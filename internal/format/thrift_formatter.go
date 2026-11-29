package format

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/kpumuk/thrift-weaver/internal/lexer"
	"github.com/kpumuk/thrift-weaver/internal/syntax"
)

type formatHints struct {
	topLevelStart    map[uint32]int
	topLevelBreaks   map[uint32]int
	memberStart      map[uint32]struct{}
	wrapListStart    map[uint32]struct{}
	wrapListOpen     map[uint32]struct{}
	wrapListClose    map[uint32]struct{}
	declBlockOpen    map[uint32]declBlockSpec
	declBlockClose   map[uint32]declBlockSpec
	omitSeparatorTok map[uint32]struct{}
	forceCommaTok    map[uint32]struct{}
	insertCommaAfter map[uint32]struct{}
}

func (h formatHints) topLevelBreakCount(tok uint32) int {
	if breaks, ok := h.topLevelBreaks[tok]; ok {
		return breaks
	}
	return 2
}

type declBlockSpec struct {
	CloseToken uint32
	HasMembers bool
}

type tokenWriter struct {
	buf           bytes.Buffer
	newline       string
	indent        string
	maxBlankLines int
	atLineStart   bool
	pendingSpace  bool
	pendingBreaks int
}

func newTokenWriter(newline, indent string, maxBlankLines int) *tokenWriter {
	return &tokenWriter{
		newline:       newline,
		indent:        indent,
		maxBlankLines: maxBlankLines,
		atLineStart:   true,
	}
}

func (w *tokenWriter) requestSpace() {
	if w.atLineStart || w.pendingBreaks > 0 {
		return
	}
	w.pendingSpace = true
}

func (w *tokenWriter) requestBreaks(lines int) {
	if lines <= 0 {
		return
	}
	if lines > w.pendingBreaks {
		w.pendingBreaks = lines
	}
	w.pendingSpace = false
}

func (w *tokenWriter) addBreak() {
	w.pendingBreaks++
	w.pendingSpace = false
}

func (w *tokenWriter) flushBeforeContent(indentLevel int) {
	if w.pendingBreaks > 0 {
		w.buf.WriteString(repeatString(w.newline, w.cappedBreaks()))
		w.atLineStart = true
		w.pendingBreaks = 0
	}
	if w.atLineStart {
		if indentLevel > 0 {
			w.buf.WriteString(repeatString(w.indent, indentLevel))
		}
		w.atLineStart = false
		w.pendingSpace = false
		return
	}
	if w.pendingSpace {
		w.buf.WriteByte(' ')
		w.pendingSpace = false
	}
}

func (w *tokenWriter) writeRaw(indentLevel int, raw []byte) {
	if len(raw) == 0 {
		return
	}
	w.flushBeforeContent(indentLevel)
	w.buf.Write(raw)
	w.pendingSpace = false
	w.atLineStart = endsWithLineBreak(raw)
}

func (w *tokenWriter) emitLeadingTrivia(src []byte, trivia []lexer.Trivia, indentLevel int, preserveNewlines bool) error {
	hasComment := triviaHasComment(trivia)
	for _, tr := range trivia {
		switch tr.Kind {
		case lexer.TriviaWhitespace:
			if hasComment {
				w.requestSpace()
			}
		case lexer.TriviaNewline:
			if hasComment || preserveNewlines {
				w.addBreak()
			}
		case lexer.TriviaLineComment, lexer.TriviaHashComment, lexer.TriviaBlockComment, lexer.TriviaDocComment:
			raw := tr.Bytes(src)
			if raw == nil {
				return fmt.Errorf("invalid trivia span %s", tr.Span)
			}
			w.writeRaw(indentLevel, raw)
		case lexer.TriviaBOM:
			// formatSyntaxTree writes the BOM from the source policy.
		default:
			// Ignore unknown trivia conservatively.
		}
	}
	return nil
}

