package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v4"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Sequence indices are edited one at a time by Mutation, so the delimiters
// and the decision to emit an empty list always refer to the current source.
func (e *Editor) deleteSequenceItem(path Path) error {
	ref, err := e.reference(path)
	if err != nil {
		return err
	}
	seq := ref.parent
	if protectedFragmentNode(ref.node) || seq.Anchor != "" || seq.Style&yaml.TaggedStyle != 0 {
		return fmt.Errorf("delete %s: %w", path, ErrProtectedNode)
	}
	if seq.Style&yaml.FlowStyle != 0 {
		return e.deleteFlowItem(path, ref)
	}

	d := e.base
	dash, _ := d.offsetAt(seq.Line, seq.Column)
	if ref.entry > 0 {
		dash = d.skipYAMLSpace(d.nodeSpan(seq.Content[ref.entry-1]).end)
	}
	if dash >= len(d.source) || d.source[dash] != '-' {
		return fmt.Errorf("cannot locate sequence item at %s", path)
	}
	span := d.blockBodySpan(ref.node)
	span.start = d.lineStarts[d.positionAt(dash).Line-1]
	var replacement []byte
	if len(seq.Content) == 1 {
		parent, _ := path.Parent()
		seqRef := d.refs[pathKey(parent)]
		if seqRef.key != nil {
			// Inline [] also works when the dashes are flush with the key.
			colon, ok := d.mappingColon(seqRef.keySpan, d.lineEnd(seqRef.keySpan.end, false))
			if !ok {
				return fmt.Errorf("cannot locate sequence key at %s", parent)
			}
			if _, err := e.stage(byteSpan{colon + 1, colon + 1}, []byte(" []")); err != nil {
				return err
			}
		} else {
			replacement = []byte("[]")
		}
	}
	if replacement != nil || !horizontalWhitespace(d.source[span.start:dash]) {
		// A compact nested sequence shares its first line with its parent.
		span.start = dash
		span.end = dash + len(bytes.TrimRight(d.source[dash:span.end], "\r\n"))
	}
	return e.stageChange("delete", path, span, replacement, finalIdentifier(path))
}

func (e *Editor) deleteFlowItem(path Path, ref *nodeRef) error {
	d, seq, span := e.base, ref.parent, ref.valueSpan
	list := d.nodeSpan(seq)
	if len(seq.Content) == 1 && !bytes.ContainsAny(d.source[list.start:list.end], "\r\n") {
		return e.stageChange("delete", path, list, []byte("[]"), finalIdentifier(path))
	}
	if comma := d.skipYAMLSpace(span.end); comma < list.end && d.source[comma] == ',' {
		end := comma + 1
		for end < list.end && (d.source[end] == ' ' || d.source[end] == '\t') {
			end++
		}
		if end < list.end && d.source[end] == '#' {
			end = comma + 1 // Keep the whitespace that introduces the comment.
		}
		if horizontalWhitespace(d.source[span.end:comma]) {
			span.end = end
		} else if _, err := e.stage(byteSpan{comma, end}, nil); err != nil {
			return err
		}
	} else if left := bytes.TrimRight(d.source[list.start:span.start], " \t"); bytes.HasSuffix(left, []byte(",")) {
		span.start = list.start + len(left) - 1
	}
	return e.stageChange("delete", path, span, nil, finalIdentifier(path))
}

func (e *Editor) flowInsertion(parent Path, parentRef *nodeRef, after string, hasAfter bool, entry string) (byteSpan, string, error) {
	span := e.base.nodeSpan(parentRef.node)
	if !span.valid(len(e.base.source)) || span.end <= span.start || e.base.source[span.end-1] != '}' {
		return byteSpan{}, "", errors.New("unable to locate flow mapping delimiter")
	}
	insertAt := span.end - 1
	prefix := ""
	if len(parentRef.node.Content) > 0 {
		for insertAt > span.start+1 && (e.base.source[insertAt-1] == ' ' || e.base.source[insertAt-1] == '\t') {
			insertAt--
		}
		prefix = e.base.flowSeparator(parentRef.node)
	} else if insertAt > span.start+1 {
		prefix = string(e.base.source[span.start+1 : insertAt])
		insertAt = span.start + 1
	} else {
		prefix = " "
		entry += " "
	}
	if hasAfter {
		anchorPath := parent.ChildKey(after)
		anchor, ok := e.base.refs[pathKey(anchorPath)]
		if !ok || anchor.parent != parentRef.node {
			return byteSpan{}, "", fmt.Errorf("after key %q: %w", after, ErrPathNotFound)
		}
		insertAt = e.base.nodeSpan(anchor.node).end
		prefix = e.base.flowSeparator(parentRef.node)
	}
	return byteSpan{start: insertAt, end: insertAt}, prefix + entry, nil
}

