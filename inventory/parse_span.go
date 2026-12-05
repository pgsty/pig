package inventory

import (
	"bytes"
	"errors"
	"go.yaml.in/yaml/v4"
	"sort"
	"strings"
	"unicode/utf8"
)

type byteSpan struct {
	start int
	end   int
}

func (s byteSpan) valid(limit int) bool {
	return s.start >= 0 && s.end >= s.start && s.end <= limit
}

func buildLineStarts(source []byte) []int {
	starts := []int{0}
	for i, b := range source {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func detectNewline(source []byte) string {
	if bytes.Contains(source, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// offsetAt computes byte offsets from the parser's one-based rune column.
func (d *Document) offsetAt(line, column int) (int, bool) {
	if d == nil || line < 1 || line > len(d.lineStarts) || column < 1 {
		return 0, false
	}
	start := d.lineStarts[line-1]
	end := len(d.source)
	if line < len(d.lineStarts) {
		end = d.lineStarts[line] - 1
		if end > start && d.source[end-1] == '\r' {
			end--
		}
	}
	offset := start
	for col := 1; col < column; col++ {
		if offset >= end {
			return 0, false
		}
		_, size := utf8.DecodeRune(d.source[offset:end])
		if size <= 0 {
			return 0, false
		}
		offset += size
	}
	return offset, true
}

func (d *Document) positionAt(offset int) Position {
	if offset < 0 {
		offset = 0
	}
	if offset > len(d.source) {
		offset = len(d.source)
	}
	lineIndex := sort.Search(len(d.lineStarts), func(i int) bool { return d.lineStarts[i] > offset }) - 1
	if lineIndex < 0 {
		lineIndex = 0
	}
	lineStart := d.lineStarts[lineIndex]
	column := utf8.RuneCount(d.source[lineStart:offset]) + 1
	return Position{Line: lineIndex + 1, Column: column, Offset: offset}
}

func (d *Document) sourceRange(span byteSpan) SourceRange {
	return SourceRange{Start: d.positionAt(span.start), End: d.positionAt(span.end)}
}

// indexComments locates every YAML comment span in d.source without a second
// YAML lexer. Quoted scalars and block-scalar body lines are excluded using the
// parsed yaml.Node AST; everywhere else, YAML 1.2 grammar dictates that '#'
// starts a comment if and only if it is at line start or preceded by space/tab.
func (d *Document) indexComments() error {
	var excluded []byteSpan
	if err := d.collectNonCommentSpans(d.root, nil, &excluded); err != nil {
		return err
	}
	sort.Slice(excluded, func(i, j int) bool {
		if excluded[i].start != excluded[j].start {
			return excluded[i].start < excluded[j].start
		}
		return excluded[i].end < excluded[j].end
	})

	exIdx := 0
	for lineIdx := 0; lineIdx < len(d.lineStarts); lineIdx++ {
		lineStart := d.lineStarts[lineIdx]
		lineEnd := d.lineEnd(lineStart, false)
		if lineEnd > lineStart && d.source[lineEnd-1] == '\r' {
			lineEnd--
		}
		for i := lineStart; i < lineEnd; i++ {
			for exIdx < len(excluded) && excluded[exIdx].end <= i {
				exIdx++
			}
			if exIdx < len(excluded) && i >= excluded[exIdx].start && i < excluded[exIdx].end {
				i = excluded[exIdx].end - 1
				continue
			}
			if d.source[i] == '#' && (i == lineStart || d.source[i-1] == ' ' || d.source[i-1] == '\t') {
				d.comments = append(d.comments, byteSpan{start: i, end: lineEnd})
				break
			}
		}
	}
	return d.normalizeCommentSpans()
}

func (d *Document) collectNonCommentSpans(node, parent *yaml.Node, out *[]byteSpan) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode {
		if node.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
			return nil
		}
		start, ok := d.indicatorOffset(node, '\'', '"', '|', '>')
		if !ok {
			return errors.New("cannot locate styled scalar in YAML source")
		}
		var end int
		excludeFrom := start
		if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			end = d.blockScalarEnd(start, d.collectionIndent(parent))
			excludeFrom = d.lineEnd(start, true) // comments on the header are editable
		} else {
			end = d.scanScalarEnd(start, d.scalarFlow[node])
		}
		d.styled[node] = byteSpan{start: excludeFrom, end: end}
		if excludeFrom < end {
			*out = append(*out, d.styled[node])
		}
	}
	for _, child := range node.Content {
		if err := d.collectNonCommentSpans(child, node, out); err != nil {
			return err
		}
	}
	return nil
}

func (d *Document) collectionIndent(node *yaml.Node) int {
	if node == nil {
		return -1
	}
	if node.Anchor != "" || node.Style&yaml.TaggedStyle != 0 {
		if node.Kind == yaml.SequenceNode {
			if dash, ok := d.indicatorOffset(node, '-'); ok {
				return d.positionAt(dash).Column - 1
			}
		} else if len(node.Content) > 0 {
			return node.Content[0].Column - 1
		}
	}
	return node.Column - 1
}

func (d *Document) indicatorOffset(node *yaml.Node, indicators ...byte) (int, bool) {
	start, ok := d.offsetAt(node.Line, node.Column)
	if !ok || start >= len(d.source) {
		return 0, false
	}
	// If yaml.Node positioned on a preceding anchor/tag property, advance past
	// property tokens and whitespace until reaching the scalar indicator.
	for i := d.skipYAMLSpace(start); i < len(d.source); i = d.skipYAMLSpace(i) {
		b := d.source[i]
		if bytes.IndexByte(indicators, b) >= 0 {
			return i, true
		}
		if b == '&' || b == '!' {
			for i < len(d.source) && d.source[i] != ' ' && d.source[i] != '\t' && d.source[i] != '\r' && d.source[i] != '\n' {
				i++
			}
			continue
		}
		break
	}
	return 0, false
}

func (d *Document) normalizeCommentSpans() error {
	sort.Slice(d.comments, func(i, j int) bool { return d.comments[i].start < d.comments[j].start })
	unique := d.comments[:0]
	for _, comment := range d.comments {
		if !comment.valid(len(d.source)) || comment.start >= comment.end || d.source[comment.start] != '#' {
			return errors.New("invalid comment source span")
		}
		if len(unique) > 0 {
			previous := unique[len(unique)-1]
			if comment.start < previous.end {
				if comment == previous {
					continue
				}
				return errors.New("overlapping comment source spans")
			}
		}
		unique = append(unique, comment)
	}
	d.comments = unique
	return nil
}

func (d *Document) nodeSpan(node *yaml.Node) byteSpan {
	if node == nil {
		return byteSpan{}
	}
	if node.Kind == yaml.AliasNode && node.Alias != nil {
		start, _ := d.offsetAt(node.Line, node.Column)
		return byteSpan{start: start, end: d.scanPlainEnd(start, d.scalarFlow[node])}
	}
	if node.Kind == yaml.ScalarNode {
		return d.scalarSpan(node)
	}
	start, ok := d.offsetAt(node.Line, node.Column)
	if !ok {
		start = len(d.source)
	}
	if node.Style&yaml.FlowStyle != 0 {
		if end, ok := d.flowEnd(node); ok {
			return byteSpan{start: start, end: end}
		}
	}
	end := start
	for _, child := range node.Content {
		span := d.nodeSpan(child)
		if span.end > end {
			end = span.end
		}
	}
	return byteSpan{start: start, end: end}
}

func (d *Document) scalarSpan(node *yaml.Node) byteSpan {
	start, ok := d.offsetAt(node.Line, node.Column)
	if !ok {
		return byteSpan{}
	}
	if node.Value == "" && node.Style == 0 && (node.Tag == "!!null" || node.Tag == "") {
		return byteSpan{start: start, end: start}
	}
	if content, ok := d.styled[node]; ok {
		return byteSpan{start: start, end: content.end}
	}
	end := d.scanScalarEnd(start, d.scalarFlow[node])
	if node.Style == 0 && node.Anchor == "" && end > start && len(node.Value) > end-start {
		if remaining, ok := strings.CutPrefix(node.Value, string(d.source[start:end])); ok {
			end = d.plainContinuationEnd(end, remaining, d.scalarFlow[node])
		}
	}
	return byteSpan{start: start, end: end}
}

// Match physical continuation lines against the parser's folded scalar value.
// A single line break folds to a space; further blank lines preserve newlines.
func (d *Document) plainContinuationEnd(end int, remaining string, flow bool) int {
	for remaining != "" {
		next := end
		for next < len(d.source) && strings.IndexByte(" \t\r\n", d.source[next]) >= 0 {
			next++
		}
		breaks := bytes.Count(d.source[end:next], []byte{'\n'})
		if breaks == 0 || next == len(d.source) {
			break
		}
		separator := " "
		if breaks > 1 {
			separator = strings.Repeat("\n", breaks-1)
		}
		lineEnd := d.scanPlainEnd(next, flow)
		rest, ok := strings.CutPrefix(remaining, separator)
		if !ok || lineEnd == next {
			break
		}
		remaining, ok = strings.CutPrefix(rest, string(d.source[next:lineEnd]))
		if !ok {
			break
		}
		end = lineEnd
	}
	return end
}

func (d *Document) scanScalarEnd(start int, flow bool) int {
	if start >= len(d.source) {
		return start
	}
	quote := d.source[start]
	if quote != '\'' && quote != '"' {
		return d.scanPlainEnd(start, flow)
	}
	escaped := false
	for i := start + 1; i < len(d.source); i++ {
		if quote == '"' && (escaped || d.source[i] == '\\') {
			escaped = !escaped
			continue
		}
		if d.source[i] == quote {
			if quote == '\'' && i+1 < len(d.source) && d.source[i+1] == quote {
				i++
				continue
			}
			return i + 1
		}
	}
	return d.scanPlainEnd(start, flow)
}

func (d *Document) scanPlainEnd(start int, flow bool) int {
	end := start
	for end < len(d.source) {
		b := d.source[end]
		if b == '\n' || b == '\r' || (flow && (b == ',' || b == ']' || b == '}')) {
			break
		}
		if b == '#' && (end == start || d.source[end-1] == ' ' || d.source[end-1] == '\t') {
			break
		}
		if b == ':' && end+1 < len(d.source) && isYAMLSeparator(d.source[end+1]) {
			break
		}
		end++
	}
	for end > start && (d.source[end-1] == ' ' || d.source[end-1] == '\t') {
		end--
	}
	return end
}

func (d *Document) validateScalarSpan(node, parent *yaml.Node, span byteSpan) error {
	if node == nil || node.Kind != yaml.ScalarNode || node.Anchor != "" || node.Style&yaml.TaggedStyle != 0 {
		return nil
	}
	if !span.valid(len(d.source)) {
		return errors.New("scalar source span is invalid")
	}
	raw := d.source[span.start:span.end]
	if node.Value == "" && len(raw) == 0 {
		return nil
	}
	if node.Style == 0 && !bytes.ContainsAny(raw, "\r\n") {
		if string(raw) != node.Value {
			return errors.New("plain scalar source span does not match its semantic value")
		}
		return nil
	}
	if node.Style == 0 || node.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 && parseBlockScalarHeaderIndent(raw) > 0 && parent != nil {
			// Explicit indentation is relative to the owning collection. Reparse
			// with a key at that column to preserve the original interpretation.
			prefix := append(bytes.Repeat([]byte(" "), d.collectionIndent(parent)), "v: "...)
			var value map[string]string
			if err := yaml.Unmarshal(append(prefix, raw...), &value); err != nil || value["v"] != node.Value {
				return errors.New("styled scalar source span does not match its semantic value")
			}
			return nil
		}
		var decoded string
		if err := yaml.Unmarshal(raw, &decoded); err != nil || decoded != node.Value {
			return errors.New("styled scalar source span does not match its semantic value")
		}
	}
	return nil
}

