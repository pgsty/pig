// Package pigstyparam indexes Pigsty's declared Inventory parameter metadata.
// It contains no defaults, credentials or executable SQL.
package pigstyparam

//go:generate go run generate.go b2b2b74576a23fa148d7fdb1aa4802e8a95d910e

// Parameter uses the CMDB ID for display order and a lower-case module name
// to match Inventory selectors.
type Parameter struct {
	ID      int
	Module  string
	Section string
	Type    string
}

// Lookup returns the zero value for a key absent from pigsty.default_var.
func Lookup(key string) Parameter { return catalog[key] }
