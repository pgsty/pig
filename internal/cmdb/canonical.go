package cmdb

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

// JSONField is one declaration value already encoded as JSON. Value bytes are
// private input and must never be copied into a Result or error.
type JSONField struct {
	Key   string
	Value json.RawMessage
}

type HostDeclaration struct {
	IP   string
	Vars []JSONField
}

type GroupDeclaration struct {
	Name  string
	Vars  []JSONField
	Hosts []HostDeclaration
}

type Declarations struct {
	Globals []JSONField
	Groups  []GroupDeclaration
}

// Decimal holds a normalized decimal number (sign, significant digits without
// leading/trailing zeros, and decimal point position relative to digits[0]).
type Decimal struct {
	Zero       bool
	Sign       string
	Digits     string
	DecimalPos int64
}

// ParseDecimal parses an optional-sign decimal or scientific-notation literal
// into normalized significant digits. It rejects empty strings, non-digit
// mantissas, and out-of-bounds exponents.
func ParseDecimal(text string, maxAbsExponent int64) (Decimal, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return Decimal{}, false
	}
	sign := ""
	if strings.HasPrefix(trimmed, "-") {
		sign, trimmed = "-", trimmed[1:]
	} else if strings.HasPrefix(trimmed, "+") {
		trimmed = trimmed[1:]
	}
	mantissa, exponentText := trimmed, ""
	if index := strings.IndexAny(trimmed, "eE"); index >= 0 {
		mantissa, exponentText = trimmed[:index], trimmed[index+1:]
	}
	var exponent int64
	if exponentText != "" {
		parsed, err := strconv.ParseInt(exponentText, 10, 32)
		if err != nil || (maxAbsExponent > 0 && (parsed < -maxAbsExponent || parsed > maxAbsExponent)) {
			return Decimal{}, false
		}
		exponent = parsed
	}
	integer, fraction := mantissa, ""
	if index := strings.IndexByte(mantissa, '.'); index >= 0 {
		integer, fraction = mantissa[:index], mantissa[index+1:]
	}
	digits := integer + fraction
	if digits == "" {
		return Decimal{}, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return Decimal{}, false
		}
	}
	leading := len(digits) - len(strings.TrimLeft(digits, "0"))
	if leading == len(digits) {
		return Decimal{Zero: true}, true
	}
	digits = strings.TrimRight(digits[leading:], "0")
	decimalPos := int64(len(integer)-leading) + exponent
	return Decimal{Sign: sign, Digits: digits, DecimalPos: decimalPos}, true
}

// CanonicalDeclarationsJSON renders the declaration subset represented by the
// existing five Pigsty CMDB tables. JSON object ordering and YAML presentation
// are intentionally discarded; declaration values remain private bytes.
func CanonicalDeclarationsJSON(input Declarations) ([]byte, error) {
	if err := validateDeclarations(input); err != nil {
		return nil, err
	}
	vars := make(map[string]json.RawMessage, len(input.Globals))
	for _, field := range input.Globals {
		value, err := canonicalJSONValue(field.Value)
		if err != nil {
			return nil, failure(CodeDeclarationInvalid, "global declaration value could not be canonicalized")
		}
		vars[field.Key] = value
	}
	children := make(map[string]any, len(input.Groups))
	for _, group := range input.Groups {
		groupVars := make(map[string]json.RawMessage, len(group.Vars))
		for _, field := range group.Vars {
			value, err := canonicalJSONValue(field.Value)
			if err != nil {
				return nil, failure(CodeDeclarationInvalid, "group declaration value could not be canonicalized")
			}
			groupVars[field.Key] = value
		}
		hosts := make(map[string]any, len(group.Hosts))
		for _, host := range group.Hosts {
			hostVars := make(map[string]json.RawMessage, len(host.Vars))
			for _, field := range host.Vars {
				value, err := canonicalJSONValue(field.Value)
				if err != nil {
					return nil, failure(CodeDeclarationInvalid, "host declaration value could not be canonicalized")
				}
				hostVars[field.Key] = value
			}
			hosts[host.IP] = hostVars
		}
		children[group.Name] = map[string]any{"hosts": hosts, "vars": groupVars}
	}
	body, err := json.Marshal(map[string]any{"all": map[string]any{"children": children, "vars": vars}})
	if err != nil {
		return nil, failure(CodeDeclarationInvalid, "declarations could not be canonicalized")
	}
	return body, nil
}

