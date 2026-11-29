// Package main generates a CycloneDX SBOM for the shipped release payload:
// the Go modules and toolchain linked into the release binaries, the
// tree-sitter runtime compiled into the embedded parser wasm, and the npm
// packages bundled into the VS Code extension.
package main

import (
	"context"
	"crypto/rand"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"
)

// commands are the release binaries; each must be present in the binaries directory.
var commands = []string{"thriftfmt", "thriftlint", "thriftls"}

const (
	defaultNPMLockfile      = "editors/vscode/package-lock.json"
	defaultTreeSitterReadme = "third_party/tree-sitter/README.md"
	treeSitterVendoredPath  = "third_party/tree-sitter"
	propShippedIn           = "thrift-weaver:shippedIn"
)

type config struct {
	output           string
	version          string
	binariesDir      string
	npmLockfile      string
	treeSitterReadme string
}

type bom struct {
	BOMFormat   string      `json:"bomFormat"`
	SpecVersion string      `json:"specVersion"`
	Serial      string      `json:"serialNumber"`
	Version     int         `json:"version"`
	Metadata    metadata    `json:"metadata"`
	Components  []component `json:"components,omitempty"`
}

type metadata struct {
	Timestamp string     `json:"timestamp,omitempty"`
	Component *component `json:"component,omitempty"`
}

type component struct {
	Type        string     `json:"type"`
	Name        string     `json:"name"`
	Version     string     `json:"version,omitempty"`
	Description string     `json:"description,omitempty"`
	PURL        string     `json:"purl,omitempty"`
	Pedigree    *pedigree  `json:"pedigree,omitempty"`
	Properties  []property `json:"properties,omitempty"`
}

type pedigree struct {
	Ancestors []component `json:"ancestors,omitempty"`
	Notes     string      `json:"notes,omitempty"`
}

type property struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func main() {
	cfg := parseFlags()
	if err := run(context.Background(), cfg); err != nil {
		fmt.Fprintf(os.Stderr, "generate-sbom: %v\n", err)
		os.Exit(1)
	}
}

func parseFlags() config {
	var cfg config
	flag.StringVar(&cfg.output, "output", "", "output path for CycloneDX JSON")
	flag.StringVar(&cfg.version, "version", "", "application version to record for the main module")
	flag.StringVar(&cfg.binariesDir, "binaries-dir", "", "directory searched for built thriftfmt, thriftlint and thriftls binaries (default: build them for the host platform)")
	flag.StringVar(&cfg.npmLockfile, "npm-lockfile", defaultNPMLockfile, "package-lock.json of the VS Code extension")
	flag.StringVar(&cfg.treeSitterReadme, "tree-sitter-readme", defaultTreeSitterReadme, "README recording the vendored tree-sitter runtime snapshot")
	flag.Parse()
	return cfg
}

func run(ctx context.Context, cfg config) error {
	if cfg.output == "" {
		return errors.New("--output is required")
	}

	binariesDir := cfg.binariesDir
	if binariesDir == "" {
		dir, err := os.MkdirTemp("", "generate-sbom-*")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		if err := buildCommands(ctx, dir); err != nil {
			return err
		}
		binariesDir = dir
	}

	out, err := generate(cfg, binariesDir)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(cfg.output, data, 0o600)
}

func generate(cfg config, binariesDir string) (bom, error) {
	infos, err := readBinaries(binariesDir)
	if err != nil {
		return bom{}, err
	}
	root, goComponents, err := goPayload(infos, cfg.version)
	if err != nil {
		return bom{}, err
	}
	treeSitter, err := treeSitterComponent(cfg.treeSitterReadme)
	if err != nil {
		return bom{}, err
	}
	npmComponents, err := npmComponents(cfg.npmLockfile)
	if err != nil {
		return bom{}, err
	}

	components := make([]component, 0, len(goComponents)+1+len(npmComponents))
	components = append(components, goComponents...)
	components = append(components, treeSitter)
	components = append(components, npmComponents...)
	sort.Slice(components, func(i, j int) bool {
		if components[i].PURL != components[j].PURL {
			return components[i].PURL < components[j].PURL
		}
		return components[i].Name < components[j].Name
	})

	return bom{
		BOMFormat:   "CycloneDX",
		SpecVersion: "1.5",
		Serial:      newSerialNumber(),
		Version:     1,
		Metadata: metadata{
			Timestamp: time.Now().UTC().Format(time.RFC3339),
			Component: &root,
		},
		Components: components,
	}, nil
}

