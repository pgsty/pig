package ext

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/pgver"
	"slices"
	"sort"
	"strings"

	_ "embed"

	"github.com/sirupsen/logrus"
)

//go:embed assets/extension.csv
var embedExtensionData []byte

// The global default extension catalog (use config file if applicable, fallback to embedded data)
var Catalog, _ = NewExtensionCatalog()

// ExtensionCatalog hold extension metadata, for given DataPath or embed data
type ExtensionCatalog struct {
	Extensions  []*Extension
	ExtNameMap  map[string]*Extension
	ExtPkgMap   map[string]*Extension
	Dependency  map[string][]string
	ControlLess map[string]bool
	DataPath    string
}

// ReloadCatalog reloads the extension catalog from the default data path
func ReloadCatalog(paths ...string) (err error) {
	Catalog, err = NewExtensionCatalog(paths...)
	return
}

// NewExtensionCatalog creates a new ExtensionCatalog, using embedded data if any error occurs
func NewExtensionCatalog(paths ...string) (*ExtensionCatalog, error) {
	ec := &ExtensionCatalog{DataPath: "embedded"}
	var data []byte
	explicitPaths := len(paths)
	var defaultCsvPath string
	if config.ConfigDir != "" {
		defaultCsvPath = filepath.Join(config.ConfigDir, "extension.csv")
		if !slices.Contains(paths, defaultCsvPath) {
			paths = append(paths, defaultCsvPath)
		}
	}

	for i, path := range paths {
		if fileData, err := os.ReadFile(path); err == nil {
			// git show v1.11.0:cli/ext/assets/extension.csv | sha256sum
			// Only supersede the unmodified official cache loaded by default.
			if i >= explicitPaths && fmt.Sprintf("%x", sha256.Sum256(fileData)) == "9a901fd39aa7bb0f997a9086329a81f9425dd5773a96e6dc01b2fd47661d1a82" {
				logrus.Debug("using embedded catalog in place of the v1.11.0 cache")
				continue
			}
			logrus.Debugf("check extension csv data file: %s", path)
			data = fileData
			ec.DataPath = path
			break
		}
	}
	if err := ec.Load(data); err != nil {
		if ec.DataPath != defaultCsvPath {
			logrus.Debugf("failed to load extension data from %s, using embedded", ec.DataPath)
		} else {
			logrus.Debugf("extension data not found at default path, using embedded")
		}
		ec.DataPath = "embedded"
		if err = ec.Load(embedExtensionData); err != nil {
			logrus.Errorf("failed to parse embedded extension data: %v", err)
			return nil, fmt.Errorf("failed to load extension catalog: %w", err)
		}
		return ec, nil
	}
	logrus.Debugf("extension catalog loaded: %s", ec.DataPath)
	return ec, nil
}

// Load loads extension data from the provided data or embedded data
func (ec *ExtensionCatalog) Load(data []byte) error {
	var csvReader *csv.Reader
	if data == nil {
		data = embedExtensionData
		ec.DataPath = "embedded"
	}
	csvReader = csv.NewReader(bytes.NewReader(data))
	if _, err := csvReader.Read(); err != nil {
		return fmt.Errorf("failed to read CSV header: %v", err)
	}

	// read & parse all records
	records, err := csvReader.ReadAll()
	if err != nil {
		return fmt.Errorf("failed to read CSV records: %v", err)
	}
	extensions := make([]Extension, 0, len(records))
	for _, record := range records {
		ext, err := parseCatalogExtension(record)
		if err != nil {
			logrus.Debugf("failed to parse extension record: %v", err)
			return fmt.Errorf("failed to parse extension record: %v", err)
		}
		extensions = append(extensions, *ext)
	}
	sort.Slice(extensions, func(i, j int) bool {
		return extensions[i].ID < extensions[j].ID
	})

	// update peripheral data
	ec.Extensions = make([]*Extension, len(extensions))
	ec.ExtNameMap = make(map[string]*Extension)
	ec.ExtPkgMap = make(map[string]*Extension)
	ec.Dependency = make(map[string][]string)
	for i := range extensions {
		ext := &extensions[i]
		ec.Extensions[i] = ext
		ec.ExtNameMap[ext.Name] = ext
		// Use Pkg field as alias for lead extensions
		if ext.Pkg != "" && ext.Lead {
			ec.ExtPkgMap[ext.Pkg] = ext
		}
		if len(ext.Requires) > 0 {
			for _, req := range ext.Requires {
				if _, exists := ec.Dependency[req]; !exists {
					ec.Dependency[req] = []string{ext.Name}
				} else {
					ec.Dependency[req] = append(ec.Dependency[req], ext.Name)
				}
			}
		}
	}

	var ctrlLess = make(map[string]bool)
	for _, ext := range ec.Extensions {
		if ext.HasLib && !ext.NeedDDL {
			ctrlLess[ext.Name] = true
		}
	}
	ec.ControlLess = ctrlLess
	return nil
}

