package inventorycli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"pig/internal/cmdb"
	"pig/internal/config"
	"pig/internal/output"
	"pig/inventory"

	"go.yaml.in/yaml/v4"
)

type preparedPigstyInventory struct {
	Path         string
	Document     *inventory.Document
	Declarations cmdb.Declarations
	Diagnostics  []inventory.Diagnostic
	Canonical    []byte
	Revision     string
	Snapshot     *cmdbSourceSnapshot
}

func preparePigstyInventory(path string, strict bool) (*preparedPigstyInventory, *output.Result) {
	snapshot, err := readInventoryCMDBSourceSnapshot(path)
	if err != nil {
		return nil, cmdbFailureResult("Inventory source must be one bounded regular file", err)
	}
	doc, err := inventory.Parse(snapshot.Path, snapshot.Body)
	if err != nil {
		diagnostic := parseDiagnostic(err)
		return nil, output.Fail(output.CodeInventoryValidationFailed, "Inventory validation failed before CMDB operation").
			WithData(&CMDBValidationData{Kind: CMDBValidationKind, Path: snapshot.Path, Diagnostics: inventoryDiagnostics([]inventory.Diagnostic{diagnostic})})
	}
	diagnostics := doc.ValidateComplete()
	inventory.SortDiagnostics(diagnostics)
	if inventory.HasErrors(diagnostics) || strict && hasWarnings(diagnostics) {
		return nil, output.Fail(output.CodeInventoryValidationFailed, "Inventory validation failed before CMDB operation").
			WithData(&CMDBValidationData{Kind: CMDBValidationKind, Path: snapshot.Path, Diagnostics: inventoryDiagnostics(diagnostics)})
	}
	declarations, representabilityFailure := pigstyDeclarationsFromDocument(doc, snapshot.Path)
	if representabilityFailure != nil {
		return nil, representabilityFailure
	}
	canonical, err := cmdb.CanonicalDeclarationsJSON(declarations)
	if err != nil {
		return nil, cmdbRepresentabilityFailure(snapshot.Path, cmdb.CodeDeclarationInvalid)
	}
	return &preparedPigstyInventory{
		Path: snapshot.Path, Document: doc, Declarations: declarations, Diagnostics: diagnostics,
		Canonical: canonical, Revision: snapshot.Digest, Snapshot: snapshot,
	}, nil
}

func pigstyDeclarationsFromDocument(doc *inventory.Document, path string) (cmdb.Declarations, *output.Result) {
	semantic := doc.Inventory()
	if semantic == nil || semantic.All == nil || len(semantic.All.Hosts) > 0 {
		return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeDeclarationInvalid)
	}
	for _, group := range semantic.Groups {
		if group != nil && !cmdbAllChildGroupPath(group.Path) {
			return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeRootGroupUnsupported)
		}
	}
	globals, err := valueFields(semantic.All.Vars)
	if err != nil {
		return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeDeclarationInvalid)
	}
	declarations := cmdb.Declarations{Globals: globals, Groups: make([]cmdb.GroupDeclaration, 0, len(semantic.All.Children))}
	for _, group := range semantic.All.Children {
		if group == nil || len(group.Children) > 0 {
			return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeNestedGroupUnsupported)
		}
		groupValue, ok := doc.Lookup(group.Path)
		if !ok || groupValue.Kind != inventory.MappingValue {
			return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeDeclarationInvalid)
		}
		hostsValue, ok := groupValue.LookupKey("hosts")
		if !ok || hostsValue.Kind != inventory.MappingValue {
			return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeHostsRequired)
		}
		vars, err := valueFields(group.Vars)
		if err != nil {
			return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeDeclarationInvalid)
		}
		declaration := cmdb.GroupDeclaration{Name: group.Name, Vars: vars, Hosts: make([]cmdb.HostDeclaration, 0, len(group.Hosts))}
		for _, host := range group.Hosts {
			if host == nil || host.Vars.Kind != inventory.MappingValue {
				return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeHostVarsRequired)
			}
			vars, err := valueFields(&host.Vars)
			if err != nil {
				return cmdb.Declarations{}, cmdbRepresentabilityFailure(path, cmdb.CodeDeclarationInvalid)
			}
			declaration.Hosts = append(declaration.Hosts, cmdb.HostDeclaration{IP: host.Name, Vars: vars})
		}
		declarations.Groups = append(declarations.Groups, declaration)
	}
	return declarations, nil
}

func cmdbAllChildGroupPath(path inventory.Path) bool {
	return len(path) >= 3 &&
		path[0].Kind == inventory.KeySegment && path[0].Key == "all" &&
		path[1].Kind == inventory.KeySegment && path[1].Key == "children"
}

