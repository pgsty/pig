package inventory

import (
	"bytes"
	"errors"
	"fmt"
	"go.yaml.in/yaml/v4"
	"slices"
	"sort"
	"strconv"
	"strings"
)

var (
	// ErrPathNotFound indicates that an edit target is not active in the source.
	ErrPathNotFound = errors.New("inventory path not found")
	// ErrEditConflict indicates overlapping source patches in one transaction.
	ErrEditConflict = errors.New("inventory edit conflict")
	// ErrProtectedNode indicates a v1-unsupported direct edit of a tagged,
	// anchored, aliased, or block-scalar node.
	ErrProtectedNode = errors.New("inventory node cannot be directly edited losslessly")
)

// Change contains identifiers and source paths only; old/new values are never
// retained, so ChangeSet is safe for password-bearing configure operations.
type Change struct {
	Operation  string `json:"operation" yaml:"operation"`
	Path       Path   `json:"path,omitempty" yaml:"path,omitempty"`
	Identifier string `json:"identifier,omitempty" yaml:"identifier,omitempty"`
	Count      int    `json:"count,omitempty" yaml:"count,omitempty"`
}

// ChangeSet summarizes a committed transaction without source values.
type ChangeSet struct {
	Changes []Change `json:"changes,omitempty" yaml:"changes,omitempty"`
}

// EditResult reports what a targeted source operation observed and changed.
// Paths are populated after a continuous Mutation reparses the candidate.
type EditResult struct {
	Matched int    `json:"matched" yaml:"matched"`
	Changed int    `json:"changed" yaml:"changed"`
	Paths   []Path `json:"paths,omitempty" yaml:"paths,omitempty"`
}

// ValidationError reports diagnostics from a candidate that was never made
// visible as a committed Document.
type ValidationError struct {
	Diagnostics []Diagnostic
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Diagnostics) == 0 {
		return "inventory validation failed"
	}
	first := e.Diagnostics[0]
	for _, diagnostic := range e.Diagnostics {
		if diagnostic.Severity == SeverityError {
			first = diagnostic
			break
		}
	}
	return fmt.Sprintf("inventory validation failed: %s at %s: %s", first.Code, first.Path.String(), first.Message)
}

type sourcePatch struct {
	span        byteSpan
	replacement []byte
	order       int
}

// Editor stages a transaction against one immutable Document.
type Editor struct {
	base    *Document
	patches []sourcePatch
	changes []Change
	failed  error
}

// Edit starts a transaction. The source Document remains immutable.
func (d *Document) Edit() *Editor { return &Editor{base: d} }

// Set replaces only the target scalar lexeme. Whitespace, comments, padding,
// and all surrounding bytes remain untouched.
func (e *Editor) Set(path Path, value any) (err error) {
	defer e.captureFailure(&err)
	ref, err := e.reference(path)
	if err != nil {
		return err
	}
	if err := editableScalar(ref.node); err != nil {
		return fmt.Errorf("set %s: %w", path.String(), err)
	}
	replacement, err := renderExistingScalar(ref.node, value, ref.parent != nil && ref.parent.Style&yaml.FlowStyle != 0)
	if err != nil {
		return fmt.Errorf("set %s: %w", path.String(), err)
	}
	if err := e.stageChange("set", path, ref.valueSpan, []byte(replacement), finalIdentifier(path)); err != nil {
		return fmt.Errorf("set %s: %w", path.String(), err)
	}
	return nil
}

// Upsert sets an existing mapping entry or inserts it beneath its parent.
func (e *Editor) Upsert(path Path, value any, options ...InsertOption) (err error) {
	defer e.captureFailure(&err)
	if e == nil || e.base == nil {
		return errors.New("inventory editor is nil")
	}
	if _, ok := e.base.refs[pathKey(path)]; ok {
		return e.Set(path, value)
	}
	parent, ok := path.Parent()
	if !ok {
		return fmt.Errorf("upsert %s: %w", path.String(), ErrPathNotFound)
	}
	last, ok := path.Last()
	if !ok || last.Kind != KeySegment {
		return fmt.Errorf("upsert %s: final segment must be a mapping key", path.String())
	}
	return e.Insert(parent, last.Key, value, options...)
}

type insertOptions struct {
	after         string
	hasAfter      bool
	inlineComment string
}

// InsertOption customizes a mapping insertion.
type InsertOption func(*insertOptions)

// AfterKey inserts immediately after an existing sibling when possible.
func AfterKey(key string) InsertOption {
	return func(options *insertOptions) {
		options.after = key
		options.hasAfter = true
	}
}

