package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestRunListsShippedPayloadOnly builds the real commands and checks that the
// SBOM lists what they link, not the module graph of development tools.
func TestRunListsShippedPayloadOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the release commands")
	}
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(repoRoot)

	output := filepath.Join(t.TempDir(), "sbom.cdx.json")
	if err := run(context.Background(), config{
		output:           output,
		version:          "1.2.3",
		npmLockfile:      defaultNPMLockfile,
		treeSitterReadme: defaultTreeSitterReadme,
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var got bom
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}

	if got.BOMFormat != "CycloneDX" || got.SpecVersion != "1.5" {
		t.Fatalf("format=%q spec=%q", got.BOMFormat, got.SpecVersion)
	}
	if root := got.Metadata.Component; root == nil || root.PURL != "pkg:golang/github.com/kpumuk/thrift-weaver@1.2.3" {
		t.Fatalf("root component=%+v", root)
	}

	byName := make(map[string]component)
	for _, c := range got.Components {
		byName[c.Name] = c
	}
	// Linked into every binary: the wasm runtime and its platform package.
	for _, name := range []string{"github.com/tetratelabs/wazero", "golang.org/x/sys"} {
		c, ok := byName[name]
		if !ok {
			t.Errorf("missing linked module %s", name)
			continue
		}
		if !strings.HasPrefix(c.Version, "v") || c.PURL != "pkg:golang/"+name+"@"+c.Version {
			t.Errorf("%s: version=%q purl=%q", name, c.Version, c.PURL)
		}
		if shipped := prop(c, propShippedIn); shipped != "thriftfmt,thriftlint,thriftls" {
			t.Errorf("%s: shippedIn=%q", name, shipped)
		}
	}
	// govulncheck is a go.mod tool dependency; its module graph is not shipped.
	for _, name := range []string{"golang.org/x/vuln", "golang.org/x/tools", "golang.org/x/mod", "golang.org/x/telemetry", "github.com/google/go-cmp"} {
		if _, ok := byName[name]; ok {
			t.Errorf("development-only module %s listed", name)
		}
	}

	wantGo := strings.TrimPrefix(runtime.Version(), "go")
	if c := byName["stdlib"]; c.Version != wantGo || c.PURL != "pkg:golang/stdlib@"+wantGo {
		t.Errorf("stdlib component=%+v, want version %s", c, wantGo)
	}
	if c := byName["tree-sitter"]; c.Pedigree == nil || len(c.Pedigree.Ancestors) != 1 || c.Pedigree.Ancestors[0].Version != "v0.25.0" {
		t.Errorf("tree-sitter component=%+v", c)
	}
	for _, name := range []string{"adm-zip", "tar", "vscode-languageclient", "vscode-jsonrpc", "brace-expansion"} {
		if c, ok := byName[name]; !ok || prop(c, propShippedIn) != "vsix" {
			t.Errorf("missing bundled npm package %s", name)
		}
	}
	for _, name := range []string{"esbuild", "typescript", "@vscode/vsce"} {
		if _, ok := byName[name]; ok {
			t.Errorf("npm dev dependency %s listed", name)
		}
	}
}

func TestReadBinariesRequiresEveryCommand(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"thriftfmt", "thriftls.exe"} {
		//nolint:gosec // Test copies its own executable to fixed names in a temporary directory.
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = readBinaries(dir)
	if err == nil || !strings.Contains(err.Error(), "no thriftlint binary") {
		t.Fatalf("readBinaries err=%v, want missing thriftlint", err)
	}
}

func TestNPMComponentsKeepsProductionPackages(t *testing.T) {
	lockfile := filepath.Join(t.TempDir(), "package-lock.json")
	writeFile(t, lockfile, `{
  "lockfileVersion": 3,
  "packages": {
    "": {"name": "ext", "version": "0.1.0"},
    "node_modules/@scope/prod": {"version": "1.0.0"},
    "node_modules/prod/node_modules/nested": {"version": "2.0.0"},
    "node_modules/nested": {"version": "3.0.0"},
    "node_modules/other/node_modules/nested": {"version": "2.0.0"},
    "node_modules/alias": {"name": "real-name", "version": "4.0.0"},
    "node_modules/opt": {"version": "5.0.0", "optional": true},
    "node_modules/devonly": {"version": "6.0.0", "dev": true},
    "node_modules/devopt": {"version": "7.0.0", "devOptional": true},
    "node_modules/linked": {"resolved": "../linked", "link": true}
  }
}`)
	components, err := npmComponents(lockfile)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]bool)
	for _, c := range components {
		got[c.PURL] = true
	}
	want := []string{
		"pkg:npm/%40scope/prod@1.0.0",
		"pkg:npm/nested@2.0.0",
		"pkg:npm/nested@3.0.0",
		"pkg:npm/real-name@4.0.0",
		"pkg:npm/opt@5.0.0",
	}
	for _, purl := range want {
		if !got[purl] {
			t.Errorf("missing %s", purl)
		}
	}
	if len(components) != len(want) {
		t.Errorf("got %d components %v, want %d", len(components), got, len(want))
	}
}

func TestNPMComponentsRejectsLockfileV1(t *testing.T) {
	lockfile := filepath.Join(t.TempDir(), "package-lock.json")
	writeFile(t, lockfile, `{"lockfileVersion": 1, "dependencies": {"x": {"version": "1.0.0"}}}`)
	if _, err := npmComponents(lockfile); err == nil {
		t.Fatal("expected error for lockfile without packages map")
	}
}

func TestTreeSitterComponentRequiresRecordedSnapshot(t *testing.T) {
	readme := filepath.Join(t.TempDir(), "README.md")
	writeFile(t, readme, "# Vendored Tree-sitter Core\n\nNo snapshot recorded.\n")
	if _, err := treeSitterComponent(readme); err == nil {
		t.Fatal("expected error when README records no snapshot")
	}
}

func TestNewSerialNumber(t *testing.T) {
	serial := newSerialNumber()
	if !strings.HasPrefix(serial, "urn:uuid:") {
		t.Fatalf("serial=%q", serial)
	}
	if len(serial) != len("urn:uuid:00000000-0000-0000-0000-000000000000") {
		t.Fatalf("serial length=%d", len(serial))
	}
}

func prop(c component, name string) string {
	for _, p := range c.Properties {
		if p.Name == name {
			return p.Value
		}
	}
	return ""
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
