package index

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/testutil"
	"github.com/kpumuk/thrift-weaver/internal/text"
)

func TestManagerDefinitionReferencesAndWorkspaceSymbols(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "navigation")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	typesPath := filepath.Join(root, "types.thrift")
	snapshot := mustSnapshot(t, m)
	mainDoc := mustDocument(t, snapshot, mainPath)
	typesDoc := mustDocument(t, snapshot, typesPath)
	mainSource := testutil.ReadFile(t, mainPath)
	includePos := mustUTF16PositionForSubstring(t, mainSource, "types.thrift")
	userRefPos := mustUTF16PositionForSubstring(t, mainSource, "types.User input")

	includeDefinitions, _, err := m.Definition(context.Background(), QueryDocument{
		URI:        mainDoc.URI,
		Version:    mainDoc.Version,
		Generation: mainDoc.Generation,
	}, includePos)
	if err != nil {
		t.Fatalf("Definition on include: %v", err)
	}
	if len(includeDefinitions) != 1 {
		t.Fatalf("len(Definition on include)=%d, want 1", len(includeDefinitions))
	}
	if includeDefinitions[0].URI != typesDoc.URI {
		t.Fatalf("include definition URI=%q, want %q", includeDefinitions[0].URI, typesDoc.URI)
	}
	if includeDefinitions[0].Span != (text.Span{}) {
		t.Fatalf("include definition span=%v, want file start", includeDefinitions[0].Span)
	}

	definitions, _, err := m.Definition(context.Background(), QueryDocument{
		URI:        mainDoc.URI,
		Version:    mainDoc.Version,
		Generation: mainDoc.Generation,
	}, userRefPos)
	if err != nil {
		t.Fatalf("Definition: %v", err)
	}
	if len(definitions) != 1 {
		t.Fatalf("len(Definition)=%d, want 1", len(definitions))
	}
	if got := locationText(t, definitions[0]); got != "User" {
		t.Fatalf("definition text=%q, want %q", got, "User")
	}

	declPos := mustUTF16PositionForSubstring(t, testutil.ReadFile(t, typesPath), "User {")
	references, _, err := m.References(context.Background(), QueryDocument{
		URI:        typesDoc.URI,
		Version:    typesDoc.Version,
		Generation: typesDoc.Generation,
	}, declPos, true)
	if err != nil {
		t.Fatalf("References: %v", err)
	}
	if len(references) != 3 {
		t.Fatalf("len(References)=%d, want 3", len(references))
	}
	gotTexts := []string{
		locationText(t, references[0]),
		locationText(t, references[1]),
		locationText(t, references[2]),
	}
	wantTexts := []string{"types.User", "types.User", "User"}
	for i := range wantTexts {
		if gotTexts[i] != wantTexts[i] {
			t.Fatalf("reference %d text=%q, want %q", i, gotTexts[i], wantTexts[i])
		}
	}

	symbols, _, err := m.WorkspaceSymbols(context.Background(), "user")
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	if len(symbols) != 2 {
		t.Fatalf("len(WorkspaceSymbols)=%d, want 2", len(symbols))
	}
	if symbols[0].Name != "User" || symbols[1].Name != "UserError" {
		t.Fatalf("workspace symbols=%+v, want User and UserError", symbols)
	}
}

