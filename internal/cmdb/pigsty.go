package cmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const metadbEnvironment = "METADB_URL"

var simpleDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// PigstyConnectionOptions follows the existing script convention: an explicit
// libpq target, METADB_URL, then service=meta. LookupEnv is a test seam.
type PigstyConnectionOptions struct {
	Database  string
	LookupEnv func(string) (string, bool)
}

// ResolvePigstyConnection resolves only the existing Pigsty CMDB convention.
// The actual connection value remains private to this package.
func ResolvePigstyConnection(options PigstyConnectionOptions) (ResolvedConnection, error) {
	if value := strings.TrimSpace(options.Database); value != "" {
		if simpleDatabaseName.MatchString(value) {
			value = "dbname=" + value
		}
		return ResolvedConnection{source: ConnectionArgSource, value: value}, nil
	}
	lookup := options.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if value, ok := lookup(metadbEnvironment); ok {
		if strings.TrimSpace(value) == "" {
			return ResolvedConnection{}, failure(CodeConnectionInvalid, "METADB_URL is empty")
		}
		return ResolvedConnection{source: ConnectionURLSource, value: value}, nil
	}
	return ResolvedConnection{source: ConnectionMetaSource, value: "service=meta"}, nil
}

// BaselineInspection reports whether init would replace either schema.
type BaselineInspection struct {
	ExistingSchemas int
}

// BaselineResult is value-free verification metadata for exact cmdb.sql use.
type BaselineResult struct {
	StatementResults int
	VerifiedObjects  int
}

var requiredPigstyObjects = []string{
	"pigsty.global_var", "pigsty.group", "pigsty.group_var", "pigsty.host",
	"pigsty.host_var", "pigsty.raw_config", "pigsty.inventory", "pglog.sample",
}

