package format

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/syntax"
	"github.com/kpumuk/thrift-weaver/internal/text"
)

func TestNormalizeOptionsDefaultsAndValidation(t *testing.T) {
	t.Parallel()

	got, err := normalizeOptions(Options{})
	if err != nil {
		t.Fatalf("normalizeOptions default: %v", err)
	}
	if got.LineWidth != defaultLineWidth {
		t.Fatalf("LineWidth = %d, want %d", got.LineWidth, defaultLineWidth)
	}
	if got.Indent != defaultIndent {
		t.Fatalf("Indent = %q, want %q", got.Indent, defaultIndent)
	}
	if got.MaxBlankLines != defaultMaxBlankLines {
		t.Fatalf("MaxBlankLines = %d, want %d", got.MaxBlankLines, defaultMaxBlankLines)
	}

	if _, err := normalizeOptions(Options{LineWidth: -1}); err == nil {
		t.Fatal("expected error for negative LineWidth")
	}
	if _, err := normalizeOptions(Options{MaxBlankLines: -1}); err == nil {
		t.Fatal("expected error for negative MaxBlankLines")
	}
}

func TestDocumentPreservesBOMAndReportsMixedNewlines(t *testing.T) {
	t.Parallel()

	src := []byte("\xEF\xBB\xBFconst i32 x = 1\r\nconst i32 y = 2\n")
	tree, err := syntax.Parse(context.Background(), src, syntax.ParseOptions{URI: "test.thrift"})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	res, err := Document(context.Background(), tree, Options{})
	if err != nil {
		t.Fatalf("Document: %v", err)
	}
	want := []byte("\xEF\xBB\xBFconst i32 x = 1\nconst i32 y = 2\n")
	if !bytes.Equal(res.Output, want) {
		t.Fatalf("output = %q, want %q (exactly one BOM)", res.Output, want)
	}

	again, err := syntax.Parse(context.Background(), res.Output, syntax.ParseOptions{URI: "test.thrift"})
	if err != nil {
		t.Fatalf("Parse formatted output: %v", err)
	}
	res2, err := Document(context.Background(), again, Options{})
	if err != nil {
		t.Fatalf("Document formatted output: %v", err)
	}
	if !bytes.Equal(res2.Output, res.Output) {
		t.Fatalf("fmt(fmt(x)) = %q, want fmt(x) = %q", res2.Output, res.Output)
	}

	var sawMixed bool
	for _, d := range res.Diagnostics {
		if d.Code == DiagnosticFormatterMixedNewlines {
			sawMixed = true
			break
		}
	}
	if !sawMixed {
		t.Fatal("expected mixed newline formatter diagnostic")
	}
}

func TestDocumentRefusesInvalidUTF8(t *testing.T) {
	t.Parallel()

	tree := &syntax.Tree{Source: []byte{0xff}}
	res, err := Document(context.Background(), tree, Options{})
	if err == nil {
		t.Fatal("expected ErrUnsafeToFormat")
	}
	if !IsErrUnsafeToFormat(err) {
		t.Fatalf("unexpected error type: %T %v", err, err)
	}

	var unsafe *ErrUnsafeToFormat
	if !AsUnsafeToFormat(err, &unsafe) {
		t.Fatal("AsUnsafeToFormat = false")
	}
	if unsafe.Reason != UnsafeReasonInvalidUTF8 {
		t.Fatalf("unsafe reason = %q, want %q", unsafe.Reason, UnsafeReasonInvalidUTF8)
	}

	var sawInvalidUTF8 bool
	for _, d := range res.Diagnostics {
		if d.Code == DiagnosticFormatterInvalidUTF8 {
			sawInvalidUTF8 = true
			break
		}
	}
	if !sawInvalidUTF8 {
		t.Fatal("expected invalid UTF-8 formatter diagnostic")
	}
}

