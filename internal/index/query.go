package index

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/kpumuk/thrift-weaver/internal/lexer"
	"github.com/kpumuk/thrift-weaver/internal/syntax"
	"github.com/kpumuk/thrift-weaver/internal/text"
)

type queryContext struct {
	snapshot *WorkspaceSnapshot
	view     *DocumentView
	meta     QueryMeta
	offset   text.ByteOffset
}

type renameTarget struct {
	symbol Symbol
	span   text.Span
}

// Definition resolves the declaration location for the symbol or reference under pos.
func (m *Manager) Definition(ctx context.Context, doc QueryDocument, pos text.UTF16Position) (locations []Location, meta QueryMeta, err error) {
	start := time.Now()
	defer func() { m.observeQuery("definition", start, meta) }()

	qctx, err := m.queryDocumentContext(ctx, doc, pos)
	if err != nil {
		return nil, qctx.meta, err
	}
	if location, ok := includeLocationAtOffset(qctx.view.Document, qctx.offset); ok {
		return []Location{location}, qctx.meta, nil
	}
	symbol := targetSymbolAtOffset(qctx)
	if symbol == nil {
		return []Location{}, qctx.meta, nil
	}
	return []Location{{URI: symbol.URI, Span: symbol.NameSpan}}, qctx.meta, nil
}

// References resolves all indexed reference sites for the symbol under pos.
func (m *Manager) References(ctx context.Context, doc QueryDocument, pos text.UTF16Position, includeDecl bool) (locations []Location, meta QueryMeta, err error) {
	start := time.Now()
	defer func() { m.observeQuery("references", start, meta) }()

	qctx, symbol, err := m.queryTargetSymbol(ctx, doc, pos)
	if err != nil {
		return nil, qctx.meta, err
	}
	if symbol == nil {
		return []Location{}, qctx.meta, nil
	}
	// Discovery must have finished, but files it skipped do not block this
	// read-only query: the answer covers every indexed file.
	if err := m.discoveryError(qctx.snapshot); err != nil {
		return nil, qctx.meta, err
	}

	refs := qctx.snapshot.RefsByTarget[symbol.ID]
	out := make([]Location, 0, len(refs)+1)
	if includeDecl {
		out = append(out, Location{URI: symbol.URI, Span: symbol.NameSpan})
	}
	for _, refID := range refs {
		ref, ok := referenceByID(qctx.snapshot, refID)
		if !ok {
			continue
		}
		out = append(out, Location{URI: ref.URI, Span: ref.Span})
	}
	sortLocations(out)
	return out, qctx.meta, nil
}

// maxCoverageGapsInError caps how many skipped files an error names.
const maxCoverageGapsInError = 3

// discoveryError returns nil once discovery has finished for snapshot, as
// references require. Otherwise it returns an error wrapping
// ErrWorkspaceIncomplete that names the last failed scan, if any.
func (m *Manager) discoveryError(snapshot *WorkspaceSnapshot) error {
	if snapshot.DiscoveryComplete {
		return nil
	}
	if scanErr := m.scanErr.Load(); scanErr != nil {
		return fmt.Errorf("%w: workspace scan failed: %w", ErrWorkspaceIncomplete, *scanErr)
	}
	return ErrWorkspaceIncomplete
}

// coverageGapError returns an error wrapping ErrWorkspaceIncomplete that names
// the files discovery skipped although they may hold references, or nil when
// there are none. Rename needs every reference, so it refuses on a gap.
func coverageGapError(snapshot *WorkspaceSnapshot) error {
	var gaps []string
	total := 0
	for _, issue := range snapshot.SnapshotIssues {
		if issue.Code != DiagnosticDiscoveryCoverageGap {
			continue
		}
		total++
		if len(gaps) < maxCoverageGapsInError {
			gaps = append(gaps, issue.Message)
		}
	}
	if total == 0 {
		return nil
	}
	msg := strings.Join(gaps, "; ")
	if total > len(gaps) {
		msg += fmt.Sprintf("; and %d more", total-len(gaps))
	}
	return fmt.Errorf("%w: %s", ErrWorkspaceIncomplete, msg)
}

