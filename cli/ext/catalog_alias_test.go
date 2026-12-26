package ext

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/pgver"

	"go.yaml.in/yaml/v4"
)

func withAliasMapTestEnv(t *testing.T, osType, osCode, osArch string) func() {
	t.Helper()

	oldOSType := config.OSType
	oldOSCode := config.OSCode
	oldOSArch := config.OSArch

	config.OSType = osType
	config.OSCode = osCode
	config.OSArch = osArch

	return func() {
		config.OSType = oldOSType
		config.OSCode = oldOSCode
		config.OSArch = oldOSArch
	}
}

// Set PIG_TEST_PIGSTY_VARS to a Pigsty roles/node_id/vars directory or the
// output of pgext gen conf to check the embedded catalog before a release.
func TestPigstyPackageMap(t *testing.T) {
	dir := os.Getenv("PIG_TEST_PIGSTY_VARS")
	if dir == "" {
		t.Skip("set PIG_TEST_PIGSTY_VARS to compare Pigsty package maps")
	}
	catalog := loadEmbeddedCatalogForTest(t)
	for code := range validOSCodes {
		family := config.DistroDEB
		if strings.HasPrefix(code, "el") {
			family = config.DistroEL
		}
		for _, arch := range []string{"amd64", "arm64"} {
			platform := osFullName(code, arch)
			t.Run(platform, func(t *testing.T) {
				t.Cleanup(withResolveAliasTestEnv(t, family, "", code, arch, catalog))
				data, err := os.ReadFile(filepath.Join(dir, platform+".yml"))
				if err != nil {
					t.Fatal(err)
				}
				var vars struct {
					Packages map[string]string `yaml:"package_map"`
					Node     []string          `yaml:"node_packages_default"`
					Infra    []string          `yaml:"infra_packages_default"`
				}
				if err := yaml.Unmarshal(data, &vars); err != nil {
					t.Fatal(err)
				}
				if vars.Packages["java-runtime"] == "" || vars.Packages["kafka-stack"] == "" {
					t.Fatal("missing Kafka package aliases")
				}
				// Unnumbered category aliases follow the platform's supported default major.
				templateMajor := packageMajor(0, nil)
				if !pgver.SupportsOS(code, templateMajor) {
					t.Fatalf("unsupported default PG %d on %s", templateMajor, code)
				}
				for name, batches := range map[string][]string{"node": vars.Node, "infra": vars.Infra} {
					want := ProcessPkgName(strings.Join(batches, " "), templateMajor)
					got := ResolveInstallPackages(templateMajor, []string{name}, false).Packages
					slices.Sort(want)
					slices.Sort(got)
					if !slices.Equal(got, want) {
						t.Errorf("%s = %v, Pigsty expects %v", name, got, want)
					}
				}
				// Also check the reverse direction. A missing alias in the
				// generated YAML cannot be caught by resolving its keys.
				for _, ext := range catalog.Extensions {
					if !ext.Lead || ext.Contrib || slices.Contains(ext.Tags, "fork") {
						continue
					}
					if vars.Packages[ext.Pkg] == "" {
						t.Errorf("missing individual alias %s", ext.Pkg)
					}
				}
				for name, pattern := range vars.Packages {
					major := templateMajor
					switch name {
					case "agensgraph", "agens", "orioledb", "orioledb-server":
						major = 18
					case "polar", "polardb":
						major = 17
					}
					if e := catalog.ExtPkgMap[name]; e != nil && !e.Contrib {
						// Compare on a declared major when a package is absent on the default major.
						versions := e.DebPg
						if family == config.DistroEL {
							versions = e.RpmPg
						}
						if len(versions) > 0 && !slices.Contains(versions, strconv.Itoa(major)) {
							major, err = strconv.Atoi(versions[0])
							if err != nil {
								t.Fatal(err)
							}
						}
					}
					if fixedPG19Kernel(name) != "" {
						major = 19
					}
					want := ProcessPkgName(pattern, major)
					res := ResolveInstallPackages(major, []string{name}, false)
					if !pgver.SupportsOS(code, major) && strings.Contains(pattern, "$v") {
						if !slices.Equal(res.NoPackage, []string{name}) || len(res.Packages) > 0 {
							t.Errorf("%s should be unavailable for PG %d on %s", name, major, code)
						}
						continue
					}
					got := res.Packages
					if !slices.Equal(got, want) {
						t.Errorf("%s = %v, Pigsty expects %v", name, got, want)
					}
					if spec, ok := parseCategoryAlias(name, 0); ok && !strings.HasPrefix(name, "pgsql-") {
						group := ResolveInstallPackages(spec.targetPG, []string{"pgsql-" + spec.category}, false)
						if !slices.Equal(group.Packages, want) {
							t.Errorf("pgsql-%s -v %d differs from %s", spec.category, spec.targetPG, name)
						}
					}
				}
			})
		}
	}
}

func TestIndividualAliasesIndependentOfCategoryVisibility(t *testing.T) {
	for _, tc := range []struct {
		family, code, fallback string
	}{
		{config.DistroEL, "el9", "other_ext_18"},
		{config.DistroDEB, "d13", "postgresql-18-other-ext"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			visible := newTestCategoryExt(1, "visible", "visible", "OLAP", []string{tc.code + "i:18:A:f:1:P:1.0"})
			hidden := newTestCategoryExt(2, "hidden", "hidden", "OLAP", []string{tc.code + "i:18:A:t:1:P:1.0"})
			other := newTestCategoryExt(3, "other_ext", "other_ext", "OLAP", []string{tc.code + "i:18:N:f:0::"})
			visible.RpmPkg, visible.DebPkg = "public-$v", "public-$v"
			hidden.RpmPkg, hidden.DebPkg = "private-$v", "private-$v"
			if tc.family == config.DistroEL {
				other.DebPkg = "postgresql-$v-other-ext"
			} else {
				other.RpmPkg = "other_ext_$v"
			}
			t.Cleanup(withCategoryAliasTestEnv(t, tc.family, tc.code, "amd64", []*Extension{visible, hidden, other}))
			names := []string{"hidden", "other_ext"}
			want := []string{"private-18", tc.fallback}
			if got := ResolveInstallPackages(18, names, false); !slices.Equal(got.Packages, want) {
				t.Errorf("install = %v, want %v", got.Packages, want)
			}
			if got := ResolveExtensionPackages(18, names, true); !slices.Equal(got.Packages, want) {
				t.Errorf("ext add = %v, want %v", got.Packages, want)
			}
			got, failed, invalid := resolveImportPackages(newPackageAliases(ActiveCatalog()), 18, names)
			if !slices.Equal(got, want) || len(failed) != 0 || invalid != "" {
				t.Errorf("import = %v, failed %v, invalid %q", got, failed, invalid)
			}
			if !hidden.Available(18) || other.Available(18) {
				t.Error("individual aliases must preserve catalog availability")
			}
			group := ResolveInstallPackages(18, []string{"pg18-olap"}, false)
			if !slices.Equal(group.Packages, []string{"public-18"}) {
				t.Errorf("unexpected category packages %v", group.Packages)
			}
		})
	}
}

