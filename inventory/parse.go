package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v4"
	"io"
	"math"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxDocumentDepth = 128

var (
	// ErrNotRegularFile indicates an inventory path is not a regular static file.
	ErrNotRegularFile = errors.New("inventory source must be one static YAML file")
	// ErrExecutableSource indicates an inventory path has executable permission bits set.
	ErrExecutableSource = errors.New("executable dynamic inventory sources are unsupported")
)

type nodeRef struct {
	path      Path
	node      *yaml.Node
	parent    *yaml.Node
	key       *yaml.Node
	entry     int
	keySpan   byteSpan
	valueSpan byteSpan
	entrySpan byteSpan
}

// Parse parses one non-empty UTF-8 YAML document while retaining its exact
// source representation. The private yaml.Node tree supplies semantics and
// scalar boundaries for lossless comment indexing; it is never used for
// write-back marshaling.
func Parse(name string, source []byte) (*Document, error) {
	if !utf8.Valid(source) {
		return nil, fmt.Errorf("%s: inventory source is not valid UTF-8", sourceName(name))
	}
	if len(bytes.TrimSpace(source)) == 0 {
		return nil, fmt.Errorf("%s: inventory must contain one non-empty YAML document", sourceName(name))
	}

	root, err := decodeOneYAMLDocument(source)
	if err != nil {
		return nil, fmt.Errorf("%s: invalid YAML: %w", sourceName(name), err)
	}

	doc := &Document{
		name:       name,
		source:     bytes.Clone(source),
		lineStarts: buildLineStarts(source),
		newline:    detectNewline(source),
		root:       root,
		scalarFlow: make(map[*yaml.Node]bool),
		styled:     make(map[*yaml.Node]byteSpan),
		refs:       make(map[string]*nodeRef),
		values:     make(map[string]*Value),
		keyPaths:   make(map[string][]Path),
	}
	doc.indexScalarContexts(root, false)
	if err := doc.indexComments(); err != nil {
		return nil, fmt.Errorf("%s: invalid YAML source index: %w", sourceName(name), err)
	}
	var rootValue Value
	if err := doc.indexNode(root, nil, nil, -1, nil, &rootValue, 0); err != nil {
		return nil, fmt.Errorf("%s: %w", sourceName(name), err)
	}
	doc.inventory = doc.buildInventory()
	return doc, nil
}

// Load reads and parses a static YAML inventory.
func Load(path string) (*Document, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegularFile
	}
	if info.Mode().Perm()&0111 != 0 {
		return nil, ErrExecutableSource
	}
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(path, source)
}

func sourceName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "inventory"
	}
	return name
}

func decodeOneYAMLDocument(source []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(source))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("inventory must contain one non-empty YAML document")
		}
		return nil, err
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || document.Content[0] == nil {
		return nil, errors.New("inventory must contain one non-empty YAML document")
	}
	var extra yaml.Node
	err := decoder.Decode(&extra)
	if err == nil {
		return nil, errors.New("inventory must contain exactly one YAML document")
	}
	if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return document.Content[0], nil
}

func (d *Document) indexScalarContexts(node *yaml.Node, flow bool) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode || node.Kind == yaml.AliasNode {
		d.scalarFlow[node] = flow
	}
	childFlow := node.Style&yaml.FlowStyle != 0
	for _, child := range node.Content {
		d.indexScalarContexts(child, childFlow)
	}
}

func (d *Document) indexNode(node, parent, key *yaml.Node, entry int, path Path, value *Value, depth int) error {
	if node == nil {
		return nil
	}
	if depth > maxDocumentDepth {
		return fmt.Errorf("YAML nesting exceeds maximum depth %d", maxDocumentDepth)
	}
	span := d.nodeSpan(node)
	if node.Kind == yaml.ScalarNode {
		if err := d.validateScalarSpan(node, parent, span); err != nil {
			return fmt.Errorf("%s: %w", path.String(), err)
		}
	}
	d.initializeIndexedValue(node, span, path, value)
	d.indexValueReference(node, parent, key, entry, path, value, span)
	switch node.Kind {
	case yaml.MappingNode:
		return d.indexMappingNode(node, path, value, depth)
	case yaml.SequenceNode:
		return d.indexSequenceNode(node, path, value, depth)
	default:
		return nil
	}
}

