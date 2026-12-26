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
	"sync"

	_ "embed"

	"github.com/sirupsen/logrus"
)

//go:embed assets/extension.csv
var embedExtensionData []byte

// Only byte-identical official snapshots are superseded. Row counts and
// timestamps cannot distinguish a stale mirror from a customized catalog.
// Reproduce with: git show <tag>:cli/ext/assets/extension.csv | shasum -a 256
var supersededCatalogs = map[string]string{
	"9a901fd39aa7bb0f997a9086329a81f9425dd5773a96e6dc01b2fd47661d1a82": "v1.11.0",
	"a3f58883d828ba5f861b1f45a3598fbcd077a2bdcde6a973eefcfe95b2a07827": "v1.12.0",
	"510a4db72da8a6b8360838188949a0ac52637161551287a900e749083f892d26": "v1.12.1",
	"0f18d3eb5b3104daa1ef879732a5f922f98403cfe75344ae2cccb9e17897e7e9": "v1.12.2",
	"9acd3876ad91471f693b67d79f50a722a1af98729aac88a7b5738b05a2b9fd47": "v1.13.0",
	"3b466d7400653973e27705b64063684b9d5b6ad7c75bb487fe8dd26f6301473b": "v1.14.0",
	"37ed6acebb6f89f534d588de591a6fabcb1d62478c5803ebda7358c132c57604": "v1.14.1",
}

func supersededCatalogVersion(data []byte) string {
	return supersededCatalogs[fmt.Sprintf("%x", sha256.Sum256(data))]
}

// Catalog is the explicit selection made by ReloadCatalog. The initial
// selection is lazy so that unrelated commands and shell completions never
// parse extension.csv. Use ActiveCatalog to read it. An explicit nil still
// means no catalog (for example, after a failed reload).
var (
	embeddedDefault     = &ExtensionCatalog{DataPath: "embedded"}
	Catalog             = embeddedDefault
	loadEmbeddedDefault = sync.OnceValue(func() *ExtensionCatalog {
		if err := embeddedDefault.Load(nil); err != nil {
			logrus.Errorf("failed to parse embedded extension data: %v", err)
			return nil
		}
		return embeddedDefault
	})
)

// ActiveCatalog resolves the initial embedded fallback once. Configured
// catalogs are still selected after reading the command's configuration.
func ActiveCatalog() *ExtensionCatalog {
	if Catalog == embeddedDefault {
		return loadEmbeddedDefault()
	}
	return Catalog
}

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
			if version := supersededCatalogVersion(fileData); i >= explicitPaths && version != "" {
				logrus.Debugf("using embedded catalog in place of the %s cache", version)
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
	// Pigsty uses the same first two package groups for node installation and repository downloads.
	nodePackage1 = "bash python3 sudo acl ca-certificates openssl curl wget lz4 zstd unzip bzip2 gzip tar tzdata chrony openssh-server util-linux rsync psmisc logrotate"
	nodePackage2 = "pv jq git make patch lsof less ncdu htop iotop socat net-tools telnet ipvsadm tuned numactl nvme-cli sysstat keepalived etcd haproxy vector pig uv wg"
	nodeBaseEL   = "zlib readline xz glibc-langpack-en cronie openssh-clients node-exporter bind-utils iproute iputils nmap-ncat procps-ng vim-minimal yum audit grubby chkconfig"
	nodeBaseDEB  = "zlib1g libreadline-dev xz-utils locales cron openssh-client node-exporter bind9-dnsutils iproute2 iputils-ping netcat-openbsd procps vim-tiny"
	nodeComboEL7 = "lz4 unzip bzip2 pv jq git ncdu make patch bash lsof wget uuid tuned nvme-cli numactl sysstat iotop htop rsync tcpdump python3 socat lrzsz net-tools ipvsadm telnet ca-certificates openssl keepalived etcd haproxy chrony cronie pig uv zlib yum audit bind-utils iproute readline vim-minimal node-exporter grubby openssh-server openssh-clients chkconfig"
)