// WorkspaceSymbols searches indexed top-level symbols by name.
func (m *Manager) WorkspaceSymbols(ctx context.Context, query string) (symbols []WorkspaceSymbol, meta QueryMeta, err error) {
	start := time.Now()
	defer func() { m.observeQuery("workspace/symbol", start, meta) }()

	if err := contextOrBackground(ctx).Err(); err != nil {
		return nil, QueryMeta{}, err
	}

	snapshot, ok := m.Snapshot()
	if !ok || snapshot == nil {
		return nil, QueryMeta{}, ErrWorkspaceClosed
	}
	meta = QueryMeta{
		WorkspaceGeneration: snapshot.Generation,
		DiscoveryComplete:   snapshot.DiscoveryComplete,
	}
	query = strings.TrimSpace(strings.ToLower(query))

	out := make([]WorkspaceSymbol, 0, len(snapshot.SymbolsByID))
	for _, key := range sortedDocumentKeys(snapshot.Documents) {
		doc := snapshot.Documents[key]
		if doc == nil {
			continue
		}
		for _, symbol := range doc.Declarations {
			if query != "" && !strings.Contains(strings.ToLower(symbol.Name), query) {
				continue
			}
			out = append(out, WorkspaceSymbol{
				Name:          symbol.Name,
				Kind:          symbol.Kind,
				URI:           symbol.URI,
				Span:          symbol.NameSpan,
				ContainerName: symbol.QName.DeclaringURI,
			})
		}
	}
	slices.SortFunc(out, compareWorkspaceSymbols)
	return out, meta, nil
}

// PrepareRename validates that the position resolves to an exact rename target.
func (m *Manager) PrepareRename(ctx context.Context, doc QueryDocument, pos text.UTF16Position) (result *PrepareRenameResult, meta QueryMeta, err error) {
	start := time.Now()
	defer func() { m.observeQuery("prepareRename", start, meta) }()

	qctx, target, blockers, err := m.queryRenameTarget(ctx, doc, pos)
	if err != nil {
		return nil, qctx.meta, err
	}
	if len(blockers) > 0 {
		m.observeRenameBlockers(blockers)
		return &PrepareRenameResult{Blockers: blockers}, qctx.meta, ErrRenameBlocked
	}
	return &PrepareRenameResult{
		Placeholder: target.symbol.Name,
		Span:        target.span,
	}, qctx.meta, nil
}

// Rename plans a fail-closed workspace rename for an indexed top-level declaration.
func (m *Manager) Rename(ctx context.Context, doc QueryDocument, pos text.UTF16Position, newName string) (result *RenameResult, meta QueryMeta, err error) {
	start := time.Now()
	defer func() { m.observeQuery("rename", start, meta) }()

	qctx, target, blockers, err := m.queryRenameTarget(ctx, doc, pos)
	if err != nil {
		return nil, qctx.meta, err
	}
	placeholder := ""
	if target != nil {
		placeholder = target.symbol.Name
	}
	if len(blockers) > 0 {
		m.observeRenameBlockers(blockers)
		return &RenameResult{Placeholder: placeholder, Blockers: blockers}, qctx.meta, ErrRenameBlocked
	}
	if err := m.discoveryError(qctx.snapshot); err != nil {
		return &RenameResult{Placeholder: placeholder}, qctx.meta, err
	}
	if err := coverageGapError(qctx.snapshot); err != nil {
		return &RenameResult{Placeholder: placeholder}, qctx.meta, err
	}

	if blocker := validateRenameIdentifier(target.symbol, newName); blocker != nil {
		m.observeRenameBlockers([]IndexDiagnostic{*blocker})
		return &RenameResult{
			Placeholder: placeholder,
			Blockers:    []IndexDiagnostic{*blocker},
		}, qctx.meta, ErrRenameBlocked
	}

	result, blockers, err = m.planRename(qctx, target.symbol, newName)
	if err != nil {
		if len(blockers) > 0 {
			m.observeRenameBlockers(blockers)
		}
		if errors.Is(err, ErrContentModified) {
			return &RenameResult{Placeholder: placeholder, Blockers: blockers}, qctx.meta, err
		}
		return nil, qctx.meta, err
	}
	if len(blockers) > 0 {
		m.observeRenameBlockers(blockers)
		return &RenameResult{
			Placeholder: placeholder,
			Blockers:    blockers,
		}, qctx.meta, ErrRenameBlocked
	}

	result.Placeholder = placeholder
	return result, qctx.meta, nil
}