func TestPlatformAliasesUseRequestedOS(t *testing.T) {
	t.Cleanup(withAliasMapTestEnv(t, config.DistroEL, "el9", "arm64"))
	for _, tc := range []struct{ code, runtime, patroni string }{
		{"el8", "java-17-openjdk-headless", "patroni patroni-etcd"},
		{"el9", "java-17-openjdk-headless", "patroni.noarch patroni-etcd.noarch"},
		{"el10", "java-21-openjdk-headless", "patroni patroni-etcd"},
		{"d12", "openjdk-17-jre-headless", "patroni python3-etcd"},
		{"d13", "openjdk-21-jre-headless", "patroni python3-etcd"},
		{"u22", "openjdk-17-jre-headless", "patroni python3-etcd"},
		{"u24", "openjdk-17-jre-headless", "patroni python3-etcd"},
		{"u26", "openjdk-17-jre-headless", "patroni python3-etcd"},
		{"deb", "openjdk-17-jre-headless", "patroni python3-etcd"},
	} {
		aliases := platformAliases(tc.code)
		if aliases["java-runtime"] != tc.runtime || aliases["patroni"] != tc.patroni {
			t.Errorf("%s resolved java-runtime=%q patroni=%q", tc.code, aliases["java-runtime"], aliases["patroni"])
		}
	}
}

func TestPlatformAliasesRequestedAliasesEL9(t *testing.T) {
	cleanup := withAliasMapTestEnv(t, config.DistroEL, "el9", "amd64")
	defer cleanup()

	aliases := platformAliases(config.OSType)

	expect := map[string]string{
		"docker":         "docker-ce docker-compose-plugin",
		"kafka-stack":    "kafka kafka-exporter jmx-exporter",
		"mysql":          "mysql-community-server mysql-community-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
		"kubernetes":     "kubeadm kubelet kubectl",
		"java-runtime":   "java-17-openjdk-headless",
		"kube-runtime":   "containerd.io",
		"agensgraph":     "agensgraph-$v",
		"agens":          "agensgraph-$v",
		"pgedge":         "pgedge-$v",
		"orioledb":       "orioledb-$v",
		"vtraces":        "victoria-traces",
		"ansible":        ansibleComboEL9,
		"node-bootstrap": nodeBootstrapComboEL9,
	}

	for key, want := range expect {
		if got := aliases[key]; got != want {
			t.Fatalf("unexpected alias for %s: want %q, got %q", key, want, got)
		}
	}
	if aliases["ansible"] == aliases["node-bootstrap"] {
		t.Fatalf("ansible should be a lean combo and must differ from node-bootstrap, got %q", aliases["ansible"])
	}
	if _, ok := aliases["kafka"]; ok {
		t.Fatal("legacy kafka alias should not shadow the raw kafka package")
	}
}

func TestNodeBootstrapUsesSowWithoutLegacyRepoTools(t *testing.T) {
	tests := []struct {
		name      string
		combo     string
		forbidden []string
	}{
		{name: "el7", combo: nodeBootstrapComboEL7, forbidden: []string{"createrepo_c"}},
		{name: "el8", combo: nodeBootstrapComboEL8, forbidden: []string{"createrepo_c", "modulemd-tools"}},
		{name: "el9", combo: nodeBootstrapComboEL9, forbidden: []string{"createrepo_c", "modulemd-tools"}},
		{name: "el10", combo: nodeBootstrapComboEL10, forbidden: []string{"createrepo_c"}},
		{name: "debian", combo: nodeBootstrapComboD12, forbidden: []string{"dpkg-dev"}},
		{name: "ubuntu", combo: nodeBootstrapComboU22, forbidden: []string{"dpkg-dev"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			packages := " " + tt.combo + " "
			if !strings.Contains(packages, " sow ") {
				t.Fatalf("node-bootstrap %q does not contain sow", tt.combo)
			}
			for _, forbidden := range tt.forbidden {
				if strings.Contains(packages, " "+forbidden+" ") {
					t.Fatalf("node-bootstrap %q still contains %q", tt.combo, forbidden)
				}
			}
		})
	}
}

func TestNodeAndRepositoryGroups(t *testing.T) {
	for _, tc := range []struct{ family, code, arch, utility string }{
		{config.DistroEL, "el9", "arm64", "patroni.noarch"},
		{config.DistroEL, "el10", "amd64", "patroni"},
		{config.DistroDEB, "d12", "amd64", "python3-etcd"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Cleanup(withAliasMapTestEnv(t, tc.family, tc.code, tc.arch))
			for alias, pkg := range map[string]string{
				"node": "zstd", "node-package1": "sudo", "node-package2": "pig",
				"node-package3": "node-exporter", "infra-package": "sow",
				"infra-addons": "grafana", "extra-modules": "restic", "pgsql-utility": tc.utility,
			} {
				got := ResolveInstallPackages(18, []string{alias}, false).Packages
				if !slices.Contains(got, pkg) {
					t.Errorf("%s = %v, missing %s", alias, got, pkg)
				}
			}
		})
	}
}

func TestEL7NodeAliasKeepsYum(t *testing.T) {
	cleanup := withAliasMapTestEnv(t, config.DistroEL, "el7", "amd64")
	defer cleanup()

	aliases := platformAliases(config.OSType)
	packages := " " + aliases["node"] + " "
	if !strings.Contains(packages, " yum ") {
		t.Fatalf("el7 node alias does not install yum: %q", aliases["node"])
	}
	if strings.Contains(packages, " dnf ") {
		t.Fatalf("el7 node alias unexpectedly installs dnf: %q", aliases["node"])
	}
}

