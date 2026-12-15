package inventory

import (
	"reflect"
	"testing"
)

func TestDiffDocumentsIgnoresMappingOrderAndFormatting(t *testing.T) {
	left, err := Parse("left.yml", []byte("all:\n  vars: { region: default, version: v4.4.0 }\n  children: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	right, err := Parse("right.yml", []byte("all:\n  children: { }\n  vars:\n    version: v4.4.0\n    region: default\n"))
	if err != nil {
		t.Fatal(err)
	}
	changes, err := DiffDocuments(left, right)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 {
		t.Fatalf("presentation-only diff = %+v", changes)
	}
}

func TestDiffDocumentsIsValueFreeAndSequenceAtomic(t *testing.T) {
	left, err := Parse("left.yml", []byte(`all:
  vars:
    password: old-secret
    remove_me: true
    ports: [1, 2]
  children: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	right, err := Parse("right.yml", []byte(`all:
  vars:
    password: new-secret
    add_me: false
    ports: [2, 1]
  children: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	changes, err := DiffDocuments(left, right)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"replace /all/vars/password scalar",
		"remove /all/vars/remove_me scalar",
		"replace /all/vars/ports sequence",
		"add /all/vars/add_me scalar",
	}
	got := make([]string, 0, len(changes))
	for _, change := range changes {
		got = append(got, change.Operation+" "+change.Path.String()+" "+string(change.ValueKind))
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diff = %v, want %v", got, want)
	}
}

func TestDiffAnsibleScalarIdentity(t *testing.T) {
	for _, tc := range []struct {
		left, right string
		changed     bool
	}{
		{"{6379: {}}", "{'6379': {}}", true},
		{"{1: a}", "{true: a}", true},
		{"[{1: a}]", "[{1.0: a}]", true},
		{"!!binary YWJj", "YWJj", true},
		{"[!!binary YWJj]", "[YWJj]", true},
		{"{!!binary YWJj: a}", "{YWJj: a}", true},
		{"{1: a, '1': b}", "{'1': b, 1: a}", false},
		{"[{true: {}}]", "[{'true': {}}]", true},
		{"{on: a}", "{true: a}", false},
		{"{01: a}", "{1: a}", false},
		{"no", "false", false},
		{"['no']", "[false]", true},
		{"[yes]", "[true]", false},
		{"[0o10]", "['0o10']", false},
		{".nan", ".nan", false},
		{"!custom abc", "abc", true},
	} {
		parse := func(value string) *Document {
			doc, err := Parse("diff", []byte("all:\n  vars:\n    x: "+value+"\n"))
			if err != nil {
				t.Fatal(err)
			}
			return doc
		}
		changes, err := DiffDocuments(parse(tc.left), parse(tc.right))
		if err != nil || (len(changes) > 0) != tc.changed {
			t.Errorf("%q -> %q: %+v, %v", tc.left, tc.right, changes, err)
		}
	}
}
