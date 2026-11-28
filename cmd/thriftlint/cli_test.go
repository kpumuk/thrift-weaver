package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/lint"
)

func TestRunRejectsInvalidArgs(t *testing.T) {
	t.Parallel()

	var out, err bytes.Buffer
	code := run(context.Background(), strings.NewReader(""), &out, &err, []string{"--stdin", "file.thrift"})
	if code != exitInternal {
		t.Fatalf("exit code = %d, want %d", code, exitInternal)
	}
	if !strings.Contains(err.String(), "positional file path is not allowed with --stdin") {
		t.Fatalf("stderr missing validation message: %q", err.String())
	}
}

func TestRunNoDiagnosticsExitOK(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "valid.thrift")
	if err := os.WriteFile(path, []byte("struct S {\n  1: string name,\n}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var out, errb bytes.Buffer
	code := run(context.Background(), strings.NewReader(""), &out, &errb, []string{path})
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, errb.String())
	}
	if out.Len() != 0 || errb.Len() != 0 {
		t.Fatalf("expected no output for clean file; stdout=%q stderr=%q", out.String(), errb.String())
	}
}

func TestRunIssuesExitAndTextDiagnostics(t *testing.T) {
	t.Parallel()

	var out, errb bytes.Buffer
	src := "struct S {\n  string name xsd_optional,\n}\n"
	code := run(context.Background(), strings.NewReader(src), &out, &errb, []string{"--stdin", "--assume-filename", "stdin.thrift"})
	if code != exitIssues {
		t.Fatalf("exit code = %d, want %d", code, exitIssues)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected stdout for text diagnostics: %q", out.String())
	}
	stderr := errb.String()
	if !strings.Contains(stderr, "LINT_FIELD_ID_REQUIRED") {
		t.Fatalf("missing field-id diagnostic in stderr: %q", stderr)
	}
	if !strings.Contains(stderr, "LINT_DEPRECATED_FIELD_XSD_OPTIONAL") {
		t.Fatalf("missing deprecated-field diagnostic in stderr: %q", stderr)
	}
}

func TestRunJSONDiagnostics(t *testing.T) {
	t.Parallel()

	var out, errb bytes.Buffer
	src := "struct S {\n  string name,\n}\n"
	code := run(context.Background(), strings.NewReader(src), &out, &errb, []string{"--stdin", "--format", "json"})
	if code != exitIssues {
		t.Fatalf("exit code = %d, want %d", code, exitIssues)
	}
	if errb.Len() != 0 {
		t.Fatalf("expected empty stderr for json mode, got %q", errb.String())
	}

	var payload []diagnosticJSON
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("json.Unmarshal: %v; payload=%q", err, out.String())
	}
	if len(payload) == 0 {
		t.Fatalf("expected diagnostics in json payload: %q", out.String())
	}
	if payload[0].Code == "" || payload[0].Message == "" {
		t.Fatalf("unexpected diagnostic payload: %+v", payload[0])
	}
}

