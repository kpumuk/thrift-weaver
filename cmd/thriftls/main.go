// Package main provides the thriftls CLI entry point.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/kpumuk/thrift-weaver/internal/lsp"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "thriftls:", err)
		os.Exit(1)
	}
}

type config struct {
	workspaceIndexWorkers int
	workspaceMaxFiles     int
	workspaceMaxFileBytes int64
	stdio                 bool
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, stderr io.Writer) error {
	cfg, err := parseConfig(args, stderr)
	if err != nil {
		return err
	}
	return lsp.NewServerWithOptions(lsp.Options{
		WorkspaceIndexWorkers: cfg.workspaceIndexWorkers,
		WorkspaceMaxFiles:     cfg.workspaceMaxFiles,
		WorkspaceMaxFileBytes: cfg.workspaceMaxFileBytes,
	}).Run(ctx, stdin, stdout)
}

func parseConfig(args []string, stderr io.Writer) (config, error) {
	cfg := config{}
	fs := flag.NewFlagSet("thriftls", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.IntVar(
		&cfg.workspaceIndexWorkers,
		"workspace-index-workers",
		0,
		"number of parallel workspace index parse workers (0 = auto)",
	)
	fs.IntVar(
		&cfg.workspaceMaxFiles,
		"workspace-max-files",
		0,
		"maximum number of .thrift files workspace discovery indexes (0 = default 10000)",
	)
	fs.Int64Var(
		&cfg.workspaceMaxFileBytes,
		"workspace-max-file-bytes",
		0,
		"maximum size in bytes of a .thrift file workspace discovery indexes (0 = default 2 MiB)",
	)
	fs.BoolVar(
		&cfg.stdio,
		"stdio",
		false,
		"serve LSP over stdio (accepted for client compatibility; stdio is always used)",
	)
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if cfg.workspaceIndexWorkers < 0 {
		return config{}, errors.New("--workspace-index-workers must be >= 0")
	}
	if cfg.workspaceMaxFiles < 0 {
		return config{}, errors.New("--workspace-max-files must be >= 0")
	}
	if cfg.workspaceMaxFileBytes < 0 {
		return config{}, errors.New("--workspace-max-file-bytes must be >= 0")
	}
	return cfg, nil
}