func cmdbRepresentabilityFailure(path, code string) *output.Result {
	return output.Fail(output.CodeInventoryCMDBUnrepresentable, "Inventory cannot be represented by the existing Pigsty CMDB").
		WithData(&CMDBFailureData{Kind: CMDBFailureKind, CMDBCode: code}).
		WithDetail("source: " + path)
}

func valueFields(value *inventory.Value) ([]cmdb.JSONField, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != inventory.MappingValue {
		return nil, errors.New("declaration vars must be a mapping")
	}
	fields := make([]cmdb.JSONField, 0, len(value.Mapping))
	for _, entry := range value.Mapping {
		key, ok := entry.Key.Value.(string)
		if !ok || key == "" {
			return nil, errors.New("declaration key must be a string")
		}
		plain, err := plainInventoryValue(&entry.Value)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(plain)
		if err != nil {
			return nil, err
		}
		fields = append(fields, cmdb.JSONField{Key: key, Value: encoded})
	}
	return fields, nil
}

func plainInventoryValue(value *inventory.Value) (any, error) {
	if value == nil || value.Kind == inventory.NullValue {
		return nil, nil
	}
	if value.Anchor != "" || value.Alias != "" || strings.HasPrefix(value.Tag, "!") && !strings.HasPrefix(value.Tag, "!!") {
		return nil, errors.New("tagged or aliased value")
	}
	switch value.Kind {
	case inventory.MappingValue:
		mapping := make(map[string]any, len(value.Mapping))
		for _, entry := range value.Mapping {
			key, ok := jsonMappingKey(entry.Key)
			if !ok {
				return nil, errors.New("mapping key is not a string")
			}
			if _, exists := mapping[key]; exists {
				return nil, errors.New("mapping keys collide after JSON string coercion")
			}
			child, err := plainInventoryValue(&entry.Value)
			if err != nil {
				return nil, err
			}
			mapping[key] = child
		}
		return mapping, nil
	case inventory.SequenceValue:
		sequence := make([]any, len(value.Sequence))
		for index := range value.Sequence {
			child, err := plainInventoryValue(&value.Sequence[index])
			if err != nil {
				return nil, err
			}
			sequence[index] = child
		}
		return sequence, nil
	case inventory.ScalarValue:
		if value.Scalar == nil || value.Scalar.Style == "tagged" {
			return nil, errors.New("unsupported scalar")
		}
		switch value.Scalar.Kind {
		case inventory.StringScalar, inventory.BoolScalar, inventory.IntegerScalar, inventory.FloatScalar:
			return value.Scalar.Value, nil
		case inventory.NullScalar:
			return nil, nil
		default:
			return nil, errors.New("unknown scalar")
		}
	default:
		return nil, errors.New("unsupported value")
	}
}

func jsonMappingKey(key inventory.Scalar) (string, bool) {
	switch key.Kind {
	case inventory.StringScalar:
		value, ok := key.Value.(string)
		return value, ok
	case inventory.BoolScalar, inventory.IntegerScalar, inventory.FloatScalar:
		return fmt.Sprint(key.Value), true
	case inventory.NullScalar:
		return "null", true
	default:
		return "", false
	}
}

var osDefaultKeys = map[string]string{
	"repo_packages_default":       "repo_packages",
	"repo_extra_packages_default": "repo_extra_packages",
	"node_packages_default":       "node_packages",
	"infra_packages_default":      "infra_packages",
	"repo_upstream_default":       "repo_upstream",
}