func (m *Manager) queryTargetSymbol(ctx context.Context, doc QueryDocument, pos text.UTF16Position) (queryContext, *Symbol, error) {
	qctx, err := m.queryDocumentContext(ctx, doc, pos)
	if err != nil {
		return qctx, nil, err
	}
	return qctx, targetSymbolAtOffset(qctx), nil
}

func targetSymbolAtOffset(qctx queryContext) *Symbol {
	if symbol, ok := declarationAtOffset(qctx.view.Document, qctx.offset); ok {
		return &symbol
	}
	ref, ok := referenceAtOffset(qctx.view.Document, qctx.offset)
	if !ok || ref.Binding.Status != BindingStatusBound {
		return nil
	}
	symbol, ok := qctx.snapshot.SymbolsByID[ref.Binding.Target]
	if !ok {
		return nil
	}
	return &symbol
}

func (m *Manager) queryRenameTarget(ctx context.Context, doc QueryDocument, pos text.UTF16Position) (queryContext, *renameTarget, []IndexDiagnostic, error) {
	qctx, err := m.queryDocumentContext(ctx, doc, pos)
	if err != nil {
		return qctx, nil, nil, err
	}

	if symbol, ok := declarationAtOffset(qctx.view.Document, qctx.offset); ok {
		return qctx, &renameTarget{symbol: symbol, span: symbol.NameSpan}, nil, nil
	}

	ref, ok := referenceAtOffset(qctx.view.Document, qctx.offset)
	if !ok {
		return qctx, nil, renameBlockers(
			qctx.view.Document.URI,
			DiagnosticRenameTargetUnavailable,
			"rename requires a declaration or exact bound reference",
			text.Span{Start: qctx.offset, End: qctx.offset},
		), nil
	}

	switch ref.Binding.Status {
	case BindingStatusBound:
		symbol, ok := qctx.snapshot.SymbolsByID[ref.Binding.Target]
		if !ok {
			return qctx, nil, renameBlockers(
				ref.URI,
				DiagnosticRenameTargetUnavailable,
				"rename target is no longer available",
				renameReferenceSpan(ref),
			), nil
		}
		return qctx, &renameTarget{symbol: symbol, span: renameReferenceSpan(ref)}, nil, nil
	case BindingStatusTainted:
		return qctx, nil, renameBlockers(
			ref.URI,
			DiagnosticRenameTargetTainted,
			"rename is blocked because the reference is tainted by parser recovery",
			renameReferenceSpan(ref),
		), nil
	case BindingStatusAmbiguous:
		return qctx, nil, renameBlockers(
			ref.URI,
			DiagnosticRenameTargetAmbiguous,
			"rename is blocked because the reference is ambiguous",
			renameReferenceSpan(ref),
		), nil
	case BindingStatusUnknown, BindingStatusUnresolved, BindingStatusUnsupported:
		return qctx, nil, renameBlockers(
			ref.URI,
			DiagnosticRenameTargetUnavailable,
			"rename requires an exact bound reference",
			renameReferenceSpan(ref),
		), nil
	}

	return qctx, nil, renameBlockers(
		ref.URI,
		DiagnosticRenameTargetUnavailable,
		"rename requires an exact bound reference",
		renameReferenceSpan(ref),
	), nil
}

func (m *Manager) queryDocumentContext(ctx context.Context, doc QueryDocument, pos text.UTF16Position) (queryContext, error) {
	ctx = contextOrBackground(ctx)
	if err := ctx.Err(); err != nil {
		return queryContext{}, err
	}

	snapshot, ok := m.Snapshot()
	if !ok || snapshot == nil {
		return queryContext{}, ErrWorkspaceClosed
	}
	view, ok, err := ViewForDocument(snapshot, doc.URI)
	if err != nil {
		return queryContext{}, err
	}
	if !ok || view.Document.Version != doc.Version || view.Document.Generation != doc.Generation {
		return queryContext{}, ErrContentModified
	}

	src, err := m.queryDocumentSource(view.Document)
	if err != nil {
		return queryContext{}, err
	}
	lineIndex := text.NewLineIndex(src)
	offset, err := lineIndex.UTF16PositionToOffset(pos)
	if err != nil {
		return queryContext{}, err
	}

	meta := QueryMeta{
		WorkspaceGeneration: snapshot.Generation,
		DocumentURI:         view.Document.URI,
		DocumentVersion:     view.Document.Version,
		DocumentGeneration:  view.Document.Generation,
		DiscoveryComplete:   snapshot.DiscoveryComplete,
	}
	return queryContext{
		snapshot: snapshot,
		view:     view,
		meta:     meta,
		offset:   offset,
	}, nil
}

