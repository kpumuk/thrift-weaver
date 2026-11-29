package format

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/testutil"
)

func TestFormattedOutputParsesWithOfficialThriftOracle(t *testing.T) {
	t.Parallel()

	oracle := testutil.RequireThriftOracle(t)
	cases, err := testutil.FormatGoldenCases()
	if err != nil {
		t.Fatalf("FormatGoldenCases: %v", err)
	}

	var ran int
	for _, tc := range cases {
		if reason, skip := oracleSkippedFixtures[tc.Name]; skip {
			// Keep the skip honest: once the compiler accepts the input, the fixture must run.
			if err := oracle.ValidateFile(context.Background(), tc.InputPath); err == nil {
				t.Errorf("%s: official compiler now accepts the input; remove it from oracleSkippedFixtures (%s)", tc.Name, reason)
			}
			continue
		}
		input := testutil.ReadFile(t, tc.InputPath)
		ran++

		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			res, err := Source(context.Background(), input, filepath.Base(tc.InputPath), Options{})
			if err != nil {
				t.Fatalf("Source: %v", err)
			}

			tmpDir := t.TempDir()
			outPath := filepath.Join(tmpDir, filepath.Base(tc.InputPath))
			if err := os.WriteFile(outPath, res.Output, 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			if err := oracle.ValidateFile(context.Background(), outPath); err != nil {
				t.Fatalf("oracle validation failed: %v\noutput:\n%s", err, res.Output)
			}
		})
	}

	if ran == 0 {
		t.Fatal("oracle test did not run any fixture; corpus subset selection is too strict")
	}
}

// oracleSkippedFixtures lists format golden fixtures whose input the official compiler
// rejects before formatting, with the reason. Every other fixture must pass the oracle.
var oracleSkippedFixtures = map[string]string{
	"001_top_level_grouping": `ends "include" with ";", which the compiler grammar rejects, and includes a missing a.thrift`,
}