func TestPlatformAliasesNormalizesLegacyInfraPackageNames(t *testing.T) {
	legacy := map[string]string{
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
	}
	tests := []struct {
		name   string
		osType string
		osCode string
	}{
		{name: "el", osType: config.DistroEL, osCode: "el9"},
		{name: "deb", osType: config.DistroDEB, osCode: "u24"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)
			legacyPackages := make(map[string]bool, len(legacy))
			for oldName, canonical := range legacy {
				legacyPackages[oldName] = true
				if got := aliases[oldName]; got != canonical {
					t.Fatalf("legacy alias %s = %q, want %q", oldName, got, canonical)
				}
				if got, ok := aliases[canonical]; ok {
					t.Fatalf("canonical package %s should not have an identity alias, got %q", canonical, got)
				}
			}
			for alias, value := range aliases {
				for _, pkg := range strings.Fields(strings.ReplaceAll(value, ",", " ")) {
					if legacyPackages[pkg] {
						t.Fatalf("alias %s still references legacy package name %s", alias, pkg)
					}
				}
			}
			for _, canonical := range []string{"ivorysql-18", "ivorysql-18-contrib", "ivorysql-19", "ivorysql-19-contrib"} {
				if got, ok := aliases[canonical]; ok {
					t.Fatalf("canonical package %s should not have an identity alias, got %q", canonical, got)
				}
			}
		})
	}
}

func TestPlatformAliasesIncludesPG19LegacyPG14AndBetaStaticAliases(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	beta := pgver.BetaMajor
	tests := []struct {
		name   string
		osType string
		osCode string
		want   map[string]string
	}{
		{
			name:   "el",
			osType: config.DistroEL,
			osCode: "el9",
			want: map[string]string{
				"pg19":                          "postgresql19 postgresql19-server postgresql19-libs postgresql19-contrib postgresql19-plperl postgresql19-plpython3 postgresql19-pltcl",
				"pg14":                          "postgresql14 postgresql14-server postgresql14-libs postgresql14-contrib postgresql14-plperl postgresql14-plpython3 postgresql14-pltcl",
				"pg14-devel":                    "postgresql14-devel",
				fmt.Sprintf("pg%d", beta):       fmt.Sprintf("postgresql%d postgresql%d-server postgresql%d-libs postgresql%d-contrib postgresql%d-plperl postgresql%d-plpython3 postgresql%d-pltcl", beta, beta, beta, beta, beta, beta, beta),
				fmt.Sprintf("pg%d-mini", beta):  fmt.Sprintf("postgresql%d postgresql%d-server postgresql%d-libs postgresql%d-contrib", beta, beta, beta, beta),
				fmt.Sprintf("pg%d-devel", beta): fmt.Sprintf("postgresql%d-devel", beta),
				fmt.Sprintf("pg%d-basic", beta): fmt.Sprintf("pg_repack_%d wal2json_%d pgvector_%d", beta, beta, beta),
				"pgsql-devel":                   "postgresql$v-devel",
			},
		},
		{
			name:   "deb",
			osType: config.DistroDEB,
			osCode: "u24",
			want: map[string]string{
				"pg19":                          "postgresql-19 postgresql-client-19 postgresql-plpython3-19 postgresql-plperl-19 postgresql-pltcl-19",
				"pg14":                          "postgresql-14 postgresql-client-14 postgresql-plpython3-14 postgresql-plperl-14 postgresql-pltcl-14",
				"pg14-devel":                    "postgresql-server-dev-14",
				fmt.Sprintf("pg%d", beta):       fmt.Sprintf("postgresql-%d postgresql-client-%d postgresql-plpython3-%d postgresql-plperl-%d postgresql-pltcl-%d", beta, beta, beta, beta, beta),
				fmt.Sprintf("pg%d-mini", beta):  fmt.Sprintf("postgresql-%d postgresql-client-%d", beta, beta),
				fmt.Sprintf("pg%d-devel", beta): fmt.Sprintf("postgresql-server-dev-%d", beta),
				fmt.Sprintf("pg%d-basic", beta): fmt.Sprintf("postgresql-%d-repack postgresql-%d-wal2json postgresql-%d-pgvector", beta, beta, beta),
				"pgsql-devel":                   "postgresql-server-dev-$v",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)

			for key, want := range tt.want {
				if got := aliases[key]; got != want {
					t.Fatalf("unexpected alias for %s: want %q, got %q", key, want, got)
				}
			}
		})
	}
}

func TestPlatformAliasesIncludesPolarDBCanonicalAlias(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
	}{
		{name: "el", osType: config.DistroEL, osCode: "el9"},
		{name: "deb", osType: config.DistroDEB, osCode: "u24"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)

			for _, key := range []string{"polardb", "polar"} {
				if got := aliases[key]; got != "polardb-$v" {
					t.Fatalf("unexpected alias for %s: want %q, got %q", key, "polardb-$v", got)
				}
			}
		})
	}
}

func TestPlatformAliasesIncludesCanonicalForkAliases(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
		want   map[string]string
	}{
		{
			name:   "el",
			osType: config.DistroEL,
			osCode: "el9",
			want: map[string]string{
				"openhalo":    "openhalodb-$v",
				"openhalodb":  "openhalodb-$v",
				"ivorysql":    "ivorysql-$v ivorysql-$v-contrib",
				"ivorysqldb":  "ivorysql-$v ivorysql-$v-contrib",
				"babelfish":   "babelfish-$v",
				"babelfishpg": "babelfish-$v",
				"cloudberry":  "cloudberry cloudberry-backup cloudberry-pxf",
			},
		},
		{
			name:   "deb",
			osType: config.DistroDEB,
			osCode: "u24",
			want: map[string]string{
				"openhalo":    "openhalodb-$v",
				"openhalodb":  "openhalodb-$v",
				"ivorysql":    "ivorysql-$v ivorysql-$v-contrib",
				"ivorysqldb":  "ivorysql-$v ivorysql-$v-contrib",
				"babelfish":   "babelfish-$v",
				"babelfishpg": "babelfish-$v",
				"cloudberry":  "cloudberry cloudberry-backup cloudberry-pxf",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)

			for key, want := range tt.want {
				if got := aliases[key]; got != want {
					t.Fatalf("unexpected alias for %s: want %q, got %q", key, want, got)
				}
			}
			for _, retired := range []string{"openhalo-19", "openhalo19", "ivorysql18", "ivorysql19", "ivorysql5", "ivorysql-5"} {
				if got, ok := aliases[retired]; ok {
					t.Fatalf("retired versioned alias %s should not exist, got %q", retired, got)
				}
			}
		})
	}
}