// WithInlineComment appends one inline comment to a newly inserted entry.
// Existing entries and their comments are never rewritten by this option.
func WithInlineComment(comment string) InsertOption {
	return func(options *insertOptions) {
		options.inlineComment = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(comment), "#"))
	}
}

// Insert adds a new mapping entry while inheriting local flow/block style,
// indentation, colon padding, inline-comment alignment, newline form, and
// delimiter spacing.
func (e *Editor) Insert(parent Path, key string, value any, options ...InsertOption) (err error) {
	defer e.captureFailure(&err)
	if e == nil || e.base == nil {
		return errors.New("inventory editor is nil")
	}
	childPath := parent.ChildKey(key)
	if _, exists := e.base.refs[pathKey(childPath)]; exists {
		return fmt.Errorf("insert %s: key already exists", childPath.String())
	}
	parentRef, ok := e.base.refs[pathKey(parent)]
	if !ok {
		return fmt.Errorf("insert %s: %w", parent.String(), ErrPathNotFound)
	}
	if err := editableContainer(parentRef.node); err != nil {
		return fmt.Errorf("insert %s: %w", childPath.String(), err)
	}
	config := insertOptions{}
	for _, option := range options {
		if option != nil {
			option(&config)
		}
	}
	if strings.TrimSpace(key) == "" {
		return errors.New("insert key must not be empty")
	}
	if strings.ContainsAny(config.inlineComment, "\r\n") {
		return fmt.Errorf("insert %s: inline comment must contain exactly one line", childPath.String())
	}
	keyText := renderKey(key)
	valueText, err := renderNewValue(value, parentRef.node.Style&yaml.FlowStyle != 0)
	if err != nil {
		return fmt.Errorf("insert %s: %w", childPath.String(), err)
	}
	var span byteSpan
	var fragment string
	var commentSpan byteSpan
	var commentFragment string
	if parentRef.node.Kind == yaml.MappingNode && parentRef.node.Style&yaml.FlowStyle != 0 {
		span, fragment, err = e.flowInsertion(parent, parentRef, config.after, config.hasAfter, keyText+": "+valueText)
		if err == nil && config.inlineComment != "" {
			commentSpan, commentFragment, err = e.base.flowCommentInsertion(parentRef.node, config.inlineComment)
		}
	} else {
		span, fragment, err = e.blockInsertion(parent, parentRef, config.after, config.hasAfter, keyText, valueText, config.inlineComment)
	}
	if err != nil {
		return fmt.Errorf("insert %s: %w", childPath.String(), err)
	}
	if err := e.stageChange("insert", childPath, span, []byte(fragment), key); err != nil {
		return fmt.Errorf("insert %s: %w", childPath.String(), err)
	}
	if commentFragment != "" {
		if _, err := e.stage(commentSpan, []byte(commentFragment)); err != nil {
			return fmt.Errorf("insert %s comment: %w", childPath.String(), err)
		}
	}
	return nil
}

// Delete removes one active mapping entry. Its inline comment is part of the
// entry span; independent comment lines are intentionally left in place.
func (e *Editor) Delete(path Path) (err error) {
	defer e.captureFailure(&err)
	ref, err := e.reference(path)
	if err != nil {
		return err
	}
	if ref.key == nil || ref.parent == nil || ref.parent.Kind != yaml.MappingNode {
		return fmt.Errorf("delete %s: target is not a mapping entry", path.String())
	}
	if err := editableContainer(ref.node); err != nil {
		return fmt.Errorf("delete %s: %w", path.String(), err)
	}
	if ref.parent.Style&yaml.FlowStyle == 0 && ref.entry == 0 && bytes.HasPrefix(bytes.TrimSpace(e.base.source[ref.entrySpan.start:ref.keySpan.start]), []byte("-")) {
		// The line also introduces the list item. Dropping it would merge its
		// remaining keys into the previous item or change the collection type.
		return fmt.Errorf("delete %s: compact mapping shares its first line with its parent: %w", path.String(), ErrProtectedNode)
	}
	if err := e.stageChange("delete", path, ref.entrySpan, nil, finalIdentifier(path)); err != nil {
		return fmt.Errorf("delete %s: %w", path.String(), err)
	}
	return nil
}