func TestManagerDefinitionAndWorkspaceSymbolsWorkBeforeDiscoveryCompletes(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "navigation")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	mainPath := filepath.Join(root, "main.thrift")
	mainSource := testutil.ReadFile(t, mainPath)
	if err := m.UpsertOpenDocumentWithReason(context.Background(), DocumentInput{
		URI:        mainPath,
		Version:    1,
		Generation: 1,
		Source:     mainSource,
	}, RebuildReasonOpen); err != nil {
		t.Fatalf("UpsertOpenDocumentWithReason: %v", err)
	}
	if err := m.RefreshOpenDocumentClosureWithReason(context.Background(), RebuildReasonOpen); err != nil {
		t.Fatalf("RefreshOpenDocumentClosureWithReason: %v", err)
	}

	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	userPos := mustUTF16PositionForSubstring(t, mainSource, "types.User input")

	definitions, meta, err := m.Definition(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, userPos)
	if err != nil {
		t.Fatalf("Definition: %v", err)
	}
	if meta.DiscoveryComplete {
		t.Fatal("definition query should report incomplete discovery before workspace rescan")
	}
	if len(definitions) != 1 || locationText(t, definitions[0]) != "User" {
		t.Fatalf("definition results=%+v", definitions)
	}

	if _, meta, err = m.References(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, userPos, true); !errors.Is(err, ErrWorkspaceIncomplete) {
		t.Fatalf("References error=%v, want %v", err, ErrWorkspaceIncomplete)
	}
	if meta.DiscoveryComplete {
		t.Fatal("references query should report incomplete discovery before workspace rescan")
	}

	symbols, meta, err := m.WorkspaceSymbols(context.Background(), "user")
	if err != nil {
		t.Fatalf("WorkspaceSymbols: %v", err)
	}
	if meta.DiscoveryComplete {
		t.Fatal("workspace symbols should report incomplete discovery before workspace rescan")
	}
	if len(symbols) != 2 {
		t.Fatalf("workspace symbols=%+v, want two loaded symbols", symbols)
	}

	if err := m.RescanWorkspaceWithReason(context.Background(), RebuildReasonManualRescan); err != nil {
		t.Fatalf("RescanWorkspaceWithReason: %v", err)
	}

	doc = mustDocument(t, mustSnapshot(t, m), mainPath)
	references, meta, err := m.References(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, userPos, true)
	if err != nil {
		t.Fatalf("References after rescan: %v", err)
	}
	if !meta.DiscoveryComplete {
		t.Fatal("references query should report complete discovery after workspace rescan")
	}
	if len(references) != 3 {
		t.Fatalf("len(References)=%d, want 3", len(references))
	}
}

func TestManagerDefinitionAndReferencesReturnEmptyForUnresolvedBinding(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "missing_include")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	pos := mustUTF16PositionForSubstring(t, testutil.ReadFile(t, mainPath), "missing.User")

	definitions, _, err := m.Definition(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos)
	if err != nil {
		t.Fatalf("Definition: %v", err)
	}
	if len(definitions) != 0 {
		t.Fatalf("Definition returned %+v, want empty", definitions)
	}

	references, _, err := m.References(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos, true)
	if err != nil {
		t.Fatalf("References: %v", err)
	}
	if len(references) != 0 {
		t.Fatalf("References returned %+v, want empty", references)
	}
}

func TestManagerDefinitionResolvesIncludeTargetsDespiteAliasConflict(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "duplicate_alias")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	snapshot := mustSnapshot(t, m)
	mainDoc := mustDocument(t, snapshot, mainPath)
	sharedDoc := mustDocument(t, snapshot, filepath.Join(root, "shared.thrift"))
	nestedSharedDoc := mustDocument(t, snapshot, filepath.Join(root, "nested", "shared.thrift"))
	mainSource := testutil.ReadFile(t, mainPath)

	testCases := []struct {
		name    string
		needle  string
		wantURI string
	}{
		{
			name:    "top-level include",
			needle:  "shared.thrift",
			wantURI: sharedDoc.URI,
		},
		{
			name:    "nested include",
			needle:  "nested/shared.thrift",
			wantURI: nestedSharedDoc.URI,
		},
	}

	for _, tc := range testCases {
		definitions, _, err := m.Definition(context.Background(), QueryDocument{
			URI:        mainDoc.URI,
			Version:    mainDoc.Version,
			Generation: mainDoc.Generation,
		}, mustUTF16PositionForSubstring(t, mainSource, tc.needle))
		if err != nil {
			t.Fatalf("%s Definition: %v", tc.name, err)
		}
		if len(definitions) != 1 {
			t.Fatalf("%s len(Definition)=%d, want 1", tc.name, len(definitions))
		}
		if definitions[0].URI != tc.wantURI {
			t.Fatalf("%s definition URI=%q, want %q", tc.name, definitions[0].URI, tc.wantURI)
		}
		if definitions[0].Span != (text.Span{}) {
			t.Fatalf("%s definition span=%v, want file start", tc.name, definitions[0].Span)
		}
	}
}