// emitTopLevelBreaks writes the comments that end the previous declaration's
// line, then requests the breaks that separate it from the next declaration.
// It returns the trivia left to emit before the next declaration.
func (w *tokenWriter) emitTopLevelBreaks(src []byte, trivia []lexer.Trivia, breaks, indentLevel int) ([]lexer.Trivia, error) {
	trailing, leading := splitTrailingComments(trivia)
	if err := w.emitLeadingTrivia(src, trailing, indentLevel, false); err != nil {
		return nil, err
	}
	if triviaHasComment(leading) {
		breaks = max(breaks-leadingNewlinesBeforeFirstComment(leading), 0)
	}
	w.requestBreaks(breaks)
	return leading, nil
}

func (w *tokenWriter) finish() []byte {
	if w.pendingBreaks > 0 {
		w.buf.WriteString(repeatString(w.newline, w.cappedBreaks()))
		w.pendingBreaks = 0
		w.pendingSpace = false
		w.atLineStart = true
	}
	return w.buf.Bytes()
}

func (w *tokenWriter) cappedBreaks() int {
	return min(w.pendingBreaks, max(w.maxBlankLines, 1))
}

func formatSyntaxTree(tree *syntax.Tree, opts Options, policy SourcePolicy) ([]byte, error) {
	if tree == nil {
		return nil, errors.New("nil syntax tree")
	}
	if len(tree.Tokens) == 0 || tree.Root == syntax.NoNode {
		return bytes.Clone(tree.Source), nil
	}

	hints := collectFormatHints(tree, opts)
	w := newTokenWriter(policy.Newline, opts.Indent, opts.MaxBlankLines)
	if policy.HasBOM {
		w.buf.WriteString(utf8BOM)
		w.atLineStart = false
	}

	indentLevel := 0
	var prevKind lexer.TokenKind
	var havePrev bool

	for i := range tree.Tokens {
		idx := uint32(i)
		tok := tree.Tokens[i]
		if tok.Kind == lexer.TokenEOF {
			if err := w.emitLeadingTrivia(tree.Source, tok.Leading, indentLevel, true); err != nil {
				return nil, err
			}
			break
		}
		leadingHasComment := triviaHasComment(tok.Leading)

		if spec, ok := hints.declBlockClose[idx]; ok && spec.HasMembers {
			if indentLevel > 0 {
				indentLevel--
			}
			if !leadingHasComment {
				w.requestBreaks(1)
			}
		}
		if _, ok := hints.wrapListClose[idx]; ok {
			if indentLevel > 0 {
				indentLevel--
			}
			if !leadingHasComment {
				w.requestBreaks(1)
			}
		}
		leading := tok.Leading
		if order, ok := hints.topLevelStart[idx]; ok && order > 0 {
			var err error
			leading, err = w.emitTopLevelBreaks(tree.Source, leading, hints.topLevelBreakCount(idx), indentLevel)
			if err != nil {
				return nil, err
			}
		} else if !leadingHasComment {
			if _, ok := hints.memberStart[idx]; ok {
				w.requestBreaks(1)
			} else if _, ok := hints.wrapListStart[idx]; ok {
				w.requestBreaks(1)
			}
		}

		if err := w.emitLeadingTrivia(tree.Source, leading, indentLevel, false); err != nil {
			return nil, err
		}
		if havePrev && shouldInsertSpace(prevKind, tok.Kind) {
			w.requestSpace()
		}

		if _, omit := hints.omitSeparatorTok[idx]; !omit || !isCommaOrSemiToken(tok.Kind) {
			raw := tok.Bytes(tree.Source)
			if raw == nil {
				return nil, fmt.Errorf("invalid token span %s at index %d", tok.Span, i)
			}
			if _, ok := hints.forceCommaTok[idx]; ok && isCommaOrSemiToken(tok.Kind) {
				raw = []byte(",")
			}
			w.writeRaw(indentLevel, raw)
		}
		insertedComma := false
		if _, ok := hints.insertCommaAfter[idx]; ok {
			w.writeRaw(indentLevel, []byte(","))
			insertedComma = true
		}

		if spec, ok := hints.declBlockOpen[idx]; ok && spec.HasMembers {
			indentLevel++
			if !nextTokenHasLeadingComment(tree.Tokens, i+1) {
				w.requestBreaks(1)
			}
		}
		if _, ok := hints.wrapListOpen[idx]; ok {
			indentLevel++
			if !nextTokenHasLeadingComment(tree.Tokens, i+1) {
				w.requestBreaks(1)
			}
		}

		if insertedComma {
			prevKind = lexer.TokenComma
		} else {
			prevKind = tok.Kind
		}
		havePrev = true
	}

	return bytes.Clone(w.finish()), nil
}