func readPigstyOSDefaults(home, osCode, arch string) (cmdb.OSDefaults, string) {
	osCode = strings.TrimSpace(strings.ToLower(osCode))
	if rpmArch, ok := config.RPMArch(arch); ok {
		arch = rpmArch
	} else {
		arch = strings.TrimSpace(strings.ToLower(arch))
	}
	fallback := ""
	switch {
	case strings.HasPrefix(osCode, "el"):
		fallback = "el9"
	case strings.HasPrefix(osCode, "d"):
		fallback = "d12"
	case strings.HasPrefix(osCode, "u"):
		fallback = "u22"
	default:
		return cmdb.OSDefaults{}, "CMDB_DEFAULTS_UNAVAILABLE"
	}
	directory := filepath.Join(home, "roles", "node_id", "vars")
	path := filepath.Join(directory, osCode+"."+arch+".yml")
	if _, err := os.Stat(path); err != nil {
		path = filepath.Join(directory, fallback+"."+arch+".yml")
	}
	source, err := os.ReadFile(path)
	if err != nil {
		return cmdb.OSDefaults{}, "CMDB_DEFAULTS_UNAVAILABLE"
	}
	doc, err := inventory.Parse(path, source)
	if err != nil {
		return cmdb.OSDefaults{}, "CMDB_DEFAULTS_PARSE_FAILED"
	}
	root, ok := doc.Lookup(nil)
	if !ok {
		return cmdb.OSDefaults{}, "CMDB_DEFAULTS_PARSE_FAILED"
	}
	plain, err := plainInventoryValue(root)
	if err != nil {
		return cmdb.OSDefaults{}, "CMDB_DEFAULTS_PARSE_FAILED"
	}
	values, ok := plain.(map[string]any)
	if !ok {
		return cmdb.OSDefaults{}, "CMDB_DEFAULTS_PARSE_FAILED"
	}
	defaults := cmdb.OSDefaults{}
	for sourceKey, targetKey := range osDefaultKeys {
		value, exists := values[sourceKey]
		if !exists {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return cmdb.OSDefaults{}, "CMDB_DEFAULTS_PARSE_FAILED"
		}
		defaults.Values = append(defaults.Values, cmdb.JSONField{Key: targetKey, Value: encoded})
	}
	if packages, ok := values["package_map"].(map[string]any); ok {
		for key, value := range packages {
			defaults.Packages = append(defaults.Packages, cmdb.TextField{Key: key, Value: fmt.Sprint(value)})
		}
	}
	return defaults, ""
}

func preflightPigstyOSDefaults(data *InventoryCMDBData, home, osCode, arch string) {
	if data == nil || !data.Changed {
		return
	}
	_, warning := readPigstyOSDefaults(home, osCode, arch)
	if warning != "" {
		appendCMDBWarning(data, warning)
	}
}

func appendCMDBWarning(data *InventoryCMDBData, warning string) {
	if data == nil || warning == "" {
		return
	}
	for _, existing := range data.Warnings {
		if existing == warning {
			return
		}
	}
	data.Warnings = append(data.Warnings, warning)
}

func canonicalCMDBYAML(source []byte) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(source, &document); err != nil {
		return nil, err
	}
	clearGeneratedYAMLStyle(&document)
	var buffer bytes.Buffer
	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func clearGeneratedYAMLStyle(node *yaml.Node) {
	if node == nil {
		return
	}
	node.Style = 0
	if node.Kind == yaml.ScalarNode {
		switch node.Tag {
		case "!!str":
			if inventory.IsAmbiguousPlainString(node.Value) {
				node.Style = yaml.DoubleQuotedStyle
			}
		case "!!int", "!!float":
			if tag, formatted, ok := normalizeGeneratedYAMLNumber(node.Value); ok {
				node.Tag = tag
				node.Value = formatted
			}
		}
	}
	for _, child := range node.Content {
		clearGeneratedYAMLStyle(child)
	}
}

func normalizeGeneratedYAMLNumber(text string) (string, string, bool) {
	dec, ok := cmdb.ParseDecimal(text, 0)
	if !ok {
		return "", "", false
	}
	if dec.Zero {
		return "!!int", "0", true
	}
	if dec.DecimalPos >= int64(len(dec.Digits)) && dec.DecimalPos <= 20 {
		candidate := dec.Sign + dec.Digits + strings.Repeat("0", int(dec.DecimalPos)-len(dec.Digits))
		if _, err := strconv.ParseInt(candidate, 10, 64); err == nil {
			return "!!int", candidate, true
		}
		if _, err := strconv.ParseUint(candidate, 10, 64); err == nil {
			return "!!int", candidate, true
		}
	}
	return "!!float", formatGeneratedYAMLFloat(dec.Sign, dec.Digits, dec.DecimalPos), true
}

func formatGeneratedYAMLFloat(sign, digits string, decimalPos int64) string {
	if decimalPos > 0 && decimalPos < int64(len(digits)) && decimalPos <= 15 {
		return sign + digits[:decimalPos] + "." + digits[decimalPos:]
	}
	if decimalPos <= 0 && decimalPos >= -4 {
		return sign + "0." + strings.Repeat("0", int(-decimalPos)) + digits
	}
	sciExp := decimalPos - 1
	mantissa := digits[:1] + ".0"
	if len(digits) > 1 {
		mantissa = digits[:1] + "." + digits[1:]
	}
	if sciExp >= 0 {
		return sign + mantissa + "e+" + strconv.FormatInt(sciExp, 10)
	}
	return sign + mantissa + "e" + strconv.FormatInt(sciExp, 10)
}