func TestManagerDefinitionRejectsContentModified(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "navigation")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	source := testutil.ReadFile(t, mainPath)
	if err := m.UpsertOpenDocument(context.Background(), DocumentInput{
		URI:        doc.URI,
		Version:    1,
		Generation: 1,
		Source:     source,
	}); err != nil {
		t.Fatalf("UpsertOpenDocument: %v", err)
	}

	_, _, err := m.Definition(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, mustUTF16PositionForSubstring(t, source, "types.User input"))
	if !errors.Is(err, ErrContentModified) {
		t.Fatalf("Definition error=%v, want %v", err, ErrContentModified)
	}
}

func TestManagerPrepareRenameAndRename(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "rename")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	source := testutil.ReadFile(t, mainPath)
	pos := mustUTF16PositionForSubstring(t, source, "shared.User user")

	prep, _, err := m.PrepareRename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos)
	if err != nil {
		t.Fatalf("PrepareRename: %v", err)
	}
	if prep.Placeholder != "User" {
		t.Fatalf("PrepareRename placeholder=%q, want %q", prep.Placeholder, "User")
	}
	if got := string(source[prep.Span.Start:prep.Span.End]); got != "User" {
		t.Fatalf("PrepareRename span text=%q, want %q", got, "User")
	}

	result, _, err := m.Rename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos, "Person")
	if err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if len(result.Documents) != 2 {
		t.Fatalf("Rename documents=%d, want 2", len(result.Documents))
	}
	if result.Documents[0].URI >= result.Documents[1].URI {
		t.Fatalf("Rename documents out of order: %+v", result.Documents)
	}
	if result.Documents[0].Version != nil || result.Documents[1].Version != nil {
		t.Fatalf("on-disk rename should not set document versions: %+v", result.Documents)
	}
	if len(result.Documents[0].Edits) != 2 || result.Documents[0].Edits[0].Span.Start <= result.Documents[0].Edits[1].Span.Start {
		t.Fatalf("main edits should be descending and contain two replacements: %+v", result.Documents[0].Edits)
	}

	renamedMain := applyRenameEdits(t, mainPath, result.Documents[0].Edits)
	if string(renamedMain) != "include \"shared.thrift\"\n\nstruct Holder {\n  1: shared.Person user,\n  2: shared.Person backup,\n}\n" {
		t.Fatalf("renamed main = %q", renamedMain)
	}
	renamedShared := applyRenameEdits(t, filepath.Join(root, "shared.thrift"), result.Documents[1].Edits)
	if string(renamedShared) != "struct Person {\n  1: string name,\n}\n" {
		t.Fatalf("renamed shared = %q", renamedShared)
	}
}

func TestManagerRenameRequiresDiscoveryComplete(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "rename")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	mainPath := filepath.Join(root, "main.thrift")
	mainSource := testutil.ReadFile(t, mainPath)
	if err := m.UpsertOpenDocumentWithReason(context.Background(), DocumentInput{
		URI:        mainPath,
		Version:    1,
		Generation: 1,
		Source:     mainSource,
	}, RebuildReasonOpen); err != nil {
		t.Fatalf("UpsertOpenDocumentWithReason: %v", err)
	}
	if err := m.RefreshOpenDocumentClosureWithReason(context.Background(), RebuildReasonOpen); err != nil {
		t.Fatalf("RefreshOpenDocumentClosureWithReason: %v", err)
	}

	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	pos := mustUTF16PositionForSubstring(t, mainSource, "shared.User user")

	prep, meta, err := m.PrepareRename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos)
	if err != nil {
		t.Fatalf("PrepareRename: %v", err)
	}
	if meta.DiscoveryComplete {
		t.Fatal("prepareRename should report incomplete discovery before workspace rescan")
	}
	if prep.Placeholder != "User" {
		t.Fatalf("PrepareRename placeholder=%q, want %q", prep.Placeholder, "User")
	}

	result, meta, err := m.Rename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos, "Person")
	if !errors.Is(err, ErrWorkspaceIncomplete) {
		t.Fatalf("Rename error=%v, want %v", err, ErrWorkspaceIncomplete)
	}
	if meta.DiscoveryComplete {
		t.Fatal("rename should report incomplete discovery before workspace rescan")
	}
	if result == nil || result.Placeholder != "User" {
		t.Fatalf("Rename result=%+v, want placeholder User", result)
	}

	if err := m.RescanWorkspaceWithReason(context.Background(), RebuildReasonManualRescan); err != nil {
		t.Fatalf("RescanWorkspaceWithReason: %v", err)
	}

	doc = mustDocument(t, mustSnapshot(t, m), mainPath)
	result, meta, err = m.Rename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, pos, "Person")
	if err != nil {
		t.Fatalf("Rename after rescan: %v", err)
	}
	if !meta.DiscoveryComplete {
		t.Fatal("rename should report complete discovery after workspace rescan")
	}
	if len(result.Documents) != 2 {
		t.Fatalf("Rename documents=%d, want 2", len(result.Documents))
	}
}