func parseCatalogExtension(record []string) (*Extension, error) {
	extension, err := ParseExtension(record)
	if err != nil {
		return nil, err
	}
	oldOpenHalo := extension.Name == "aux_mysql" && extension.Pkg == "openhalo" && !slices.Equal(extension.PgVer, []string{"19"})
	if !oldOpenHalo && !legacyPGTDECatalog(extension) {
		return extension, nil
	}
	// The source manifest and binary matrix must describe the same kernel as the provider.
	reader := csv.NewReader(bytes.NewReader(embedExtensionData))
	for {
		record, err := reader.Read()
		if err != nil {
			return nil, fmt.Errorf("read embedded %s record: %w", extension.Name, err)
		}
		if len(record) > 1 && record[1] == extension.Name {
			return ParseExtension(record)
		}
	}
}

// Older Pigsty catalogs used Percona system packages or a PG18-only source list.
func legacyPGTDECatalog(e *Extension) bool {
	if e.Name != "pg_tde" || e.Pkg != "pg_tde" || e.Repo != "PIGSTY" {
		return false
	}
	switch strings.Join(e.PgVer, ",") {
	case "17", "18,17":
		return e.RpmPkg == "percona-postgresql$v" && e.DebPkg == "percona-postgresql-$v"
	case "18":
		if e.RpmPkg != "pgtde-$v" || e.DebPkg != "pgtde-$v" || (e.Version != "2.2.1" && e.Version != "2.2.2") {
			return false
		}
		return !strings.Contains(e.Source, ".sources.sha256") &&
			slices.Contains(strings.Fields(e.Source), "percona-pg_tde18-"+e.Version+".tar.gz")
	}
	return false
}

// ExtensionCount returns the catalog entry count, including package-only
// utilities and retained lifecycle records.
func (ec *ExtensionCatalog) ExtensionCount() int {
	if ec == nil {
		return 0
	}
	return len(ec.Extensions)
}

const (
	ansibleComboEL7  = "ansible sshpass"
	ansibleComboEL8  = "ansible sshpass python3.12-jmespath python3-cryptography"
	ansibleComboEL9  = "ansible sshpass python3-jmespath"
	ansibleComboEL10 = "ansible sshpass"
	ansibleComboDEB  = "ansible sshpass python3-jmespath"

	nodeBootstrapComboEL7  = "ansible python3 python36-requests python36-idna yum-utils sow sshpass"
	nodeBootstrapComboEL8  = "ansible python3 python3-requests python3.12-jmespath python3-cryptography dnf-utils sow sshpass"
	nodeBootstrapComboEL9  = "ansible python3 python3-requests python3-jmespath python3-cryptography dnf-utils sow sshpass"
	nodeBootstrapComboEL10 = "ansible python3 python3-requests python3-jmespath python3-cryptography dnf-utils sow sshpass crypto-policies-scripts"
	nodeBootstrapComboD12  = "ansible python3 python3-requests python3-jmespath sow sshpass tnftp linux-perf"
	nodeBootstrapComboU22  = "ansible python3 python3-requests python3-jmespath sow sshpass ftp linux-tools-generic"
	nodeComboEL7           = "audit bash bind-utils bzip2 ca-certificates chkconfig chrony cronie etcd git grubby haproxy htop iotop ipvsadm jq keepalived lsof lz4 make ncdu net-tools node-exporter numactl nvme-cli openssh-clients openssh-server openssl patch pig pv python3 readline rsync socat sysstat tcpdump telnet tuned unzip uv vector vim-minimal wget yum zlib"
)