func buildCommands(ctx context.Context, dir string) error {
	args := make([]string, 0, 4+len(commands))
	args = append(args, "build", "-buildvcs=false", "-o", dir+string(filepath.Separator))
	for _, name := range commands {
		args = append(args, "./cmd/"+name)
	}
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build: %w", err)
	}
	return nil
}

// readBinaries returns the build info of every release binary under dir,
// keyed by binary path, and fails unless each command was found at least once.
func readBinaries(dir string) (map[string]*debug.BuildInfo, error) {
	infos := make(map[string]*debug.BuildInfo)
	found := make(map[string]bool)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		name := strings.TrimSuffix(entry.Name(), ".exe")
		if !slices.Contains(commands, name) {
			return nil
		}
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read build info from %s: %w", path, err)
		}
		infos[path] = info
		found[name] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, name := range commands {
		if !found[name] {
			return nil, fmt.Errorf("no %s binary found under %s", name, dir)
		}
	}
	return infos, nil
}

// goPayload derives the root component, the Go standard library component and
// the linked Go module components from the binaries' build info.
func goPayload(infos map[string]*debug.BuildInfo, version string) (component, []component, error) {
	var mainPath, goVersion string
	type linked struct {
		module   debug.Module
		binaries map[string]bool
	}
	modules := make(map[string]*linked)
	for path, info := range infos {
		toolchain, _, _ := strings.Cut(info.GoVersion, " ")
		if goVersion == "" {
			goVersion, mainPath = toolchain, info.Main.Path
		}
		if toolchain != goVersion {
			return component{}, nil, fmt.Errorf("%s was built with %s, others with %s", path, toolchain, goVersion)
		}
		if info.Main.Path != mainPath {
			return component{}, nil, fmt.Errorf("%s belongs to module %s, others to %s", path, info.Main.Path, mainPath)
		}
		binary := strings.TrimSuffix(filepath.Base(path), ".exe")
		for _, dep := range info.Deps {
			key := dep.Path + "@" + moduleVersion(*dep)
			if modules[key] == nil {
				modules[key] = &linked{module: *dep, binaries: make(map[string]bool)}
			}
			modules[key].binaries[binary] = true
		}
	}

	if version == "" {
		version = "(devel)"
	}
	root := component{
		Type:    "application",
		Name:    mainPath,
		Version: version,
		PURL:    golangPURL(mainPath, version),
	}

	stdlibVersion := strings.TrimPrefix(goVersion, "go")
	components := []component{{
		Type:        "library",
		Name:        "stdlib",
		Version:     stdlibVersion,
		Description: "Go standard library and runtime, toolchain " + goVersion,
		PURL:        golangPURL("stdlib", stdlibVersion),
		Properties:  []property{{Name: propShippedIn, Value: strings.Join(commands, ",")}},
	}}
	for _, entry := range modules {
		version := moduleVersion(entry.module)
		c := component{
			Type:       "library",
			Name:       entry.module.Path,
			Version:    version,
			PURL:       golangPURL(entry.module.Path, version),
			Properties: []property{{Name: propShippedIn, Value: joinSet(entry.binaries)}},
		}
		if replacement := entry.module.Replace; replacement != nil {
			c.Properties = append(c.Properties,
				property{Name: "thrift-weaver:replace", Value: replacement.Path},
				property{Name: "thrift-weaver:replaceVersion", Value: moduleVersion(*replacement)},
			)
		}
		components = append(components, c)
	}
	return root, components, nil
}

var treeSitterSnapshot = regexp.MustCompile("`github\\.com/tree-sitter/go-tree-sitter` `(v[^`]+)`")