func (s *Store) InspectPigstyBaseline(ctx context.Context) (BaselineInspection, error) {
	if s == nil || s.conn == nil {
		return BaselineInspection{}, failure(CodeConnectionInvalid, "database is not open")
	}
	var count int
	if err := s.conn.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = ANY($1::text[])`, []string{"pigsty", "pglog"}).Scan(&count); err != nil {
		return BaselineInspection{}, sanitizeDatabaseFailure(CodeBaselineInspectionFailed, "baseline inspection", err)
	}
	return BaselineInspection{ExistingSchemas: count}, nil
}

// ApplyPigstyBaseline executes the selected Pigsty files/cmdb.sql as one exact
// simple-query stream. It does not translate the baseline into Go migrations.
func (s *Store) ApplyPigstyBaseline(ctx context.Context, source []byte) (BaselineResult, error) {
	if s == nil || s.conn == nil || len(bytes.TrimSpace(source)) == 0 {
		return BaselineResult{}, failure(CodeBaselineInvalid, "cmdb.sql is empty or database is not open")
	}
	applyCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	results, err := s.conn.PgConn().Exec(applyCtx, string(source)).ReadAll()
	if err != nil {
		return BaselineResult{}, failure(CodeBaselineApplyFailed, "cmdb.sql execution failed")
	}
	var verified int
	if err := s.conn.QueryRow(applyCtx, `
SELECT count(*)
  FROM unnest($1::text[]) AS object_name
 WHERE to_regclass(object_name) IS NOT NULL`, requiredPigstyObjects).Scan(&verified); err != nil {
		return BaselineResult{}, failure(CodeBaselineVerifyFailed, "cmdb.sql object verification failed")
	}
	if verified != len(requiredPigstyObjects) {
		return BaselineResult{}, failure(CodeBaselineVerifyFailed, "cmdb.sql required objects are incomplete")
	}
	return BaselineResult{StatementResults: len(results), VerifiedObjects: verified}, nil
}

type LoadResult struct {
	Globals  int
	Groups   int
	Hosts    int
	GroupVar int
	HostVar  int
}

// ReplaceDeclarationsIfCurrent serializes declaration replacement against the
// canonical raw_config observed by the caller. The five declaration tables are
// locked before the comparison and stay locked through commit.
func (s *Store) ReplaceDeclarationsIfCurrent(ctx context.Context, input Declarations, expectedCanonical []byte) (LoadResult, error) {
	if len(expectedCanonical) == 0 {
		return LoadResult{}, failure(CodeSourceChanged, "expected CMDB declaration revision is empty")
	}
	if s == nil || s.conn == nil {
		return LoadResult{}, failure(CodeConnectionInvalid, "database is not open")
	}
	want, err := CanonicalDeclarationsJSON(input)
	if err != nil {
		return LoadResult{}, err
	}
	txCtx, cancel := s.transactionContext(ctx)
	defer cancel()
	tx, err := s.conn.BeginTx(txCtx, pgx.TxOptions{})
	if err != nil {
		return LoadResult{}, failure(CodeLoadFailed, "Inventory transaction could not start")
	}
	defer tx.Rollback(txCtx) //nolint:errcheck
	if _, err := tx.Exec(txCtx, `LOCK TABLE pigsty.global_var, pigsty.group, pigsty.group_var, pigsty.host, pigsty.host_var IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return LoadResult{}, failure(CodeLoadFailed, "Inventory tables could not be locked")
	}
	var raw []byte
	if err := tx.QueryRow(txCtx, `SELECT jsonb_build_object FROM pigsty.raw_config`).Scan(&raw); err != nil {
		return LoadResult{}, failure(CodeRawConfigInvalid, "raw_config could not be read during replacement")
	}
	current, err := CanonicalRawConfigJSON(raw)
	if err != nil {
		return LoadResult{}, err
	}
	if !bytes.Equal(current, expectedCanonical) {
		return LoadResult{}, failure(CodeSourceChanged, "CMDB declarations changed after planning")
	}
	if _, err := tx.Exec(txCtx, `TRUNCATE pigsty.group, pigsty.host, pigsty.group_var, pigsty.host_var, pigsty.global_var`); err != nil {
		return LoadResult{}, failure(CodeLoadFailed, "Inventory tables could not be replaced")
	}

	result, err := replaceDeclarationRows(txCtx, tx, input)
	if err != nil {
		return LoadResult{}, err
	}
	stored, err := verifiedDeclarations(tx.QueryRow(txCtx, readInventorySQL))
	if err != nil {
		return LoadResult{}, err
	}
	if !bytes.Equal(stored, want) {
		return LoadResult{}, failure(CodeLoadFailed, "raw_config differs from the requested declarations")
	}
	if err := tx.Commit(txCtx); err != nil {
		return LoadResult{}, failure(CodeLoadFailed, "Inventory transaction could not commit")
	}
	return result, nil
}

func replaceDeclarationRows(ctx context.Context, tx pgx.Tx, input Declarations) (LoadResult, error) {
	result := LoadResult{}
	for _, field := range input.Globals {
		if _, err := tx.Exec(ctx, `INSERT INTO pigsty.global_var (key, value) VALUES ($1, $2::jsonb) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, mtime = now()`, field.Key, string(field.Value)); err != nil {
			return LoadResult{}, failure(CodeLoadFailed, "global declarations could not be loaded")
		}
		result.Globals++
	}
	for _, group := range input.Groups {
		if _, err := tx.Exec(ctx, `INSERT INTO pigsty.group (cls) VALUES ($1) ON CONFLICT (cls) DO UPDATE SET mtime = now()`, group.Name); err != nil {
			return LoadResult{}, failure(CodeLoadFailed, "groups could not be loaded")
		}
		result.Groups++
		for _, field := range group.Vars {
			if _, err := tx.Exec(ctx, `INSERT INTO pigsty.group_var (cls, key, value) VALUES ($1, $2, $3::jsonb) ON CONFLICT (cls, key) DO UPDATE SET value = EXCLUDED.value, mtime = now()`, group.Name, field.Key, string(field.Value)); err != nil {
				return LoadResult{}, failure(CodeLoadFailed, "group variables could not be loaded")
			}
			result.GroupVar++
		}
		for _, host := range group.Hosts {
			if _, err := tx.Exec(ctx, `INSERT INTO pigsty.host (cls, ip) VALUES ($1, $2::inet) ON CONFLICT (cls, ip) DO UPDATE SET mtime = now()`, group.Name, host.IP); err != nil {
				return LoadResult{}, failure(CodeLoadFailed, "hosts could not be loaded")
			}
			result.Hosts++
			for _, field := range host.Vars {
				if _, err := tx.Exec(ctx, `INSERT INTO pigsty.host_var (cls, ip, key, value) VALUES ($1, $2::inet, $3, $4::jsonb) ON CONFLICT (cls, ip, key) DO UPDATE SET value = EXCLUDED.value, mtime = now()`, group.Name, host.IP, field.Key, string(field.Value)); err != nil {
					return LoadResult{}, failure(CodeLoadFailed, "host variables could not be loaded")
				}
				result.HostVar++
			}
		}
	}
	return result, nil
}