func TestManagerRenameBlocksInvalidName(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "rename")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	result, _, err := m.Rename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, mustUTF16PositionForSubstring(t, testutil.ReadFile(t, mainPath), "shared.User user"), "struct")
	if !errors.Is(err, ErrRenameBlocked) {
		t.Fatalf("Rename error=%v, want %v", err, ErrRenameBlocked)
	}
	if len(result.Blockers) != 1 || result.Blockers[0].Code != DiagnosticRenameInvalidName {
		t.Fatalf("Rename blockers=%+v, want invalid-name blocker", result.Blockers)
	}
}

func TestManagerPrepareRenameBlocksAmbiguousReference(t *testing.T) {
	t.Parallel()

	root := testutil.CopyWorkspaceFixture(t, "duplicate_alias")
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()

	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	mainPath := filepath.Join(root, "main.thrift")
	doc := mustDocument(t, mustSnapshot(t, m), mainPath)
	result, _, err := m.PrepareRename(context.Background(), QueryDocument{
		URI:        doc.URI,
		Version:    doc.Version,
		Generation: doc.Generation,
	}, mustUTF16PositionForSubstring(t, testutil.ReadFile(t, mainPath), "shared.User"))
	if !errors.Is(err, ErrRenameBlocked) {
		t.Fatalf("PrepareRename error=%v, want %v", err, ErrRenameBlocked)
	}
	if len(result.Blockers) != 1 || result.Blockers[0].Code != DiagnosticRenameTargetAmbiguous {
		t.Fatalf("PrepareRename blockers=%+v, want ambiguous blocker", result.Blockers)
	}
}

func mustUTF16PositionForSubstring(t *testing.T, src []byte, needle string) text.UTF16Position {
	t.Helper()
	start := strings.Index(string(src), needle)
	if start < 0 {
		t.Fatalf("substring %q not found", needle)
	}
	li := text.NewLineIndex(src)
	pos, err := li.OffsetToUTF16Position(text.ByteOffset(start))
	if err != nil {
		t.Fatalf("OffsetToUTF16Position(%q): %v", needle, err)
	}
	return pos
}

func locationText(t *testing.T, location Location) string {
	t.Helper()
	path, err := filePathFromDocumentURI(location.URI)
	if err != nil {
		t.Fatalf("filePathFromDocumentURI(%s): %v", location.URI, err)
	}
	src := testutil.ReadFile(t, path)
	if !location.Span.IsValid() || int(location.Span.End) > len(src) {
		t.Fatalf("invalid location span %v for %s", location.Span, location.URI)
	}
	return string(src[location.Span.Start:location.Span.End])
}

func applyRenameEdits(t *testing.T, path string, edits []text.ByteEdit) []byte {
	t.Helper()
	src := testutil.ReadFile(t, path)
	out, err := text.ApplyEdits(src, edits)
	if err != nil {
		t.Fatalf("ApplyEdits(%s): %v", path, err)
	}
	return out
}