func TestMimusNativePackages(t *testing.T) {
	suffixes := strings.Fields("pgtde mysql babelfish spock documentdb postgis anon vchord vector wal2json cron lolor snowflake pgaudit pg-stat-monitor set-user credcheck")
	want := []string{"mimus-19", "mimus-19-contrib"}
	for _, suffix := range suffixes {
		want = append(want, "mimus-19-"+suffix)
	}
	names := []string{"mimus", "mimus-extra"}
	for _, tc := range []struct {
		osType, code, arch string
		available          bool
	}{
		{config.DistroEL, "el9", "amd64", true}, {config.DistroDEB, "d13", "arm64", true},
		{config.DistroEL, "el8", "amd64", false}, {config.DistroDEB, "d11", "arm64", false},
		{config.DistroDEB, "d13", "riscv64", false},
	} {
		t.Run(tc.code+"/"+tc.arch, func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, tc.osType, "", tc.code, tc.arch, loadEmbeddedCatalogForTest(t)))
			install := ResolveInstallPackages(19, names, false)
			add := ResolveExtensionPackages(19, names, true)
			imports, failed, empty := resolveImportPackages(newPackageAliases(Catalog), 19, names)
			if !tc.available {
				if len(install.Packages)+len(add.Packages)+len(imports) != 0 ||
					!slices.Equal(install.NoPackage, names) || !slices.Equal(failed, names) {
					t.Fatalf("unsupported target: install=%+v add=%+v import=%v/%v", install, add, imports, failed)
				}
				return
			}
			if !slices.Equal(install.Packages, want) || !slices.Equal(add.Packages, want) ||
				!slices.Equal(imports, want) || len(failed) != 0 || empty != "" {
				t.Fatalf("install=%v add=%v import=%v/%v/%q", install.Packages, add.Packages, imports, failed, empty)
			}
			aliases := platformAliases(tc.osType)
			for alias, packages := range map[string][]string{"mimus": want[:2], "mimus-extra": want[2:]} {
				pattern := strings.ReplaceAll(strings.Join(packages, " "), "mimus-19", "mimus-$v")
				if aliases[alias] != pattern {
					t.Errorf("%s template = %q, want %q", alias, aliases[alias], pattern)
				}
				if got := ResolveExtensionPackages(19, []string{alias}, false); !slices.Equal(got.Packages, packages) {
					t.Errorf("%s resolved to %v, want %v", alias, got.Packages, packages)
				}
				if got := ResolveExtensionPackages(18, []string{alias}, false); !slices.Equal(got.Packages, packages) {
					t.Errorf("%s with active PG18 resolved to %v, want %v", alias, got.Packages, packages)
				}
			}
			if got := ResolveExtensionPackages(19, want, true); !slices.Equal(got.Packages, want) {
				t.Fatalf("native package operands resolved to %v", got.Packages)
			}
			for _, name := range []string{"mimus", "mimus-extra", "mimus-extra =1", "mimus-19-contrib", "mimus-19-vector"} {
				if err := validateKernelPackage(name, 18, 18); err == nil {
					t.Fatalf("%s accepted an explicit PG18 target", name)
				}
			}
			if got := checkRemovalSafety(19, ResolveExtensionPackages(19, want, false)); len(got) != 2 ||
				got[0].Package != want[0] || got[1].Package != want[1] {
				t.Fatalf("expected protection for kernel and contrib, got %+v", got)
			}
			plan, err := BuildRmPlan(18, names, PackagePlanOptions{})
			if err != nil || plan.Command != "pig ext rm -v 19 mimus mimus-extra" {
				t.Fatalf("replay for explicit groups: %+v, %v", plan, err)
			}
		})
	}
}

func TestOpenHaloAndMimusMixedPackageMajors(t *testing.T) {
	removalSafetyPlatforms(t, func(t *testing.T) {
		for _, tc := range []struct {
			alias             string
			active, wantMajor int
			kernel            string
		}{
			{"openhalo", 0, 19, "openhalodb-19"},
			{"openhalodb", 18, 18, "openhalodb-19"},
			{"aux_mysql", 18, 18, "openhalodb-19"},
			{"mimus", 0, 19, "mimus-19 mimus-19-contrib"},
			{"mimus", 18, 18, "mimus-19 mimus-19-contrib"},
			{"mimus-19-vector", 0, 19, "mimus-19-vector"},
		} {
			names := []string{tc.alias, "vector"}
			want := append(strings.Fields(tc.kernel), Catalog.ExtNameMap["vector"].PackageName(tc.wantMajor))
			install := ResolveInstallPackages(tc.active, names, false)
			add := ResolveExtensionPackages(tc.active, names, true)
			imports, failed, bad := resolveImportPackages(newPackageAliases(Catalog), packageMajor(tc.active, names), names)
			if !slices.Equal(install.Packages, want) || !slices.Equal(add.Packages, want) ||
				!slices.Equal(imports, want) || len(failed) != 0 || bad != "" {
				t.Errorf("%s with active PG%d: install=%v add=%v import=%v/%v/%q, want %v",
					tc.alias, tc.active, install.Packages, add.Packages, imports, failed, bad, want)
			}
		}
	})
}

func TestUnknownMimusOperandPreservesPlanMajor(t *testing.T) {
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "", "d13", "arm64", loadEmbeddedCatalogForTest(t)))
	names := []string{"vector", "mimus-19-vectro"}
	opts := PackagePlanOptions{}
	add, err := BuildAddPlan(18, names, opts)
	if err != nil || len(add.Affects) != 1 || add.Affects[0].Name != "postgresql-18-pgvector" {
		t.Fatalf("add: %+v, %v", add, err)
	}
	rm, err := BuildRmPlan(18, names, opts)
	if err != nil || rm.Command != "pig ext rm -v 18 vector mimus-19-vectro" ||
		len(rm.Affects) != 1 || rm.Affects[0].Name != "postgresql-18-pgvector" {
		t.Fatalf("rm: %+v, %v", rm, err)
	}
}

func TestOpenHaloPackagesResolveOnlyForThePG19Kernel(t *testing.T) {
	for _, platform := range []struct {
		osType, osCode string
		available      bool
	}{
		{config.DistroEL, "el9", true}, {config.DistroDEB, "u24", true},
		{config.DistroEL, "el7", false}, {config.DistroEL, "el8", false}, {config.DistroDEB, "d11", false},
	} {
		t.Run(platform.osCode, func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, platform.osType, "", platform.osCode, "amd64", loadEmbeddedCatalogForTest(t)))
			for _, alias := range []string{"openhalo", "openhalodb", "openhalodb-19", "aux_mysql", "OpenHalo", "AUX_MYSQL"} {
				result := ResolveInstallPackages(18, []string{alias}, false)
				extResult := ResolveExtensionPackages(19, []string{alias}, false)
				if platform.available {
					if len(result.Packages) != 1 || result.Packages[0] != "openhalodb-19" {
						t.Errorf("%s install resolved to %v", alias, result.Packages)
					}
					if len(extResult.Packages) != 1 || extResult.Packages[0] != "openhalodb-19" {
						t.Errorf("%s ext resolved to %v", alias, extResult.Packages)
					}
				} else if len(result.Packages) != 0 || len(extResult.Packages) != 0 {
					t.Errorf("%s resolved on an unsupported OS: install=%v ext=%v", alias, result.Packages, extResult.Packages)
				}
			}
			for _, name := range []string{"openhalo14", "openhalo-18", "openhalo-19", "openhalo19", "openhalodb-14", "openhalodb-18"} {
				if got := ResolveInstallPackages(18, []string{name}, false); len(got.Packages) != 0 || len(got.NoPackage) != 1 {
					t.Errorf("%s should have no package for PG18: %+v", name, got)
				}
			}
			if got := ResolveInstallPackages(19, []string{"aux_mysql"}, false); (len(got.Packages) == 1 && got.Packages[0] == "openhalodb-19") != platform.available {
				t.Errorf("aux_mysql PG19 availability: %v", got.Packages)
			}
		})
	}
}