// RenameKey replaces only the mapping-key lexeme.
func (e *Editor) RenameKey(path Path, newName string) (err error) {
	defer e.captureFailure(&err)
	if strings.TrimSpace(newName) == "" {
		return errors.New("new key name must not be empty")
	}
	ref, err := e.reference(path)
	if err != nil {
		return err
	}
	if ref.key == nil {
		return fmt.Errorf("rename %s: target has no mapping key", path.String())
	}
	if err := editableScalar(ref.key); err != nil {
		return fmt.Errorf("rename %s: %w", path.String(), err)
	}
	replacement := renderStringLike(ref.key, newName, ref.parent != nil && ref.parent.Style&yaml.FlowStyle != 0)
	if err := e.stageChange("rename-key", path, ref.keySpan, []byte(replacement), newName); err != nil {
		return fmt.Errorf("rename %s: %w", path.String(), err)
	}
	return nil
}

// LiteralTarget selects the lexical regions searched by ReplaceAll.
type LiteralTarget uint8

const (
	LiteralScalars LiteralTarget = 1 << iota
	LiteralKeys
	LiteralComments
	LiteralAll = LiteralScalars | LiteralKeys | LiteralComments
)

type replaceOptions struct {
	targets    LiteralTarget
	identifier string
	excluded   []Path
}

// ReplaceOption customizes exact token-local literal replacement.
type ReplaceOption func(*replaceOptions)

// WithLiteralTargets restricts replacement to active scalar values, active
// keys, comments, or any combination of those regions.
func WithLiteralTargets(targets LiteralTarget) ReplaceOption {
	return func(options *replaceOptions) { options.targets = targets }
}

// WithoutLiteralPaths skips tokens within the specified YAML values.
func WithoutLiteralPaths(paths ...Path) ReplaceOption {
	return func(options *replaceOptions) { options.excluded = paths }
}

// WithIdentifier overrides the non-sensitive ChangeSet label.
func WithIdentifier(identifier string) ReplaceOption {
	return func(options *replaceOptions) { options.identifier = identifier }
}

// ReplaceAll performs exact replacement only inside selected YAML token
// regions. It never scans arbitrary whitespace or document delimiters.
func (e *Editor) ReplaceAll(old, replacement string, options ...ReplaceOption) (count int, err error) {
	defer e.captureFailure(&err)
	if e == nil || e.base == nil {
		return 0, errors.New("inventory editor is nil")
	}
	if old == "" {
		return 0, errors.New("replacement literal must not be empty")
	}
	if old == replacement {
		return 0, nil
	}
	config := replaceOptions{targets: LiteralAll, identifier: "literal"}
	for _, option := range options {
		if option != nil {
			option(&config)
		}
	}
	if config.targets == 0 {
		return 0, nil
	}
	var excluded []byteSpan
	for _, path := range config.excluded {
		ref, err := e.reference(path)
		if err != nil {
			return 0, err
		}
		excluded = append(excluded, ref.valueSpan)
	}
	skip := func(span byteSpan) bool {
		return slices.ContainsFunc(excluded, func(value byteSpan) bool {
			return value.start <= span.start && span.end <= value.end
		})
	}
	if protectedPath, protected := e.base.protectedLiteralOccurrence([]byte(old), config.targets, skip); protected {
		return 0, fmt.Errorf("replace literal %q at %s: %w", config.identifier, protectedPath.String(), ErrProtectedNode)
	}
	containers := e.base.literalContainers(config.targets)
	var occurrences []byteSpan
	needle := []byte(old)
	for _, container := range containers {
		if !container.valid(len(e.base.source)) || container.end <= container.start || skip(container) {
			continue
		}
		search := e.base.source[container.start:container.end]
		for offset := 0; offset <= len(search)-len(needle); {
			index := bytes.Index(search[offset:], needle)
			if index < 0 {
				break
			}
			start := container.start + offset + index
			item := byteSpan{start: start, end: start + len(needle)}
			occurrences = append(occurrences, item)
			offset += index + len(needle)
		}
	}
	sort.Slice(occurrences, func(i, j int) bool { return occurrences[i].start < occurrences[j].start })
	for _, item := range occurrences {
		if _, err := e.stage(item, []byte(replacement)); err != nil {
			return 0, fmt.Errorf("replace literal %q: %w", config.identifier, err)
		}
	}
	if len(occurrences) > 0 {
		e.changes = append(e.changes, Change{Operation: "replace-literal", Identifier: config.identifier, Count: len(occurrences)})
	}
	return len(occurrences), nil
}