func addCommaTerminatorHint(tree *syntax.Tree, hints *formatHints, parentKind string, member *syntax.Node) {
	if tree == nil || hints == nil || member == nil {
		return
	}
	if !requiresCommaTerminator(parentKind, syntax.KindName(member.Kind)) {
		return
	}
	if int(member.LastToken) >= len(tree.Tokens) {
		return
	}
	lastKind := tree.Tokens[member.LastToken].Kind
	if parentKind == "parameter_list" {
		parent := tree.NodeByID(member.Parent)
		if parameterListTrailingFieldShouldOmitComma(tree, hints, parent, member) {
			if isCommaOrSemiToken(lastKind) {
				hints.omitSeparatorTok[member.LastToken] = struct{}{}
			}
			return
		}
	}

	if isCommaOrSemiToken(lastKind) {
		hints.forceCommaTok[member.LastToken] = struct{}{}
		return
	}
	hints.insertCommaAfter[member.LastToken] = struct{}{}
}

func requiresCommaTerminator(parentKind, memberKind string) bool {
	switch {
	case parentKind == "field_block" && memberKind == "field":
		return true
	case parentKind == "parameter_list" && memberKind == "field":
		return true
	case parentKind == "function_block" && memberKind == "function_definition":
		return true
	default:
		return false
	}
}

func isCommaOrSemiToken(kind lexer.TokenKind) bool {
	return kind == lexer.TokenComma || kind == lexer.TokenSemi
}

func parameterListTrailingFieldShouldOmitComma(tree *syntax.Tree, hints *formatHints, list *syntax.Node, member *syntax.Node) bool {
	if tree == nil || hints == nil || list == nil || member == nil {
		return false
	}
	if syntax.KindName(list.Kind) != "parameter_list" {
		return false
	}
	next := member.LastToken + 1
	if int(next) >= len(tree.Tokens) || tree.Tokens[next].Kind != lexer.TokenRParen {
		return false
	}
	openTok, _, ok := parenListTokenBounds(tree, list)
	if !ok {
		return false
	}
	_, wrapped := hints.wrapListOpen[openTok]
	return !wrapped
}

func collectFormatHints(tree *syntax.Tree, opts Options) formatHints {
	hints := formatHints{
		topLevelStart:    make(map[uint32]int),
		topLevelBreaks:   make(map[uint32]int),
		memberStart:      make(map[uint32]struct{}),
		wrapListStart:    make(map[uint32]struct{}),
		wrapListOpen:     make(map[uint32]struct{}),
		wrapListClose:    make(map[uint32]struct{}),
		declBlockOpen:    make(map[uint32]declBlockSpec),
		declBlockClose:   make(map[uint32]declBlockSpec),
		omitSeparatorTok: make(map[uint32]struct{}),
		forceCommaTok:    make(map[uint32]struct{}),
		insertCommaAfter: make(map[uint32]struct{}),
	}

	prevTopKind := ""
	for order, id := range tree.TopLevelDeclarationIDs() {
		n := tree.NodeByID(id)
		if n == nil {
			continue
		}
		kind := syntax.KindName(n.Kind)
		hints.topLevelStart[n.FirstToken] = order
		if order > 0 {
			breaks := topLevelBreakCount(prevTopKind, kind)
			if prevTopKind == "const_declaration" && kind == "const_declaration" && int(n.FirstToken) < len(tree.Tokens) {
				_, leading := splitTrailingComments(tree.Tokens[n.FirstToken].Leading)
				breaks = max(leadingNewlinesBeforeFirstComment(leading), 1)
			}
			hints.topLevelBreaks[n.FirstToken] = breaks
		}
		prevTopKind = kind
	}

	for i := 1; i < len(tree.Nodes); i++ {
		id := syntax.NodeID(i)
		for _, memberID := range tree.MemberNodeIDs(id) {
			member := tree.NodeByID(memberID)
			if member == nil {
				continue
			}
			hints.memberStart[member.FirstToken] = struct{}{}
			if syntax.KindName(member.Kind) == "function_definition" {
				addWrappedFunctionSignatureHints(tree, opts, &hints, member)
			}
		}
	}

	for i := 1; i < len(tree.Nodes); i++ {
		node := &tree.Nodes[i]
		parentKind := ""
		if parent := tree.NodeByID(node.Parent); parent != nil {
			parentKind = syntax.KindName(parent.Kind)
		}
		addCommaTerminatorHint(tree, &hints, parentKind, node)
	}

	for i := 1; i < len(tree.Nodes); i++ {
		n := &tree.Nodes[i]
		switch syntax.KindName(n.Kind) {
		case "field_block", "function_block", "enum_block":
			if spec, ok := declBlockSpecFromBraces(tree, n.FirstToken, n.LastToken, countNamedChildNodes(tree, n.ID)); ok {
				hints.declBlockOpen[n.FirstToken] = spec
				hints.declBlockClose[spec.CloseToken] = spec
			}
		case "senum_definition":
			memberCount := len(tree.MemberNodeIDs(n.ID))
			if openTok, spec, ok := declBlockSpecFromNodeTokenScan(tree, n.FirstToken, n.LastToken, memberCount); ok {
				hints.declBlockOpen[openTok] = spec
				hints.declBlockClose[spec.CloseToken] = spec
			}
		}
	}

	return hints
}

