package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/output"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

func TestConnectionInputPrivacy(t *testing.T) {
	const marker = "private_input_marker"
	const sql = "SELECT 42 /* " + marker + " */"
	if bin := os.Getenv("PIG_TEST_PRIVATE_PSQL_BIN"); bin != "" {
		rootCmd.AddCommand(pgCmd)
		pgCmd.PersistentPreRunE = func(*cobra.Command, []string) error {
			// The fake psql is the only PostgreSQL program this child needs.
			config.CurrentUser, pgConfig.DbSU, pgConfig.PgVersion = "pigtest", "pigtest", 18
			ext.Inited = true
			ext.Installs = map[int]*ext.PostgresInstall{18: {BinPath: bin}}
			return initOutputFormat()
		}
		os.Args = append([]string{"pig"}, os.Args[slices.Index(os.Args, "--")+1:]...)
		Execute()
		os.Exit(0)
	}

	bin := t.TempDir()
	script := "#!/bin/sh\n" + `[ "$#" = 4 ] && [ "$1" = -d ] && [ "$3" = -c ] && [ "$4" = "$PIG_TEST_SQL" ] || exit 99
printf 'query_result_42 %s\n' "$2"
`
	if err := os.WriteFile(filepath.Join(bin, "psql"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	const dsn = "postgresql://user:" + marker + "@localhost/db"
	for _, tc := range []struct {
		args     []string
		want     string
		code     int
		textExit int
	}{
		{[]string{"pg", "psql", "-c", sql}, "query_result_42 postgres", 0, 0},
		{[]string{"pg", "psql", "sales-2026 订单", "-c", sql}, "query_result_42 sales-2026 订单", 0, 0},
		{[]string{"pg", "psql", dsn}, "database name", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "psql", "dbname=" + marker}, "database name", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "ps", "-u", "password=" + marker}, "username", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "ps", "-d", dsn}, "database name", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "kill", "--plan", "-d", dsn}, "database name", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "kill", "-u", dsn, "--pid", "-1"}, "invalid pid", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "kill", "-s", marker}, "invalid session state", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pg", "kill", "-q", "'" + marker}, "invalid query pattern", output.GenericParamError(output.MODULE_PG), 1},
		{[]string{"pe", "get", "--host", "user:" + marker + "@localhost"}, "--host", output.GenericParamError(output.MODULE_PE), 1},
		{[]string{"pe", "reload", "--port", "65536"}, "--port", output.GenericParamError(output.MODULE_PE), 2},
		{[]string{"pe", "reload", "-p", "99999999999999999999"}, "--port", output.GenericParamError(output.MODULE_PE), 2},
		{[]string{"pe", "reload", "--port=" + marker}, "--port", output.GenericParamError(output.MODULE_PE), 2},
		{[]string{"pe", "get", "-p"}, "--port", output.GenericParamError(output.MODULE_PE), 2},
	} {
		for _, format := range []string{"text", "json", "yaml"} {
			t.Run(strings.Join(tc.args[:2], "/")+"/"+tc.want+"/"+format, func(t *testing.T) {
				args := append([]string{"-test.run=^TestConnectionInputPrivacy$", "--", "-o", format}, tc.args...)
				child := exec.Command(os.Args[0], args...)
				child.Env = cleanSubprocessEnv(t, "PIG_TEST_PRIVATE_PSQL_BIN="+bin, "PIG_TEST_SQL="+sql)
				var stdout, stderr bytes.Buffer
				child.Stdout, child.Stderr = &stdout, &stderr
				err := child.Run()
				both := stdout.String() + stderr.String()
				wantExit := output.ExitCode(tc.code)
				if format == "text" {
					wantExit = tc.textExit
				}
				if child.ProcessState == nil || child.ProcessState.ExitCode() != wantExit || strings.Contains(both, marker) || !strings.Contains(both, tc.want) {
					t.Fatalf("unexpected output or exit: %v\n%s", err, both)
				}
				if format == "text" {
					return
				}
				var result output.Result
				if format == "json" {
					err = json.Unmarshal(stdout.Bytes(), &result)
				} else {
					err = yaml.Unmarshal(stdout.Bytes(), &result)
				}
				if err != nil || result.Code != tc.code || result.Success != (tc.code == 0) || stderr.Len() != 0 {
					t.Fatalf("invalid structured result: %v\n%s", err, both)
				}
			})
		}
	}
}