func TestSourceRefusesUnsafeSyntaxAndReturnsDiagnostics(t *testing.T) {
	t.Parallel()

	res, err := Source(context.Background(), []byte("const string X = 'unterminated\n"), "test.thrift", Options{})
	if err == nil {
		t.Fatal("expected unsafe formatting refusal")
	}
	if !IsErrUnsafeToFormat(err) {
		t.Fatalf("expected ErrUnsafeToFormat, got %T %v", err, err)
	}

	var unsafe *ErrUnsafeToFormat
	if !AsUnsafeToFormat(err, &unsafe) {
		t.Fatal("AsUnsafeToFormat = false")
	}
	if unsafe.Reason != UnsafeReasonSyntaxErrors {
		t.Fatalf("unsafe reason = %q, want %q", unsafe.Reason, UnsafeReasonSyntaxErrors)
	}
	if len(res.Diagnostics) == 0 {
		t.Fatal("expected parse diagnostics in result")
	}
}

func TestDocumentAndRangeRefuseFilesWithSyntaxErrors(t *testing.T) {
	t.Parallel()

	// Before refusal, each of these formatted with exit 0 into code the user
	// never wrote: an inserted comma, "/ / 2" turned into a comment, and
	// "1 . 5" merged into one float literal.
	for name, src := range map[string]string{
		"missing_closing_brace": "struct User {\n  1: required i64 id,\n  2: optional string name,\n\nenum Role {\n  ADMIN = 1,\n  GUEST = 2,\n}\n",
		"spaced_slashes":        "const i32 X = 1 / / 2\nconst i32 Y = 3\n",
		"spaced_float":          "const double X = 1 . 5\n",
		"unclosed_struct":       "struct X {",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tree, err := syntax.Parse(context.Background(), []byte(src), syntax.ParseOptions{URI: "test.thrift"})
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			defer tree.Close()

			res, err := Document(context.Background(), tree, Options{})
			assertSyntaxRefusal(t, "Document", err, res.Diagnostics)
			if res.Output != nil {
				t.Fatalf("Document output = %q, want none", res.Output)
			}

			// The last line is valid on its own; the refusal covers the whole file.
			lastLine := strings.LastIndex(strings.TrimSuffix(src, "\n"), "\n") + 1
			r := text.Span{Start: text.ByteOffset(lastLine), End: text.ByteOffset(len(src))}
			rangeRes, err := Range(context.Background(), tree, r, Options{})
			assertSyntaxRefusal(t, "Range", err, rangeRes.Diagnostics)
			if len(rangeRes.Edits) != 0 {
				t.Fatalf("Range edits = %+v, want none", rangeRes.Edits)
			}
		})
	}
}

func assertSyntaxRefusal(t *testing.T, op string, err error, diags []syntax.Diagnostic) {
	t.Helper()

	var unsafe *ErrUnsafeToFormat
	if !AsUnsafeToFormat(err, &unsafe) {
		t.Fatalf("%s error = %v, want ErrUnsafeToFormat", op, err)
	}
	if unsafe.Reason != UnsafeReasonSyntaxErrors {
		t.Fatalf("%s unsafe reason = %q, want %q", op, unsafe.Reason, UnsafeReasonSyntaxErrors)
	}
	for _, d := range diags {
		if d.Source == "parser" && d.Severity == syntax.SeverityError {
			return
		}
	}
	t.Fatalf("%s diagnostics = %+v, want a parser error", op, diags)
}

func TestRangeReturnsNoEditsForSafeInputTrackA(t *testing.T) {
	t.Parallel()

	src := []byte("const i32 X = 1;\n")
	tree, err := syntax.Parse(context.Background(), src, syntax.ParseOptions{URI: "test.thrift"})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	start := bytes.Index(src, []byte("X"))
	r := text.Span{Start: text.ByteOffset(start), End: text.ByteOffset(start + 1)}

	res, err := Range(context.Background(), tree, r, Options{})
	if err != nil {
		t.Fatalf("Range: %v", err)
	}
	if len(res.Edits) != 0 {
		t.Fatalf("expected no edits for already-formatted declaration range, got %d", len(res.Edits))
	}
}