func isYAMLSeparator(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == ',' || b == ']' || b == '}' || b == '{' || b == '['
}

func parseBlockScalarHeaderIndent(header []byte) int {
	for i := 1; i < len(header); i++ {
		b := header[i]
		if b == '+' || b == '-' {
			continue
		}
		if b >= '1' && b <= '9' {
			return int(b - '0')
		}
		break
	}
	return 0
}

func (d *Document) blockScalarEnd(start, parentIndent int) int {
	// start points at the indicator, which can be several lines after a property.
	headerEnd := d.lineEnd(start, false)
	explicit := parseBlockScalarHeaderIndent(d.source[start:headerEnd])
	autoIndent := explicit == 0
	minIndent := max(parentIndent+1, 1)
	if !autoIndent {
		minIndent = max(parentIndent, 0) + explicit
	}
	last := d.lineEnd(start, true)
	for last < len(d.source) {
		next := d.lineEnd(last, true)
		line := bytes.TrimRight(d.source[last:next], "\r\n")
		body := bytes.TrimLeft(line, " ")
		indent := len(line) - len(body)
		if autoIndent {
			minIndent = max(minIndent, indent)
			autoIndent = len(body) == 0
		}
		if len(body) > 0 && indent < minIndent {
			break
		}
		last = next
	}
	return last
}