func (d *Document) flowSeparator(mapping *yaml.Node) string {
	for i := 0; i+3 < len(mapping.Content); i += 2 {
		leftEnd := d.nodeSpan(mapping.Content[i+1]).end
		rightStart := d.scalarSpan(mapping.Content[i+2]).start
		if leftEnd >= 0 && rightStart > leftEnd && rightStart <= len(d.source) {
			between := string(d.source[leftEnd:rightStart])
			if comma := strings.IndexByte(between, ','); comma >= 0 {
				return between[comma:]
			}
		}
	}
	return ", "
}

func (d *Document) flowCommentInsertion(mapping *yaml.Node, comment string) (byteSpan, string, error) {
	span := d.nodeSpan(mapping)
	if !span.valid(len(d.source)) {
		return byteSpan{}, "", errors.New("unable to locate flow mapping")
	}
	line := d.positionAt(span.end).Line
	lineStart, ok := d.offsetAt(line, 1)
	if !ok {
		return byteSpan{}, "", errors.New("unable to locate flow mapping line")
	}
	lineEnd := d.lineEnd(lineStart, false)
	if lineEnd > span.end && d.source[lineEnd-1] == '\r' {
		lineEnd--
	}
	if d.inlineCommentColumn(line, span.end) > 0 {
		return byteSpan{}, "", nil
	}
	if lineEnd < span.end || !horizontalWhitespace(d.source[span.end:lineEnd]) {
		return byteSpan{}, "", errors.New("flow mapping is not the final value on its line")
	}
	prefix := "# "
	if lineEnd == span.end {
		prefix = " # "
	}
	return byteSpan{start: lineEnd, end: lineEnd}, prefix + comment, nil
}

type blockEntryStyle struct {
	beforeColon   string
	afterColon    string
	colonColumn   int
	commentColumn int
}

func (e *Editor) blockInsertion(parent Path, parentRef *nodeRef, after string, hasAfter bool, key, value, inlineComment string) (byteSpan, string, error) {
	indent := 0
	insertAt := 0
	prefixNewline := false
	var reference *nodeRef
	node := parentRef.node
	if node.Kind == yaml.MappingNode {
		if len(node.Content) > 0 {
			indent = max(node.Content[0].Column-1, 0)
			lastKey := node.Content[len(node.Content)-2].Value
			lastRef := e.base.refs[pathKey(parent.ChildKey(lastKey))]
			if lastRef == nil {
				return byteSpan{}, "", errors.New("unable to locate final mapping entry")
			}
			insertAt = lastRef.entrySpan.end
			reference = lastRef
		} else {
			indent = max(node.Column-1, 0)
			span := e.base.nodeSpan(node)
			insertAt = span.end
			prefixNewline = true
		}
	} else if isNullNode(node) {
		if parentRef.key == nil {
			return byteSpan{}, "", errors.New("implicit mapping has no parent key")
		}
		indent = max(parentRef.key.Column+1, 0)
		lineStart, _ := e.base.offsetAt(parentRef.key.Line, 1)
		insertAt = e.base.lineEnd(lineStart, true)
	} else {
		return byteSpan{}, "", errors.New("target is not a mapping")
	}
	if hasAfter {
		anchorPath := parent.ChildKey(after)
		anchor, ok := e.base.refs[pathKey(anchorPath)]
		if !ok || anchor.parent != node {
			return byteSpan{}, "", fmt.Errorf("after key %q: %w", after, ErrPathNotFound)
		}
		insertAt = anchor.entrySpan.end
		reference = anchor
	}
	if insertAt > 0 && insertAt <= len(e.base.source) && e.base.source[insertAt-1] != '\n' {
		prefixNewline = true
	}
	prefix := ""
	if prefixNewline {
		prefix = e.base.newline
	}
	entry := e.base.renderBlockEntry(node, reference, indent, key, value, inlineComment)
	fragment := prefix + entry + e.base.newline
	return byteSpan{start: insertAt, end: insertAt}, fragment, nil
}

