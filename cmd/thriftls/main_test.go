package main

import (
	"bytes"
	"testing"
)

func TestParseConfigAcceptsWorkspaceIndexWorkers(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	cfg, err := parseConfig([]string{"--workspace-index-workers", "3"}, &stderr)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.workspaceIndexWorkers != 3 {
		t.Fatalf("workspaceIndexWorkers=%d, want 3", cfg.workspaceIndexWorkers)
	}
}

func TestParseConfigAcceptsWorkspaceLimits(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	cfg, err := parseConfig([]string{"--workspace-max-files", "50000", "--workspace-max-file-bytes", "8388608"}, &stderr)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.workspaceMaxFiles != 50000 || cfg.workspaceMaxFileBytes != 8388608 {
		t.Fatalf("limits=(%d, %d), want (50000, 8388608)", cfg.workspaceMaxFiles, cfg.workspaceMaxFileBytes)
	}
}

func TestParseConfigRejectsNegativeWorkspaceLimits(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"--workspace-max-files", "--workspace-max-file-bytes"} {
		var stderr bytes.Buffer
		_, err := parseConfig([]string{flag, "-1"}, &stderr)
		if err == nil || err.Error() != flag+" must be >= 0" {
			t.Fatalf("parseConfig(%s -1) error=%v, want negative-value rejection", flag, err)
		}
	}
}

func TestParseConfigAcceptsStdioCompatibilityFlag(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	_, err := parseConfig([]string{"--stdio"}, &stderr)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
}

func TestParseConfigRejectsNegativeWorkspaceIndexWorkers(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	_, err := parseConfig([]string{"--workspace-index-workers", "-1"}, &stderr)
	if err == nil || err.Error() != "--workspace-index-workers must be >= 0" {
		t.Fatalf("parseConfig error=%v, want negative-value rejection", err)
	}
}
