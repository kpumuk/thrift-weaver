package index

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestScanWorkspaceIgnoresMetadataDirsAndRespectsLimits(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o750); err != nil {
		t.Fatalf("MkdirAll .git: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "ignored.thrift"), []byte("struct Ignored {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile ignored: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "one.thrift"), []byte("struct One {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile one: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "two.thrift"), []byte("struct Two {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile two: %v", err)
	}

	result, err := scanWorkspace(context.Background(), []string{root}, nil, 10, 1<<20)
	if err != nil {
		t.Fatalf("scanWorkspace: %v", err)
	}
	files := result.files
	if len(files) != 2 {
		t.Fatalf("len(files)=%d, want 2", len(files))
	}
	for _, file := range files {
		if strings.Contains(file.Path, ".git") {
			t.Fatalf("scanned ignored path %q", file.Path)
		}
	}

	if len(result.issues) != 0 {
		t.Fatalf("issues=%v, want none", result.issues)
	}
}

func TestScanWorkspaceRespectsRecursiveGitIgnore(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.thrift"), []byte("struct Main {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile main: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("vendor/\n"), 0o600); err != nil {
		t.Fatalf("WriteFile root .gitignore: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "vendor"), 0o750); err != nil {
		t.Fatalf("MkdirAll vendor: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "vendor", "hidden.thrift"), []byte("struct Hidden {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile hidden: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o750); err != nil {
		t.Fatalf("MkdirAll nested: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", ".gitignore"), []byte("*.thrift\n!keep.thrift\n"), 0o600); err != nil {
		t.Fatalf("WriteFile nested .gitignore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "skip.thrift"), []byte("struct Skip {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile skip: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "nested", "keep.thrift"), []byte("struct Keep {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile keep: %v", err)
	}

	result, err := scanWorkspace(context.Background(), []string{root}, nil, 10, 1<<20)
	if err != nil {
		t.Fatalf("scanWorkspace: %v", err)
	}
	files := result.files

	normalizedRoot, err := normalizeRuntimePath(root)
	if err != nil {
		t.Fatalf("normalizeRuntimePath(%s): %v", root, err)
	}
	got := make([]string, 0, len(files))
	for _, file := range files {
		rel, err := filepath.Rel(normalizedRoot, file.Path)
		if err != nil {
			t.Fatalf("filepath.Rel(%s, %s): %v", normalizedRoot, file.Path, err)
		}
		got = append(got, filepath.ToSlash(rel))
	}
	slices.Sort(got)
	want := []string{"main.thrift", "nested/keep.thrift"}
	if !slices.Equal(got, want) {
		t.Fatalf("scanned files=%v, want %v", got, want)
	}
	if result.gitIgnoreSkippedPaths != 2 {
		t.Fatalf("gitIgnoreSkippedPaths=%d, want 2", result.gitIgnoreSkippedPaths)
	}
}

// TestRescanWorkspaceSkipsBadEntries checks that one bad entry no longer
// stops discovery: the rest of the workspace is indexed and queryable, the
// entry is reported, and references and rename stay exact by refusing to
// answer when the skipped entry may hold references.
func TestRescanWorkspaceSkipsBadEntries(t *testing.T) {
	t.Parallel()

	const (
		mainSrc   = "include \"shared.thrift\"\n\nstruct Holder {\n  1: shared.User user,\n}\n"
		sharedSrc = "struct User {\n  1: string name,\n}\n"
		// The healthy files are smaller than this; each oversized one is larger.
		maxFileBytes = 128
	)
	oversized := "struct Big {\n  1: shared.User user,\n}\n" + strings.Repeat(" ", maxFileBytes)

	write := func(t *testing.T, path, src string, perm os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(path, []byte(src), perm); err != nil {
			t.Fatalf("WriteFile(%s): %v", path, err)
		}
	}
	symlink := func(t *testing.T, target, link string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(link), 0o750); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
	}
	// lock removes all permissions from path until the test ends, then
	// restores mode so the temporary directory can be removed.
	lock := func(t *testing.T, path string, mode os.FileMode) {
		t.Helper()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("permission bits do not stop reads here")
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatalf("Chmod: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, mode) })
	}

	tests := []struct {
		name         string
		maxFiles     int
		parseWorkers int
		setup        func(t *testing.T, root string)
		// code and reason identify an issue recorded for the bad entries;
		// wantIssues is how many there are (default 1).
		wantIssues int
		code       string
		reason     string
		// indexed and notIndexed are root-relative paths checked in the snapshot.
		indexed    []string
		notIndexed []string
	}{
		{
			name: "oversized file",
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, "big.thrift"), oversized, 0o600)
			},
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "big.thrift: file exceeds size limit",
			notIndexed: []string{"big.thrift"},
		},
		{
			// The limit applies to the target: the link itself is tiny.
			name: "symlink to oversized file",
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, ".gitignore"), "hidden/\n", 0o600)
				write(t, filepath.Join(root, "hidden", "big.thrift"), oversized, 0o600)
				symlink(t, filepath.Join(root, "hidden", "big.thrift"), filepath.Join(root, "link.thrift"))
			},
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "link.thrift: file exceeds size limit",
			notIndexed: []string{"link.thrift", "hidden/big.thrift"},
		},
		{
			name: "dangling symlink",
			setup: func(t *testing.T, root string) {
				symlink(t, filepath.Join(root, "missing", "x.thrift"), filepath.Join(root, "third_party", "dangling.thrift"))
			},
			code:   DiagnosticDiscoveryEntrySkipped,
			reason: "dangling.thrift: symlink target does not exist",
		},
		{
			name: "symlink leaving the root",
			setup: func(t *testing.T, root string) {
				outside := filepath.Join(t.TempDir(), "outside.thrift")
				write(t, outside, "struct Outside {\n  1: string name,\n}\n", 0o600)
				symlink(t, outside, filepath.Join(root, "escape.thrift"))
			},
			code:       DiagnosticDiscoveryEntrySkipped,
			reason:     "escape.thrift: resolves outside the workspace roots",
			notIndexed: []string{"escape.thrift"},
		},
		{
			name: "unreadable directory",
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, "locked", "inner.thrift"), sharedSrc, 0o600)
				lock(t, filepath.Join(root, "locked"), 0o700)
			},
			code:   DiagnosticDiscoveryCoverageGap,
			reason: "locked: cannot read directory",
		},
		{
			// Its rules are unknown: a negation in it could re-include a
			// file that an inherited rule excludes, as here, so the files
			// it governs may hold references.
			name: "unreadable gitignore",
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, ".gitignore"), "sub/*.thrift\n", 0o600)
				write(t, filepath.Join(root, "sub", ".gitignore"), "!ref.thrift\n", 0o600)
				write(t, filepath.Join(root, "sub", "ref.thrift"), "include \"../shared.thrift\"\nstruct Ref {\n  1: shared.User user,\n}\n", 0o600)
				lock(t, filepath.Join(root, "sub", ".gitignore"), 0o600)
			},
			code:   DiagnosticDiscoveryCoverageGap,
			reason: ".gitignore: cannot read .gitignore",
		},
		{
			// Skipped files count toward MaxFiles, so a tree of bad files
			// cannot make discovery walk and record without bound.
			name:     "more skipped files than maxFiles",
			maxFiles: 3,
			setup: func(t *testing.T, root string) {
				for i := range 50 {
					write(t, filepath.Join(root, fmt.Sprintf("z%02d.thrift", i)), oversized, 0o600)
				}
			},
			wantIssues: 2,
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "z01.thrift: workspace file limit reached (maxFiles=3,",
		},
		{
			// Like git, a pattern with an unbalanced bracket matches nothing;
			// the other rules in the file still apply.
			name: "gitignore line with unbalanced bracket",
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, ".gitignore"), "[abc\nignored.thrift\n", 0o600)
				write(t, filepath.Join(root, "ignored.thrift"), "struct Ignored {}\n", 0o600)
			},
			code:       DiagnosticDiscoveryEntrySkipped,
			reason:     `.gitignore: line 1: invalid pattern "[abc"`,
			notIndexed: []string{"ignored.thrift"},
		},
		{
			// Git accepts this escaped bracket but the parser does not, so
			// the negation may re-include a file that holds references.
			name: "gitignore negation that cannot be parsed",
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, ".gitignore"), "*.thrift\n!main.thrift\n!shared.thrift\n!ref\\[.thrift\n", 0o600)
				write(t, filepath.Join(root, "ref[.thrift"), "include \"shared.thrift\"\nstruct Ref {\n  1: shared.User user,\n}\n", 0o600)
			},
			code:   DiagnosticDiscoveryCoverageGap,
			reason: `.gitignore: line 4: invalid pattern "!ref\\[.thrift"`,
		},
		{
			name:     "more unreadable directories than maxFiles",
			maxFiles: 3,
			setup: func(t *testing.T, root string) {
				for i := range 50 {
					dir := filepath.Join(root, fmt.Sprintf("z%02d", i))
					write(t, filepath.Join(dir, "inner.thrift"), sharedSrc, 0o600)
					lock(t, dir, 0o700)
				}
			},
			wantIssues: 2,
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "z01: workspace file limit reached (maxFiles=3,",
		},
		{
			name:     "more invalid gitignore patterns than maxFiles",
			maxFiles: 3,
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, "zz", ".gitignore"), strings.Repeat("[abc\n", 50), 0o600)
			},
			wantIssues: 2,
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "zz/.gitignore: workspace file limit reached (maxFiles=3,",
		},
		{
			name:         "unreadable file",
			parseWorkers: 1,
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, "locked.thrift"), sharedSrc, 0o600)
				lock(t, filepath.Join(root, "locked.thrift"), 0o600)
			},
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "locked.thrift: cannot read file",
			notIndexed: []string{"locked.thrift"},
		},
		{
			name:         "unreadable file with parallel parsing",
			parseWorkers: 3,
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, "locked.thrift"), sharedSrc, 0o600)
				lock(t, filepath.Join(root, "locked.thrift"), 0o600)
			},
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "locked.thrift: cannot read file",
			notIndexed: []string{"locked.thrift"},
		},
		{
			// Walk order is lexical, so the cap keeps main and shared and
			// stops before z.thrift.
			name:     "more files than maxFiles",
			maxFiles: 2,
			setup: func(t *testing.T, root string) {
				write(t, filepath.Join(root, "z.thrift"), "struct Z {}\n", 0o600)
			},
			code:       DiagnosticDiscoveryCoverageGap,
			reason:     "z.thrift: workspace file limit reached (maxFiles=2,",
			notIndexed: []string{"z.thrift"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root, err := normalizeRuntimePath(t.TempDir())
			if err != nil {
				t.Fatalf("normalizeRuntimePath: %v", err)
			}
			mainPath := filepath.Join(root, "main.thrift")
			sharedPath := filepath.Join(root, "shared.thrift")
			write(t, mainPath, mainSrc, 0o600)
			write(t, sharedPath, sharedSrc, 0o600)
			tt.setup(t, root)

			m := NewManager(Options{
				WorkspaceRoots: []string{root},
				MaxFiles:       tt.maxFiles,
				MaxFileBytes:   maxFileBytes,
				ParseWorkers:   tt.parseWorkers,
			})
			defer m.Close()
			if err := m.RescanWorkspace(context.Background()); err != nil {
				t.Fatalf("RescanWorkspace: %v", err)
			}

			snap := mustSnapshot(t, m)
			if !snap.DiscoveryComplete {
				t.Fatal("DiscoveryComplete=false, want true")
			}
			var discoveryIssues []IndexDiagnostic
			for _, issue := range snap.SnapshotIssues {
				if issue.Code == DiagnosticDiscoveryCoverageGap || issue.Code == DiagnosticDiscoveryEntrySkipped {
					discoveryIssues = append(discoveryIssues, issue)
				}
			}
			wantIssues := max(tt.wantIssues, 1)
			if len(discoveryIssues) != wantIssues {
				t.Fatalf("discovery issues=%+v, want %d", discoveryIssues, wantIssues)
			}
			if !slices.ContainsFunc(discoveryIssues, func(issue IndexDiagnostic) bool {
				return issue.Code == tt.code && strings.Contains(issue.Message, tt.reason)
			}) {
				t.Fatalf("discovery issues=%+v, want one %s containing %q", discoveryIssues, tt.code, tt.reason)
			}

			for _, rel := range tt.indexed {
				mustDocument(t, snap, filepath.Join(root, filepath.FromSlash(rel)))
			}
			for _, rel := range tt.notIndexed {
				uri := fileURIFromPathForOS(filepath.Join(root, filepath.FromSlash(rel)), runtime.GOOS)
				for _, doc := range snap.Documents {
					if doc.URI == uri {
						t.Fatalf("%s is indexed, want it skipped", rel)
					}
				}
			}
			for _, name := range []string{"Big", "Outside", "Ignored", "Z"} {
				if len(lookupSymbolsByName(snap, name)) > 0 {
					t.Fatalf("symbol %s from a skipped entry is indexed", name)
				}
			}

			mainDoc := mustDocument(t, snap, mainPath)
			sharedDoc := mustDocument(t, snap, sharedPath)
			defs, _, err := m.Definition(context.Background(), QueryDocument{URI: mainDoc.URI, Version: mainDoc.Version}, mustUTF16PositionForSubstring(t, []byte(mainSrc), "User user"))
			if err != nil || len(defs) != 1 || defs[0].URI != sharedDoc.URI {
				t.Fatalf("Definition=%v err=%v, want User in shared.thrift", defs, err)
			}

			sharedDocQuery := QueryDocument{URI: sharedDoc.URI, Version: sharedDoc.Version}
			declPos := mustUTF16PositionForSubstring(t, []byte(sharedSrc), "User {")
			refs, _, refsErr := m.References(context.Background(), sharedDocQuery, declPos, true)
			rename, _, renameErr := m.Rename(context.Background(), sharedDocQuery, declPos, "Person")
			if tt.code == DiagnosticDiscoveryCoverageGap {
				// The skipped entry may reference User, so neither query may
				// answer from what was indexed; both name the skipped entry.
				for name, err := range map[string]error{"References": refsErr, "Rename": renameErr} {
					if !errors.Is(err, ErrWorkspaceIncomplete) || !strings.Contains(err.Error(), tt.reason) {
						t.Fatalf("%s error=%v, want %v naming %q", name, err, ErrWorkspaceIncomplete, tt.reason)
					}
				}
				return
			}
			if refsErr != nil || len(refs) != 2 || refs[0].URI != mainDoc.URI || refs[1].URI != sharedDoc.URI {
				t.Fatalf("References=%v err=%v, want main.thrift and shared.thrift", refs, refsErr)
			}
			if renameErr != nil || rename == nil || len(rename.Documents) != 2 {
				t.Fatalf("Rename=%+v err=%v, want edits in main.thrift and shared.thrift", rename, renameErr)
			}
		})
	}
}

func lookupSymbolsByName(snap *WorkspaceSnapshot, name string) []SymbolID {
	var out []SymbolID
	for qname, ids := range snap.SymbolsByQName {
		if qname.Name == name {
			out = append(out, ids...)
		}
	}
	return out
}