func addWrappedFunctionSignatureHints(tree *syntax.Tree, opts Options, hints *formatHints, fn *syntax.Node) {
	if tree == nil || hints == nil || fn == nil {
		return
	}
	if opts.LineWidth <= 0 {
		return
	}
	if !functionDefinitionExceedsLineWidth(tree, fn, opts) {
		return
	}

	for _, childID := range tree.ChildNodeIDs(fn.ID) {
		child := tree.NodeByID(childID)
		if child == nil {
			continue
		}
		switch syntax.KindName(child.Kind) {
		case "parameter_list":
			addWrappedParameterListHints(tree, hints, child)
		case "throws_clause":
			for _, throwsChildID := range tree.ChildNodeIDs(child.ID) {
				throwsChild := tree.NodeByID(throwsChildID)
				if throwsChild == nil || syntax.KindName(throwsChild.Kind) != "parameter_list" {
					continue
				}
				addWrappedParameterListHints(tree, hints, throwsChild)
			}
		}
	}
}

func addWrappedParameterListHints(tree *syntax.Tree, hints *formatHints, list *syntax.Node) {
	if tree == nil || hints == nil || list == nil {
		return
	}

	openTok, closeTok, ok := parenListTokenBounds(tree, list)
	if !ok {
		return
	}

	hints.wrapListOpen[openTok] = struct{}{}
	hints.wrapListClose[closeTok] = struct{}{}
	for _, childID := range tree.ChildNodeIDs(list.ID) {
		child := tree.NodeByID(childID)
		if child == nil || syntax.KindName(child.Kind) != "field" {
			continue
		}
		hints.wrapListStart[child.FirstToken] = struct{}{}
	}
}

func parenListTokenBounds(tree *syntax.Tree, list *syntax.Node) (uint32, uint32, bool) {
	if tree == nil || list == nil {
		return 0, 0, false
	}
	if int(list.FirstToken) >= len(tree.Tokens) || int(list.LastToken) >= len(tree.Tokens) || list.LastToken < list.FirstToken {
		return 0, 0, false
	}
	open := -1
	closeTok := -1
	for i := list.FirstToken; i <= list.LastToken && int(i) < len(tree.Tokens); i++ {
		// We intentionally care only about the paren delimiters here.
		//exhaustive:ignore
		switch tree.Tokens[i].Kind {
		case lexer.TokenLParen:
			if open == -1 {
				open = int(i)
			}
		case lexer.TokenRParen:
			closeTok = int(i)
		default:
			// Ignore non-paren tokens while scanning the parameter list bounds.
		}
	}
	if open == -1 || closeTok == -1 || closeTok < open {
		return 0, 0, false
	}
	return uint32(open), uint32(closeTok), true
}