// OSAliasOverride contains package name overrides for specific OS code combinations
// Key format: "el9", value is a map of alias -> package list
var OSAliasOverride = map[string]map[string]string{
	"el7": {
		"java-runtime":   "java-11-openjdk-src java-11-openjdk-headless",
		"ansible":        ansibleComboEL7,
		"node-bootstrap": nodeBootstrapComboEL7,
		"node":           nodeComboEL7,
		"kube-runtime":   "containerd.io cri-dockerd",
		"oriole":         "",
	},
	"el8": {
		"java-runtime":   "java-17-openjdk-src java-17-openjdk-headless",
		"ansible":        ansibleComboEL8,
		"node-bootstrap": nodeBootstrapComboEL8,
	},
	"el9": {
		"java-runtime":   "java-17-openjdk-src java-17-openjdk-headless",
		"ansible":        ansibleComboEL9,
		"node-bootstrap": nodeBootstrapComboEL9,
	},
	"el10": {
		"java-runtime":   "java-21-openjdk-src java-21-openjdk-headless",
		"ansible":        ansibleComboEL10,
		"node-bootstrap": nodeBootstrapComboEL10,
	},
	"d11": {
		"java-runtime":   "openjdk-17-jdk",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboD12,
	},
	"d12": {
		"java-runtime":   "openjdk-17-jdk",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboD12,
	},
	"d13": {
		"java-runtime":   "openjdk-21-jdk",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboD12,
	},
	"u22": {
		"java-runtime":   "openjdk-17-jdk",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	},
	"u24": {
		"java-runtime":   "openjdk-17-jdk",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	},
	"u26": {
		"java-runtime":   "openjdk-17-jdk",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	},
}

// ArchAliasOverride contains package name overrides for specific OS+arch combinations
// Key format: "el9.arm64", value is a map of alias -> package names
var ArchAliasOverride = map[string]map[string]string{
	"el9.arm64": {
		"patroni":      "patroni.noarch patroni-etcd.noarch",
		"pgsql-common": "patroni.noarch patroni-etcd.noarch pgbouncer pgbackrest pg-exporter pgbackrest-exporter vip-manager",
	},
}

// commonAliases defines package aliases shared identically by EL and DEB distributions.
var commonAliases = map[string]string{
	// Legacy underscore package names remain aliases for the canonical hyphenated packages.
	"blackbox_exporter":   "blackbox-exporter",
	"kafka_exporter":      "kafka-exporter",
	"keepalived_exporter": "keepalived-exporter",
	"mongodb_exporter":    "mongodb-exporter",
	"mysqld_exporter":     "mysqld-exporter",
	"nginx_exporter":      "nginx-exporter",
	"node_exporter":       "node-exporter",
	"pg_exporter":         "pg-exporter",
	"pg_timetable":        "pg-timetable",
	"pgbackrest_exporter": "pgbackrest-exporter",
	"redis_exporter":      "redis-exporter",
	"zfs_exporter":        "zfs-exporter",
	"pg_hardstorage":      "pg-hardstorage",
	"timescaledb-utils":   "timescaledb-tools timescaledb-event-streamer",
	"agensgraph":          "agensgraph-$v",
	"agens":               "agensgraph-$v",
	"polardb":             "polardb-$v",
	"polar":               "polardb-$v",
	"ivorysql":            "ivorysql-$v ivorysql-$v-contrib",
	"ivorysqldb":          "ivorysql-$v ivorysql-$v-contrib",
	"babelfish":           "babelfish-$v",
	"babelfishpg":         "babelfish-$v",
	"orioledb":            "orioledb-$v",
	"orioledb-server":     "orioledb-$v",
	"pgedge":              "pgedge-$v",
	"ferretdb":            "ferretdb2",
	"cloudberry":          "cloudberry cloudberry-backup cloudberry-pxf",
	"docker":              "docker-ce docker-compose-plugin",
	"kafka-stack":         "kafka kafka-exporter jmx-exporter",
	"kube-runtime":        "containerd.io",
	"kubernetes":          "kubeadm kubelet kubectl",
	"infra":               "alertmanager ansible blackbox-exporter certbot dnsmasq etcd grafana grafana-plugins grafana-victorialogs-ds grafana-victoriametrics-ds mcli nginx nginx-exporter node-exporter pev2 pg-exporter python3-certbot-nginx python3-requests redis restic victoria-logs victoria-metrics victoria-traces vlogscli vmutils",
	"infra-extra":         "victoria-metrics victoria-metrics-cluster vmutils grafana-victoriametrics-ds victoria-logs vlogscli vlagent victoria-traces grafana-victorialogs-ds rclone mysqld-exporter mongodb-exporter kafka-exporter openbao kes juicefs duckdb vray",
	"victoria":            "victoria-metrics victoria-metrics-cluster vmutils grafana-victoriametrics-ds victoria-logs vlogscli vlagent victoria-traces grafana-victorialogs-ds",
	"vmetrics":            "victoria-metrics victoria-metrics-cluster vmutils",
	"vlogs":               "victoria-logs vlogscli vlagent",
	"vtraces":             "victoria-traces",
}