func (d *Document) initializeIndexedValue(node *yaml.Node, span byteSpan, path Path, value *Value) {
	*value = Value{
		Path:   clonePath(path),
		Range:  d.sourceRange(span),
		Flow:   node.Style&yaml.FlowStyle != 0,
		Tag:    node.Tag,
		Anchor: node.Anchor,
	}
	if node.Kind == yaml.AliasNode {
		value.Kind = ScalarValue
		value.Alias = node.Value
		raw := ""
		if span.valid(len(d.source)) {
			raw = string(d.source[span.start:span.end])
		}
		value.Scalar = &Scalar{Kind: UnknownScalar, Value: node.Value, Raw: raw, Tag: node.Tag, Style: "alias", Range: value.Range}
		return
	}
	switch node.Kind {
	case yaml.MappingNode:
		value.Kind = MappingValue
		value.Mapping = make([]Entry, len(node.Content)/2)
	case yaml.SequenceNode:
		value.Kind = SequenceValue
		value.Sequence = make([]Value, len(node.Content))
	default:
		scalar := d.semanticScalar(node, span)
		value.Kind = ScalarValue
		if scalar.Kind == NullScalar {
			value.Kind = NullValue
		}
		value.Scalar = &scalar
	}
}

func (d *Document) indexValueReference(node, parent, key *yaml.Node, entry int, path Path, value *Value, span byteSpan) {
	ref := &nodeRef{
		path:      clonePath(path),
		node:      node,
		parent:    parent,
		key:       key,
		entry:     entry,
		valueSpan: span,
	}
	if key != nil {
		ref.keySpan = d.scalarSpan(key)
	}
	keyPath := pathKey(path)
	d.refs[keyPath] = ref
	d.values[keyPath] = value
}

func (d *Document) indexMappingNode(node *yaml.Node, path Path, value *Value, depth int) error {
	seenKeys := make(map[string]struct{}, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], node.Content[i+1]
		keyName := keyNode.Value
		childPath := appendPath(path, Key(keyName))
		keySpan := d.scalarSpan(keyNode)
		keyScalar := d.semanticScalar(keyNode, keySpan)
		identity := scalarKeyIdentity(keyScalar)
		if _, exists := seenKeys[identity]; exists {
			return fmt.Errorf("%s: duplicate mapping key %q", childPath.String(), keyName)
		}
		seenKeys[identity] = struct{}{}
		childValue := &value.Mapping[i/2]
		*childValue = Entry{
			Key: keyScalar, Path: clonePath(childPath),
			Range: d.sourceRange(byteSpan{start: keySpan.start, end: d.nodeSpan(valueNode).end}),
		}
		d.keyPaths[keyName] = append(d.keyPaths[keyName], clonePath(childPath))
		if err := d.indexNode(valueNode, node, keyNode, i/2, childPath, &childValue.Value, depth+1); err != nil {
			return err
		}
		childRef := d.refs[pathKey(childPath)]
		if node.Style&yaml.FlowStyle != 0 {
			childRef.entrySpan = d.flowEntrySpan(node, i/2)
		} else {
			start, _ := d.offsetAt(keyNode.Line, 1)
			end := childRef.valueSpan.end
			// A block scalar may already include its final line break.
			if end == 0 || d.source[end-1] != '\n' {
				end = d.lineEnd(end, true)
			}
			childRef.entrySpan = byteSpan{start: start, end: end}
		}
	}
	return nil
}

func (d *Document) indexSequenceNode(node *yaml.Node, path Path, value *Value, depth int) error {
	for i, child := range node.Content {
		if err := d.indexNode(child, node, nil, i, appendPath(path, Index(i)), &value.Sequence[i], depth+1); err != nil {
			return err
		}
	}
	return nil
}

// scalarKeyIdentity follows the equality behavior of PyYAML's Python mapping:
// booleans, integers, and floats share one numeric key space (true == 1 ==
// 1.0), while strings remain distinct. This prevents declarations that
// Ansible would silently collapse from entering the semantic model.
func scalarKeyIdentity(scalar Scalar) string {
	switch scalar.Kind {
	case BoolScalar:
		if value, _ := scalar.Value.(bool); value {
			return "number\x001"
		}
		return "number\x000"
	case IntegerScalar:
		return "number\x00" + fmt.Sprint(scalar.Value)
	case FloatScalar:
		value, ok := scalar.Value.(float64)
		switch {
		case !ok:
			return "float\x00" + fmt.Sprint(scalar.Value)
		case math.IsNaN(value):
			return "float\x00nan"
		case math.IsInf(value, 1):
			return "float\x00+inf"
		case math.IsInf(value, -1):
			return "float\x00-inf"
		default:
			return "number\x00" + new(big.Rat).SetFloat64(value).RatString()
		}
	case StringScalar:
		return "string\x00" + fmt.Sprint(scalar.Value)
	case NullScalar:
		return "null"
	default:
		return string(scalar.Kind) + "\x00" + scalar.Tag + "\x00" + scalar.Raw
	}
}

func clonePath(path Path) Path {
	return slices.Clone(path)
}