func functionDefinitionExceedsLineWidth(tree *syntax.Tree, fn *syntax.Node, opts Options) bool {
	if tree == nil || fn == nil || opts.LineWidth <= 0 {
		return false
	}
	flat, ok := flatTokenText(tree, fn.FirstToken, fn.LastToken)
	if !ok {
		return false
	}
	indentWidth := len(opts.Indent) // service members are rendered at indent level 1 in v1 formatter.
	return indentWidth+len(flat) > opts.LineWidth
}

func flatTokenText(tree *syntax.Tree, first, last uint32) (string, bool) {
	if tree == nil || int(first) >= len(tree.Tokens) || int(last) >= len(tree.Tokens) || last < first {
		return "", false
	}

	var b strings.Builder
	var prev lexer.TokenKind
	havePrev := false

	for i := first; i <= last && int(i) < len(tree.Tokens); i++ {
		tok := tree.Tokens[i]
		if tok.Kind == lexer.TokenEOF {
			break
		}
		if i != first && triviaHasComment(tok.Leading) {
			return "", false
		}
		if havePrev && shouldInsertSpace(prev, tok.Kind) {
			b.WriteByte(' ')
		}
		raw := tok.Bytes(tree.Source)
		if raw == nil {
			return "", false
		}
		b.Write(raw)
		prev = tok.Kind
		havePrev = true
	}

	return b.String(), true
}

func topLevelBreakCount(prevKind, currKind string) int {
	// The wasm parse path currently surfaces namespace annotations as a trailing
	// ERROR node starting at "(". Keep it attached to the namespace declaration
	// to preserve stable formatting until grammar parity work lands.
	if prevKind == "namespace_declaration" && currKind == "ERROR" {
		return 0
	}
	if sameTopLevelDirectiveGroup(prevKind, currKind) {
		return 1
	}
	return 2
}

func sameTopLevelDirectiveGroup(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return topLevelDirectiveGroup(a) != "" && topLevelDirectiveGroup(a) == topLevelDirectiveGroup(b)
}

func topLevelDirectiveGroup(kind string) string {
	switch kind {
	case "include_declaration", "cpp_include_declaration":
		return "include"
	case "namespace_declaration":
		return "namespace"
	case "typedef_declaration":
		return "typedef"
	default:
		return ""
	}
}

func countNamedChildNodes(tree *syntax.Tree, parent syntax.NodeID) int {
	count := 0
	for _, id := range tree.ChildNodeIDs(parent) {
		n := tree.NodeByID(id)
		if n != nil && n.Flags.Has(syntax.NodeFlagNamed) {
			count++
		}
	}
	return count
}

func declBlockSpecFromBraces(tree *syntax.Tree, openTok, closeTok uint32, memberCount int) (declBlockSpec, bool) {
	if int(openTok) >= len(tree.Tokens) || int(closeTok) >= len(tree.Tokens) {
		return declBlockSpec{}, false
	}
	if tree.Tokens[openTok].Kind != lexer.TokenLBrace || tree.Tokens[closeTok].Kind != lexer.TokenRBrace {
		return declBlockSpec{}, false
	}
	return declBlockSpec{CloseToken: closeTok, HasMembers: memberCount > 0}, true
}

func declBlockSpecFromNodeTokenScan(tree *syntax.Tree, first, last uint32, memberCount int) (uint32, declBlockSpec, bool) {
	if int(first) >= len(tree.Tokens) || int(last) >= len(tree.Tokens) || last < first {
		return 0, declBlockSpec{}, false
	}
	open := -1
	closeTok := -1
	for i := first; i <= last && int(i) < len(tree.Tokens); i++ {
		kind := tree.Tokens[i].Kind
		if kind == lexer.TokenLBrace {
			if open == -1 {
				open = int(i)
			}
			continue
		}
		if kind == lexer.TokenRBrace {
			closeTok = int(i)
		}
	}
	if open == -1 || closeTok == -1 || closeTok < open {
		return 0, declBlockSpec{}, false
	}
	return uint32(open), declBlockSpec{CloseToken: uint32(closeTok), HasMembers: memberCount > 0}, true
}