// treeSitterComponent describes the vendored tree-sitter C runtime compiled
// into the embedded parser wasm. The repository records only the
// go-tree-sitter release the sources were copied from, so that release is
// recorded as the ancestor rather than inventing a tree-sitter core version.
func treeSitterComponent(readmePath string) (component, error) {
	data, err := os.ReadFile(readmePath)
	if err != nil {
		return component{}, err
	}
	match := treeSitterSnapshot.FindSubmatch(data)
	if match == nil {
		return component{}, fmt.Errorf("%s does not record a go-tree-sitter source snapshot", readmePath)
	}
	snapshot := string(match[1])
	return component{
		Type:        "library",
		Name:        "tree-sitter",
		Description: "tree-sitter core C runtime, vendored in " + treeSitterVendoredPath + " and compiled into the parser wasm embedded in every binary",
		Pedigree: &pedigree{
			Ancestors: []component{{
				Type:    "library",
				Name:    "github.com/tree-sitter/go-tree-sitter",
				Version: snapshot,
				PURL:    golangPURL("github.com/tree-sitter/go-tree-sitter", snapshot),
			}},
			Notes: "include/ and src/ copied unmodified from github.com/tree-sitter/go-tree-sitter " + snapshot,
		},
		Properties: []property{
			{Name: "thrift-weaver:vendoredPath", Value: treeSitterVendoredPath},
			{Name: propShippedIn, Value: strings.Join(commands, ",")},
		},
	}, nil
}

type npmLockfile struct {
	LockfileVersion int                       `json:"lockfileVersion"`
	Packages        map[string]npmLockPackage `json:"packages"`
}

type npmLockPackage struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Dev         bool   `json:"dev"`
	DevOptional bool   `json:"devOptional"`
	Link        bool   `json:"link"`
}

// npmComponents lists the production packages of the extension lockfile.
// esbuild bundles them into dist/extension.js, the only code shipped in the .vsix.
func npmComponents(lockfilePath string) ([]component, error) {
	data, err := os.ReadFile(lockfilePath)
	if err != nil {
		return nil, err
	}
	var lock npmLockfile
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, fmt.Errorf("parse %s: %w", lockfilePath, err)
	}
	if lock.LockfileVersion < 2 || lock.Packages == nil {
		return nil, fmt.Errorf("%s: lockfileVersion %d has no packages map", lockfilePath, lock.LockfileVersion)
	}

	seen := make(map[string]bool)
	var components []component
	for key, pkg := range lock.Packages {
		if key == "" || pkg.Dev || pkg.DevOptional || pkg.Link {
			continue
		}
		name := pkg.Name
		if name == "" {
			_, name, _ = strings.CutLast(key, "node_modules/")
		}
		if name == "" || pkg.Version == "" {
			return nil, fmt.Errorf("%s: package %q has no name or version", lockfilePath, key)
		}
		purl := npmPURL(name, pkg.Version)
		if seen[purl] {
			continue
		}
		seen[purl] = true
		components = append(components, component{
			Type:       "library",
			Name:       name,
			Version:    pkg.Version,
			PURL:       purl,
			Properties: []property{{Name: propShippedIn, Value: "vsix"}},
		})
	}
	return components, nil
}

func npmPURL(name, version string) string {
	return "pkg:npm/" + strings.Replace(name, "@", "%40", 1) + "@" + version
}

func moduleVersion(module debug.Module) string {
	if module.Replace != nil && module.Replace.Version != "" {
		return module.Replace.Version
	}
	if module.Version != "" {
		return module.Version
	}
	return "unknown"
}

func golangPURL(path, version string) string {
	return fmt.Sprintf("pkg:golang/%s@%s", path, version)
}

func joinSet(set map[string]bool) string {
	values := make([]string, 0, len(set))
	for value := range set {
		values = append(values, value)
	}
	sort.Strings(values)
	return strings.Join(values, ",")
}

func newSerialNumber() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf(
		"urn:uuid:%08x-%04x-%04x-%04x-%012x",
		uint32(buf[0])<<24|uint32(buf[1])<<16|uint32(buf[2])<<8|uint32(buf[3]),
		uint16(buf[4])<<8|uint16(buf[5]),
		uint16(buf[6])<<8|uint16(buf[7]),
		uint16(buf[8])<<8|uint16(buf[9]),
		uint64(buf[10])<<40|uint64(buf[11])<<32|uint64(buf[12])<<24|uint64(buf[13])<<16|uint64(buf[14])<<8|uint64(buf[15]),
	)
}