type TextField struct {
	Key   string
	Value string
}

type OSDefaults struct {
	Values   []JSONField
	Packages []TextField
}

type DefaultsResult struct {
	Values   int
	Packages int
}

// ApplyOSDefaults mirrors the loader's separate best-effort default update.
func (s *Store) ApplyOSDefaults(ctx context.Context, input OSDefaults) (DefaultsResult, error) {
	if s == nil || s.conn == nil {
		return DefaultsResult{}, failure(CodeConnectionInvalid, "database is not open")
	}
	if len(input.Values) == 0 && len(input.Packages) == 0 {
		return DefaultsResult{}, nil
	}
	txCtx, cancel := s.transactionContext(ctx)
	defer cancel()
	tx, err := s.conn.BeginTx(txCtx, pgx.TxOptions{})
	if err != nil {
		return DefaultsResult{}, failure(CodeDefaultsFailed, "OS-default transaction could not start")
	}
	defer tx.Rollback(txCtx) //nolint:errcheck
	result := DefaultsResult{}
	for _, field := range input.Values {
		if field.Key == "" || !json.Valid(field.Value) {
			return DefaultsResult{}, failure(CodeDefaultsFailed, "OS-default value is invalid")
		}
		tag, err := tx.Exec(txCtx, `UPDATE pigsty.default_var SET value = $1::jsonb WHERE key = $2`, string(field.Value), field.Key)
		if err != nil {
			return DefaultsResult{}, failure(CodeDefaultsFailed, "OS-default values could not be updated")
		}
		result.Values += int(tag.RowsAffected())
	}
	if len(input.Packages) > 0 {
		if _, err := tx.Exec(txCtx, `TRUNCATE pigsty.package_map`); err != nil {
			return DefaultsResult{}, failure(CodeDefaultsFailed, "package map could not be replaced")
		}
		for _, field := range input.Packages {
			if field.Key == "" {
				return DefaultsResult{}, failure(CodeDefaultsFailed, "package map key is empty")
			}
			if _, err := tx.Exec(txCtx, `INSERT INTO pigsty.package_map (key, value) VALUES ($1, $2)`, field.Key, field.Value); err != nil {
				return DefaultsResult{}, failure(CodeDefaultsFailed, "package map could not be loaded")
			}
			result.Packages++
		}
	}
	if err := tx.Commit(txCtx); err != nil {
		return DefaultsResult{}, failure(CodeDefaultsFailed, "OS-default transaction could not commit")
	}
	return result, nil
}

func (s *Store) RawConfig(ctx context.Context) ([]byte, error) {
	if s == nil || s.conn == nil {
		return nil, failure(CodeConnectionInvalid, "database is not open")
	}
	var body []byte
	if err := s.conn.QueryRow(ctx, `SELECT jsonb_build_object FROM pigsty.raw_config`).Scan(&body); err != nil || !json.Valid(body) {
		return nil, failure(CodeDumpFailed, "raw_config could not be read")
	}
	return bytes.Clone(body), nil
}

// PigstyInspection is safe structural metadata plus the private canonical
// raw_config revision needed by Check and Load orchestration.
type PigstyInspection struct {
	VerifiedObjects int
	Globals         int
	Groups          int
	Hosts           int
	GroupVars       int
	HostVars        int
	CanonicalRaw    []byte
}

