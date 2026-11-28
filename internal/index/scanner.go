package index

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/kpumuk/thrift-weaver/internal/syntax"
	"github.com/kpumuk/thrift-weaver/internal/text"
)

type scannedFile struct {
	Path       string
	DisplayURI string
	Key        DocumentKey
	Size       int64
	ModTime    time.Time
}

type scanWorkspaceResult struct {
	files                 []scannedFile
	gitIgnoreSkippedPaths int
	// issues lists the entries discovery skipped, sorted. Entries whose
	// content may hold declarations or references carry
	// DiagnosticDiscoveryCoverageGap; the rest carry
	// DiagnosticDiscoveryEntrySkipped.
	issues []IndexDiagnostic
}

// workspaceScan holds the state of one scanWorkspace walk. A bad entry is
// skipped and recorded as an issue instead of aborting the walk.
type workspaceScan struct {
	allowedRoots  []string
	maxFiles      int
	maxFileBytes  int64
	matchersByDir map[string][]*gitIgnoreMatcher
	seen          map[DocumentKey]struct{}
	result        scanWorkspaceResult
	limitReached  bool
}

func scanWorkspace(ctx context.Context, roots []string, includeDirs []string, maxFiles int, maxFileBytes int64) (scanWorkspaceResult, error) {
	dirs, err := scanDirectories(roots, includeDirs)
	if err != nil {
		return scanWorkspaceResult{}, err
	}
	allowedRoots, err := canonicalScanRoots(dirs)
	if err != nil {
		return scanWorkspaceResult{}, err
	}

	s := &workspaceScan{
		allowedRoots: allowedRoots,
		maxFiles:     maxFiles,
		maxFileBytes: maxFileBytes,
		seen:         make(map[DocumentKey]struct{}),
		result:       scanWorkspaceResult{files: make([]scannedFile, 0, 16)},
	}
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return scanWorkspaceResult{}, err
		}

		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			// A configured root that exists but cannot be reached is a
			// configuration error, not a stray entry.
			return scanWorkspaceResult{}, err
		}
		if !info.IsDir() {
			continue
		}

		s.matchersByDir = make(map[string][]*gitIgnoreMatcher)
		s.matchersByDir[dir] = s.gitIgnoreMatchersForDir(dir, nil)
		err = filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if s.limitReached {
				return filepath.SkipAll
			}
			if walkErr != nil {
				// WalkDir reports a directory it cannot list after visiting it.
				s.coverageGap(path, "cannot read directory: "+pathErrorReason(walkErr))
				if d != nil && d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return s.walkDir(path, dir, d.Name())
			}
			return s.walkFile(path, d)
		})
		if err != nil {
			return scanWorkspaceResult{}, err
		}
		if s.limitReached {
			break
		}
	}

	slices.SortFunc(s.result.files, func(a, b scannedFile) int {
		switch {
		case a.Key < b.Key:
			return -1
		case a.Key > b.Key:
			return 1
		default:
			return 0
		}
	})
	sortDiagnostics(s.result.issues)
	return s.result, nil
}

// coverageGap records a skipped entry whose content may hold declarations or
// references, so queries that need every workspace file cannot be exact.
func (s *workspaceScan) coverageGap(path, reason string) {
	s.record(path, DiagnosticDiscoveryCoverageGap, reason)
}

// skipped records a skipped entry that cannot hold indexable content.
func (s *workspaceScan) skipped(path, reason string) {
	s.record(path, DiagnosticDiscoveryEntrySkipped, reason)
}

// record adds an issue unless indexed files and recorded issues have used up
// maxFiles; then it stops the scan instead, so bad entries cannot make the
// walk record without bound.
func (s *workspaceScan) record(path, code, reason string) {
	if s.limitReached {
		return
	}
	if s.budgetSpent() {
		s.stopAt(path)
		return
	}
	s.result.issues = append(s.result.issues, discoveryIssue(path, code, reason))
}

func (s *workspaceScan) budgetSpent() bool {
	return len(s.result.files)+len(s.result.issues) >= s.maxFiles
}

// stopAt ends the scan at path and records it as the first entry left out,
// so queries that need every file stay exact.
func (s *workspaceScan) stopAt(path string) {
	s.limitReached = true
	s.result.issues = append(s.result.issues, discoveryIssue(path, DiagnosticDiscoveryCoverageGap,
		fmt.Sprintf("workspace file limit reached (maxFiles=%d, counting skipped entries); this and any later entries are not indexed, raise the workspace file limit to index them", s.maxFiles)))
}

func discoveryIssue(path, code, reason string) IndexDiagnostic {
	return newDiagnostic(
		fileURIFromPathForOS(filepath.Clean(path), runtime.GOOS),
		code,
		fmt.Sprintf("workspace discovery skipped %s: %s", path, reason),
		syntax.SeverityWarning,
		text.Span{},
	)
}

// pathErrorReason returns the cause of err without the path that the issue
// message already names.
func pathErrorReason(err error) string {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err.Error()
	}
	return err.Error()
}