func (d *Document) protectedLiteralOccurrence(needle []byte, targets LiteralTarget, skip func(byteSpan) bool) (Path, bool) {
	contains := func(node *yaml.Node, span byteSpan) bool {
		span = d.literalSpan(node, span)
		return span.valid(len(d.source)) && !skip(span) && bytes.Contains(d.source[span.start:span.end], needle)
	}
	for _, ref := range d.refs {
		if ref == nil {
			continue
		}
		if targets&LiteralKeys != 0 && ref.key != nil && !isEditableLiteralNode(ref.key) && contains(ref.key, ref.keySpan) {
			return ref.path, true
		}
		if targets&LiteralScalars != 0 && ref.node != nil && (ref.node.Kind == yaml.ScalarNode || ref.node.Kind == yaml.AliasNode) && !isEditableLiteralNode(ref.node) && contains(ref.node, ref.valueSpan) {
			return ref.path, true
		}
	}
	return nil, false
}

// Property and block-header comments have their own editable spans, even when
// the scalar's complete source range encloses them.
func (d *Document) literalSpan(node *yaml.Node, full byteSpan) byteSpan {
	if content, ok := d.styled[node]; ok {
		return content
	}
	return full
}

func (d *Document) literalContainers(targets LiteralTarget) []byteSpan {
	containers := make([]byteSpan, 0, len(d.refs))
	appendSpan := func(span byteSpan) {
		if span.valid(len(d.source)) {
			containers = append(containers, span)
		}
	}
	for _, ref := range d.refs {
		if ref == nil {
			continue
		}
		if targets&LiteralKeys != 0 && ref.key != nil && isEditableLiteralNode(ref.key) {
			appendSpan(d.literalSpan(ref.key, ref.keySpan))
		}
		if targets&LiteralScalars != 0 && ref.node != nil && (ref.node.Kind == yaml.ScalarNode || ref.node.Kind == yaml.AliasNode) && isEditableLiteralNode(ref.node) {
			appendSpan(d.literalSpan(ref.node, ref.valueSpan))
		}
	}
	if targets&LiteralComments != 0 {
		for _, comment := range d.comments {
			appendSpan(comment)
		}
	}
	return containers
}

// UncommentKey activates exact commented mapping keys with this name. Only
// the comment marker and its separator spaces are removed.
func (e *Editor) UncommentKey(key string) (result EditResult, err error) {
	defer e.captureFailure(&err)
	if e == nil || e.base == nil {
		return result, errors.New("inventory editor is nil")
	}
	if strings.TrimSpace(key) == "" {
		return result, errors.New("commented key must not be empty")
	}
	for _, marker := range e.base.commentedKeyMarkers(key) {
		result.Matched++
		changed, stageErr := e.stage(marker, nil)
		if stageErr != nil {
			return result, fmt.Errorf("uncomment key %q: %w", key, stageErr)
		}
		if changed {
			result.Changed++
		}
	}
	if result.Changed > 0 {
		e.changes = append(e.changes, Change{Operation: "uncomment-key", Identifier: key, Count: result.Changed})
	}
	return result, nil
}

// CommentedKeyCount reports exact, inactive mapping-like key comments.
func (d *Document) CommentedKeyCount(key string) int {
	if d == nil || strings.TrimSpace(key) == "" {
		return 0
	}
	return len(d.commentedKeyMarkers(key))
}

func (d *Document) commentedKeyMarkers(key string) []byteSpan {
	markers := make([]byteSpan, 0)
	for _, comment := range d.comments {
		position := d.positionAt(comment.start)
		lineStart := d.lineStarts[position.Line-1]
		if !horizontalWhitespace(d.source[lineStart:comment.start]) {
			continue
		}
		cursor := comment.start + 1
		for cursor < comment.end && (d.source[cursor] == ' ' || d.source[cursor] == '\t') {
			cursor++
		}
		if cursor+len(key) > comment.end || string(d.source[cursor:cursor+len(key)]) != key {
			continue
		}
		after := cursor + len(key)
		for after < comment.end && (d.source[after] == ' ' || d.source[after] == '\t') {
			after++
		}
		if after >= comment.end || d.source[after] != ':' {
			continue
		}
		markers = append(markers, byteSpan{start: comment.start, end: cursor})
	}
	return markers
}

// Commit applies all non-overlapping patches in descending byte order,
// reparses the complete candidate, and runs YAML plus Ansible structural rules.
// Any error leaves the base Document untouched.
func (e *Editor) Commit() (*Document, ChangeSet, error) {
	return e.commit(true)
}

// CommitCandidate applies and reparses staged patches without enforcing the
// default semantic rule set. It exists for targeted-repair workflows that
// compare original and candidate diagnostics before any write. The base
// Document remains immutable and no bytes are persisted by this method.
func (e *Editor) CommitCandidate() (*Document, ChangeSet, error) {
	return e.commit(false)
}