func (m *Manager) queryDocumentSource(doc *DocumentSummary) ([]byte, error) {
	if m == nil || doc == nil {
		return nil, errors.New("query document source unavailable")
	}

	m.mu.Lock()
	slot := m.slots[doc.Key]
	var src []byte
	if slot != nil && slot.open != nil && slot.open.summary != nil {
		if slot.open.summary.Version == doc.Version && slot.open.summary.Generation == doc.Generation {
			src = slices.Clone(slot.open.input.Source)
		}
	}
	m.mu.Unlock()
	if src != nil {
		return src, nil
	}

	path, err := filePathFromDocumentURI(doc.URI)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

func (m *Manager) planRename(qctx queryContext, target Symbol, newName string) (*RenameResult, []IndexDiagnostic, error) {
	targetDoc := qctx.snapshot.Documents[target.Key]
	if targetDoc == nil {
		return nil, nil, ErrContentModified
	}

	references := referencesForTarget(qctx.snapshot, target.ID)
	blockers := declarationCollisionBlockers(target, targetDoc, newName)
	blockers = append(blockers, renameCollisionBlockers(target, targetDoc, references, newName)...)
	blockers = append(blockers, inexactReferenceBlockers(qctx.snapshot, target, targetDoc)...)
	if len(blockers) > 0 {
		sortDiagnostics(blockers)
		return nil, blockers, nil
	}

	documents := make(map[DocumentKey]*VersionedDocumentEdits)
	captured := make(map[DocumentKey]*DocumentSummary)
	addEdits := func(doc *DocumentSummary, edits ...text.ByteEdit) {
		if doc == nil || len(edits) == 0 {
			return
		}
		entry := documents[doc.Key]
		if entry == nil {
			entry = &VersionedDocumentEdits{
				URI:         doc.URI,
				ContentHash: doc.ContentHash,
			}
			if doc.Version >= 0 {
				entry.Version = &doc.Version
			}
			documents[doc.Key] = entry
			captured[doc.Key] = doc
		}
		entry.Edits = append(entry.Edits, edits...)
	}

	replacement := []byte(newName)
	addEdits(targetDoc, text.ByteEdit{Span: target.NameSpan, NewText: replacement})
	for _, ref := range references {
		doc, ok := queryDocumentSummary(qctx.snapshot, ref.URI)
		if !ok {
			return nil, nil, ErrContentModified
		}
		addEdits(doc, text.ByteEdit{Span: renameReferenceSpan(ref), NewText: replacement})
	}

	keys := make([]DocumentKey, 0, len(documents))
	for key, docEdits := range documents {
		doc := captured[key]
		if doc == nil {
			return nil, nil, ErrContentModified
		}
		src, err := m.queryDocumentSource(doc)
		if err != nil {
			return nil, nil, err
		}
		if err := text.ValidateEdits(text.ByteOffset(len(src)), docEdits.Edits); err != nil {
			return nil, nil, err
		}
		sortByteEditsDescending(docEdits.Edits)
		if err := m.validateRenameDocument(doc); err != nil {
			return nil, nil, err
		}
		keys = append(keys, key)
	}

	slices.SortFunc(keys, func(a, b DocumentKey) int {
		return strings.Compare(documents[a].URI, documents[b].URI)
	})

	out := make([]VersionedDocumentEdits, 0, len(keys))
	for _, key := range keys {
		out = append(out, *documents[key])
	}
	return &RenameResult{Documents: out}, nil, nil
}

func validateRenameIdentifier(target Symbol, newName string) *IndexDiagnostic {
	if strings.TrimSpace(newName) != newName || newName == "" {
		return invalidRenameIdentifier(target, "new name must be a bare Thrift identifier")
	}

	result := lexer.Lex([]byte(newName))
	if len(result.Diagnostics) != 0 || len(result.Tokens) != 2 {
		return invalidRenameIdentifier(target, "new name must be a bare Thrift identifier")
	}
	if result.Tokens[0].Kind != lexer.TokenIdentifier || len(result.Tokens[0].Leading) != 0 {
		return invalidRenameIdentifier(target, "new name must be a non-keyword Thrift identifier")
	}
	if result.Tokens[0].Span.Start != 0 || int(result.Tokens[0].Span.End) != len(newName) {
		return invalidRenameIdentifier(target, "new name must not contain qualification or extra tokens")
	}
	if result.Tokens[1].Kind != lexer.TokenEOF {
		return invalidRenameIdentifier(target, "new name must not contain qualification or extra tokens")
	}
	return nil
}

// declarationCollisionBlockers refuses a rename that would declare newName
// twice in the target's document, whether or not anything references the
// target. Thrift requires type names to be unique within a document and keeps
// constants apart, so a const may share a name with a type.
func declarationCollisionBlockers(target Symbol, targetDoc *DocumentSummary, newName string) []IndexDiagnostic {
	var blockers []IndexDiagnostic
	for _, symbol := range targetDoc.Declarations {
		if symbol.ID == target.ID || symbol.Name != newName || (symbol.Kind == SymbolKindConst) != (target.Kind == SymbolKindConst) {
			continue
		}
		blockers = append(blockers, renameBlocker(
			symbol.URI,
			DiagnosticRenameCollision,
			fmt.Sprintf("rename would declare %s twice: %s %s is already declared here", newName, symbol.Kind, newName),
			symbol.NameSpan,
		))
	}
	return blockers
}

// inexactReferenceBlockers refuses a rename while any reference site that may
// name the target is tainted, ambiguous, or otherwise not bound to it. Only
// bound sites are rewritten, so such a site would keep the old name.
func inexactReferenceBlockers(snapshot *WorkspaceSnapshot, target Symbol, targetDoc *DocumentSummary) []IndexDiagnostic {
	targetAlias := strings.TrimSuffix(path.Base(targetDoc.URI), path.Ext(targetDoc.URI))
	var blockers []IndexDiagnostic
	for _, key := range sortedDocumentKeys(snapshot.Documents) {
		doc := snapshot.Documents[key]
		if doc == nil {
			continue
		}
		for _, ref := range doc.References {
			if ref.Binding.Status == BindingStatusBound || !referenceMayNameTarget(doc, ref, target, targetAlias) {
				continue
			}
			var reason string
			switch ref.Binding.Status {
			case BindingStatusTainted:
				reason = "is tainted by parser recovery"
			case BindingStatusAmbiguous:
				reason = "is ambiguous: " + ref.Binding.Reason
			case BindingStatusBound, BindingStatusUnknown, BindingStatusUnresolved, BindingStatusUnsupported:
				reason = "does not bind exactly: " + ref.Binding.Reason
			}
			blockers = append(blockers, renameBlocker(
				ref.URI,
				DiagnosticRenameCollision,
				fmt.Sprintf("rename would leave %s unchanged: this reference to %s %s", ref.RawText, target.Name, reason),
				renameReferenceSpan(ref),
			))
		}
	}
	return blockers
}

// referenceMayNameTarget reports whether ref could name target under some
// reading of its qualifier: unqualified in the target's document, qualified
// by an include alias that resolves to the target's document, or, in a
// document with parse errors that records no include with that alias because
// recovery may have dropped it, qualified by the alias the target's document
// would have.
func referenceMayNameTarget(doc *DocumentSummary, ref ReferenceSite, target Symbol, targetAlias string) bool {
	if ref.Qualifier == "" {
		return doc.Key == target.Key && ref.Name == target.Name
	}
	if doc.Key == target.Key && ref.Qualifier == target.Name && target.Kind == SymbolKindEnum && ref.Context == ReferenceKindValue {
		// alias.NAME may also read as value NAME of this enum.
		return true
	}
	if ref.Name != target.Name {
		return false
	}
	recorded := false
	for _, inc := range doc.Includes {
		if inc.Alias != ref.Qualifier {
			continue
		}
		if inc.ResolvedKey == target.Key {
			return true
		}
		recorded = true
	}
	return !recorded && doc.ParseTainted && ref.Qualifier == targetAlias
}

func renameCollisionBlockers(target Symbol, targetDoc *DocumentSummary, references []ReferenceSite, newName string) []IndexDiagnostic {
	if targetDoc == nil {
		return nil
	}

	postRename := make(map[string][]Symbol, len(targetDoc.Declarations))
	for _, symbol := range targetDoc.Declarations {
		updated := symbol
		if symbol.ID == target.ID {
			updated.Name = newName
			updated.QName = QualifiedName{DeclaringURI: updated.URI, Name: newName}
		}
		postRename[updated.Name] = append(postRename[updated.Name], updated)
	}

	blockers := make([]IndexDiagnostic, 0)
	for _, ref := range references {
		if ref.Context == ReferenceKindValue && ref.Qualifier == "" && target.Kind == SymbolKindEnum && hasIncludeAlias(targetDoc, newName) {
			// Color.RED would become newName.RED, which reads as a constant of
			// include newName.
			blockers = append(blockers, renameBlocker(ref.URI, DiagnosticRenameCollision, "rename would make this enum value read as a constant of include "+newName, renameReferenceSpan(ref)))
			continue
		}
		binding := bindAgainstSymbols(postRename[newName], ref.ExpectedKinds)
		if binding.Status == BindingStatusBound && binding.Target == target.ID {
			continue
		}
		message := "rename would change this reference binding"
		switch binding.Status {
		case BindingStatusAmbiguous:
			message = "rename would make this reference ambiguous"
		case BindingStatusUnresolved:
			message = "rename would leave this reference unresolved"
		case BindingStatusBound:
			message = "rename would rebind this reference to a different declaration"
		case BindingStatusUnknown, BindingStatusTainted, BindingStatusUnsupported:
			message = "rename would leave this reference in an invalid state"
		}
		blockers = append(blockers, renameBlocker(ref.URI, DiagnosticRenameCollision, message, renameReferenceSpan(ref)))
	}
	return blockers
}

func referencesForTarget(snapshot *WorkspaceSnapshot, id SymbolID) []ReferenceSite {
	if snapshot == nil {
		return nil
	}

	refIDs := snapshot.RefsByTarget[id]
	out := make([]ReferenceSite, 0, len(refIDs))
	for _, refID := range refIDs {
		ref, ok := referenceByID(snapshot, refID)
		if !ok {
			continue
		}
		out = append(out, ref)
	}
	return out
}

func queryDocumentSummary(snapshot *WorkspaceSnapshot, uri string) (*DocumentSummary, bool) {
	if snapshot == nil {
		return nil, false
	}
	_, key, err := CanonicalizeDocumentURI(uri)
	if err != nil {
		return nil, false
	}
	doc := snapshot.Documents[key]
	return doc, doc != nil
}

func (m *Manager) validateRenameDocument(doc *DocumentSummary) error {
	if doc == nil {
		return ErrContentModified
	}

	m.mu.Lock()
	slot := m.slots[doc.Key]
	var openSummary *DocumentSummary
	if slot != nil && slot.open != nil {
		openSummary = slot.open.summary
	}
	m.mu.Unlock()

	if doc.Version >= 0 {
		if openSummary == nil || openSummary.Version != doc.Version || openSummary.Generation != doc.Generation {
			return ErrContentModified
		}
		return nil
	}
	if openSummary != nil {
		return ErrContentModified
	}

	path, err := filePathFromDocumentURI(doc.URI)
	if err != nil {
		return err
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return ErrContentModified
	}
	if sha256.Sum256(src) != doc.ContentHash {
		return ErrContentModified
	}
	return nil
}

func declarationAtOffset(doc *DocumentSummary, offset text.ByteOffset) (Symbol, bool) {
	if doc == nil {
		return Symbol{}, false
	}
	for _, symbol := range doc.Declarations {
		if symbol.NameSpan.Contains(offset) {
			return symbol, true
		}
	}
	return Symbol{}, false
}

func referenceAtOffset(doc *DocumentSummary, offset text.ByteOffset) (ReferenceSite, bool) {
	if doc == nil {
		return ReferenceSite{}, false
	}
	for _, ref := range doc.References {
		if ref.Span.Contains(offset) {
			return ref, true
		}
	}
	return ReferenceSite{}, false
}

func includeLocationAtOffset(doc *DocumentSummary, offset text.ByteOffset) (Location, bool) {
	if doc == nil {
		return Location{}, false
	}
	for _, include := range doc.Includes {
		if include.ResolvedURI == "" {
			continue
		}
		if include.Span.Contains(offset) {
			return Location{URI: include.ResolvedURI, Span: text.Span{}}, true
		}
	}
	return Location{}, false
}

func referenceByID(snapshot *WorkspaceSnapshot, id ReferenceSiteID) (ReferenceSite, bool) {
	if snapshot == nil {
		return ReferenceSite{}, false
	}
	for _, key := range sortedDocumentKeys(snapshot.Documents) {
		doc := snapshot.Documents[key]
		if doc == nil {
			continue
		}
		for _, ref := range doc.References {
			if ref.ID == id {
				return ref, true
			}
		}
	}
	return ReferenceSite{}, false
}

func renameReferenceSpan(ref ReferenceSite) text.Span {
	if ref.Qualifier == "" || ref.Name == "" || !ref.Span.IsValid() {
		return ref.Span
	}
	nameLen := text.ByteOffset(len(ref.Name))
	if nameLen > ref.Span.Len() {
		return ref.Span
	}
	return text.Span{Start: ref.Span.End - nameLen, End: ref.Span.End}
}

func renameBlocker(uri, code, message string, span text.Span) IndexDiagnostic {
	return newDiagnostic(uri, code, message, syntax.SeverityError, span)
}

func renameBlockers(uri, code, message string, span text.Span) []IndexDiagnostic {
	return []IndexDiagnostic{renameBlocker(uri, code, message, span)}
}

func invalidRenameIdentifier(target Symbol, message string) *IndexDiagnostic {
	diag := renameBlocker(target.URI, DiagnosticRenameInvalidName, message, target.NameSpan)
	return &diag
}

func sortLocations(locations []Location) {
	slices.SortFunc(locations, compareLocations)
}

func sortByteEditsDescending(edits []text.ByteEdit) {
	slices.SortFunc(edits, func(a, b text.ByteEdit) int {
		if a.Span.Start > b.Span.Start {
			return -1
		}
		if a.Span.Start < b.Span.Start {
			return 1
		}
		if a.Span.End > b.Span.End {
			return -1
		}
		if a.Span.End < b.Span.End {
			return 1
		}
		return 0
	})
}

func compareWorkspaceSymbols(a, b WorkspaceSymbol) int {
	if cmp := strings.Compare(a.Name, b.Name); cmp != 0 {
		return cmp
	}
	if cmp := strings.Compare(a.URI, b.URI); cmp != 0 {
		return cmp
	}
	return compareByteOffsets(a.Span.Start, b.Span.Start)
}

func compareLocations(a, b Location) int {
	if cmp := strings.Compare(a.URI, b.URI); cmp != 0 {
		return cmp
	}
	return compareSpans(a.Span, b.Span)
}

func compareSpans(a, b text.Span) int {
	if cmp := compareByteOffsets(a.Start, b.Start); cmp != 0 {
		return cmp
	}
	return compareByteOffsets(a.End, b.End)
}

func compareByteOffsets(a, b text.ByteOffset) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (m *Manager) observeQuery(method string, start time.Time, meta QueryMeta) {
	m.emit(Event{
		Kind:                EventKindQuery,
		Method:              method,
		Duration:            time.Since(start),
		WorkspaceGeneration: meta.WorkspaceGeneration,
		DiscoveryComplete:   meta.DiscoveryComplete,
	})
}

func (m *Manager) observeRenameBlockers(blockers []IndexDiagnostic) {
	if len(blockers) == 0 {
		return
	}

	counts := make(map[string]int, len(blockers))
	for _, blocker := range blockers {
		counts[blocker.Code]++
	}
	m.emit(Event{
		Kind:           EventKindRenameBlockers,
		RenameBlockers: counts,
	})
}