// CanonicalRawConfigJSON validates and normalizes the exact declaration shape
// emitted by pigsty.raw_config. Null declaration containers become empty JSON
// objects so an empty table and an explicit empty mapping compare equally.
func CanonicalRawConfigJSON(source []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil || root == nil || !onlyObjectKeys(root, "all") {
		return nil, failure(CodeRawConfigInvalid, "raw_config is not one declaration object")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, failure(CodeRawConfigInvalid, "raw_config contains trailing data")
	}
	all, ok := root["all"].(map[string]any)
	if !ok || !onlyObjectKeys(all, "children", "vars") {
		return nil, failure(CodeRawConfigInvalid, "raw_config all declaration is invalid")
	}
	vars, ok := nullableObject(all["vars"])
	if !ok {
		return nil, failure(CodeRawConfigInvalid, "raw_config global declarations are invalid")
	}
	children, ok := nullableObject(all["children"])
	if !ok {
		return nil, failure(CodeRawConfigInvalid, "raw_config group declarations are invalid")
	}
	all["vars"], all["children"] = vars, children
	for name, raw := range children {
		group, ok := raw.(map[string]any)
		if name == "" || !ok || !onlyObjectKeys(group, "hosts", "vars") {
			return nil, failure(CodeRawConfigInvalid, "raw_config group declaration is invalid")
		}
		groupVars, ok := nullableObject(group["vars"])
		if !ok {
			return nil, failure(CodeRawConfigInvalid, "raw_config group variables are invalid")
		}
		hosts, ok := nullableObject(group["hosts"])
		if !ok {
			return nil, failure(CodeRawConfigInvalid, "raw_config hosts are invalid")
		}
		for address, rawVars := range hosts {
			if !validInet(address) {
				return nil, failure(CodeRawConfigInvalid, "raw_config host key is invalid")
			}
			if _, ok := rawVars.(map[string]any); !ok {
				return nil, failure(CodeRawConfigInvalid, "raw_config host variables are invalid")
			}
		}
		group["vars"], group["hosts"] = groupVars, hosts
	}
	if err := normalizeJSONNumbers(root); err != nil {
		return nil, failure(CodeRawConfigInvalid, "raw_config contains an invalid number")
	}
	body, err := json.Marshal(root)
	if err != nil {
		return nil, failure(CodeRawConfigInvalid, "raw_config could not be canonicalized")
	}
	return body, nil
}

func canonicalJSONValue(source json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("JSON value contains trailing data")
	}
	if number, ok := value.(json.Number); ok {
		canonical, err := canonicalJSONNumber(number)
		if err != nil {
			return nil, err
		}
		value = canonical
	} else if err := normalizeJSONNumbers(value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func normalizeJSONNumbers(value any) error {
	switch current := value.(type) {
	case map[string]any:
		for key, child := range current {
			if number, ok := child.(json.Number); ok {
				canonical, err := canonicalJSONNumber(number)
				if err != nil {
					return err
				}
				current[key] = canonical
				continue
			}
			if err := normalizeJSONNumbers(child); err != nil {
				return err
			}
		}
	case []any:
		for index, child := range current {
			if number, ok := child.(json.Number); ok {
				canonical, err := canonicalJSONNumber(number)
				if err != nil {
					return err
				}
				current[index] = canonical
				continue
			}
			if err := normalizeJSONNumbers(child); err != nil {
				return err
			}
		}
	case json.Number:
		_, err := canonicalJSONNumber(current)
		return err
	}
	return nil
}

func canonicalJSONNumber(number json.Number) (json.Number, error) {
	dec, ok := ParseDecimal(number.String(), 1_000_000)
	if !ok {
		return "", errors.New("JSON number exponent is out of bounds")
	}
	if dec.Zero {
		return json.Number("0"), nil
	}
	scientificExponent := dec.DecimalPos - 1
	mantissa := dec.Digits[:1]
	if len(dec.Digits) > 1 {
		mantissa += "." + dec.Digits[1:]
	}
	if scientificExponent != 0 {
		mantissa += "e" + strconv.FormatInt(scientificExponent, 10)
	}
	return json.Number(dec.Sign + mantissa), nil
}

func nullableObject(value any) (map[string]any, bool) {
	if value == nil {
		return map[string]any{}, true
	}
	object, ok := value.(map[string]any)
	return object, ok
}

func onlyObjectKeys(value map[string]any, keys ...string) bool {
	if len(value) != len(keys) {
		return false
	}
	for _, key := range keys {
		if _, exists := value[key]; !exists {
			return false
		}
	}
	return true
}

func validateDeclarations(input Declarations) error {
	seenGroups := make(map[string]struct{}, len(input.Groups))
	if !validJSONFields(input.Globals) {
		return failure(CodeDeclarationInvalid, "global declaration is not representable")
	}
	for _, group := range input.Groups {
		if group.Name == "" {
			return failure(CodeDeclarationInvalid, "group name is empty")
		}
		if _, exists := seenGroups[group.Name]; exists {
			return failure(CodeDeclarationInvalid, "group is declared more than once")
		}
		seenGroups[group.Name] = struct{}{}
		if !validJSONFields(group.Vars) {
			return failure(CodeDeclarationInvalid, "group declaration is not representable")
		}
		seenHosts := make(map[string]struct{}, len(group.Hosts))
		for _, host := range group.Hosts {
			if !validInet(host.IP) {
				return failure(CodeDeclarationInvalid, "host key is not a PostgreSQL INET value")
			}
			if _, exists := seenHosts[host.IP]; exists {
				return failure(CodeDeclarationInvalid, "host is duplicated within a group")
			}
			seenHosts[host.IP] = struct{}{}
			if !validJSONFields(host.Vars) {
				return failure(CodeDeclarationInvalid, "host declaration is not representable")
			}
		}
	}
	return nil
}

func validJSONFields(fields []JSONField) bool {
	seen := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		if field.Key == "" || !json.Valid(field.Value) {
			return false
		}
		if _, exists := seen[field.Key]; exists {
			return false
		}
		seen[field.Key] = struct{}{}
	}
	return true
}

func validInet(value string) bool {
	if _, err := netip.ParseAddr(value); err == nil {
		return true
	}
	_, err := netip.ParsePrefix(value)
	return err == nil
}
