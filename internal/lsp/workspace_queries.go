package lsp

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/kpumuk/thrift-weaver/internal/index"
	itext "github.com/kpumuk/thrift-weaver/internal/text"
)

type workspaceLocationQuery func(context.Context, *index.Manager, index.QueryDocument, itext.UTF16Position) ([]index.Location, error)

type workspaceQueryDocument struct {
	manager  *index.Manager
	query    index.QueryDocument
	snapshot *Snapshot
	view     *index.DocumentView
}

// Definition handles textDocument/definition.
func (s *Server) Definition(ctx context.Context, p DefinitionParams) ([]Location, error) {
	return s.queryWorkspaceLocations(ctx, p.TextDocument.URI, p.Position, func(ctx context.Context, manager *index.Manager, doc index.QueryDocument, pos itext.UTF16Position) ([]index.Location, error) {
		locations, _, err := manager.Definition(ctx, doc, pos)
		return locations, err
	})
}

// DocumentLinks handles textDocument/documentLink.
func (s *Server) DocumentLinks(ctx context.Context, p DocumentLinkParams) ([]DocumentLink, error) {
	qdoc, err := s.queryWorkspaceDocument(ctx, p.TextDocument.URI)
	if err != nil {
		if errors.Is(err, index.ErrContentModified) {
			return []DocumentLink{}, nil
		}
		return nil, err
	}
	if qdoc.snapshot == nil || qdoc.snapshot.Tree == nil {
		return nil, index.ErrContentModified
	}

	li := qdoc.snapshot.Tree.LineIndex
	if li == nil {
		li = itext.NewLineIndex(qdoc.snapshot.Bytes())
	}

	out := make([]DocumentLink, 0, len(qdoc.view.Document.Includes))
	for _, include := range qdoc.view.Document.Includes {
		if include.ResolvedURI == "" {
			continue
		}
		rng, err := lspRangeFromSpan(li, include.Span)
		if err != nil {
			return nil, err
		}
		out = append(out, DocumentLink{
			Range:  rng,
			Target: include.ResolvedURI,
		})
	}
	return out, nil
}

// References handles textDocument/references.
func (s *Server) References(ctx context.Context, p ReferenceParams) ([]Location, error) {
	return s.queryWorkspaceLocations(ctx, p.TextDocument.URI, p.Position, func(ctx context.Context, manager *index.Manager, doc index.QueryDocument, pos itext.UTF16Position) ([]index.Location, error) {
		locations, _, err := manager.References(ctx, doc, pos, p.Context.IncludeDeclaration)
		return locations, err
	})
}

// WorkspaceSymbols handles workspace/symbol.
func (s *Server) WorkspaceSymbols(ctx context.Context, p WorkspaceSymbolParams) ([]SymbolInformation, error) {
	manager := s.workspaceManager()
	if manager == nil {
		return nil, index.ErrWorkspaceClosed
	}

	symbols, _, err := manager.WorkspaceSymbols(ctx, p.Query)
	if err != nil {
		return nil, err
	}

	locations := make([]index.Location, len(symbols))
	for i, symbol := range symbols {
		locations[i] = index.Location{URI: symbol.URI, Span: symbol.Span}
	}
	mapped, readable, err := s.mapIndexLocations(locations)
	if err != nil {
		return nil, fmt.Errorf("workspace symbols: %w", err)
	}

	out := make([]SymbolInformation, 0, len(symbols))
	for i, symbol := range symbols {
		if !readable[i] {
			continue
		}
		out = append(out, SymbolInformation{
			Name:          symbol.Name,
			Kind:          lspSymbolKindForIndexKind(symbol.Kind),
			Location:      mapped[i],
			ContainerName: symbol.ContainerName,
		})
	}
	return out, nil
}

func (s *Server) queryWorkspaceDocument(ctx context.Context, uri string) (*workspaceQueryDocument, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	manager, err := s.ensureWorkspaceManagerForURI(ctx, uri)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		return nil, index.ErrWorkspaceClosed
	}

	snap, err := s.formattingSnapshot(uri, nil)
	if err != nil {
		return nil, err
	}
	query := index.QueryDocument{
		URI:        snap.URI,
		Version:    snap.Version,
		Generation: snap.Generation,
	}

	workspaceSnapshot, ok := manager.Snapshot()
	if !ok || workspaceSnapshot == nil {
		return nil, index.ErrWorkspaceClosed
	}
	view, ok, err := index.ViewForDocument(workspaceSnapshot, query.URI)
	if err != nil {
		return nil, err
	}
	if !ok || view.Document.Version != query.Version || view.Document.Generation != query.Generation {
		return nil, index.ErrContentModified
	}

	return &workspaceQueryDocument{
		manager:  manager,
		query:    query,
		snapshot: snap,
		view:     view,
	}, nil
}