func buildDistroAliasMap(osCode string, distroAliases, pkgMapTmpl map[string]string) map[string]string {
	pkgMap := make(map[string]string, len(commonAliases)+len(distroAliases)+len(pkgMapTmpl)*(len(pgver.KnownMajors())+1))
	for k, v := range commonAliases {
		pkgMap[k] = v
	}
	for k, v := range distroAliases {
		pkgMap[k] = v
	}
	for k, v := range pkgMapTmpl {
		pkgMap[k] = v
	}
	for _, ver := range pgver.KnownMajors() {
		pgPrefix := fmt.Sprintf("pg%d", ver)
		for k, v := range pkgMapTmpl {
			pkgMap[strings.Replace(k, "pgsql", pgPrefix, 1)] = platformPackagePattern(v, osCode, ver)
		}
	}
	return pkgMap
}

// platformAliases builds the static package names for one resolver.
func platformAliases(distroCode string) map[string]string {
	var aliases map[string]string
	if distroCode == "" {
		distroCode = config.OSType
	}
	osCode := distroCode
	switch distroCode {
	case "el", config.DistroEL, config.DistroDEB:
		osCode = config.OSCode
	}
	switch distroCode {
	case "el", "rpm", "el7", "el8", "el9", "el10":
		aliases = buildDistroAliasMap(osCode, elAliasMap, elPgAliasTemplates)
	case "deb", "d10", "d11", "d12", "d13", "u22", "u24", "u26":
		aliases = buildDistroAliasMap(osCode, debAliasMap, debPgAliasTemplates)
	default:
		aliases = map[string]string{}
	}

	if openHaloAvailableOn(osCode) {
		for _, alias := range []string{"openhalo", "openhalodb", "openhalo-19", "openhalo19"} {
			aliases[alias] = OpenHaloPackage
		}
	}

	// Apply OS code-specific alias overrides for node-level package combinations.
	if overrides, ok := OSAliasOverride[config.OSCode]; ok {
		logrus.Debugf("applying OS alias overrides for %s", config.OSCode)
		for k, v := range overrides {
			aliases[k] = v
		}
	}

	// Apply architecture-specific overrides.
	archCode := config.OSCode + "." + config.OSArch
	if overrides, ok := ArchAliasOverride[archCode]; ok {
		logrus.Debugf("applying alias overrides for %s", archCode)
		for k, v := range overrides {
			aliases[k] = v
		}
	}
	return aliases
}

var elAliasMap = map[string]string{
	"postgresql":     "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib postgresql$v-plperl postgresql$v-plpython3 postgresql$v-pltcl",
	"pgsql-common":   "patroni patroni-etcd pgbouncer pgbackrest pg-exporter pgbackrest-exporter vip-manager",
	"patroni":        "patroni patroni-etcd",
	"ansible":        ansibleComboEL9,
	"node-bootstrap": nodeBootstrapComboEL9,
	"java-runtime":   "java-17-openjdk-src java-17-openjdk-headless",
	"pg-activity":    "pg_activity",
	"pg-filedump":    "pg_filedump",
	"pgformatter":    "pgFormatter",
	"ivorysql5":      "ivorysql-18",
	"supabase":       "pg_tle_$v,pgvector_$v,pg_cron_$v,pgsodium_$v,pg_graphql_$v,pg_jsonschema_$v,wrappers_$v,vault_$v,pgjwt_$v,pgsql_http_$v,pg_net_$v,supautils_$v,index_advisor_$v,safeupdate_$v,pg_plan_filter_$v",
	"pgtde":          "pgtde-$v,pgtde-$v-contrib",
	"percona-core":   "percona-postgresql18,percona-postgresql18-server,percona-postgresql18-contrib,percona-postgresql18-plperl,percona-postgresql18-plpython3,percona-postgresql18-pltcl,percona-pg_tde18",
	"percona-main":   "percona-postgresql18,percona-postgresql18-server,percona-postgresql18-contrib,percona-postgresql18-plperl,percona-postgresql18-plpython3,percona-postgresql18-pltcl,percona-pg_tde18,percona-postgis35_18,percona-postgis35_18-client,percona-postgis35_18-utils,percona-pgvector_18,percona-wal2json18,percona-pg_repack18,percona-pgaudit18,percona-pgaudit18_set_user,percona-pg_stat_monitor18,percona-pg_gather",
	"greenplum":      "open-source-greenplum-db-7",
	"mysql":          "mysql-community-server mysql-community-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
	"node":           "audit bash bind-utils bzip2 ca-certificates chkconfig chrony cronie dnf etcd git grubby haproxy htop iotop ipvsadm jq keepalived lsof lz4 make ncdu net-tools node-exporter numactl nvme-cli openssh-clients openssh-server openssl patch pig pv python3 readline rsync socat sysstat tcpdump telnet tuned unzip uv vector vim-minimal wget zlib",
}