func (d *Document) lineEnd(start int, includeNewline bool) int {
	if start < 0 {
		start = 0
	}
	if start > len(d.source) {
		return len(d.source)
	}
	if idx := bytes.IndexByte(d.source[start:], '\n'); idx >= 0 {
		end := start + idx
		if includeNewline {
			end++
		}
		return end
	}
	return len(d.source)
}

func (d *Document) flowEnd(node *yaml.Node) (int, bool) {
	open, close := byte('{'), byte('}')
	if node.Kind == yaml.SequenceNode {
		open, close = '[', ']'
	}
	start, ok := d.indicatorOffset(node, open)
	if !ok {
		return 0, false
	}
	end := start + 1
	if n := len(node.Content); n > 0 {
		end = d.nodeSpan(node.Content[n-1]).end
	}
	end = d.skipYAMLSpace(end)
	if end < len(d.source) && d.source[end] == ',' {
		end = d.skipYAMLSpace(end + 1)
	}
	return end + 1, end < len(d.source) && d.source[end] == close
}

// Skip whitespace and comments between parsed YAML tokens.
func (d *Document) skipYAMLSpace(offset int) int {
	for offset < len(d.source) {
		switch d.source[offset] {
		case ' ', '\t', '\r', '\n':
			offset++
		case '#':
			offset = d.lineEnd(offset, true)
		default:
			return offset
		}
	}
	return offset
}

func (d *Document) flowEntrySpan(mapping *yaml.Node, entry int) byteSpan {
	count := len(mapping.Content) / 2
	keyNode := mapping.Content[entry*2]
	valueNode := mapping.Content[entry*2+1]
	keyStart := d.scalarSpan(keyNode).start
	valueEnd := d.nodeSpan(valueNode).end
	if entry+1 < count {
		nextStart := d.scalarSpan(mapping.Content[(entry+1)*2]).start
		return byteSpan{start: keyStart, end: nextStart}
	}
	if entry > 0 {
		prevEnd := d.nodeSpan(mapping.Content[(entry-1)*2+1]).end
		if comma := bytes.IndexByte(d.source[prevEnd:keyStart], ','); comma >= 0 {
			return byteSpan{start: prevEnd + comma, end: valueEnd}
		}
	}
	return byteSpan{start: keyStart, end: valueEnd}
}