func shouldInsertSpace(prev, cur lexer.TokenKind) bool {
	switch {
	case cur == lexer.TokenComma || cur == lexer.TokenSemi || cur == lexer.TokenColon:
		return false
	case cur == lexer.TokenRParen || cur == lexer.TokenRBracket || cur == lexer.TokenRBrace || cur == lexer.TokenRAngle:
		return false
	case cur == lexer.TokenDot:
		return false
	case prev == lexer.TokenDot:
		return false
	case prev == lexer.TokenEqual || cur == lexer.TokenEqual:
		return true
	case prev == lexer.TokenColon || prev == lexer.TokenComma || prev == lexer.TokenSemi:
		return true
	case cur == lexer.TokenLParen || cur == lexer.TokenLBracket || cur == lexer.TokenLAngle:
		return prev == lexer.TokenRBrace
	case prev == lexer.TokenLParen || prev == lexer.TokenLBracket || prev == lexer.TokenLAngle || prev == lexer.TokenLBrace:
		return false
	case cur == lexer.TokenLBrace:
		return isWordLike(prev) || isClosingDelimiter(prev)
	case prev == lexer.TokenPlus || prev == lexer.TokenMinus:
		return false
	case cur == lexer.TokenPlus || cur == lexer.TokenMinus:
		return false
	case isWordLike(prev) && isWordLike(cur):
		return true
	case isClosingDelimiter(prev) && isWordLike(cur):
		return true
	case prev == lexer.TokenStar || cur == lexer.TokenStar, prev == lexer.TokenAmp || cur == lexer.TokenAmp:
		return true
	default:
		return false
	}
}

func isWordLike(k lexer.TokenKind) bool {
	switch {
	case k == lexer.TokenIdentifier, k == lexer.TokenIntLiteral, k == lexer.TokenFloatLiteral, k == lexer.TokenStringLiteral:
		return true
	case k == lexer.TokenError:
		return true
	case k >= lexer.TokenKwInclude && k <= lexer.TokenKwFalse:
		return true
	default:
		return false
	}
}

func isClosingDelimiter(k lexer.TokenKind) bool {
	return k == lexer.TokenRParen || k == lexer.TokenRBracket || k == lexer.TokenRBrace || k == lexer.TokenRAngle
}

func isCommentTrivia(k lexer.TriviaKind) bool {
	return k == lexer.TriviaLineComment || k == lexer.TriviaHashComment || k == lexer.TriviaBlockComment || k == lexer.TriviaDocComment
}

func triviaHasComment(trivia []lexer.Trivia) bool {
	for _, tr := range trivia {
		if isCommentTrivia(tr.Kind) {
			return true
		}
	}
	return false
}

func leadingNewlinesBeforeFirstComment(trivia []lexer.Trivia) int {
	count := 0
	for _, tr := range trivia {
		if isCommentTrivia(tr.Kind) {
			return count
		}
		if tr.Kind == lexer.TriviaNewline {
			count++
		}
	}
	return count
}

// splitTrailingComments splits leading trivia at its first newline when the
// part before it holds a comment, which then ends the previous token's line.
// Trivia without a newline is all leading: a comment that shares a line with
// the next token belongs to that token.
func splitTrailingComments(trivia []lexer.Trivia) (trailing, leading []lexer.Trivia) {
	for i, tr := range trivia {
		if tr.Kind == lexer.TriviaNewline {
			if triviaHasComment(trivia[:i]) {
				return trivia[:i], trivia[i:]
			}
			break
		}
	}
	return nil, trivia
}

func nextTokenHasLeadingComment(tokens []lexer.Token, next int) bool {
	if next < 0 || next >= len(tokens) {
		return false
	}
	if tokens[next].Kind == lexer.TokenEOF {
		return false
	}
	return triviaHasComment(tokens[next].Leading)
}

func repeatString(s string, count int) string {
	if count <= 0 || s == "" {
		return ""
	}
	return strings.Repeat(s, count)
}
