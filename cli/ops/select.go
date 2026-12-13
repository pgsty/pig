package ops

import (
	"fmt"
	"maps"
	"net/netip"
	"path"
	inv "pig/inventory"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type matches map[*target][]string
type term struct {
	op             byte
	field, pattern string
	test           func(string) bool
}

var simpleUnion = regexp.MustCompile(`^[a-zA-Z_][\w.-]*(:[a-zA-Z_][\w.-]*)+$`)

func parseTerms(mod, expr string) ([]term, *failure) {
	if expr == "" {
		expr = "all"
	}
	parts := strings.Split(expr, ",")
	if strings.HasPrefix(expr, "~") || regexp.MustCompile(`^[a-z.]+=~`).MatchString(expr) {
		parts = []string{expr}
	}
	var terms []term
	for _, v := range parts {
		if simpleUnion.MatchString(v) {
			for _, name := range strings.Split(v, ":") {
				terms = append(terms, term{pattern: name, test: func(s string) bool { return s == name }})
			}
			continue
		}
		t := term{}
		if v != "" && (v[0] == '&' || v[0] == '!') {
			t.op = v[0]
			v = v[1:]
		}
		if strings.Contains(v, "=") && !strings.HasPrefix(v, "~") {
			t.field, v, _ = strings.Cut(v, "=")
			if !allowedField(mod, t.field) {
				return nil, param("unknown or inapplicable selector field")
			}
		}
		t.pattern = v

		if f := t.compile(mod, v, len(parts)); f != nil {
			return nil, f
		}
		terms = append(terms, t)
	}
	if !slices.ContainsFunc(terms, func(t term) bool { return t.op == 0 }) {
		return nil, param("at least one positive selector is required")
	}
	return terms, nil
}

func (t *term) compile(mod, v string, count int) *failure {
	switch {
	case strings.HasPrefix(v, "~"):
		if count != 1 || t.op != 0 || len(v) == 1 || strings.Contains(v, ",!") || strings.Contains(v, ",&") {
			return param("use a standalone regular expression")
		}
		re, err := regexp.Compile(v[1:])
		if err != nil {
			return param("invalid selector regular expression")
		}
		t.test = re.MatchString
	case strings.Contains(v, ":"):
		if ep, e := netip.ParseAddrPort(v); e == nil && ep.Addr().Is4() && ep.Port() > 0 && mod == "redis" && t.field == "" {
			t.field = "endpoint"
			t.pattern = ep.String()
		} else if ip, e := netip.ParseAddr(v); e != nil || ip.Is4() {
			return param("expected an exact Redis IPv4:PORT or IP, use commas for unions")
		}
		t.test = func(s string) bool { return s == t.pattern }
	default:
		if v == "" || strings.ContainsAny(v, "@{}/()=~ \\\t\r\n") || strings.HasPrefix(v, "!") || strings.HasPrefix(v, "&") {
			return param("invalid or empty selector item")
		}
		if _, err := path.Match(v, ""); err != nil {
			return param("invalid selector glob")
		}
		if t.field == "port" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 65535 {
				return param("port must be between 1 and 65535")
			}
		}
		t.test = func(s string) bool { ok, _ := path.Match(v, s); return ok }
	}

	return nil
}

func allowedField(mod, field string) bool {
	switch field {
	case "cls", "node", "ip", "host", "group":
		return true
	case "ins":
		return mod != "node"
	case "role":
		return mod == "pgsql"
	case "port":
		return mod == "redis"
	case "redis.node":
		return mod == "redis" || mod == "node"
	}
	prefix, suffix, _ := strings.Cut(field, ".")
	return mod == "node" && slices.Contains([]string{"pgsql", "etcd", "infra", "redis"}, prefix) && (suffix == "ins" || suffix == "cls")
}

