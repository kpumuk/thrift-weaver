package index

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/kpumuk/thrift-weaver/internal/syntax"
)

// fileReadError reports a scanned file that could not be read.
type fileReadError struct {
	path string
	err  error
}

func (e *fileReadError) Error() string {
	return fmt.Sprintf("read %s: %v", e.path, e.err)
}

func (e *fileReadError) Unwrap() error {
	return e.err
}

// summarizeScannedFiles parses the scanned files that changed since cached.
// A file that cannot be read is left out and reported as a coverage gap.
func (m *Manager) summarizeScannedFiles(ctx context.Context, files []scannedFile, cached map[DocumentKey]loadedDiskState) (map[DocumentKey]loadedDiskState, []IndexDiagnostic, error) {
	next := make(map[DocumentKey]loadedDiskState, len(files))
	pending := make([]scannedFile, 0, len(files))
	for _, file := range files {
		if state, ok := cached[file.Key]; ok && sameScannedFileMetadata(state.file, file) {
			next[file.Key] = state
			continue
		}
		pending = append(pending, file)
	}

	states, errs, err := m.parseScannedFiles(ctx, pending)
	if err != nil {
		return nil, nil, err
	}
	var issues []IndexDiagnostic
	for i, state := range states {
		if readErr := errs[i]; readErr != nil {
			issues = append(issues, discoveryIssue(pending[i].Path, DiagnosticDiscoveryCoverageGap, "cannot read file: "+pathErrorReason(readErr.err)))
			continue
		}
		next[pending[i].Key] = state
	}
	return next, issues, nil
}

// parseScannedFiles returns one state per file, or a read error in the same
// slot for a file that could not be read. Any other error fails the batch.
func (m *Manager) parseScannedFiles(ctx context.Context, files []scannedFile) ([]loadedDiskState, []*fileReadError, error) {
	if len(files) == 0 {
		return nil, nil, nil
	}
	workers := 1
	if m != nil {
		workers = min(m.parseWorkers, len(files))
	}
	if workers <= 1 {
		return parseScannedFilesSequential(ctx, files)
	}
	return parseScannedFilesParallel(ctx, files, workers)
}

func parseScannedFilesSequential(ctx context.Context, files []scannedFile) ([]loadedDiskState, []*fileReadError, error) {
	parser := syntax.NewReusableParser()
	defer parser.Close()

	out := make([]loadedDiskState, len(files))
	readErrs := make([]*fileReadError, len(files))
	for i, file := range files {
		state, err := summarizeScannedFile(ctx, parser, file)
		if err != nil {
			if !errors.As(err, &readErrs[i]) {
				return nil, nil, err
			}
			continue
		}
		out[i] = state
	}
	return out, readErrs, nil
}

func parseScannedFilesParallel(ctx context.Context, files []scannedFile, workers int) ([]loadedDiskState, []*fileReadError, error) {
	ctx = contextOrBackground(ctx)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make([]loadedDiskState, len(files))
	readErrs := make([]*fileReadError, len(files))
	errs := make([]error, len(files))
	jobs := make(chan int)

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			parser := syntax.NewReusableParser()
			defer parser.Close()

			for idx := range jobs {
				state, err := summarizeScannedFile(ctx, parser, files[idx])
				if err != nil {
					if errors.As(err, &readErrs[idx]) {
						continue
					}
					errs[idx] = err
					cancel()
					continue
				}
				results[idx] = state
			}
		})
	}

	for i := range files {
		if err := ctx.Err(); err != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			return nil, nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return results, readErrs, nil
}

func summarizeScannedFile(ctx context.Context, parser *syntax.ReusableParser, file scannedFile) (loadedDiskState, error) {
	if err := ctx.Err(); err != nil {
		return loadedDiskState{}, err
	}

	src, err := os.ReadFile(file.Path)
	if err != nil {
		return loadedDiskState{}, &fileReadError{path: file.Path, err: err}
	}

	summary, err := ParseAndSummarizeWithParser(ctx, parser, file.Key, DocumentInput{
		URI:        file.DisplayURI,
		Version:    -1,
		Generation: 0,
		Source:     src,
	})
	if err != nil {
		return loadedDiskState{}, err
	}
	return loadedDiskState{file: file, summary: summary}, nil
}