func TestPlatformAliasesKeepsOnlyNonIdentityUtilityAliases(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
		omit   []string
	}{
		{
			name:   "el",
			osType: config.DistroEL,
			osCode: "el9",
			omit:   []string{"pg-hardstorage", "pgxnclient", "pgcopydb", "pgloader"},
		},
		{
			name:   "deb",
			osType: config.DistroDEB,
			osCode: "u24",
			omit:   []string{"pg-hardstorage", "pgformatter"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)
			if got := aliases["pg_hardstorage"]; got != "pg-hardstorage" {
				t.Fatalf("pg_hardstorage compatibility alias = %q, want pg-hardstorage", got)
			}

			for _, key := range tt.omit {
				if got, ok := aliases[key]; ok {
					t.Fatalf("unexpected alias for %s: %q", key, got)
				}
			}
		})
	}
}

func TestPlatformAliasesOmitsIdentityAliases(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
	}{
		{name: "el", osType: config.DistroEL, osCode: "el9"},
		{name: "deb", osType: config.DistroDEB, osCode: "u24"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)
			for alias, packages := range aliases {
				if alias == strings.TrimSpace(packages) {
					t.Fatalf("identity alias %s -> %s should be omitted", alias, packages)
				}
			}
		})
	}
}

func TestPlatformAliasesIncludesConfgenMiscAliases(t *testing.T) {
	const infraExtra = "victoria-metrics victoria-metrics-cluster vmutils grafana-victoriametrics-ds victoria-logs vlogscli vlagent victoria-traces grafana-victorialogs-ds rclone mysqld-exporter mongodb-exporter kafka-exporter openbao kes juicefs duckdb vray"
	tests := []struct {
		name   string
		osType string
		osCode string
		want   map[string]string
	}{
		{
			name:   "el",
			osType: config.DistroEL,
			osCode: "el9",
			want: map[string]string{
				"supabase":    "pg_tle_$v,pgvector_$v,pg_cron_$v,pgsodium_$v,pg_graphql_$v,pg_jsonschema_$v,wrappers_$v,vault_$v,pgjwt_$v,pgsql_http_$v,pg_net_$v,supautils_$v,index_advisor_$v,safeupdate_$v,pg_plan_filter_$v",
				"infra-extra": infraExtra,
				"pgformatter": "pgFormatter",
				"victoria":    "victoria-metrics victoria-metrics-cluster vmutils grafana-victoriametrics-ds victoria-logs vlogscli vlagent victoria-traces grafana-victorialogs-ds",
				"vmetrics":    "victoria-metrics victoria-metrics-cluster vmutils",
				"vlogs":       "victoria-logs vlogscli vlagent",
			},
		},
		{
			name:   "deb",
			osType: config.DistroDEB,
			osCode: "u24",
			want: map[string]string{
				"postgresql":  "postgresql-$v",
				"supabase":    "postgresql-$v-pg-tle,postgresql-$v-pg-graphql,postgresql-$v-pg-jsonschema,postgresql-$v-wrappers,postgresql-$v-pgvector,postgresql-$v-cron,postgresql-$v-pgsodium,postgresql-$v-vault,postgresql-$v-pgjwt,postgresql-$v-http,postgresql-$v-pg-net,postgresql-$v-supautils,postgresql-$v-index-advisor,postgresql-$v-pg-safeupdate,postgresql-$v-pg-plan-filter",
				"infra-extra": infraExtra,
				"victoria":    "victoria-metrics victoria-metrics-cluster vmutils grafana-victoriametrics-ds victoria-logs vlogscli vlagent victoria-traces grafana-victorialogs-ds",
				"vmetrics":    "victoria-metrics victoria-metrics-cluster vmutils",
				"vlogs":       "victoria-logs vlogscli vlagent",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)
			for key, want := range tt.want {
				if got := aliases[key]; got != want {
					t.Fatalf("unexpected alias for %s: want %q, got %q", key, want, got)
				}
			}
			infra := strings.Fields(aliases["infra"])
			for _, pkg := range []string{"openbao", "kes", "juicefs", "duckdb", "vray"} {
				if slices.Contains(infra, pkg) {
					t.Errorf("infra includes optional package %s", pkg)
				}
			}
		})
	}
}

func TestPlatformAliasesPreservesGreenplumAlias(t *testing.T) {
	cleanup := withAliasMapTestEnv(t, config.DistroEL, "el9", "amd64")
	defer cleanup()

	aliases := platformAliases(config.OSType)
	if got := aliases["greenplum"]; got != "open-source-greenplum-db-7" {
		t.Fatalf("greenplum compatibility alias = %q, want open-source-greenplum-db-7", got)
	}
}