func appendPath(path Path, segment Segment) Path {
	return append(clonePath(path), segment)
}

func (d *Document) semanticScalar(node *yaml.Node, span byteSpan) Scalar {
	raw := ""
	if span.valid(len(d.source)) {
		raw = string(d.source[span.start:span.end])
	}
	scalar := Scalar{Kind: UnknownScalar, Value: node.Value, Raw: raw, Tag: node.Tag, Style: scalarStyle(node), Range: d.sourceRange(span)}
	if implicitPlainScalar(node) {
		scalar.Kind, scalar.Value = resolveAnsiblePlainScalar(node.Value)
		return scalar
	}
	switch node.Tag {
	case "!!str":
		scalar.Kind = StringScalar
	case "!!timestamp":
		// Keep unsupported date/time values opaque, rather than claiming string semantics.
	case "!!bool", "!!int", "!!float":
		switch node.Tag {
		case "!!bool":
			scalar.Kind = BoolScalar
		case "!!int":
			scalar.Kind = IntegerScalar
		default:
			scalar.Kind = FloatScalar
		}
		var value any
		if err := node.Decode(&value); err == nil {
			scalar.Value = value
		}
	case "!!null", "":
		if node.Value == "" || strings.EqualFold(node.Value, "null") || node.Value == "~" {
			scalar.Kind = NullScalar
			scalar.Value = nil
		} else {
			scalar.Kind = StringScalar
		}
	default:
		if strings.HasPrefix(node.Tag, "!!") {
			scalar.Kind = StringScalar
		}
	}
	return scalar
}