func (e *Editor) commit(validate bool) (*Document, ChangeSet, error) {
	if e == nil || e.base == nil {
		return nil, ChangeSet{}, errors.New("inventory editor is nil")
	}
	if e.failed != nil {
		return nil, ChangeSet{}, fmt.Errorf("inventory transaction aborted: %w", e.failed)
	}
	patches := slices.Clone(e.patches)
	sort.SliceStable(patches, func(i, j int) bool {
		if patches[i].span.start != patches[j].span.start {
			return patches[i].span.start > patches[j].span.start
		}
		iReplaces := patches[i].span.end > patches[i].span.start
		jReplaces := patches[j].span.end > patches[j].span.start
		if iReplaces != jReplaces {
			return iReplaces
		}
		return patches[i].order > patches[j].order
	})
	candidate := bytes.Clone(e.base.source)
	for _, patch := range patches {
		updated := make([]byte, 0, len(candidate)-(patch.span.end-patch.span.start)+len(patch.replacement))
		updated = append(updated, candidate[:patch.span.start]...)
		updated = append(updated, patch.replacement...)
		updated = append(updated, candidate[patch.span.end:]...)
		candidate = updated
	}
	doc, err := Parse(e.base.name, candidate)
	if err != nil {
		return nil, ChangeSet{}, err
	}
	if validate {
		diagnostics := doc.Validate(YAMLRules, AnsibleRules)
		if HasErrors(diagnostics) {
			return nil, ChangeSet{}, &ValidationError{Diagnostics: diagnostics}
		}
	}
	return doc, ChangeSet{Changes: slices.Clone(e.changes)}, nil
}

func (e *Editor) captureFailure(result *error) {
	if e == nil || result == nil || *result == nil || e.failed != nil {
		return
	}
	e.failed = *result
}

func (e *Editor) reference(path Path) (*nodeRef, error) {
	if e == nil || e.base == nil {
		return nil, errors.New("inventory editor is nil")
	}
	ref, ok := e.base.refs[pathKey(path)]
	if !ok {
		return nil, fmt.Errorf("%s: %w", path.String(), ErrPathNotFound)
	}
	return ref, nil
}

func (e *Editor) stage(span byteSpan, replacement []byte) (bool, error) {
	if !span.valid(len(e.base.source)) {
		return false, fmt.Errorf("invalid source span [%d,%d)", span.start, span.end)
	}
	if span.start != span.end && bytes.Equal(e.base.source[span.start:span.end], replacement) {
		return false, nil
	}
	if span.start == span.end && len(replacement) == 0 {
		return false, nil
	}
	for _, existing := range e.patches {
		if patchesOverlap(existing.span, span) {
			return false, fmt.Errorf("%w: source spans [%d,%d) and [%d,%d) overlap", ErrEditConflict, existing.span.start, existing.span.end, span.start, span.end)
		}
	}
	e.patches = append(e.patches, sourcePatch{span: span, replacement: bytes.Clone(replacement), order: len(e.patches)})
	return true, nil
}

func (e *Editor) stageChange(operation string, path Path, span byteSpan, replacement []byte, identifier string) error {
	changed, err := e.stage(span, replacement)
	if changed {
		e.changes = append(e.changes, Change{Operation: operation, Path: clonePath(path), Identifier: identifier, Count: 1})
	}
	return err
}

func patchesOverlap(a, b byteSpan) bool {
	if a.start == a.end {
		return a.start > b.start && a.start < b.end
	}
	if b.start == b.end {
		return b.start > a.start && b.start < a.end
	}
	return a.start < b.end && b.start < a.end
}

func editableScalar(node *yaml.Node) error {
	if node == nil || node.Kind != yaml.ScalarNode || !isEditableLiteralNode(node) || node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return ErrProtectedNode
	}
	return nil
}

func editableContainer(node *yaml.Node) error {
	if !isEditableLiteralNode(node) {
		return ErrProtectedNode
	}
	return nil
}

func isEditableLiteralNode(node *yaml.Node) bool {
	return node != nil && node.Kind != yaml.AliasNode && node.Anchor == "" && (node.Tag == "" || strings.HasPrefix(node.Tag, "!!"))
}

func finalIdentifier(path Path) string {
	segment, ok := path.Last()
	if !ok {
		return ""
	}
	if segment.Kind == IndexSegment {
		return strconv.Itoa(segment.Index)
	}
	return segment.Key
}