var elPgAliasTemplates = map[string]string{
	"pgsql":         "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib postgresql$v-plperl postgresql$v-plpython3 postgresql$v-pltcl",
	"pgsql-mini":    "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib",
	"pgsql-core":    "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib postgresql$v-plperl postgresql$v-plpython3 postgresql$v-pltcl",
	"pgsql-full":    "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib postgresql$v-plperl postgresql$v-plpython3 postgresql$v-pltcl postgresql$v-llvmjit postgresql$v-test postgresql$v-devel",
	"pgsql-main":    "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib postgresql$v-plperl postgresql$v-plpython3 postgresql$v-pltcl pg_repack_$v wal2json_$v pgvector_$v",
	"pgsql-client":  "postgresql$v",
	"pgsql-server":  "postgresql$v-server postgresql$v-libs postgresql$v-contrib",
	"pgsql-contrib": "postgresql$v-contrib",
	"pgsql-devel":   "postgresql$v-devel",
	"pgsql-basic":   "pg_repack_$v wal2json_$v pgvector_$v",
}

var debAliasMap = map[string]string{
	"postgresql":     "postgresql-$v",
	"pgsql-common":   "patroni python3-etcd pgbouncer pgbackrest pg-exporter pgbackrest-exporter vip-manager",
	"patroni":        "patroni python3-etcd",
	"ansible":        ansibleComboDEB,
	"node-bootstrap": nodeBootstrapComboU22,
	"java-runtime":   "openjdk-17-jdk",
	"pg_activity":    "pg-activity",
	"pg_filedump":    "postgresql-filedump",
	"ivorysql-5":     "ivorysql-18",
	"supabase":       "postgresql-$v-pg-tle,postgresql-$v-pg-graphql,postgresql-$v-pg-jsonschema,postgresql-$v-wrappers,postgresql-$v-pgvector,postgresql-$v-cron,postgresql-$v-pgsodium,postgresql-$v-vault,postgresql-$v-pgjwt,postgresql-$v-http,postgresql-$v-pg-net,postgresql-$v-supautils,postgresql-$v-index-advisor,postgresql-$v-pg-safeupdate,postgresql-$v-pg-plan-filter",
	"pgtde":          "pgtde-$v pgtde-$v-contrib",
	"percona-core":   "percona-postgresql-18 percona-postgresql-client-18 percona-postgresql-plperl-18 percona-postgresql-plpython3-18 percona-postgresql-pltcl-18 percona-pg-tde18",
	"percona-main":   "percona-postgresql-18 percona-postgresql-client-18 percona-postgresql-plperl-18 percona-postgresql-plpython3-18 percona-postgresql-pltcl-18 percona-pg-tde18 percona-postgresql-18-postgis-3 percona-postgresql-18-pgvector percona-postgresql-18-wal2json percona-postgresql-18-repack percona-postgresql-18-pgaudit percona-pgaudit18-set-user percona-pg-stat-monitor18 percona-pg-gather",
	"mysql":          "mysql-server mysql-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
	"node":           "acl bash bzip2 ca-certificates chrony cron etcd git haproxy htop iotop ipvsadm jq keepalived libreadline-dev lsof lz4 make ncdu net-tools node-exporter numactl nvme-cli openssh-client openssh-server openssl patch pig pv python3 rsync socat sysstat telnet tuned unzip uv vector vim-tiny wget zlib1g",
}

var debPgAliasTemplates = map[string]string{
	"pgsql":         "postgresql-$v postgresql-client-$v postgresql-plpython3-$v postgresql-plperl-$v postgresql-pltcl-$v",
	"pgsql-mini":    "postgresql-$v postgresql-client-$v",
	"pgsql-core":    "postgresql-$v postgresql-client-$v postgresql-plpython3-$v postgresql-plperl-$v postgresql-pltcl-$v",
	"pgsql-full":    "postgresql-$v postgresql-client-$v postgresql-plpython3-$v postgresql-plperl-$v postgresql-pltcl-$v postgresql-server-dev-$v",
	"pgsql-main":    "postgresql-$v postgresql-client-$v postgresql-plpython3-$v postgresql-plperl-$v postgresql-pltcl-$v postgresql-$v-repack postgresql-$v-wal2json postgresql-$v-pgvector",
	"pgsql-client":  "postgresql-client-$v",
	"pgsql-server":  "postgresql-$v",
	"pgsql-contrib": "", // Debian bundles contrib modules in the server package.
	"pgsql-devel":   "postgresql-server-dev-$v",
	"pgsql-basic":   "postgresql-$v-repack postgresql-$v-wal2json postgresql-$v-pgvector",
}