func (s *Server) queryDocumentForWorkspaceRequest(ctx context.Context, uri string) (*index.Manager, index.QueryDocument, error) {
	qdoc, err := s.queryWorkspaceDocument(ctx, uri)
	if err != nil {
		return nil, index.QueryDocument{}, err
	}
	return qdoc.manager, qdoc.query, nil
}

func (s *Server) queryWorkspaceLocations(ctx context.Context, uri string, pos Position, query workspaceLocationQuery) ([]Location, error) {
	manager, doc, err := s.queryDocumentForWorkspaceRequest(ctx, uri)
	if err != nil {
		return nil, err
	}

	locations, err := query(ctx, manager, doc, utf16PositionFromLSP(pos))
	if err != nil {
		return nil, err
	}
	return s.lspLocationsFromIndexLocations(locations)
}

// lspLocationsFromIndexLocations maps navigation results to LSP locations,
// leaving out the ones in files that can no longer be read.
func (s *Server) lspLocationsFromIndexLocations(locations []index.Location) ([]Location, error) {
	mapped, readable, err := s.mapIndexLocations(locations)
	if err != nil {
		return nil, err
	}
	out := make([]Location, 0, len(mapped))
	for i, location := range mapped {
		if readable[i] {
			out = append(out, location)
		}
	}
	return out, nil
}

// mapIndexLocations maps locations to LSP locations in input order. It works
// through one file at a time, so each closed file is read once and only one
// file's source is held at a time. readable[i] is false when the file of
// locations[i] can no longer be read, such as a closed file deleted from disk
// before the watcher reported it.
func (s *Server) mapIndexLocations(locations []index.Location) (mapped []Location, readable []bool, err error) {
	var uris []string
	byURI := make(map[string][]int)
	for i, location := range locations {
		if _, ok := byURI[location.URI]; !ok {
			uris = append(uris, location.URI)
		}
		byURI[location.URI] = append(byURI[location.URI], i)
	}

	mapped = make([]Location, len(locations))
	readable = make([]bool, len(locations))
	for _, uri := range uris {
		li, err := s.lineIndexForDocumentURI(uri)
		if errors.Is(err, errUnreadableDocument) {
			_ = s.writeLogMessage(MessageTypeWarning, "skipping results in "+uri+": "+err.Error())
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		for _, i := range byURI[uri] {
			rng, err := lspRangeFromSpan(li, locations[i].Span)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", uri, err)
			}
			mapped[i] = Location{URI: uri, Range: rng}
			readable[i] = true
		}
	}
	return mapped, readable, nil
}

func (s *Server) lspLocationFromIndexLocation(location index.Location) (Location, error) {
	li, err := s.lineIndexForDocumentURI(location.URI)
	if err != nil {
		return Location{}, err
	}
	rng, err := lspRangeFromSpan(li, location.Span)
	if err != nil {
		return Location{}, err
	}
	return Location{URI: location.URI, Range: rng}, nil
}

// errUnreadableDocument marks a closed document whose file cannot be read.
var errUnreadableDocument = errors.New("document file cannot be read")

// lineIndexForDocumentURI returns the line index of the open document's
// latest snapshot, or of the file on disk when the document is closed.
func (s *Server) lineIndexForDocumentURI(uri string) (*itext.LineIndex, error) {
	if s != nil {
		snap, err := s.latestSnapshot(uri)
		if err != nil && !errors.Is(err, ErrDocumentNotOpen) {
			return nil, err
		}
		if snap != nil && snap.Tree != nil && snap.Tree.LineIndex != nil {
			return snap.Tree.LineIndex, nil
		}
	}

	path, err := filePathFromDocumentURI(uri)
	if err != nil {
		return nil, err
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnreadableDocument, err)
	}
	return itext.NewLineIndex(src), nil
}

func utf16PositionFromLSP(pos Position) itext.UTF16Position {
	return itext.UTF16Position{Line: pos.Line, Character: pos.Character}
}

func lspSymbolKindForIndexKind(kind index.SymbolKind) int {
	switch kind {
	case index.SymbolKindTypedef:
		return 26 // TypeParameter
	case index.SymbolKindConst:
		return 14 // Constant
	case index.SymbolKindEnum, index.SymbolKindSenum:
		return 10 // Enum
	case index.SymbolKindStruct, index.SymbolKindUnion, index.SymbolKindException:
		return 23 // Struct
	case index.SymbolKindService:
		return 11 // Interface
	default:
		return 13 // Variable
	}
}