func TestPlatformAliasesIncludesPgTDEAlias(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
		want   string
	}{
		{name: "el", osType: config.DistroEL, osCode: "el9", want: "pgtde-$v,pgtde-$v-contrib"},
		{name: "deb", osType: config.DistroDEB, osCode: "u24", want: "pgtde-$v pgtde-$v-contrib"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)
			if got := aliases["pgtde"]; got != tt.want {
				t.Fatalf("pgtde alias = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPGTDEPackageTargets(t *testing.T) {
	for _, tc := range []struct {
		osType, osCode string
		major, want    int // zero want means the requested major is unavailable
	}{
		{config.DistroEL, "el9", 0, 19}, {config.DistroDEB, "u24", 0, 19},
		{config.DistroEL, "el9", 18, 18}, {config.DistroDEB, "u24", 19, 19},
		{config.DistroEL, "el8", 18, 18}, {config.DistroEL, "el8", 0, 18},
		{config.DistroEL, "el8", 19, 0}, {config.DistroDEB, "u24", 17, 0},
		{config.DistroEL, "el9", 20, 0}, {config.DistroDEB, "d11", 18, 0}, {config.DistroDEB, "d11", 19, 0},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.osCode, tc.major), func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, tc.osType, "", tc.osCode, "amd64", loadEmbeddedCatalogForTest(t)))
			for _, name := range []string{"pgtde", "pg_tde"} {
				names := []string{name}
				install := ResolveInstallPackages(tc.major, names, false)
				add := ResolveExtensionPackages(tc.major, names, true)
				if tc.want == 0 {
					if len(install.Packages)+len(add.Packages) != 0 || !slices.Equal(install.NoPackage, names) || !slices.Equal(add.NoPackage, names) {
						t.Fatalf("%s unexpectedly resolved: install=%+v add=%+v", name, install, add)
					}
					continue
				}
				kernel := fmt.Sprintf("pgtde-%d", tc.want)
				want := []string{kernel}
				if name == "pgtde" {
					want = append(want, kernel+"-contrib")
				}
				if !slices.Equal(install.Packages, want) || !slices.Equal(add.Packages, want) {
					t.Errorf("%s: install=%v add=%v want=%v", name, install.Packages, add.Packages, want)
				}
			}
		})
	}
}

func TestPaddedPGTDEOperands(t *testing.T) {
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "", "d12", "arm64", loadEmbeddedCatalogForTest(t)))
	names := []string{" pg_tde ", "\tpgtde "}
	group := []string{"pgtde-19", "pgtde-19-contrib"}
	if got := ResolveInstallPackages(0, names, false); !slices.Equal(got.Packages, group) {
		t.Errorf("default install = %v, want %v", got.Packages, group)
	}
	if got := ResolveExtensionPackages(0, []string{" pgtde = 19.0 "}, true); !slices.Equal(got.Packages, []string{"pgtde-19=19.0*", "pgtde-19-contrib=19.0*"}) {
		t.Errorf("pinned add = %v", got.Packages)
	}
	if got, failed, bad := resolveImportPackages(newPackageAliases(Catalog), 19, names[1:]); !slices.Equal(got, group) || len(failed) != 0 || bad != "" {
		t.Errorf("import = %v, %v, %q", got, failed, bad)
	}
	for _, operands := range [][]string{names, {names[1], names[0]}} {
		failed := checkRemovalSafety(19, ResolveExtensionPackages(19, operands, false))
		if len(failed) != 1 || failed[0].Name != names[0] || failed[0].Package != group[0] {
			t.Errorf("removal protection for %q = %+v", operands, failed)
		}
	}
	if got := ResolveInstallPackages(17, names[:1], false); !slices.Equal(got.NoPackage, names[:1]) || len(got.Packages) > 0 {
		t.Errorf("unsupported PG17 resolved to %+v", got)
	}
	if got := ResolveInstallPackages(17, names[:1], true); !slices.Equal(got.Packages, []string{"pg_tde"}) {
		t.Errorf("untranslated operand = %v", got.Packages)
	}
}

func TestVersionedPackageAliasesRespectPlatformLimits(t *testing.T) {
	for _, tc := range []struct{ osType, osCode string }{{config.DistroEL, "el8"}, {config.DistroDEB, "d11"}} {
		t.Run(tc.osCode, func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, tc.osType, "", tc.osCode, "amd64", loadEmbeddedCatalogForTest(t)))
			for _, alias := range []string{"pg19", "pg19-server", "pgsql-server", "postgresql", "pg19-gis", "postgis", "pgvector"} {
				got := ResolveInstallPackages(19, []string{alias}, false)
				if len(got.Packages) != 0 || !slices.Equal(got.NoPackage, []string{alias}) {
					t.Errorf("%s should be unavailable, got %+v", alias, got)
				}
			}
			for _, alias := range []string{"pg18-server", "pgsql-common"} {
				if got := ResolveInstallPackages(19, []string{alias}, false); len(got.Packages) == 0 {
					t.Errorf("%s should resolve independently of -v 19: %+v", alias, got)
				}
			}
		})
	}
}