// OSAliasOverride contains package name overrides for specific OS code combinations
// Key format: "el9", value is a map of alias -> package list
var OSAliasOverride = map[string]map[string]string{
	"el7": {
		"java-runtime":   "java-11-openjdk-src java-11-openjdk-headless",
		"ansible":        ansibleComboEL7,
		"node-bootstrap": nodeBootstrapComboEL7,
		"node-package1":  "lz4 unzip bzip2 zlib yum pv jq git ncdu make patch bash lsof wget uuid tuned nvme-cli numactl grubby sysstat iotop htop rsync tcpdump perf chkconfig uv",
		"node-package2":  "netcat socat ftp lrzsz net-tools iproute ipvsadm bind-utils telnet audit ca-certificates readline vim-minimal keepalived openssl openssh-server openssh-clients chrony cronie",
		"infra-package":  "nginx dnsmasq etcd haproxy vip-manager node-exporter keepalived-exporter pg-exporter pgbackrest-exporter redis-exporter redis valkey silo mcli sow pig",
		"infra-addons":   "grafana grafana-plugins grafana-victoriametrics-ds grafana-victorialogs-ds victoria-metrics victoria-logs victoria-traces vlogscli vmutils vector alertmanager uv",
		"extra-modules":  "blackbox-exporter nginx-exporter pev2 docker-ce docker-compose-plugin restic grafana-infinity-ds",
		"pgsql-utility":  "patroni patroni-etcd pgbouncer pgbackrest pg_timetable pg_filedump pgxnclient timescaledb-tools",
		"node-package3":  "",
		"infra":          "grafana grafana-plugins grafana-victorialogs-ds grafana-victoriametrics-ds victoria-metrics victoria-logs victoria-traces vmutils vlogscli alertmanager node-exporter blackbox-exporter nginx-exporter pg-exporter pev2 nginx dnsmasq ansible etcd python3-requests redis mcli restic",
		"node":           nodeComboEL7,
		"kube-runtime":   "containerd.io cri-dockerd",
		"oriole":         "",
	},
	"el8": {
		"ansible":        ansibleComboEL8,
		"node-bootstrap": nodeBootstrapComboEL8,
	},
	"el9": {
		"ansible":        ansibleComboEL9,
		"node-bootstrap": nodeBootstrapComboEL9,
	},
	"el10": {
		"java-runtime":   "java-21-openjdk-headless",
		"ansible":        ansibleComboEL10,
		"node-bootstrap": nodeBootstrapComboEL10,
	},
	"d11": {
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboD12,
	},
	"d12": {
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboD12,
	},
	"d13": {
		"java-runtime":   "openjdk-21-jre-headless",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboD12,
	},
	"u22": {
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	},
	"u24": {
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	},
	"u26": {
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	},
}

