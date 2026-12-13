package cmd

import (
	"context"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"pig/cli/ops"
	"strings"
)

func pgsqlCommands() *cobra.Command {
	group := opsGroup("pgsql", "Manage PostgreSQL clusters, instances and declarations")
	for _, kind := range []string{"user", "db"} {
		name := "alice"
		if kind == "db" {
			name = "app"
		}
		for _, verb := range []string{"add", "set", "del"} {
			text := map[string]string{"add": "Append a unique declaration and apply it", "set": "Upsert from an existing declaration without editing it", "del": "Mark the declaration absent, then delete and verify"}[verb]
			c := opsChange(group, verb+"-"+kind+" "+strings.ToUpper(kind), text+" ("+kind+")", name+" -l pg-test")
			f := c.Flags()
			if verb != "set" {
				f.Bool("no-apply", false, "edit only the local declaration, without checking runtime state")
			}
			if verb != "add" {
				continue
			}
			f.String("comment", "", "object comment")
			f.Int("connlimit", -1, "connection limit, -1 for unlimited")
			f.Bool("pgbouncer", false, "manage in PgBouncer (explicit true or false)")
			if kind == "db" {
				for _, key := range []string{"owner", "encoding", "locale", "template"} {
					f.String(key, "", "database "+key)
				}
				f.String("extensions", "", "ordered, comma-separated database extensions")
				continue
			}
			f.String("roles", "", "ordered, comma-separated role memberships")
			for _, key := range []string{"login", "createdb", "createrole", "inherit"} {
				f.Bool(key, false, "set role "+key+" explicitly")
			}
			f.String("expire-at", "", "expiry date YYYY-MM-DD")
			f.Int("expire-in", 0, "days to expiry, reapplied on each upsert")
			f.StringP("password", "p", "", "prompt twice after USER, or supply an explicit value with =")
			f.Lookup("password").NoOptDefVal = "prompt"
			f.String("password-env", "", "read one named environment variable")
			f.String("password-file", "", "read a private regular file")
			f.Bool("password-stdin", false, "read one password from standard input")
			f.Bool("plaintext", false, "store plaintext after confirmation")
			f.Bool("scram", false, "store a PostgreSQL SCRAM-SHA-256 verifier (default)")
			c.Long += "\nOmit password options to leave the password unset. Use USER -p for hidden input. USER -p VALUE exposes the password in process listings. Use --password=-VALUE for leading dashes."
			c.Example += "\n  pig pgsql add-user alice -l pg-test -p --roles dbrole_readwrite --no-apply -i lab.yml"
			// Cobra hands Args the original tokens only when parsing is disabled.
			// Consume password tokens before pflag so no parse failure can echo them.
			c.DisableFlagParsing = true
			c.Args = parseUserArgs
		}
	}

	for _, noun := range []string{"cls", "ins"} {
		scope, target := "CLS", "pg-test"
		if noun == "ins" {
			scope, target = "SEL", "pg-test-3"
		}
		c := opsChange(group, "add-"+noun+" "+scope, "Initialize declared PostgreSQL members and refresh affected services", target)
		c.Flags().Bool("with-node", false, "enroll new machines before PostgreSQL initialization")
		c = opsChange(group, "del-"+noun+" "+scope, "Remove declared PostgreSQL members, leaving topology for manual review", target)
		c.Flags().Bool("keep-data", false, "preserve PostgreSQL data")
		c.Flags().Bool("keep-backup", false, "preserve pgBackRest backups")
		c.Flags().Bool("uninstall", false, "remove PostgreSQL packages too")
	}
	c := opsChange(group, "set-hba SEL", "Distribute client authentication rules, reload when enabled", "pg-test-2")
	c.Flags().String("only", "", "postgres or pgbouncer (default both)")
	opsChange(group, "set-svc SEL", "Refresh local or delegated HAProxy services", "pg-test")
	opsChange(group, "set-ssh CLS", "Exchange DBSU public keys among enabled members", "pg-test")
	opsChange(group, "set-conf SEL", "Distribute Patroni configuration and request configured reload", "pg-test-2")
	opsChange(group, "set-cert SEL", "Issue and distribute PostgreSQL certificates, load separately", "pg-test-2")

	return group
}