func TestManagerRenameRefusesOrCompletes(t *testing.T) {
	t.Parallel()

	sharedUser := "struct User {\n  1: string name,\n}\n"
	goodUser := "include \"shared.thrift\"\n\nstruct Good {\n  1: shared.User user,\n}\n"
	colorShared := "enum Color {\n  RED = 1,\n  BLUE = 2,\n}\n\nconst i32 MAX = 10\n"
	colorMain := "include \"shared.thrift\"\n\n" +
		"const shared.Color DEFAULT_COLOR = shared.Color.RED\n" +
		"const i32 LIMIT = shared.MAX\n\n" +
		"struct Paint {\n  1: shared.Color color = shared.Color.BLUE,\n}\n"
	localValues := "include \"shared.thrift\"\n\n" +
		"enum Color {\n  RED = 1,\n}\n\nconst i32 MAX = 10\n" +
		"const list<i32> L = [MAX, 2]\n" +
		"const map<string, Color> M = {\"a\": Color.RED}\n" +
		"struct S {\n  1: i32 n = MAX,\n  2: Color c = Color.RED,\n}\n"

	tests := []struct {
		name    string
		files   map[string]string
		file    string // where the rename starts
		at      string // substring whose first byte is the rename position
		newName string
		// want holds the renamed text of every file the rename edits. Nil
		// means the rename must be refused with blockers.
		want map[string]string
		// blockedAt names the file and the text that a blocker must point at.
		blockedAt [2]string
	}{
		{
			name: "unreferenced declaration onto an existing type name",
			files: map[string]string{
				"main.thrift": "struct A {\n  1: string a,\n}\n\nstruct B {\n  1: string b,\n}\n\nstruct C {\n  1: B b,\n}\n",
			},
			file: "main.thrift", at: "A {", newName: "B",
			blockedAt: [2]string{"main.thrift", "B {"},
		},
		{
			name: "declaration onto a type name in another document is allowed",
			files: map[string]string{
				"shared.thrift": "struct A {\n  1: string a,\n}\n",
				"main.thrift":   "include \"shared.thrift\"\n\nstruct B {\n  1: shared.A a,\n}\n",
			},
			file: "shared.thrift", at: "A {", newName: "B",
			want: map[string]string{
				"shared.thrift": "struct B {\n  1: string a,\n}\n",
				"main.thrift":   "include \"shared.thrift\"\n\nstruct B {\n  1: shared.B a,\n}\n",
			},
		},
		{
			name: "const may share a name with a type",
			files: map[string]string{
				"main.thrift": "const i32 LIMIT = 3\n\nstruct B {\n  1: string b,\n}\n",
			},
			file: "main.thrift", at: "LIMIT", newName: "B",
			want: map[string]string{"main.thrift": "const i32 B = 3\n\nstruct B {\n  1: string b,\n}\n"},
		},
		{
			name: "const onto an existing const name",
			files: map[string]string{
				"main.thrift": "const i32 LIMIT = 3\nconst i32 MAX = 4\n",
			},
			file: "main.thrift", at: "LIMIT", newName: "MAX",
			blockedAt: [2]string{"main.thrift", "MAX"},
		},
		{
			name: "reference tainted by a syntax error",
			files: map[string]string{
				"shared.thrift": sharedUser,
				"good.thrift":   goodUser,
				"bad.thrift":    "include \"shared.thrift\"\n\nstruct Bad {\n  1: shared.User user\n  2: i32 = ,\n}\n",
			},
			file: "shared.thrift", at: "User {", newName: "Person",
			blockedAt: [2]string{"bad.thrift", "User user"},
		},
		{
			name: "reference whose declaration recovery dropped",
			files: map[string]string{
				"shared.thrift": sharedUser,
				"good.thrift":   goodUser,
				"broken.thrift": "include \"shared.thrift\"\nconst shared.User X = {\n",
			},
			file: "shared.thrift", at: "User {", newName: "Person",
			blockedAt: [2]string{"broken.thrift", "User X"},
		},
		{
			name: "reference whose include recovery swallowed",
			files: map[string]string{
				"shared.thrift": sharedUser,
				"good.thrift":   goodUser,
				"broken.thrift": "struct Y {\ninclude \"shared.thrift\"\nstruct X {\n 1: shared.User a,\n}\n",
			},
			file: "shared.thrift", at: "User {", newName: "Person",
			blockedAt: [2]string{"broken.thrift", "User a"},
		},
		{
			name: "reference through an alias shared by two includes",
			files: map[string]string{
				"shared.thrift":       sharedUser,
				"other/shared.thrift": "struct User {\n  1: string id,\n}\n",
				"good.thrift":         goodUser,
				"amb.thrift":          "include \"shared.thrift\"\ninclude \"other/shared.thrift\"\n\nstruct Amb {\n  1: shared.User user,\n}\n",
			},
			file: "shared.thrift", at: "User {", newName: "Person",
			blockedAt: [2]string{"amb.thrift", "User user"},
		},
		{
			name:  "included enum used in values and defaults",
			files: map[string]string{"shared.thrift": colorShared, "main.thrift": colorMain},
			file:  "shared.thrift", at: "Color {", newName: "Hue",
			want: map[string]string{
				"shared.thrift": strings.Replace(colorShared, "Color", "Hue", 1),
				"main.thrift":   strings.ReplaceAll(colorMain, "Color", "Hue"),
			},
		},
		{
			name:  "included const used in a value",
			files: map[string]string{"shared.thrift": colorShared, "main.thrift": colorMain},
			file:  "shared.thrift", at: "MAX", newName: "MAXIMUM",
			want: map[string]string{
				"shared.thrift": strings.Replace(colorShared, "MAX", "MAXIMUM", 1),
				"main.thrift":   strings.Replace(colorMain, "shared.MAX", "shared.MAXIMUM", 1),
			},
		},
		{
			name:  "local const in lists and defaults",
			files: map[string]string{"shared.thrift": "", "main.thrift": localValues},
			file:  "main.thrift", at: "MAX = 10", newName: "TOP",
			want: map[string]string{"main.thrift": strings.ReplaceAll(localValues, "MAX", "TOP")},
		},
		{
			name:  "local enum in map values and defaults",
			files: map[string]string{"shared.thrift": "", "main.thrift": localValues},
			file:  "main.thrift", at: "Color {", newName: "Hue",
			want: map[string]string{"main.thrift": strings.ReplaceAll(localValues, "Color", "Hue")},
		},
		{
			name:  "local enum onto an include alias",
			files: map[string]string{"shared.thrift": "", "main.thrift": localValues},
			file:  "main.thrift", at: "Color {", newName: "shared",
			blockedAt: [2]string{"main.thrift", "Color.RED}"},
		},
		{
			name: "value that reads as an include const and a local enum value",
			files: map[string]string{
				"shared.thrift": "const i32 MAX = 10\n",
				"main.thrift":   "include \"shared.thrift\"\n\nenum shared {\n  MAX = 1,\n}\n\nconst i32 L = shared.MAX\n",
			},
			file: "shared.thrift", at: "MAX", newName: "TOP",
			blockedAt: [2]string{"main.thrift", "MAX\n"},
		},
		{
			name: "include const named like a value of the expected enum",
			files: map[string]string{
				"shared.thrift": "const i32 RED = 10\n",
				"main.thrift":   "include \"shared.thrift\"\n\nenum Color {\n  RED = 1,\n}\n\nconst Color DEFAULT = shared.RED\n",
			},
			file: "shared.thrift", at: "RED", newName: "TOP",
			blockedAt: [2]string{"main.thrift", "RED\n"},
		},
		{
			name: "include const used under an annotated primitive type",
			files: map[string]string{
				"shared.thrift": "const i32 MAX = 10\n",
				"main.thrift":   "include \"shared.thrift\"\n\nconst i32 (foo = \"bar\") L = shared.MAX\n",
			},
			file: "shared.thrift", at: "MAX", newName: "TOP",
			want: map[string]string{
				"shared.thrift": "const i32 TOP = 10\n",
				"main.thrift":   "include \"shared.thrift\"\n\nconst i32 (foo = \"bar\") L = shared.TOP\n",
			},
		},
		{
			name: "local enum named like an include alias without that value",
			files: map[string]string{
				"shared.thrift": "const i32 MAX = 10\n",
				"main.thrift":   "include \"shared.thrift\"\n\nenum shared {\n  OTHER = 1,\n}\n\nconst i32 L = shared.MAX\n",
			},
			file: "main.thrift", at: "shared {", newName: "Local",
			want: map[string]string{
				"main.thrift": "include \"shared.thrift\"\n\nenum Local {\n  OTHER = 1,\n}\n\nconst i32 L = shared.MAX\n",
			},
		},
		{
			name: "tainted reference through an intact include of another file with the same stem",
			files: map[string]string{
				"one/shared.thrift": sharedUser,
				"one/good.thrift":   goodUser,
				"two/shared.thrift": "struct User {\n  1: string id,\n}\n",
				"two/bad.thrift":    "include \"shared.thrift\"\n\nstruct Bad {\n  1: shared.User user\n  2: i32 = ,\n}\n",
			},
			file: "one/shared.thrift", at: "User {", newName: "Person",
			want: map[string]string{
				"one/shared.thrift": "struct Person {\n  1: string name,\n}\n",
				"one/good.thrift":   strings.Replace(goodUser, "shared.User", "shared.Person", 1),
			},
		},
		{
			name: "local enum named like an include alias used as alias.VALUE",
			files: map[string]string{
				"shared.thrift": "const i32 MAX = 10\n",
				"main.thrift":   "include \"shared.thrift\"\n\nenum shared {\n  MAX = 1,\n}\n\nconst i32 L = shared.MAX\n",
			},
			file: "main.thrift", at: "shared {", newName: "Level",
			blockedAt: [2]string{"main.thrift", "MAX\n"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			for rel, src := range tt.files {
				path := filepath.Join(root, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			m := NewManager(Options{WorkspaceRoots: []string{root}})
			defer m.Close()
			if err := m.RescanWorkspace(context.Background()); err != nil {
				t.Fatalf("RescanWorkspace: %v", err)
			}

			path := filepath.Join(root, tt.file)
			doc := mustDocument(t, mustSnapshot(t, m), path)
			result, _, err := m.Rename(context.Background(), QueryDocument{
				URI:        doc.URI,
				Version:    doc.Version,
				Generation: doc.Generation,
			}, mustUTF16PositionForSubstring(t, testutil.ReadFile(t, path), tt.at), tt.newName)

			if tt.want == nil {
				if !errors.Is(err, ErrRenameBlocked) {
					t.Fatalf("Rename error=%v, want %v (result %+v)", err, ErrRenameBlocked, result)
				}
				blockedPath := filepath.Join(root, filepath.FromSlash(tt.blockedAt[0]))
				wantStart := strings.Index(tt.files[tt.blockedAt[0]], tt.blockedAt[1])
				for _, blocker := range result.Blockers {
					if blocker.Code == DiagnosticRenameCollision && strings.HasSuffix(blocker.URI, filepath.ToSlash(blockedPath)) && int(blocker.Span.Start) == wantStart {
						return
					}
				}
				t.Fatalf("Rename blockers=%+v, want a collision blocker at %s offset %d", result.Blockers, tt.blockedAt[0], wantStart)
			}

			if err != nil {
				t.Fatalf("Rename: %v (blockers %+v)", err, result)
			}
			got := make(map[string]string, len(result.Documents))
			for _, edited := range result.Documents {
				editedPath, err := filePathFromDocumentURI(edited.URI)
				if err != nil {
					t.Fatal(err)
				}
				rel, err := filepath.Rel(root, editedPath)
				if err != nil {
					t.Fatal(err)
				}
				got[filepath.ToSlash(rel)] = string(applyRenameEdits(t, editedPath, edited.Edits))
			}
			if len(got) != len(tt.want) {
				t.Fatalf("Rename edited %d documents %v, want %d", len(got), got, len(tt.want))
			}
			for rel, want := range tt.want {
				if got[rel] != want {
					t.Fatalf("renamed %s =\n%s\nwant\n%s", rel, got[rel], want)
				}
			}
		})
	}
}

func TestManagerReferencesIncludeValueUses(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	shared := "enum Color {\n  RED = 1,\n}\n\nconst i32 MAX = 10\n"
	main := "include \"shared.thrift\"\n\n" +
		"const shared.Color C = shared.Color.RED\n" +
		"const list<i32> L = [shared.MAX]\n" +
		"struct S {\n  1: i32 n = shared.MAX,\n}\n"
	for name, src := range map[string]string{"shared.thrift": shared, "main.thrift": main} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := NewManager(Options{WorkspaceRoots: []string{root}})
	defer m.Close()
	if err := m.RescanWorkspace(context.Background()); err != nil {
		t.Fatalf("RescanWorkspace: %v", err)
	}

	sharedPath := filepath.Join(root, "shared.thrift")
	doc := mustDocument(t, mustSnapshot(t, m), sharedPath)
	for needle, want := range map[string][]string{
		"MAX":     {"shared.MAX", "shared.MAX"},
		"Color {": {"shared.Color", "shared.Color"},
	} {
		refs, _, err := m.References(context.Background(), QueryDocument{
			URI:        doc.URI,
			Version:    doc.Version,
			Generation: doc.Generation,
		}, mustUTF16PositionForSubstring(t, []byte(shared), needle), false)
		if err != nil {
			t.Fatalf("References(%q): %v", needle, err)
		}
		got := make([]string, 0, len(refs))
		for _, ref := range refs {
			got = append(got, locationText(t, ref))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("References(%q) texts=%q, want %q", needle, got, want)
		}
	}
}
