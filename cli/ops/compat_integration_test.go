package ops

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// Opt in with an absolute path to a trusted, unpacked Pigsty project. No
// inventory from the project is used. Never invoke a remote play here.
func compatibilityProject(t *testing.T) string {
	t.Helper()
	home := os.Getenv("PIG_TEST_PIGSTY")
	if home == "" {
		t.Skip("set PIG_TEST_PIGSTY for the Pigsty integration tests")
	}
	if !filepath.IsAbs(home) {
		t.Fatal("PIG_TEST_PIGSTY must be absolute")
	}
	return home
}

func compatOperation(t *testing.T, home, module, action, selector, name string) *operation {
	t.Helper()
	data := strings.NewReplacer("pg_users: []", "pg_users: [{name: app, pgbouncer: true}]", "pg_databases: []", "pg_databases: [{name: demo}]").Replace(lab)
	if action == "set-sentinel" {
		data += `    redis-meta:
      hosts: {10.10.10.10: {redis_node: 1, redis_instances: {26379: {}}}}
      vars: {redis_cluster: redis-meta, redis_mode: sentinel, redis_sentinel_monitor: [{name: example, host: 10.10.10.11}]}
`
	}
	x := fixture(t, data)
	req := Request{Home: home, File: x.doc.Name(), Module: module, Action: action, Selector: selector, Name: name}
	if action == "add-pkg" {
		req.Packages = []string{"jq", "htop"}
	}
	o, f := req.build(x)
	if f != nil {
		t.Fatal(f)
	}
	return o
}

func TestModuleProjectPreflight(t *testing.T) {
	home := compatibilityProject(t)
	count := 0
	for _, tc := range []struct{ module, actions, selector, name string }{
		{"pgsql", "add-user add-db", "pg-test", "other"},
		{"pgsql", "set-user del-user", "pg-test", "app"},
		{"pgsql", "set-db del-db", "pg-test", "demo"},
		{"pgsql", "add-cls del-cls set-hba set-svc set-ssh set-conf set-cert", "pg-test", ""},
		{"pgsql", "add-ins del-ins", "pg-test-3", ""},
		{"node", "add del add-pkg set-hosts set-dns set-ntp set-repo set-tune set-cert", "pg-test-2", ""},
		{"infra", "add del set-repo set-nginx set-portal set-dns set-cert set-env", "infra-2", ""},
		{"infra", "set-dashboard", "infra-1", ""},
		{"etcd", "add-cls del-cls set-conf set-cert", "etcd", ""},
		{"etcd", "add-ins del-ins", "etcd-2", ""},
		{"redis", "add-cls del-cls set-conf set-exporter set-monitor", "redis-test", ""},
		{"redis", "add-node del-node", "redis-test-1", ""},
		{"redis", "add-ins del-ins", "redis-test-1-6379", ""},
		{"redis", "set-sentinel", "redis-meta", ""},
	} {
		for _, action := range strings.Fields(tc.actions) {
			count++
			t.Run(tc.module+"/"+action, func(t *testing.T) {
				o := compatOperation(t, home, tc.module, action, tc.selector, tc.name)
				if len(o.steps) == 0 {
					t.Fatal("no executable step")
				}
				for _, s := range o.steps {
					if f := (live{}).prepare(t.Context(), o, s); f != nil {
						t.Fatal(s.play, f)
					}
				}
			})
		}
	}
	if count != 49 {
		t.Fatalf("covered %d changes, want 49", count)
	}
}

// Render the effective template through Ansible, including the legacy private
// view. Only debug runs, on localhost. No role or remote host is executed.
func TestModuleRedisRemovalTemplate(t *testing.T) {
	project := compatibilityProject(t)
	for _, variant := range []string{"project", "legacy"} {
		t.Run(variant, func(t *testing.T) {
			home := project
			if variant == "legacy" {
				home = t.TempDir()
				writeProjectFile(t, home, "redis-rm.yml", redisRemovalPlayFixture)
				writeProjectFile(t, home, redisRemoveTasks, redisRemovalFixture)
			}
			o := compatOperation(t, home, "redis", "del-ins", "redis-test-1-6379", "")
			s := o.steps[0]
			if f := o.checkTasks(s); f != nil {
				t.Fatal(f)
			}
			if len(s.view) != 0 {
				dir := t.TempDir()
				if err := s.view.stage(home, dir); err != nil {
					t.Fatal(err)
				}
				home = dir
			}
			parent := named(readTasks(home, redisRemoveTasks), "remove redis register from victoria")
			remove := named(parent["block"].([]any), "deregister redis instance from victoria")
			body := remove["copy"].(task)["content"]
			for _, ports := range []any{map[int]task{6379: {}, 6380: {}, 6381: {}}, map[string]task{"6379": {}, "6380": {}, "6381": {}}} {
				play, err := yaml.Marshal([]task{{
					"hosts": "localhost", "gather_facts": false,
					"vars":  task{"redis_instances": ports, "redis_port": s.vars["redis_port"], "redis_cluster": "redis-test", "redis_node": 1},
					"tasks": []task{{"ansible.builtin.debug": task{"msg": body}}},
				}})
				if err != nil {
					t.Fatal(err)
				}
				got := renderDebugPlay(t, play)
				if strings.Count(got, "redis://") != 2 || !strings.Contains(got, "redis://localhost:6380") || !strings.Contains(got, "redis://localhost:6381") || strings.Contains(got, "localhost:6379") {
					t.Fatalf("unexpected delegated targets for %T", ports)
				}
			}
		})
	}
}

