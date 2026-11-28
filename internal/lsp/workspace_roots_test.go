package lsp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/index"
)

// The workspace folder gets a sibling directory with Thrift files, so indexing
// the folder's parent instead of the folder itself is observable.
func TestWorkspaceFoldersIndexOnlyTheFolderItself(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	ws := filepath.Join(parent, "ws")
	minePath := filepath.Join(ws, "mine.thrift")
	mineText := "struct MyType {\n  1: string name\n}\n"
	usesPath := filepath.Join(parent, "sibling-project", "uses.thrift")
	writeTestFile(t, minePath, mineText)
	writeTestFile(t, filepath.Join(parent, "sibling-project", "secret", "other.thrift"), "struct SiblingSecretType {\n  1: i32 id\n}\n")
	writeTestFile(t, usesPath, "include \"../ws/mine.thrift\"\n\nstruct Uses {\n  1: mine.MyType value\n}\n")
	mineURI := mustCanonicalURI(t, minePath)
	usesURI := mustCanonicalURI(t, usesPath)

	s := NewServer()
	if _, err := s.Initialize(context.Background(), InitializeParams{
		WorkspaceFolders: []WorkspaceFolder{{URI: mustCanonicalURI(t, ws)}},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := s.DidOpen(context.Background(), DidOpenParams{
		TextDocument: TextDocumentItem{URI: mineURI, Version: 1, Text: mineText},
	}); err != nil {
		t.Fatalf("DidOpen: %v", err)
	}
	if err := s.workspaceManager().RescanWorkspaceWithReason(context.Background(), index.RebuildReasonManualRescan); err != nil {
		t.Fatalf("RescanWorkspaceWithReason: %v", err)
	}
	waitForWorkspaceDiscoveryIdle(t, s)

	symbols, err := s.WorkspaceSymbols(context.Background(), WorkspaceSymbolParams{Query: ""})
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	if names := symbolNames(symbols); len(names) != 1 || names[0] != "MyType" {
		t.Fatalf("workspace symbols=%v, want only MyType", names)
	}

	edit, err := s.Rename(context.Background(), RenameParams{
		TextDocument: TextDocumentIdentifier{URI: mineURI},
		Position:     mustLSPPositionForSubstring(t, []byte(mineText), "MyType"),
		NewName:      "Renamed",
	})
	if err != nil {
		t.Fatalf("Rename: %v", err)
	}
	raw, err := json.Marshal(edit)
	if err != nil {
		t.Fatalf("marshal rename edit: %v", err)
	}
	if !strings.Contains(string(raw), mineURI) || strings.Contains(string(raw), usesURI) {
		t.Fatalf("rename edit=%s, want edits for %s only", raw, mineURI)
	}
}

func TestRemovingOneOfTwoSiblingWorkspaceFoldersKeepsTheOther(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	proj := filepath.Join(parent, "proj")
	sibling := filepath.Join(parent, "sibling")
	projPath := filepath.Join(proj, "main.thrift")
	projText := "struct ProjType {\n  1: string name\n}\n"
	writeTestFile(t, projPath, projText)
	writeTestFile(t, filepath.Join(sibling, "other.thrift"), "struct SiblingType {\n  1: i32 id\n}\n")

	s := NewServer()
	if _, err := s.Initialize(context.Background(), InitializeParams{
		WorkspaceFolders: []WorkspaceFolder{{URI: mustCanonicalURI(t, proj)}, {URI: mustCanonicalURI(t, sibling)}},
	}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if err := s.DidOpen(context.Background(), DidOpenParams{
		TextDocument: TextDocumentItem{URI: mustCanonicalURI(t, projPath), Version: 1, Text: projText},
	}); err != nil {
		t.Fatalf("DidOpen: %v", err)
	}
	if err := s.DidChangeWorkspaceFolders(context.Background(), DidChangeWorkspaceFoldersParams{
		Event: WorkspaceFoldersChangeEvent{Removed: []WorkspaceFolder{{URI: mustCanonicalURI(t, sibling)}}},
	}); err != nil {
		t.Fatalf("DidChangeWorkspaceFolders: %v", err)
	}
	if s.workspaceManager() == nil {
		t.Fatal("removing the sibling folder closed the workspace manager for proj")
	}
	if err := s.workspaceManager().RescanWorkspaceWithReason(context.Background(), index.RebuildReasonManualRescan); err != nil {
		t.Fatalf("RescanWorkspaceWithReason: %v", err)
	}
	waitForWorkspaceDiscoveryIdle(t, s)

	symbols, err := s.WorkspaceSymbols(context.Background(), WorkspaceSymbolParams{Query: ""})
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	if names := symbolNames(symbols); len(names) != 1 || names[0] != "ProjType" {
		t.Fatalf("workspace symbols=%v, want only ProjType", names)
	}
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("MkdirAll(%s): %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
}

func symbolNames(symbols []SymbolInformation) []string {
	names := make([]string, 0, len(symbols))
	for _, symbol := range symbols {
		names = append(names, symbol.Name)
	}
	return names
}