func scanDirectories(roots []string, includeDirs []string) ([]string, error) {
	out := make([]string, 0, len(roots)+len(includeDirs))
	seen := make(map[string]struct{})

	addDir := func(dir string) error {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return nil
		}
		abs, err := normalizeRuntimePath(dir)
		if err != nil {
			return err
		}
		if _, ok := seen[abs]; ok {
			return nil
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
		return nil
	}

	for _, root := range roots {
		if err := addDir(root); err != nil {
			return nil, err
		}
	}
	for _, inc := range includeDirs {
		if filepath.IsAbs(inc) {
			if err := addDir(inc); err != nil {
				return nil, err
			}
			continue
		}
		for _, root := range roots {
			if err := addDir(filepath.Join(root, inc)); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func isIgnoredWorkspaceDir(name string) bool {
	switch name {
	case ".git", ".hg", ".svn", ".idea", ".vscode":
		return true
	default:
		return false
	}
}

func canonicalScanRoots(dirs []string) ([]string, error) {
	out := make([]string, 0, len(dirs))
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		abs, err := normalizeRuntimePath(dir)
		if err != nil {
			return nil, err
		}
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		out = append(out, abs)
	}
	return out, nil
}

func pathWithinAnyRoot(path string, roots []string) bool {
	for _, root := range roots {
		if pathWithinRoot(path, root) {
			return true
		}
	}
	return false
}

func pathWithinRoot(path string, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (s *workspaceScan) walkDir(path string, root string, name string) error {
	if path != root && isIgnoredWorkspaceDir(name) {
		return filepath.SkipDir
	}
	if path == root {
		return nil
	}

	matchers := s.matchersByDir[filepath.Dir(path)]
	if matchesGitIgnore(matchers, path, true) {
		s.result.gitIgnoreSkippedPaths++
		return filepath.SkipDir
	}

	s.matchersByDir[path] = s.gitIgnoreMatchersForDir(path, matchers)
	return nil
}

func (s *workspaceScan) walkFile(path string, d os.DirEntry) error {
	if matchesGitIgnore(s.matchersByDir[filepath.Dir(path)], path, false) {
		s.result.gitIgnoreSkippedPaths++
		return nil
	}
	if filepath.Ext(d.Name()) != ".thrift" {
		return nil
	}
	if s.budgetSpent() {
		s.stopAt(path)
		return filepath.SkipAll
	}

	info, ok := s.entryInfo(path, d)
	if !ok {
		return nil
	}

	resolvedPath, displayURI, key, err := canonicalizeScannedWorkspacePath(path, d)
	if err != nil {
		s.coverageGap(path, "cannot resolve path: "+err.Error())
		//nolint:nilerr // the entry is recorded as a coverage gap and the walk continues
		return nil
	}
	if !pathWithinAnyRoot(resolvedPath, s.allowedRoots) {
		s.skipped(path, "resolves outside the workspace roots")
		return nil
	}
	if s.maxFileBytes > 0 && info.Size() > s.maxFileBytes {
		s.coverageGap(path, fmt.Sprintf("file exceeds size limit (%d > %d bytes), raise the workspace file size limit to index it", info.Size(), s.maxFileBytes))
		return nil
	}
	if _, ok := s.seen[key]; ok {
		return nil
	}

	s.seen[key] = struct{}{}
	s.result.files = append(s.result.files, scannedFile{
		Path:       resolvedPath,
		DisplayURI: displayURI,
		Key:        key,
		Size:       info.Size(),
		ModTime:    info.ModTime(),
	})
	return nil
}

// entryInfo returns the file info of a .thrift entry, following a symlink to
// its target so the size limit applies to the bytes that would be read. It
// returns false for an entry to skip, after recording why when that matters.
func (s *workspaceScan) entryInfo(path string, d os.DirEntry) (os.FileInfo, bool) {
	if d.Type()&os.ModeSymlink == 0 {
		info, err := d.Info()
		switch {
		case err == nil:
			return info, true
		case os.IsNotExist(err):
			// Removed during the walk.
		default:
			s.coverageGap(path, "cannot stat file: "+pathErrorReason(err))
		}
		return nil, false
	}

	info, err := os.Stat(path)
	switch {
	case os.IsNotExist(err):
		s.skipped(path, "symlink target does not exist")
	case err != nil:
		s.coverageGap(path, "cannot stat symlink target: "+pathErrorReason(err))
	case info.IsDir():
		// A symlink to a directory is not followed.
	default:
		return info, true
	}
	return nil, false
}

func canonicalizeScannedWorkspacePath(path string, d os.DirEntry) (resolvedPath string, displayURI string, key DocumentKey, err error) {
	resolvedPath = filepath.Clean(path)
	if d == nil || d.Type()&os.ModeSymlink != 0 {
		displayURI, key, err = CanonicalizeDocumentURI(resolvedPath)
		if err != nil {
			return "", "", "", err
		}
		resolvedPath, err = filePathFromDocumentURI(displayURI)
		if err != nil {
			return "", "", "", err
		}
		return resolvedPath, displayURI, key, nil
	}

	displayURI = fileURIFromPathForOS(resolvedPath, runtime.GOOS)
	key = documentKeyForDisplayURIWithCase(displayURI, runtimeCaseInsensitive)
	return resolvedPath, displayURI, key, nil
}

type gitIgnoreMatcher struct {
	baseDir string
	rules   []gitIgnoreRule
}

type gitIgnoreRule struct {
	anchored bool
	dirOnly  bool
	negated  bool
	hasSlash bool
	regex    *regexp.Regexp
}

func (s *workspaceScan) gitIgnoreMatchersForDir(dir string, inherited []*gitIgnoreMatcher) []*gitIgnoreMatcher {
	out := slices.Clone(inherited)
	matcher := s.readGitIgnoreMatcher(dir)
	if matcher == nil {
		return out
	}
	return append(out, matcher)
}

// readGitIgnoreMatcher loads dir/.gitignore. Like git, it ignores a file it
// cannot read and a pattern it cannot parse, and records each as an issue.
// An unreadable file or an unparseable negation is a coverage gap: it could
// re-include a file that another rule excludes.
func (s *workspaceScan) readGitIgnoreMatcher(dir string) *gitIgnoreMatcher {
	path := filepath.Join(dir, ".gitignore")
	src, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) && dirReadable(dir) {
			s.coverageGap(path, "cannot read .gitignore, so its rules are not applied: "+pathErrorReason(err))
		}
		return nil
	}

	lines := strings.Split(string(src), "\n")
	rules := make([]gitIgnoreRule, 0, len(lines))
	for i, raw := range lines {
		rule, ok, err := parseGitIgnoreRule(raw)
		if err != nil {
			pattern := strings.TrimSpace(raw)
			code := DiagnosticDiscoveryEntrySkipped
			if strings.HasPrefix(pattern, "!") {
				// The parser rejects some patterns git accepts, and a dropped
				// negation could hide a file that git includes.
				code = DiagnosticDiscoveryCoverageGap
			}
			s.record(path, code, fmt.Sprintf("line %d: invalid pattern %q is not applied: %v", i+1, pattern, err))
			continue
		}
		if ok {
			rules = append(rules, rule)
		}
	}
	if len(rules) == 0 {
		return nil
	}
	return &gitIgnoreMatcher{baseDir: dir, rules: rules}
}

// dirReadable reports whether dir can be opened. The walk reports a directory
// it cannot read, so its .gitignore needs no issue of its own.
func dirReadable(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func parseGitIgnoreRule(raw string) (gitIgnoreRule, bool, error) {
	line := strings.TrimSpace(raw)
	if line == "" || strings.HasPrefix(line, "#") {
		return gitIgnoreRule{}, false, nil
	}

	negated := strings.HasPrefix(line, "!")
	if negated {
		line = strings.TrimSpace(strings.TrimPrefix(line, "!"))
	}
	if line == "" {
		return gitIgnoreRule{}, false, nil
	}

	anchored := strings.HasPrefix(line, "/")
	line = strings.TrimPrefix(line, "/")
	dirOnly := strings.HasSuffix(line, "/")
	line = strings.TrimSuffix(line, "/")
	if line == "" {
		return gitIgnoreRule{}, false, nil
	}

	regex, err := regexp.Compile(globPatternToRegex(line))
	if err != nil {
		return gitIgnoreRule{}, false, err
	}
	return gitIgnoreRule{
		anchored: anchored,
		dirOnly:  dirOnly,
		negated:  negated,
		hasSlash: strings.Contains(line, "/"),
		regex:    regex,
	}, true, nil
}

func matchesGitIgnore(matchers []*gitIgnoreMatcher, candidate string, isDir bool) bool {
	ignored := false
	for _, matcher := range matchers {
		rel, err := filepath.Rel(matcher.baseDir, candidate)
		if err != nil {
			continue
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}

		rel = filepath.ToSlash(rel)
		for _, rule := range matcher.rules {
			if !rule.matches(rel, isDir) {
				continue
			}
			ignored = !rule.negated
		}
	}
	return ignored
}

func (r gitIgnoreRule) matches(rel string, isDir bool) bool {
	if rel == "" || (r.dirOnly && !isDir) || r.regex == nil {
		return false
	}
	if r.hasSlash {
		return r.regex.MatchString(rel)
	}

	if r.anchored {
		segment, _, found := strings.Cut(rel, "/")
		if !found {
			segment = rel
		}
		return r.regex.MatchString(segment)
	}

	return slices.ContainsFunc(strings.Split(rel, "/"), func(segment string) bool {
		return r.regex.MatchString(segment)
	})
}

func globPatternToRegex(pattern string) string {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch ch := pattern[i]; ch {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				b.WriteString(".*")
				i++
				continue
			}
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		case '.', '+', '(', ')', '|', '^', '$', '{', '}', '\\':
			b.WriteByte('\\')
			b.WriteByte(ch)
		case '/':
			b.WriteByte('/')
		default:
			b.WriteByte(ch)
		}
	}
	b.WriteString("$")
	return b.String()
}