// parseUserArgs keeps the source separate from flag values, including for an
// explicit password equal to the flag's displayed no-option default.
func parseUserArgs(c *cobra.Command, args []string) error {
	fail := func(reason string) error {
		return silentRuntimeError(c, handleAuxResult(ops.Request{Module: "pgsql"}.Invalid(reason)))
	}
	clean, pw, reason := userTokens(c, args)
	if reason != "" {
		return fail(reason)
	}
	flags := c.Flags()
	if err := flags.Parse(clean); err != nil {
		return fail("invalid add-user option or value")
	}
	if help, _ := flags.GetBool("help"); !help {
		if err := opsOperands(c, flags.Args()); err != nil {
			return err
		}
	}
	ctx := c.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	c.SetContext(context.WithValue(ctx, userPasswordKey{}, pw))
	return nil
}

func completeUser(c *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	const directive = cobra.ShellCompDirectiveNoFileComp
	if strings.HasPrefix(prefix, "--progress=") || len(args) > 0 && args[len(args)-1] == "--progress" {
		var matches []string
		for _, choice := range opsProgressModes {
			if strings.HasPrefix(prefix, "--progress=") {
				choice = "--progress=" + choice
			}
			if strings.HasPrefix(choice, prefix) {
				matches = append(matches, choice)
			}
		}
		return matches, directive
	}
	flagPrefix := ""
	for _, flag := range []string{"--limit=", "-l="} {
		if strings.HasPrefix(prefix, flag) {
			flagPrefix, prefix = flag, strings.TrimPrefix(prefix, flag)
		}
	}
	limit := flagPrefix != ""
	if n := len(args); n > 0 && (args[n-1] == "-l" || args[n-1] == "--limit") {
		limit = true
		args = args[:n-1]
	}
	if !limit {
		return nil, directive
	}
	clean, _, reason := userTokens(c, args)
	if reason != "" || c.Flags().Parse(clean) != nil {
		return nil, directive
	}
	r, problem := opsSource(c)
	if problem != nil {
		return nil, directive
	}
	names := r.Complete(prefix, true)
	for i := range names {
		names[i] = flagPrefix + names[i]
	}
	return names, directive
}

func userTokens(c *cobra.Command, args []string) ([]string, ops.Password, string) {
	c.InheritedFlags()
	var clean []string
	var pw ops.Password
	user := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			clean = append(clean, a)
			user = true
			continue
		}
		key, v, eq := strings.Cut(a, "=")

		if passwordOption(key) {
			if pw.Source != "" {
				return nil, ops.Password{}, "use only one password source"
			}
			var reason string
			pw, i, reason = passwordToken(args, i, user, key, v, eq)
			if reason != "" {
				return nil, ops.Password{}, reason
			}
			continue
		}
		if key == "--" || len(key) < 2 {
			return nil, ops.Password{}, "unexpected argument boundary"
		}
		flag := userOption(c, key)
		if flag == nil {
			return nil, ops.Password{}, "unknown add-user option"
		}

		clean = append(clean, a)
		if !eq && flag.NoOptDefVal == "" && (len(key) == 2 || strings.HasPrefix(key, "--")) {
			if i+1 == len(args) {
				return nil, ops.Password{}, "missing option value"
			}
			i++
			clean = append(clean, args[i])
		}
	}
	return clean, pw, ""
}

type userPasswordKey struct{}

func passwordToken(args []string, i int, user bool, key, v string, eq bool) (ops.Password, int, string) {
	var pw ops.Password
	if key == "-p" || key == "--password" {
		if !eq && !user {
			return pw, i, "put USER before -p or use --password=VALUE"
		}
		if !eq && (i+1 == len(args) || strings.HasPrefix(args[i+1], "-")) {
			pw.Source = "prompt"
			return pw, i, ""
		}
		pw.Source = "argument"
	} else {
		pw.Source = strings.TrimPrefix(key, "--password-")
		if pw.Source == "stdin" {
			if eq {
				return pw, i, "use --password-stdin without a value"
			}
			return pw, i, ""
		}
	}
	if !eq {
		i++
		if i >= len(args) {
			return pw, i, "missing password source"
		}
		v = args[i]
	}
	if v == "" {
		return pw, i, "empty password option"
	}
	pw.Value = v
	return pw, i, ""
}

func passwordOption(key string) bool {
	switch key {
	case "-p", "--password", "--password-env", "--password-file", "--password-stdin":
		return true
	}
	return false
}

func userOption(c *cobra.Command, key string) *pflag.Flag {
	if strings.HasPrefix(key, "--") {
		return c.Flags().Lookup(key[2:])
	}
	flag := c.Flags().ShorthandLookup(key[1:2])
	if strings.Trim(key[1:], "v") == "" || strings.Trim(key[1:], "q") == "" {
		return flag
	}
	if len(key) > 2 && (flag == nil || flag.NoOptDefVal != "") {
		return nil
	}
	return flag
}