func (d *Document) renderBlockEntry(mapping *yaml.Node, reference *nodeRef, indent int, key, value, comment string) string {
	style := d.detectBlockEntryStyle(mapping, reference)
	beforeColon := style.beforeColon
	if style.colonColumn > 0 {
		keyEndColumn := indent + 1 + utf8.RuneCountInString(key)
		beforeColon = strings.Repeat(" ", max(style.colonColumn-keyEndColumn, 1))
	}
	afterColon := style.afterColon
	if value == "" {
		afterColon = ""
	}
	line := strings.Repeat(" ", indent) + key + beforeColon + ":" + afterColon + value
	if comment == "" {
		return line
	}
	nextColumn := utf8.RuneCountInString(line) + 1
	return line + strings.Repeat(" ", max(style.commentColumn-nextColumn, 1)) + "# " + comment
}

func (d *Document) detectBlockEntryStyle(mapping *yaml.Node, reference *nodeRef) blockEntryStyle {
	style := blockEntryStyle{afterColon: " "}
	preferredColon := 0
	if reference != nil && reference.key != nil {
		if _, colon, ok := d.keyColon(reference.key); ok {
			preferredColon = d.positionAt(colon).Column
			before := d.source[reference.keySpan.end:colon]
			if horizontalWhitespace(before) {
				style.beforeColon = string(before)
				if len(before) > 0 && !bytes.ContainsRune(before, '\t') {
					style.colonColumn = preferredColon
				}
			}
			valueSpan := d.nodeSpan(reference.node)
			if reference.node.Line == reference.key.Line && valueSpan.start > colon {
				after := d.source[colon+1 : valueSpan.start]
				if len(after) > 0 && horizontalWhitespace(after) {
					style.afterColon = string(after)
				}
			}
			style.commentColumn = d.inlineCommentColumn(reference.key.Line, colon+1)
		}
	}
	if style.colonColumn == 0 && style.beforeColon == "" {
		if column, ok := d.dominantAlignedColonColumn(mapping, preferredColon); ok {
			style.colonColumn = column
		}
	}
	if style.commentColumn == 0 {
		style.commentColumn = d.nearestInlineCommentColumn(mapping, reference)
	}
	if style.commentColumn == 0 {
		style.commentColumn = d.dominantInlineCommentColumn(mapping)
	}
	return style
}

func (d *Document) mappingColon(keySpan byteSpan, lineEnd int) (int, bool) {
	if !keySpan.valid(len(d.source)) || keySpan.end > lineEnd {
		return 0, false
	}
	cursor := keySpan.end
	for cursor < lineEnd && (d.source[cursor] == ' ' || d.source[cursor] == '\t') {
		cursor++
	}
	return cursor, cursor < lineEnd && d.source[cursor] == ':'
}

func horizontalWhitespace(value []byte) bool {
	return len(bytes.Trim(value, " \t")) == 0
}

func (d *Document) inlineCommentColumn(line, after int) int {
	if line < 1 || line > len(d.lineStarts) {
		return 0
	}
	lineStart := d.lineStarts[line-1]
	lineEnd := d.lineEnd(lineStart, false)
	commentStart := lineEnd
	for _, comment := range d.comments {
		if comment.start >= after && comment.start >= lineStart && comment.start < commentStart {
			commentStart = comment.start
		}
	}
	if commentStart == lineEnd {
		return 0
	}
	return d.positionAt(commentStart).Column
}

func (d *Document) dominantAlignedColonColumn(mapping *yaml.Node, preferred int) (int, bool) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return 0, false
	}
	type alignment struct {
		count  int
		padded bool
	}
	stats := make(map[int]alignment)
	var order []int
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		keySpan, colon, ok := d.keyColon(mapping.Content[i])
		if !ok {
			continue
		}
		column := d.positionAt(colon).Column
		stat := stats[column]
		if stat.count == 0 {
			order = append(order, column)
		}
		stat.count++
		stat.padded = stat.padded || colon > keySpan.end && bytes.IndexByte(d.source[keySpan.end:colon], 9) < 0
		stats[column] = stat
	}
	if stat := stats[preferred]; stat.count >= 2 && stat.padded {
		return preferred, true
	}
	bestColumn, bestCount := 0, 0
	for _, column := range order {
		if stat := stats[column]; stat.count >= 2 && stat.padded && stat.count > bestCount {
			bestColumn, bestCount = column, stat.count
		}
	}
	return bestColumn, bestColumn > 0
}