func TestRunPathDefaultsToCrossFileTransitive(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	path := filepath.Join(root, "main.thrift")
	if err := os.WriteFile(path, []byte("include \"missing.thrift\"\n\nstruct Holder {\n  1: missing.User user,\n}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var out, errb bytes.Buffer
	code := run(context.Background(), strings.NewReader(""), &out, &errb, []string{path})
	if code != exitIssues {
		t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitIssues, errb.String())
	}
	if !strings.Contains(errb.String(), string(lint.DiagnosticIncludeTargetUnknown)) {
		t.Fatalf("stderr missing %s: %q", lint.DiagnosticIncludeTargetUnknown, errb.String())
	}
}

func TestRunPathCrossFileResolvesIncludes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    []string
		include string
		setup   func(t *testing.T, root string)
		// wantStderr is a warning that must name the skipped entry.
		wantStderr string
		// wantNoWarning requires that nothing was skipped.
		wantNoWarning bool
	}{
		{
			name:    "sibling include",
			include: "types.thrift",
		},
		{
			name:    "git-ignored include",
			include: "gen/types.thrift",
			setup: func(t *testing.T, root string) {
				t.Helper()
				writeTestFile(t, filepath.Join(root, ".gitignore"), "gen/\n")
			},
		},
		{
			name:    "broken unrelated neighbour",
			include: "types.thrift",
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.Symlink(filepath.Join(root, "missing-target.thrift"), filepath.Join(root, "dangling.thrift")); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
		},
		{
			name:    "workspace mode",
			args:    []string{"--cross-file", "workspace"},
			include: "types.thrift",
		},
		{
			name:    "workspace mode skips dangling symlink",
			args:    []string{"--cross-file", "workspace"},
			include: "types.thrift",
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.Symlink(filepath.Join(root, "missing-target.thrift"), filepath.Join(root, "dangling.thrift")); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
			wantStderr: "dangling.thrift: symlink target does not exist",
		},
		{
			name:    "workspace mode skips oversized file",
			args:    []string{"--cross-file", "workspace"},
			include: "types.thrift",
			setup: func(t *testing.T, root string) {
				t.Helper()
				writeTestFile(t, filepath.Join(root, "big.thrift"), strings.Repeat(" ", 2800000))
			},
			wantStderr: "big.thrift: file exceeds size limit (2800000 > 2097152 bytes)",
		},
		{
			name:    "workspace mode with a raised size limit",
			args:    []string{"--cross-file", "workspace", "--workspace-max-file-bytes", "3000000"},
			include: "types.thrift",
			setup: func(t *testing.T, root string) {
				t.Helper()
				writeTestFile(t, filepath.Join(root, "big.thrift"), strings.Repeat(" ", 2800000))
			},
			wantNoWarning: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if tt.setup != nil {
				tt.setup(t, root)
			}
			writeTestFile(t, filepath.Join(root, filepath.FromSlash(tt.include)), "struct User {\n  1: string name,\n}\n")
			path := filepath.Join(root, "main.thrift")
			writeTestFile(t, path, "include \""+tt.include+"\"\n\nstruct Holder {\n  1: types.User user,\n}\n")

			var out, errb bytes.Buffer
			code := run(context.Background(), strings.NewReader(""), &out, &errb, append(tt.args, path))
			if code != exitOK {
				t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, errb.String())
			}
			// Discovery reports paths under the resolved root (macOS /var is a symlink).
			resolvedRoot, err := filepath.EvalSymlinks(root)
			if err != nil {
				t.Fatalf("EvalSymlinks: %v", err)
			}
			if tt.wantStderr != "" && !strings.Contains(errb.String(), "thriftlint: warning: workspace discovery skipped "+filepath.Join(resolvedRoot, tt.wantStderr)) {
				t.Fatalf("stderr=%q, want a warning containing %q", errb.String(), tt.wantStderr)
			}
			if tt.wantNoWarning && strings.Contains(errb.String(), "warning") {
				t.Fatalf("stderr=%q, want no warning", errb.String())
			}
		})
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestRunRejectsNegativeWorkspaceLimits(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"--workspace-max-files", "--workspace-max-file-bytes"} {
		var out, errb bytes.Buffer
		code := run(context.Background(), strings.NewReader(""), &out, &errb, []string{flag, "-1", "main.thrift"})
		if code != exitInternal || !strings.Contains(errb.String(), flag+" must be >= 0") {
			t.Fatalf("%s -1: exit=%d stderr=%q, want rejection", flag, code, errb.String())
		}
	}
}

func TestRunStdinDefaultsToCrossFileOff(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	assumePath := filepath.Join(root, "stdin.thrift")
	src := "include \"missing.thrift\"\n\nstruct Holder {\n  1: missing.User user,\n}\n"

	var out, errb bytes.Buffer
	code := run(context.Background(), strings.NewReader(src), &out, &errb, []string{"--stdin", "--assume-filename", assumePath})
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d; stderr=%q", code, exitOK, errb.String())
	}
}

func TestRunCrossFileWorkspaceRequiresRootForStdin(t *testing.T) {
	t.Parallel()

	var out, errb bytes.Buffer
	code := run(context.Background(), strings.NewReader("struct S {}\n"), &out, &errb, []string{"--stdin", "--cross-file", "workspace", "--assume-filename", "stdin.thrift"})
	if code != exitInternal {
		t.Fatalf("exit code = %d, want %d", code, exitInternal)
	}
	if !strings.Contains(errb.String(), "--workspace-root is required") {
		t.Fatalf("stderr missing workspace-root validation: %q", errb.String())
	}
}
