package inventory

import (
	"errors"
	"math"
	"reflect"
)

// Difference is a value-free semantic declaration change. It deliberately
// retains no scalar, source fragment, comment, or formatting data.
type Difference struct {
	Operation string
	Path      Path
	ValueKind ValueKind
}

// DiffDocuments compares semantic declarations. Mapping order and YAML
// presentation are ignored; sequence order is significant and a changed
// sequence is reported as one atomic replacement.
func DiffDocuments(left, right *Document) ([]Difference, error) {
	if left == nil || right == nil {
		return nil, errors.New("inventory diff requires two documents")
	}
	leftRoot, leftOK := left.Lookup(nil)
	rightRoot, rightOK := right.Lookup(nil)
	if !leftOK || !rightOK {
		return nil, errors.New("inventory diff root is unavailable")
	}
	changes := make([]Difference, 0)
	diffValues(&changes, nil, leftRoot, rightRoot)
	return changes, nil
}

func diffValues(changes *[]Difference, path Path, left, right *Value) {
	switch {
	case left == nil && right == nil:
		return
	case left == nil:
		*changes = append(*changes, Difference{Operation: "add", Path: clonePath(path), ValueKind: right.Kind})
		return
	case right == nil:
		*changes = append(*changes, Difference{Operation: "remove", Path: clonePath(path), ValueKind: left.Kind})
		return
	case !sameValueType(left, right):
		*changes = append(*changes, Difference{Operation: "replace", Path: clonePath(path), ValueKind: right.Kind})
		return
	}

	switch left.Kind {
	case MappingValue:
		rightEntries := mappingEntriesByKey(right)
		leftNames := make(map[string]struct{}, len(left.Mapping))
		for index := range left.Mapping {
			entry := &left.Mapping[index]
			name := diffKey(entry.Key)
			leftNames[name] = struct{}{}
			other, exists := rightEntries[name]
			if !exists {
				diffValues(changes, entry.Path, &entry.Value, nil)
				continue
			}
			diffValues(changes, entry.Path, &entry.Value, &other.Value)
		}
		for index := range right.Mapping {
			entry := &right.Mapping[index]
			if _, exists := leftNames[diffKey(entry.Key)]; !exists {
				diffValues(changes, entry.Path, nil, &entry.Value)
			}
		}
	case SequenceValue:
		if !semanticValueEqual(left, right) {
			*changes = append(*changes, Difference{Operation: "replace", Path: clonePath(path), ValueKind: SequenceValue})
		}
	case ScalarValue:
		if !semanticScalarEqual(left.Scalar, right.Scalar) {
			*changes = append(*changes, Difference{Operation: "replace", Path: clonePath(path), ValueKind: ScalarValue})
		}
	case NullValue:
		return
	default:
		if !semanticValueEqual(left, right) {
			*changes = append(*changes, Difference{Operation: "replace", Path: clonePath(path), ValueKind: right.Kind})
		}
	}
}

func mappingEntriesByKey(value *Value) map[string]*Entry {
	result := make(map[string]*Entry, len(value.Mapping))
	for index := range value.Mapping {
		entry := &value.Mapping[index]
		result[diffKey(entry.Key)] = entry
	}
	return result
}

// The parser rejects numeric keys that collide in Python. Across documents
// a change from an integer to a boolean or float is still a type change.
func diffKey(key Scalar) string {
	return diffScalarType(key) + "\x00" + scalarKeyIdentity(key)
}

// Ansible resolves plain scalars independently of the YAML library. For
// example, no and false are both booleans. Preserve opaque tags such as
// !!binary even when their content is represented as a Go string.
func diffScalarType(s Scalar) string {
	switch s.Tag {
	case "!!str", "!!bool", "!!int", "!!float", "!!timestamp":
		if s.Kind != UnknownScalar {
			return string(s.Kind)
		}
	}
	return string(s.Kind) + ":" + s.Tag
}

func sameValueType(left, right *Value) bool {
	return left.Kind == right.Kind && left.Alias == right.Alias &&
		(left.Kind == ScalarValue || left.Tag == right.Tag)
}

func semanticValueEqual(left, right *Value) bool {
	if left == nil || right == nil {
		return left == right
	}
	if !sameValueType(left, right) {
		return false
	}
	switch left.Kind {
	case ScalarValue:
		return semanticScalarEqual(left.Scalar, right.Scalar)
	case NullValue:
		return true
	case SequenceValue:
		if len(left.Sequence) != len(right.Sequence) {
			return false
		}
		for index := range left.Sequence {
			if !semanticValueEqual(&left.Sequence[index], &right.Sequence[index]) {
				return false
			}
		}
		return true
	case MappingValue:
		if len(left.Mapping) != len(right.Mapping) {
			return false
		}
		rightEntries := mappingEntriesByKey(right)
		for index := range left.Mapping {
			entry := &left.Mapping[index]
			other, exists := rightEntries[diffKey(entry.Key)]
			if !exists || !semanticValueEqual(&entry.Value, &other.Value) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func semanticScalarEqual(left, right *Scalar) bool {
	if left == nil || right == nil {
		return left == right
	}
	if diffScalarType(*left) != diffScalarType(*right) {
		return false
	}
	if left.Kind == FloatScalar {
		a, _ := left.Value.(float64)
		b, _ := right.Value.(float64)
		if math.IsNaN(a) && math.IsNaN(b) {
			return true
		}
	}
	return reflect.DeepEqual(left.Value, right.Value)
}