func (d *Document) keyColon(key *yaml.Node) (byteSpan, int, bool) {
	lineStart, ok := d.offsetAt(key.Line, 1)
	if !ok {
		return byteSpan{}, 0, false
	}
	span := d.scalarSpan(key)
	colon, ok := d.mappingColon(span, d.lineEnd(lineStart, false))
	return span, colon, ok
}

func (d *Document) keyCommentColumn(key *yaml.Node) int {
	_, colon, ok := d.keyColon(key)
	if !ok {
		return 0
	}
	return d.inlineCommentColumn(key.Line, colon+1)
}

func (d *Document) nearestInlineCommentColumn(mapping *yaml.Node, reference *nodeRef) int {
	if mapping == nil || mapping.Kind != yaml.MappingNode || reference == nil || reference.entry < 0 {
		return 0
	}
	count := len(mapping.Content) / 2
	for distance := 1; distance < count; distance++ {
		for _, entry := range []int{reference.entry - distance, reference.entry + distance} {
			if entry < 0 || entry >= count {
				continue
			}
			if column := d.keyCommentColumn(mapping.Content[entry*2]); column > 0 {
				return column
			}
		}
	}
	return 0
}

func (d *Document) dominantInlineCommentColumn(mapping *yaml.Node) int {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return 0
	}
	counts := make(map[int]int)
	bestColumn, bestCount := 0, 0
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		column := d.keyCommentColumn(mapping.Content[i])
		if column == 0 {
			continue
		}
		counts[column]++
		if counts[column] > bestCount {
			bestColumn, bestCount = column, counts[column]
		}
	}
	return bestColumn
}

func renderExistingScalar(node *yaml.Node, value any, flow bool) (string, error) {
	if node == nil {
		return "", ErrProtectedNode
	}
	if text, ok := value.(string); ok {
		return renderStringLike(node, text, flow), nil
	}
	return renderNewValue(value, flow)
}

func renderStringLike(node *yaml.Node, value string, flow bool) string {
	if node.Style&yaml.SingleQuotedStyle != 0 {
		return "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	if node.Style&yaml.DoubleQuotedStyle != 0 {
		return strconv.Quote(value)
	}
	if plainStringSafe(value, flow) {
		return value
	}
	return strconv.Quote(value)
}

func renderKey(value string) string {
	if plainStringSafe(value, false) && !strings.Contains(value, ":") {
		return value
	}
	return strconv.Quote(value)
}

func renderNewValue(value any, flow bool) (string, error) {
	switch typed := value.(type) {
	case nil:
		return "null", nil
	case objectList:
		return string(typed), nil
	case implicitMapping:
		if flow {
			return "{}", nil
		}
		return "", nil
	case string:
		if conservativePlainStringSafe(typed, flow) {
			return typed, nil
		}
		return strconv.Quote(typed), nil
	case bool:
		return strconv.FormatBool(typed), nil
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprint(typed), nil
	case []string:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			rendered, _ := renderNewValue(item, true)
			parts = append(parts, rendered)
		}
		return "[ " + strings.Join(parts, ", ") + " ]", nil
	default:
		return "", fmt.Errorf("unsupported inserted value type %T", value)
	}
}

func conservativePlainStringSafe(value string, flow bool) bool {
	if !plainStringSafe(value, flow) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(value)
	if unicode.IsDigit(first) || first == '+' || first == '.' {
		return false
	}
	return !strings.ContainsAny(value, ":,#[]{}&*!|>'\"%@`")
}

func plainStringSafe(value string, flow bool) bool {
	if value == "" || strings.TrimSpace(value) != value {
		return false
	}
	first, _ := utf8.DecodeRuneInString(value)
	if strings.ContainsRune("-?:,[]{}#&*!|>'\"%@`", first) {
		return false
	}
	if IsAmbiguousPlainString(value) {
		return false
	}
	if _, err := strconv.ParseInt(value, 0, 64); err == nil {
		return false
	}
	if _, err := strconv.ParseFloat(value, 64); err == nil {
		return false
	}
	for i, r := range value {
		if unicode.IsControl(r) || r == '\n' || r == '\r' {
			return false
		}
		if r == '#' && i > 0 {
			previous := value[i-1]
			if previous == ' ' || previous == '\t' {
				return false
			}
		}
	}
	if strings.Contains(value, ": ") || strings.HasSuffix(value, ":") {
		return false
	}
	if flow && strings.ContainsAny(value, ",[]{}") {
		return false
	}
	return true
}