var (
	ansiblePlainBool  = regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)
	ansiblePlainInt   = regexp.MustCompile(`^[-+]?(?:0b[0-1_]+|0[0-7_]+|(?:0|[1-9][0-9_]*)|0x[0-9a-fA-F_]+|[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)
	ansiblePlainFloat = regexp.MustCompile(
		`^[-+]?(?:(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`,
	)
	// Match PyYAML SafeLoader's timestamp resolver, including forms that yaml.v3
	// leaves as strings. Resolution is syntactic: even invalid dates need quoting.
	ansiblePlainTimestamp = regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}(?:[Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9]{1,2}(?::[0-9]{2})?))?)$`)
	// yaml.v3 additionally recognizes dates with one-digit months or days, and YAML 1.2
	// octal / signless-exponent numeric literals that PyYAML treats differently.
	yamlPlainDate   = regexp.MustCompile(`^[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}$`)
	yamlPlainNumber = regexp.MustCompile(`^[-+]?(?:0o[0-7_]+|(?:[0-9][0-9_]*(?:\.[0-9_]*)?|\.[0-9][0-9_]*)[eE][-+]?[0-9]+)$`)
)

func implicitPlainScalar(node *yaml.Node) bool {
	if node == nil || node.Kind != yaml.ScalarNode {
		return false
	}
	return node.Style&(yaml.TaggedStyle|yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0
}

// resolveAnsiblePlainScalar follows the scalar resolver used by PyYAML's
// SafeLoader, which is also the semantic baseline of Ansible's legacy YAML
// inventory plugin and Pigsty's bin/inventory_load. The original lexeme remains
// in Scalar.Raw, so this affects semantics without normalizing presentation.
func resolveAnsiblePlainScalar(text string) (ScalarKind, any) {
	if text == "" || text == "~" || text == "null" || text == "Null" || text == "NULL" {
		return NullScalar, nil
	}
	if ansiblePlainBool.MatchString(text) {
		switch strings.ToLower(text) {
		case "yes", "true", "on":
			return BoolScalar, true
		default:
			return BoolScalar, false
		}
	}
	if ansiblePlainInt.MatchString(text) {
		value, ok := parseAnsibleInteger(text)
		if !ok {
			return UnknownScalar, text
		}
		return IntegerScalar, value
	}
	if ansiblePlainFloat.MatchString(text) {
		value, ok := parseAnsibleFloat(text)
		if !ok {
			return UnknownScalar, text
		}
		return FloatScalar, value
	}
	if ansiblePlainTimestamp.MatchString(text) {
		return UnknownScalar, text
	}
	return StringScalar, text
}

// IsAmbiguousPlainString reports whether text would resolve as a non-string
// scalar under PyYAML SafeLoader or yaml.v3 plain-scalar rules.
func IsAmbiguousPlainString(text string) bool {
	trimmed := strings.TrimSpace(text)
	switch strings.ToLower(trimmed) {
	case "y", "n", "=", "<<":
		return true
	}
	kind, _ := resolveAnsiblePlainScalar(trimmed)
	return kind != StringScalar || yamlPlainDate.MatchString(trimmed) || yamlPlainNumber.MatchString(trimmed)
}

func parseAnsibleInteger(text string) (any, bool) {
	cleaned := strings.ReplaceAll(text, "_", "")
	if strings.Contains(cleaned, ":") {
		sign := int64(1)
		if cleaned[0] == '-' || cleaned[0] == '+' {
			if cleaned[0] == '-' {
				sign = -1
			}
			cleaned = cleaned[1:]
		}
		parts := strings.Split(cleaned, ":")
		value := int64(0)
		for _, part := range parts {
			digit, err := strconv.ParseInt(part, 10, 64)
			if err != nil || value > (math.MaxInt64-digit)/60 {
				return nil, false
			}
			value = value*60 + digit
		}
		return sign * value, true
	}
	if value, err := strconv.ParseInt(cleaned, 0, 64); err == nil {
		return value, true
	}
	if !strings.HasPrefix(cleaned, "-") {
		unsigned := strings.TrimPrefix(cleaned, "+")
		if value, err := strconv.ParseUint(unsigned, 0, 64); err == nil {
			return value, true
		}
	}
	return nil, false
}

func parseAnsibleFloat(text string) (float64, bool) {
	cleaned := strings.ReplaceAll(text, "_", "")
	lower := strings.ToLower(cleaned)
	switch lower {
	case ".inf", "+.inf":
		return math.Inf(1), true
	case "-.inf":
		return math.Inf(-1), true
	case ".nan", "+.nan", "-.nan":
		return math.NaN(), true
	}
	if strings.Contains(cleaned, ":") {
		sign := 1.0
		if cleaned[0] == '-' || cleaned[0] == '+' {
			if cleaned[0] == '-' {
				sign = -1
			}
			cleaned = cleaned[1:]
		}
		parts := strings.Split(cleaned, ":")
		value := 0.0
		for _, part := range parts {
			digit, err := strconv.ParseFloat(part, 64)
			if err != nil {
				return 0, false
			}
			value = value*60 + digit
		}
		return sign * value, true
	}
	value, err := strconv.ParseFloat(cleaned, 64)
	return value, err == nil
}

func scalarStyle(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	switch {
	case node.Style&yaml.DoubleQuotedStyle != 0:
		return "double-quoted"
	case node.Style&yaml.SingleQuotedStyle != 0:
		return "single-quoted"
	case node.Style&yaml.LiteralStyle != 0:
		return "literal"
	case node.Style&yaml.FoldedStyle != 0:
		return "folded"
	case node.Style&yaml.TaggedStyle != 0:
		return "tagged"
	default:
		return "plain"
	}
}

func (d *Document) buildInventory() *Inventory {
	root, ok := d.Lookup(nil)
	if !ok || root.Kind != MappingValue {
		return &Inventory{}
	}
	inv := &Inventory{}
	var flatten func(*Group)
	flatten = func(group *Group) {
		if group == nil {
			return
		}
		for _, child := range group.Children {
			inv.Groups = append(inv.Groups, child)
			flatten(child)
		}
	}
	for i := range root.Mapping {
		entry := &root.Mapping[i]
		name := declarationKey(entry)
		if name == "all" {
			inv.All = d.buildGroup("all", entry.Path, &entry.Value)
			flatten(inv.All)
			continue
		}
		group := d.buildGroup(name, entry.Path, &entry.Value)
		inv.Groups = append(inv.Groups, group)
		flatten(group)
	}
	return inv
}

func declarationKey(entry *Entry) string {
	if entry != nil {
		if segment, ok := entry.Path.Last(); ok && segment.Kind == KeySegment {
			return segment.Key
		}
		return fmt.Sprint(entry.Key.Value)
	}
	return ""
}

func (d *Document) buildGroup(name string, path Path, source *Value) *Group {
	group := &Group{Name: name, Path: clonePath(path)}
	if source == nil {
		return group
	}
	group.Range = source.Range
	if source.Kind != MappingValue {
		return group
	}
	if vars, ok := source.LookupKey("vars"); ok {
		group.Vars = vars
	}
	if hosts, ok := source.LookupKey("hosts"); ok && hosts.Kind == MappingValue {
		for i := range hosts.Mapping {
			entry := &hosts.Mapping[i]
			group.Hosts = append(group.Hosts, &Host{
				Name: declarationKey(entry), Vars: entry.Value,
				Path: clonePath(entry.Path), Range: entry.Range,
			})
		}
	}
	if children, ok := source.LookupKey("children"); ok && children.Kind == MappingValue {
		for i := range children.Mapping {
			entry := &children.Mapping[i]
			childName := declarationKey(entry)
			group.Children = append(group.Children, d.buildGroup(childName, entry.Path, &entry.Value))
		}
	}
	return group
}