// InspectPigstyCMDB verifies the existing schema, declaration projection, and
// dynamic Inventory projection without mutating the database.
func (s *Store) InspectPigstyCMDB(ctx context.Context) (PigstyInspection, error) {
	if s == nil || s.conn == nil {
		return PigstyInspection{}, failure(CodeConnectionInvalid, "database is not open")
	}
	inspection := PigstyInspection{}
	if err := s.conn.QueryRow(ctx, `
SELECT count(*)
  FROM unnest($1::text[]) AS object_name
 WHERE to_regclass(object_name) IS NOT NULL`, requiredPigstyObjects).Scan(&inspection.VerifiedObjects); err != nil {
		return PigstyInspection{}, sanitizeDatabaseFailure(CodeBaselineInspectionFailed, "schema inspection", err)
	}
	if inspection.VerifiedObjects != len(requiredPigstyObjects) {
		return PigstyInspection{}, failure(CodeBaselineVerifyFailed, "required Pigsty CMDB objects are incomplete")
	}
	if err := s.conn.QueryRow(ctx, `
SELECT (SELECT count(*) FROM pigsty.global_var),
       (SELECT count(*) FROM pigsty.group),
       (SELECT count(*) FROM pigsty.host),
       (SELECT count(*) FROM pigsty.group_var),
       (SELECT count(*) FROM pigsty.host_var)`).Scan(
		&inspection.Globals, &inspection.Groups, &inspection.Hosts,
		&inspection.GroupVars, &inspection.HostVars,
	); err != nil {
		return PigstyInspection{}, sanitizeDatabaseFailure(CodeBaselineInspectionFailed, "declaration inspection", err)
	}
	canonical, err := verifiedDeclarations(s.conn.QueryRow(ctx, readInventorySQL))
	if err != nil {
		return PigstyInspection{}, err
	}
	inspection.CanonicalRaw = canonical
	return inspection, nil
}

// Read the declaration and dynamic views in one snapshot. Keep expanded host variables
// in PostgreSQL. Only declaration bytes and a membership check leave the database.
// Scalar subqueries require each view to produce a single result.
const readInventorySQL = `
WITH dynamic AS (SELECT (SELECT text FROM pigsty.inventory)::jsonb AS doc),
     members AS (
         SELECT g.cls, coalesce(array_agg(host(h.ip) ORDER BY host(h.ip)) FILTER (WHERE h.ip IS NOT NULL), ARRAY[]::text[]) AS hosts
           FROM pigsty.group g LEFT JOIN pigsty.host h USING (cls) GROUP BY g.cls
     ),
     children AS (SELECT DISTINCT jsonb_array_elements_text(doc #> '{all,children}') AS cls FROM dynamic),
     hostvars AS (SELECT key, jsonb_typeof(value) AS kind FROM dynamic, jsonb_each(doc #> '{_meta,hostvars}'))
SELECT (SELECT jsonb_build_object FROM pigsty.raw_config),
       coalesce(jsonb_typeof(doc #> '{all,children}') = 'array'
       AND jsonb_typeof(doc #> '{_meta,hostvars}') = 'object'
       AND NOT EXISTS (
           -- Pigsty also lists a synthetic meta child when any group exists.
           SELECT FROM members m FULL JOIN children c USING (cls)
            WHERE c.cls IS NULL OR (m.cls IS NULL AND c.cls <> 'meta')
       ) AND NOT EXISTS (
           SELECT FROM members m FULL JOIN jsonb_each(doc - 'all' - '_meta') g ON g.key = m.cls
            WHERE m.cls IS NULL OR g.key IS NULL OR jsonb_typeof(g.value->'hosts') IS DISTINCT FROM 'array'
               OR m.hosts IS DISTINCT FROM
                  ARRAY(SELECT value FROM jsonb_array_elements_text(g.value->'hosts') ORDER BY value)
       ) AND NOT EXISTS (
           SELECT FROM (SELECT DISTINCT to_jsonb(ip) #>> '{}' AS key FROM pigsty.host) h
             FULL JOIN hostvars v USING (key) WHERE h.key IS NULL OR v.kind IS DISTINCT FROM 'object'
       ), false)
  FROM dynamic`

func verifiedDeclarations(row pgx.Row) ([]byte, error) {
	var raw []byte
	var valid bool
	if err := row.Scan(&raw, &valid); err != nil || !valid {
		return nil, failure(CodeInventoryFailed, "the CMDB projections or group and host memberships could not be verified")
	}
	return CanonicalRawConfigJSON(raw)
}