func (t *target) identities(yield func(string, string)) {
	yield("host", t.Host)
	yield("ip", t.IP)
	yield("node", t.Node)
	yield("cls", t.Cluster)
	yield("ins", t.Instance)
	for g := range t.machine.groups {
		if inv.ValidSummarySelector(g) {
			yield("group", g)
		}
	}
	switch t.module {
	case "pgsql":
		yield("role", t.Role)
	case "redis":
		yield("redis.node", t.RedisNode)
		yield("port", strconv.Itoa(t.Port))
		yield("endpoint", t.IP+":"+strconv.Itoa(t.Port))
	case "node":
		for mod, rows := range t.machine.objects {
			if mod == "node" {
				continue
			}
			for _, o := range rows {
				yield(mod+".ins", o.Instance)
				yield(mod+".cls", o.Cluster)
				if mod == "redis" {
					yield("redis.node", o.RedisNode)
				}
			}
		}
	}
}

func (p term) match(rows targets) (matches, *failure) {
	sets := map[string]matches{}
	for _, t := range rows {
		if p.pattern == "all" && p.field == "" {
			if sets["all"] == nil {
				sets["all"] = matches{}
			}
			sets["all"][t] = []string{"all"}
			continue
		}
		t.identities(func(k, s string) {
			if s == "" || (p.field != "" && k != p.field) || p.field == "" && (k == "role" || k == "port" || k == "endpoint") || !p.test(s) {
				return
			}
			if sets[k] == nil {
				sets[k] = matches{}
			}
			sets[k][t] = append(sets[k][t], k+"="+s)
		})
	}
	var result matches
	var first string
	for _, field := range slices.Sorted(maps.Keys(sets)) {
		m := sets[field]
		if result == nil {
			result = m
			first = field
			continue
		}
		if !maps.EqualFunc(result, m, func(a, b []string) bool { return true }) {
			return nil, param(fmt.Sprintf("ambiguous selection, qualify with %s= (%d) or %s= (%d)", first, len(result), field, len(m)))
		}
		for t, why := range m {
			result[t] = append(result[t], why...)
		}
	}
	return result, nil
}

func (x *index) selectTargets(mod, expr string, write, explain bool) (targets, *failure) {
	terms, f := parseTerms(mod, expr)
	if f != nil {
		return nil, f
	}
	rows := x.objects[mod]
	chosen := matches{}
	for _, op := range []byte{0, '&', '!'} {
		for _, term := range terms {
			if term.op != op {
				continue
			}
			set, f := term.match(rows)
			if f != nil {
				return nil, f
			}
			if write && len(set) == 0 {
				return nil, missing("a selector condition matched no targets, check each inclusion and exclusion")
			}

			chosen.combine(op, set)
		}
	}
	var result targets
	for _, t := range rows {
		if why, ok := chosen[t]; ok {
			if write && (t.Conflict || t.Host == "" || t.Host != t.IP) {
				return nil, badConfig("ambiguous declaration or non-IP host key, check identity and inheritance")
			}
			if explain {
				slices.Sort(why)
				t.Explain = slices.Compact(why)
			}
			result = append(result, t)
		}
	}
	if write && len(result) == 0 {
		return nil, missing("selection is empty")
	}
	return result, nil
}

func (chosen matches) combine(op byte, set matches) {
	switch op {
	case 0:
		for t, why := range set {
			chosen[t] = append(chosen[t], why...)
		}
	case '&':
		for t := range chosen {
			if why, ok := set[t]; ok {
				chosen[t] = append(chosen[t], why...)
			} else {
				delete(chosen, t)
			}
		}
	case '!':
		for t := range set {
			delete(chosen, t)
		}
	}

}

func (ts targets) display(as string) []Item {
	out := []Item{}
	groups := map[string]int{}
	for _, t := range ts {
		item := t.Item
		if t.module == "redis" && (as == "node" || as == "cls") {
			key := t.RedisNode
			item.Instance = ""
			item.Port = 0
			if as == "cls" {
				key = t.Cluster
				item.Node = ""
				item.RedisNode = ""
				item.Host = ""
				item.IP = ""
			}
			if i, ok := groups[key]; ok {
				out[i].Count++
				out[i].Explain = append(out[i].Explain, t.Explain...)
				continue
			}
			groups[key] = len(out)
			item.Count = 1
		}
		out = append(out, item)
	}
	return out
}