func TestPlatformAliasesPreservesCompatibilityForkAliases(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
	}{
		{name: "el", osType: config.DistroEL, osCode: "el9"},
		{name: "deb", osType: config.DistroDEB, osCode: "u24"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, "amd64")
			defer cleanup()

			aliases := platformAliases(config.OSType)
			for key, want := range map[string]string{
				"agens":       "agensgraph-$v",
				"polar":       "polardb-$v",
				"openhalo":    "openhalodb-$v",
				"ivorysqldb":  "ivorysql-$v ivorysql-$v-contrib",
				"babelfishpg": "babelfish-$v",
			} {
				if got := aliases[key]; got != want {
					t.Fatalf("compatibility alias %s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

func TestPlatformAliasesRequestedAliasesU22(t *testing.T) {
	cleanup := withAliasMapTestEnv(t, config.DistroDEB, "u22", "amd64")
	defer cleanup()

	aliases := platformAliases(config.OSType)

	expect := map[string]string{
		"docker":         "docker-ce docker-compose-plugin",
		"kafka-stack":    "kafka kafka-exporter jmx-exporter",
		"mysql":          "mysql-server mysql-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
		"kubernetes":     "kubeadm kubelet kubectl",
		"java-runtime":   "openjdk-17-jre-headless",
		"kube-runtime":   "containerd.io",
		"agensgraph":     "agensgraph-$v",
		"pgedge":         "pgedge-$v",
		"orioledb":       "orioledb-$v",
		"vtraces":        "victoria-traces",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	}

	for key, want := range expect {
		if got := aliases[key]; got != want {
			t.Fatalf("unexpected alias for %s: want %q, got %q", key, want, got)
		}
	}
	if aliases["ansible"] == aliases["node-bootstrap"] {
		t.Fatalf("ansible should be a lean combo and must differ from node-bootstrap, got %q", aliases["ansible"])
	}
	if _, ok := aliases["kafka"]; ok {
		t.Fatal("legacy kafka alias should not shadow the raw kafka package")
	}
}

func TestPlatformAliasesRequestedAliasesU26(t *testing.T) {
	cleanup := withAliasMapTestEnv(t, config.DistroDEB, "u26", "amd64")
	defer cleanup()

	aliases := platformAliases(config.OSType)

	expect := map[string]string{
		"docker":         "docker-ce docker-compose-plugin",
		"kafka-stack":    "kafka kafka-exporter jmx-exporter",
		"mysql":          "mysql-server mysql-client mysql-shell mysql-router-community percona-xtrabackup-84 mysqld-exporter",
		"kubernetes":     "kubeadm kubelet kubectl",
		"java-runtime":   "openjdk-17-jre-headless",
		"kube-runtime":   "containerd.io",
		"agensgraph":     "agensgraph-$v",
		"pgedge":         "pgedge-$v",
		"orioledb":       "orioledb-$v",
		"vtraces":        "victoria-traces",
		"ansible":        ansibleComboDEB,
		"node-bootstrap": nodeBootstrapComboU22,
	}

	for key, want := range expect {
		if got := aliases[key]; got != want {
			t.Fatalf("unexpected alias for %s: want %q, got %q", key, want, got)
		}
	}
	if aliases["ansible"] == aliases["node-bootstrap"] {
		t.Fatalf("ansible should be a lean combo and must differ from node-bootstrap, got %q", aliases["ansible"])
	}
	if _, ok := aliases["kafka"]; ok {
		t.Fatal("legacy kafka alias should not shadow the raw kafka package")
	}
}

func TestPlatformAliasesOSOverrides(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		osCode string
		osArch string
		key    string
		want   string
	}{
		{
			name:   "el8_ansible_combo",
			osType: config.DistroEL,
			osCode: "el8",
			osArch: "amd64",
			key:    "ansible",
			want:   ansibleComboEL8,
		},
		{
			name:   "el10_java_runtime",
			osType: config.DistroEL,
			osCode: "el10",
			osArch: "amd64",
			key:    "java-runtime",
			want:   "java-21-openjdk-headless",
		},
		{
			name:   "el10_ansible_combo",
			osType: config.DistroEL,
			osCode: "el10",
			osArch: "amd64",
			key:    "ansible",
			want:   ansibleComboEL10,
		},
		{
			name:   "el10_node_bootstrap",
			osType: config.DistroEL,
			osCode: "el10",
			osArch: "amd64",
			key:    "node-bootstrap",
			want:   nodeBootstrapComboEL10,
		},
		{
			name:   "d13_java_runtime",
			osType: config.DistroDEB,
			osCode: "d13",
			osArch: "amd64",
			key:    "java-runtime",
			want:   "openjdk-21-jre-headless",
		},
		{
			name:   "d13_ansible_combo",
			osType: config.DistroDEB,
			osCode: "d13",
			osArch: "amd64",
			key:    "ansible",
			want:   ansibleComboDEB,
		},
		{
			name:   "d11_node_bootstrap",
			osType: config.DistroDEB,
			osCode: "d11",
			osArch: "amd64",
			key:    "node-bootstrap",
			want:   nodeBootstrapComboD12,
		},
		{
			name:   "el7_kube_runtime",
			osType: config.DistroEL,
			osCode: "el7",
			osArch: "amd64",
			key:    "kube-runtime",
			want:   "containerd.io cri-dockerd",
		},
		{
			name:   "el7_oriole_disabled",
			osType: config.DistroEL,
			osCode: "el7",
			osArch: "amd64",
			key:    "oriole",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withAliasMapTestEnv(t, tt.osType, tt.osCode, tt.osArch)
			defer cleanup()

			aliases := platformAliases(config.OSType)

			if got := aliases[tt.key]; got != tt.want {
				t.Fatalf("unexpected alias for %s: want %q, got %q", tt.key, tt.want, got)
			}
		})
	}
}

func TestPlatformAliasesEl9Arm64UsesNoarchPatroniAliases(t *testing.T) {
	cleanup := withAliasMapTestEnv(t, config.DistroEL, "el9", "arm64")
	defer cleanup()

	aliases := platformAliases(config.OSType)

	if got := aliases["patroni"]; got != "patroni.noarch patroni-etcd.noarch" {
		t.Fatalf("unexpected patroni alias for el9 arm64: %q", got)
	}
	if got := aliases["pgsql-common"]; got != "patroni.noarch patroni-etcd.noarch pgbouncer pgbackrest pg-exporter pgbackrest-exporter vip-manager" {
		t.Fatalf("unexpected pgsql-common alias for el9 arm64: %q", got)
	}
}

func TestPGTDEMixedPackageOperations(t *testing.T) {
	removalSafetyPlatforms(t, func(t *testing.T) {
		for _, major := range []int{18, 19, 0} {
			target := major
			if target == 0 {
				target = 19
			}
			names := []string{"pgtde", "vector"}
			kernel := fmt.Sprintf("pgtde-%d", target)
			want := []string{kernel, kernel + "-contrib", Catalog.ExtNameMap["vector"].PackageName(target)}
			imports, failed, bad := resolveImportPackages(newPackageAliases(Catalog), target, names)
			if !slices.Equal(imports, want) || len(failed) > 0 || bad != "" {
				t.Fatalf("import: %v %v %s", imports, failed, bad)
			}
			plan, err := BuildAddPlan(major, names, PackagePlanOptions{Yes: true})
			if err != nil || len(plan.Affects) != len(want) {
				t.Fatalf("add plan: %v %v", plan, err)
			}
			for i, r := range plan.Affects {
				if r.Name != want[i] {
					t.Fatalf("plan target=%v want=%v", plan.Affects, want)
				}
			}
			for _, op := range []pkgOp{pkgOpInstall, pkgOpUpdate} {
				calls := removalSafetyRecorder(t)
				var ok bool
				if op == pkgOpInstall {
					ok = AddExtensions(major, names, true).Success
				} else {
					ok = UpgradeExtensions(major, names, true).Success
				}
				if !ok {
					t.Fatalf("operation %d failed", op)
				}
				removalSafetyCalls(t, calls, buildPackageManagerCommand(op, true, want))
			}
		}
	})
}

func TestBabelfishPackageSelection(t *testing.T) {
	removalSafetyPlatforms(t, func(t *testing.T) {
		for _, name := range []string{"babelfish", "babelfishpg", "babelfishpg_tsql", "babelfishpg_common", "babelfishpg_tds", "babelfishpg_money"} {
			names := []string{name, "vector"}
			for _, major := range []int{0, 17, 18, 19} {
				target := major
				if target == 0 {
					target = 18
				}
				want := []string{fmt.Sprintf("babelfish-%d", target), Catalog.ExtNameMap["vector"].PackageName(target)}
				got := ResolveInstallPackages(major, names, false)
				if !slices.Equal(got.Packages, want) {
					t.Fatalf("install %s PG%d = %v, want %v", name, major, got.Packages, want)
				}
				imports, failed, bad := resolveImportPackages(newPackageAliases(Catalog), packageMajor(major, names), names)
				if !slices.Equal(imports, want) || len(failed) > 0 || bad != "" {
					t.Fatalf("import %s PG%d: %v %v %s", name, major, imports, failed, bad)
				}
			}
		}
	})
}

func TestIvorySQLPackagesByMajor(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	for _, tc := range []struct {
		code, name string
		major      int
		want       string
	}{
		{"el9", "ivorysql", 19, "ivorysql-19 ivorysql-19-contrib"}, {"el9", "ivorysql_ora", 19, "ivorysql-19"},
		{"el9", "ivorysql", 18, "ivorysql-18 ivorysql-18-contrib"}, {"d13", "ivorysql", 19, "ivorysql-19 ivorysql-19-contrib"},
		{"d13", "ivorysqldb", 18, "ivorysql-18 ivorysql-18-contrib"}, {"d13", "ivorysql", 17, "ivorysql-17"},
		{"d11", "ivorysql", 19, ""},
		{"el8", "ivorysql", 19, "ivorysql-19"},
		{"el8", "ivorysqldb", 19, "ivorysql-19"},
		{"el8", "ivorysql", 18, "ivorysql-18 ivorysql-18-contrib"},
		{"el9", "ivorysql18", 18, ""}, {"d13", "ivorysql19", 19, ""},
	} {
		t.Run(tc.code+"/"+tc.name, func(t *testing.T) {
			family := config.DistroEL
			if strings.HasPrefix(tc.code, "d") {
				family = config.DistroDEB
			}
			t.Cleanup(withResolveAliasTestEnv(t, family, "", tc.code, "amd64", ec))
			got := ResolveExtensionPackages(tc.major, []string{tc.name}, false)
			if !slices.Equal(got.Packages, strings.Fields(tc.want)) {
				t.Fatalf("got %v, want %s", got.Packages, tc.want)
			}
			if tc.want != "" {
				imports, failed, invalid := resolveImportPackages(newPackageAliases(ec), tc.major, []string{tc.name})
				if len(failed) != 0 || invalid != "" || !slices.Equal(imports, got.Packages) {
					t.Fatalf("import = %v, failed = %v, invalid = %q", imports, failed, invalid)
				}
				blocked := checkRemovalSafety(tc.major, got)
				if (len(blocked) > 0) != (tc.name == "ivorysql_ora") {
					t.Errorf("unexpected removal decision: %v", blocked)
				}
			}
		})
	}
}

func TestFreshPostgresPackageTargets(t *testing.T) {
	catalog := loadEmbeddedCatalogForTest(t)
	for _, tc := range []struct {
		family, code, server, repack, timescale, age string
		major                                        int
	}{
		{config.DistroDEB, "d13", "postgresql-19", "postgresql-19-repack", "postgresql-19-timescaledb-tsl", "postgresql-18-age", 19},
		{config.DistroEL, "el9", "postgresql19-server", "pg_repack_19", "timescaledb-tsl_19", "age_18", 19},
		{config.DistroEL, "el8", "postgresql18-server", "pg_repack_18", "timescaledb-tsl_18", "age_18", 18},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, tc.family, "", tc.code, "arm64", catalog))
			aliases := newPackageAliases(catalog)
			category, _ := aliases.lookup(0, "pgsql-gis")
			numberedCategory, _ := aliases.lookup(0, fmt.Sprintf("pg%d-gis", tc.major))
			if category == "" || category != numberedCategory {
				t.Fatalf("default GIS packages = %q, want %q", category, numberedCategory)
			}
			generic := []string{"pgsql-main", "timescaledb", "pg_repack"}
			got := ResolveInstallPackages(0, generic, false)
			repack := slices.Index(got.Packages, tc.repack)
			if len(got.NoPackage) != 0 || !slices.Contains(got.Packages, tc.server) || !slices.Contains(got.Packages, tc.timescale) ||
				repack < 0 || slices.Contains(got.Packages[repack+1:], tc.repack) {
				t.Fatalf("fresh install = %v", got.Packages)
			}
			numbered := []string{fmt.Sprintf("pg%d-main", tc.major), "timescaledb", "pg_repack"}
			if ext := ResolveExtensionPackages(tc.major, numbered, true); !slices.Equal(ext.Packages, got.Packages) {
				t.Errorf("numbered extension packages = %v, install = %v", ext.Packages, got.Packages)
			}
			if age := ResolveInstallPackages(18, []string{"age"}, false); !slices.Equal(age.Packages, []string{tc.age}) {
				t.Errorf("PG 18 AGE packages = %v", age.Packages)
			}
			for _, raw := range []string{"age", "age=1.8.0"} {
				if age := ResolveInstallPackages(19, []string{raw}, false); !slices.Equal(age.NoPackage, []string{raw}) || len(age.Packages) != 0 {
					t.Errorf("PG 19 fabricated package %v for %s", age.Packages, raw)
				}
			}
			pin := "age-1.8.0"
			if tc.family == config.DistroDEB {
				pin = "age=1.8.0*"
			}
			if literal := ResolveInstallPackages(19, []string{"age", "age=1.8.0"}, true); !slices.Equal(literal.Packages, []string{"age", pin}) {
				t.Errorf("raw install returned %v", literal.Packages)
			}
			for _, group := range []string{"main", "time", "feat"} {
				g := ResolveInstallPackages(18, []string{"pgsql-" + group}, false)
				n := ResolveInstallPackages(19, []string{"pg18-" + group}, false)
				if len(g.Packages) == 0 || !slices.Equal(g.Packages, n.Packages) {
					t.Errorf("pg18-%s changed with the generic target", group)
				}
			}
		})
	}
}

func TestKernelPackageDefaultsDoNotInventPG19Builds(t *testing.T) {
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "", "d13", "arm64", loadEmbeddedCatalogForTest(t)))
	for _, tc := range []struct{ name, pkg, major string }{
		{"agens", "agensgraph-18", "18"}, {"orioledb-server", "orioledb-18", "18"}, {"polar", "polardb-17", "17"},
	} {
		got := ResolveInstallPackages(0, []string{tc.name, "vector"}, false)
		if !slices.Equal(got.Packages, []string{tc.pkg, "postgresql-" + tc.major + "-pgvector"}) {
			t.Errorf("%s fresh install = %v", tc.name, got.Packages)
		}
		if req := ResolveInstallPackages(19, []string{tc.name}, false); !slices.Equal(req.NoPackage, []string{tc.name}) {
			t.Errorf("PG 19 unexpectedly accepted %s", tc.name)
		}
	}
	if req := ResolveInstallPackages(18, []string{"polar"}, false); !slices.Equal(req.NoPackage, []string{"polar"}) {
		t.Errorf("PG 18 unexpectedly accepted polar: %+v", req)
	}
}
