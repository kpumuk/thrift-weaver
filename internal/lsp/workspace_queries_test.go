package lsp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/index"
	itext "github.com/kpumuk/thrift-weaver/internal/text"
)

// A closed file deleted from disk before any watcher event drops out of
// navigation results instead of failing them, while rename still fails rather
// than returning a workspace edit that misses the deleted file.
func TestWorkspaceQueriesSkipIndexedFileDeletedFromDisk(t *testing.T) {
	t.Parallel()

	ws := t.TempDir()
	mainPath := filepath.Join(ws, "main.thrift")
	typesPath := filepath.Join(ws, "types.thrift")
	otherPath := filepath.Join(ws, "other.thrift")
	writeTestFile(t, mainPath, "include \"types.thrift\"\n\nstruct Main {\n  1: types.User user\n}\n")
	writeTestFile(t, typesPath, "struct User {\n  1: string name\n}\n")
	writeTestFile(t, otherPath, "include \"types.thrift\"\n\nstruct Other {\n  1: types.User owner\n}\n")
	mainURI := mustCanonicalURI(t, mainPath)
	typesURI := mustCanonicalURI(t, typesPath)
	otherURI := mustCanonicalURI(t, otherPath)

	// The open buffer has unsaved lines above the reference, so its positions
	// differ from the file on disk.
	mainText := "include \"types.thrift\"\n\n// unsaved\n// lines\nstruct Main {\n  1: types.User user\n}\n"
	s := NewServer()
	if _, err := s.Initialize(context.Background(), InitializeParams{
		WorkspaceFolders: []WorkspaceFolder{{URI: mustCanonicalURI(t, ws)}},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := s.DidOpen(context.Background(), DidOpenParams{
		TextDocument: TextDocumentItem{URI: mainURI, Version: 1, Text: mainText},
	}); err != nil {
		t.Fatalf("DidOpen: %v", err)
	}
	if err := s.workspaceManager().RescanWorkspaceWithReason(context.Background(), index.RebuildReasonManualRescan); err != nil {
		t.Fatalf("RescanWorkspaceWithReason: %v", err)
	}
	waitForWorkspaceDiscoveryIdle(t, s)

	userRef := mustLSPPositionForSubstring(t, []byte(mainText), "User user")
	references := func() []Location {
		t.Helper()
		locations, err := s.References(context.Background(), ReferenceParams{
			TextDocument: TextDocumentIdentifier{URI: mainURI},
			Position:     userRef,
			Context:      ReferenceContext{IncludeDeclaration: true},
		})
		if err != nil {
			t.Fatalf("References: %v", err)
		}
		return locations
	}
	if got := locationURIs(references()); !slices.Equal(got, []string{mainURI, otherURI, typesURI}) {
		t.Fatalf("references before delete in %v, want main, other and types", got)
	}

	if err := os.Remove(otherPath); err != nil {
		t.Fatal(err)
	}

	symbols, err := s.WorkspaceSymbols(context.Background(), WorkspaceSymbolParams{Query: ""})
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	if names := symbolNames(symbols); !slices.Equal(names, []string{"Main", "User"}) {
		t.Fatalf("workspace symbols=%v, want Main and User", names)
	}

	locations := references()
	if got := locationURIs(locations); !slices.Equal(got, []string{mainURI, typesURI}) {
		t.Fatalf("references after delete in %v, want main and types", got)
	}
	for _, location := range locations {
		if want := mustLSPPositionForSubstring(t, []byte(mainText), "types.User user"); location.URI == mainURI && location.Range.Start != want {
			t.Fatalf("main reference at %+v, want %+v from the unsaved buffer", location.Range.Start, want)
		}
	}

	edit, err := s.Rename(context.Background(), RenameParams{
		TextDocument: TextDocumentIdentifier{URI: mainURI},
		Position:     userRef,
		NewName:      "Person",
	})
	if err == nil {
		t.Fatalf("Rename with other.thrift deleted returned %+v, want an error", edit)
	}

	if err := os.Remove(typesPath); err != nil {
		t.Fatal(err)
	}
	definitions, err := s.Definition(context.Background(), DefinitionParams{
		TextDocument: TextDocumentIdentifier{URI: mainURI},
		Position:     userRef,
	})
	if err != nil {
		t.Fatalf("Definition: %v", err)
	}
	if len(definitions) != 0 {
		t.Fatalf("definitions=%+v, want none once types.thrift is deleted", definitions)
	}
}

// Every symbol in one large closed file maps to its own name, on lines whose
// lengths differ so a wrong or shared line index shows up as a wrong range.
func TestWorkspaceSymbolsMapManySymbolsInOneClosedFile(t *testing.T) {
	t.Parallel()

	const count = 2000
	ws := t.TempDir()
	var big strings.Builder
	for i := range count {
		fmt.Fprintf(&big, "%sstruct Struct%d {\n  1: string name\n}\n\n", strings.Repeat("\n", i%3), i)
	}
	bigPath := filepath.Join(ws, "big.thrift")
	writeTestFile(t, bigPath, big.String())
	bigURI := mustCanonicalURI(t, bigPath)
	openPath := filepath.Join(ws, "open.thrift")
	openText := "struct Opened {\n  1: string name\n}\n"
	writeTestFile(t, openPath, openText)

	s := NewServer()
	if _, err := s.Initialize(context.Background(), InitializeParams{
		WorkspaceFolders: []WorkspaceFolder{{URI: mustCanonicalURI(t, ws)}},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := s.DidOpen(context.Background(), DidOpenParams{
		TextDocument: TextDocumentItem{URI: mustCanonicalURI(t, openPath), Version: 1, Text: openText},
	}); err != nil {
		t.Fatalf("DidOpen: %v", err)
	}
	if err := s.workspaceManager().RescanWorkspaceWithReason(context.Background(), index.RebuildReasonManualRescan); err != nil {
		t.Fatalf("RescanWorkspaceWithReason: %v", err)
	}
	waitForWorkspaceDiscoveryIdle(t, s)

	symbols, err := s.WorkspaceSymbols(context.Background(), WorkspaceSymbolParams{Query: "struct"})
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	if len(symbols) != count {
		t.Fatalf("workspace symbol count=%d, want %d", len(symbols), count)
	}
	src := []byte(big.String())
	li := itext.NewLineIndex(src)
	for _, symbol := range symbols {
		if symbol.Location.URI != bigURI {
			t.Fatalf("symbol %s in %s, want %s", symbol.Name, symbol.Location.URI, bigURI)
		}
		span, err := byteSpanFromLSPRange(li, symbol.Location.Range)
		if err != nil {
			t.Fatalf("byteSpanFromLSPRange(%s): %v", symbol.Name, err)
		}
		if got := string(src[span.Start:span.End]); got != symbol.Name {
			t.Fatalf("symbol %s range %+v covers %q", symbol.Name, symbol.Location.Range, got)
		}
	}
}

func locationURIs(locations []Location) []string {
	uris := make([]string, 0, len(locations))
	for _, location := range locations {
		if !slices.Contains(uris, location.URI) {
			uris = append(uris, location.URI)
		}
	}
	slices.Sort(uris)
	return uris
}