// ArchAliasOverride contains package name overrides for specific OS+arch combinations
// Key format: "el9.arm64", value is a map of alias -> package names
var ArchAliasOverride = map[string]map[string]string{
	"el9.arm64": {
		"pgsql-utility": "patroni.noarch patroni-etcd.noarch pgbouncer pgbackrest pg-timetable pg_filedump pgxnclient timescaledb-tools",
		"patroni":       "patroni.noarch patroni-etcd.noarch",
		"pgsql-common":  "patroni.noarch patroni-etcd.noarch pgbouncer pgbackrest pg-exporter pgbackrest-exporter vip-manager",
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
	"node-package1":       nodePackage1,
	"node-package2":       nodePackage2,
	"infra-package":       "nginx dnsmasq etcd haproxy vip-manager node-exporter keepalived-exporter pg-exporter pgbackrest-exporter redis-exporter redis valkey silo mcli sow pig lego",
	"infra-addons":        "grafana grafana-plugins grafana-victoriametrics-ds grafana-victorialogs-ds victoria-metrics victoria-logs victoria-traces vlogscli vmutils vector alertmanager",
	"extra-modules":       "blackbox-exporter nginx-exporter pev2 docker-ce docker-compose-plugin restic grafana-infinity-ds",
	"infra":               "alertmanager ansible blackbox-exporter dnsmasq etcd grafana grafana-plugins grafana-victorialogs-ds grafana-victoriametrics-ds lego mcli nginx nginx-exporter node-exporter pev2 pg-exporter python3-requests redis restic victoria-logs victoria-metrics victoria-traces vlogscli vmutils",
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
	if distroCode == "el" {
		distroCode = config.DistroEL
	}
	osCode := distroCode
	// Only a request for the host family inherits the host OS version.
	if distroCode == config.OSType {
		osCode = config.OSCode
	}
	switch distroCode {
	case config.DistroEL, "el7", "el8", "el9", "el10":
		aliases = buildDistroAliasMap(osCode, elAliasMap, elPgAliasTemplates)
	case config.DistroDEB, "d10", "d11", "d12", "d13", "u22", "u24", "u26":
		aliases = buildDistroAliasMap(osCode, debAliasMap, debPgAliasTemplates)
	default:
		aliases = map[string]string{}
	}

	if privatePG19AvailableOn(osCode) {
		aliases["openhalo"] = openHaloPackagePattern
		aliases["openhalodb"] = openHaloPackagePattern
	}
	if mimusAvailableOn(osCode) {
		aliases["mimus"] = mimusKernelPackages
		aliases["mimus-extra"] = mimusExtensionPackages
	}

	// Apply OS code-specific alias overrides for node-level package combinations.
	if overrides, ok := OSAliasOverride[osCode]; ok {
		logrus.Debugf("applying OS alias overrides for %s", osCode)
		for k, v := range overrides {
			aliases[k] = v
		}
	}

	// Apply architecture-specific overrides.
	archCode := osCode + "." + config.OSArch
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
	"java-runtime":   "java-17-openjdk-headless",
	"pg-activity":    "pg_activity",
	"pg-filedump":    "pg_filedump",
	"pgformatter":    "pgFormatter",
	"supabase":       "pg_tle_$v,pgvector_$v,pg_cron_$v,pgsodium_$v,pg_graphql_$v,pg_jsonschema_$v,wrappers_$v,vault_$v,pgjwt_$v,pgsql_http_$v,pg_net_$v,supautils_$v,index_advisor_$v,safeupdate_$v,pg_plan_filter_$v",
	"pgtde":          "pgtde-$v,pgtde-$v-contrib",
	"percona-core":   "percona-postgresql18,percona-postgresql18-server,percona-postgresql18-contrib,percona-postgresql18-plperl,percona-postgresql18-plpython3,percona-postgresql18-pltcl,percona-pg_tde18",
	"percona-main":   "percona-postgresql18,percona-postgresql18-server,percona-postgresql18-contrib,percona-postgresql18-plperl,percona-postgresql18-plpython3,percona-postgresql18-pltcl,percona-pg_tde18,percona-postgis35_18,percona-postgis35_18-client,percona-postgis35_18-utils,percona-pgvector_18,percona-wal2json18,percona-pg_repack18,percona-pgaudit18,percona-pgaudit18_set_user,percona-pg_stat_monitor18,percona-pg_gather",
	"greenplum":      "open-source-greenplum-db-7",
	"mysql":          "mysql-community-server mysql-community-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
	"node":           nodePackage1 + " " + nodePackage2 + " " + nodeBaseEL,
	"node-package3":  nodeBaseEL + " netcat ftp perf",
	"pgsql-utility":  "patroni patroni-etcd pgbouncer pgbackrest pg-timetable pg_filedump pgxnclient timescaledb-tools",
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
	"java-runtime":   "openjdk-17-jre-headless",
	"pg_activity":    "pg-activity",
	"pg_filedump":    "postgresql-filedump",
	"supabase":       "postgresql-$v-pg-tle,postgresql-$v-pg-graphql,postgresql-$v-pg-jsonschema,postgresql-$v-wrappers,postgresql-$v-pgvector,postgresql-$v-cron,postgresql-$v-pgsodium,postgresql-$v-vault,postgresql-$v-pgjwt,postgresql-$v-http,postgresql-$v-pg-net,postgresql-$v-supautils,postgresql-$v-index-advisor,postgresql-$v-pg-safeupdate,postgresql-$v-pg-plan-filter",
	"pgtde":          "pgtde-$v pgtde-$v-contrib",
	"percona-core":   "percona-postgresql-18 percona-postgresql-client-18 percona-postgresql-plperl-18 percona-postgresql-plpython3-18 percona-postgresql-pltcl-18 percona-pg-tde18",
	"percona-main":   "percona-postgresql-18 percona-postgresql-client-18 percona-postgresql-plperl-18 percona-postgresql-plpython3-18 percona-postgresql-pltcl-18 percona-pg-tde18 percona-postgresql-18-postgis-3 percona-postgresql-18-pgvector percona-postgresql-18-wal2json percona-postgresql-18-repack percona-postgresql-18-pgaudit percona-pgaudit18-set-user percona-pg-stat-monitor18 percona-pg-gather",
	"mysql":          "mysql-server mysql-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
	"node":           nodePackage1 + " " + nodePackage2 + " " + nodeBaseDEB,
	"node-package3":  nodeBaseDEB,
	"pgsql-utility":  "patroni python3-etcd pgbouncer pgbackrest pg-timetable postgresql-filedump pgxnclient timescaledb-tools",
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