// Exercise the same dynamic includes as del-user, which also includes the
// create and update branches. The Python fixture redirects all SQL and pool
// operations to private sockets and paths, with no sudo or external services.
func TestModuleProjectLogin(t *testing.T) {
	home := compatibilityProject(t)
	bin := os.Getenv("PIG_TEST_BINARY")
	if bin == "" {
		t.Skip("set PIG_TEST_BINARY to the PIG binary under test")
	}
	o := compatOperation(t, home, "pgsql", "del-user", "pg-test", "app")
	s := o.steps[0]
	if f := o.checkTasks(s); f != nil {
		t.Fatal(f)
	}
	dir := t.TempDir()
	if err := s.view.stage(home, dir); err != nil {
		t.Fatal(err)
	}
	// A native play needs no private copy during normal execution.
	for _, play := range []string{"pgsql-user.yml", "pgsql-db.yml"} {
		if s.view[play] == nil {
			if err := os.Symlink(filepath.Join(home, play), filepath.Join(dir, play)); err != nil {
				t.Fatal(err)
			}
		}
	}
	cmd := exec.CommandContext(t.Context(), "python3", "integration/check_login.py", bin, dir, "--prepared")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

// Run only a generated localhost debug play with no project configuration.
func renderDebugPlay(t *testing.T, play []byte) string {
	t.Helper()
	dir := t.TempDir()
	writeProjectFile(t, dir, "render.yml", string(play))
	writeProjectFile(t, dir, "hosts.yml", "all:\n  children:\n    infra:\n      hosts:\n        localhost: {}\n")
	writeProjectFile(t, dir, "ansible.cfg", "[defaults]\nstdout_callback=default\n")
	cmd := exec.CommandContext(t.Context(), "ansible-playbook", "-i", "hosts.yml", "-l", "localhost", "-c", "local", "render.yml")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "LANG=en_US.UTF-8", "ANSIBLE_CONFIG=" + filepath.Join(dir, "ansible.cfg")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestModuleInfraDatasourceRender(t *testing.T) {
	compatibilityProject(t)
	for _, path := range []string{infraRegister, "infra-rm.yml"} {
		t.Run(path, func(t *testing.T) {
			taskDef := adaptedInfraTask(t, path)
			uri := taskDef["uri"].(task)
			// Render the loop, method, URL, delegate and condition without
			// executing the HTTP task or resolving any credentials.
			msg := taskDef["delegate_to"].(string) + " " + uri["method"].(string) + " " + uri["url"].(string)
			debug := task{"ansible.builtin.debug": task{"msg": msg}}
			for _, k := range []string{"loop", "loop_control", "vars", "when"} {
				debug[k] = taskDef[k]
			}
			play, err := yaml.Marshal([]task{{
				"hosts": "localhost", "gather_facts": false,
				"vars":  task{"infra_seq": 2, "vmetrics_enabled": "{{ metrics_switch }}", "metrics_switch": true, "vlogs_enabled": false},
				"tasks": []task{debug},
			}})
			if err != nil {
				t.Fatal(err)
			}
			got := renderDebugPlay(t, play)
			const api = "http://127.0.0.1:3000/ui/api/datasources/"
			if !strings.Contains(got, "localhost DELETE "+api+"name/vmetrics-2") {
				t.Fatal("missing datasource deletion")
			}
			if path == infraRegister {
				if strings.Count(got, api) != 2 || !strings.Contains(got, "localhost POST "+api) {
					t.Fatal("expected only enabled datasource to be replaced")
				}
			} else if strings.Count(got, api) != 3 || !strings.Contains(got, "name/vlogs-2") || !strings.Contains(got, "name/vtraces-2") {
				t.Fatal("incomplete datasource cleanup")
			}
		})
	}
}
