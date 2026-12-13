package inventory

import (
	"bytes"
	"errors"
	"go.yaml.in/yaml/v4"
	"maps"
	"slices"
	"strings"
)

// objectList is internal so callers cannot supply raw YAML to Insert.
type objectList string

// AppendObject appends one typed mapping, preserving bytes outside the insertion.
// Missing lists are created in an existing, explicitly selected vars mapping.
func (e *Editor) AppendObject(path Path, fields map[string]any) (err error) {
	defer e.captureFailure(&err)
	keys := slices.Sorted(maps.Keys(fields))
	if i := slices.Index(keys, "name"); i > 0 {
		copy(keys[1:i+1], keys[:i])
		keys[0] = "name"
	}
	var pairs []string
	for _, k := range keys {
		value, err := renderNewValue(fields[k], true)
		if err != nil {
			return err
		}
		pairs = append(pairs, renderKey(k)+": "+value)
	}
	entry := "{ " + strings.Join(pairs, ", ") + " }"
	ref, ok := e.base.refs[pathKey(path)]
	if !ok {
		return e.Upsert(path, objectList("[ "+entry+" ]"))
	}
	node := ref.node
	if node.Kind != yaml.SequenceNode || protectedFragmentNode(node) {
		return ErrProtectedNode
	}
	doc := e.base
	pos := doc.nodeSpan(node).end
	if node.Style&yaml.FlowStyle != 0 {
		pos--
		if pos < 0 || pos >= len(doc.source) || doc.source[pos] != ']' {
			return errors.New("missing sequence delimiter")
		}
		if len(node.Content) > 0 {
			pos = doc.nodeSpan(node.Content[len(node.Content)-1]).end
			entry = ", " + entry
		}
	} else {
		pos = doc.blockBodySpan(node).end
		prefix := ""
		if pos > 0 && !bytes.HasSuffix(doc.source[:pos], []byte("\n")) {
			prefix = doc.newline
		}
		entry = prefix + strings.Repeat(" ", node.Column-1) + "- " + entry + doc.newline
	}
	return e.stageChange("append", path, byteSpan{pos, pos}, []byte(entry), finalIdentifier(path))
}
