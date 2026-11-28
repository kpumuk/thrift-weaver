package format

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/kpumuk/thrift-weaver/internal/lexer"
	"github.com/kpumuk/thrift-weaver/internal/syntax"
	"github.com/kpumuk/thrift-weaver/internal/testutil"
	"github.com/kpumuk/thrift-weaver/internal/text"
)

func FuzzDocumentAndRange(f *testing.F) {
	addFormatSeeds(f)

	f.Fuzz(func(t *testing.T, src []byte) {
		t.Helper()
		if len(src) > 512*1024 {
			t.Skip()
		}

		tree, err := syntax.Parse(context.Background(), src, syntax.ParseOptions{URI: "fuzz.thrift"})
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		defer tree.Close()

		res, err := Document(context.Background(), tree, Options{})
		switch {
		case err == nil:
			assertSameTokens(t, "Document", src, res.Output)
			again, err := Source(context.Background(), res.Output, "fuzz.thrift", Options{})
			if err != nil {
				t.Fatalf("formatting Document output again: %v\ninput:  %q\noutput: %q", err, src, res.Output)
			}
			if !bytes.Equal(again.Output, res.Output) {
				t.Fatalf("Document is not idempotent\ninput:  %q\nfirst:  %q\nsecond: %q", src, res.Output, again.Output)
			}
		case !IsErrUnsafeToFormat(err):
			t.Fatalf("Document unexpected error: %v", err)
		}

		if len(src) == 0 {
			return
		}
		r := fuzzSpan(src)
		rangeRes, err := Range(context.Background(), tree, r, Options{})
		switch {
		case err == nil:
			if len(rangeRes.Edits) > 1 {
				t.Fatalf("Range returned %d edits, want at most 1", len(rangeRes.Edits))
			}
			for _, e := range rangeRes.Edits {
				assertSameTokens(t, "Range", src, slices.Concat(src[:e.Span.Start], e.NewText, src[e.Span.End:]))
			}
		case !IsErrUnsafeToFormat(err):
			t.Fatalf("Range unexpected error: %v", err)
		}
	})
}

// assertSameTokens checks that formatting kept every token the user wrote, in
// order and with the same bytes. Commas and semicolons are skipped because the
// formatter normalizes member separators on valid input.
func assertSameTokens(t *testing.T, op string, src, out []byte) {
	t.Helper()

	want, got := nonSeparatorTokens(src), nonSeparatorTokens(out)
	if !slices.Equal(want, got) {
		t.Fatalf("%s changed the token sequence\ninput:  %q\noutput: %q\ninput tokens:  %q\noutput tokens: %q", op, src, out, want, got)
	}
}

func nonSeparatorTokens(src []byte) []string {
	tokens := lexer.Lex(src).Tokens
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if tok.Kind != lexer.TokenComma && tok.Kind != lexer.TokenSemi && tok.Kind != lexer.TokenEOF {
			out = append(out, string(tok.Bytes(src)))
		}
	}
	return out
}

func addFormatSeeds(f *testing.F) {
	f.Helper()

	for _, s := range [][]byte{
		nil,
		[]byte(""),
		[]byte("struct S {\n  1: string a\n}\n"),
		[]byte("service Demo {\n  void ping(1: i32 id)\n}\n"),
		[]byte("const string X = 'unterminated\n"), // unsafe refusal expected
		[]byte("/* unterminated block comment"),    // unsafe refusal expected
		[]byte("struct T {\n  1: string a\n\n# comment\n  2: string b\n}\n"),
		{0xff, 0xfe, 0xfd},                  // invalid UTF-8 -> unsafe refusal expected
		[]byte("\xEF\xBB\xBFstruct S {}\n"), // UTF-8 BOM at file start
		// Syntax errors that formatting used to rewrite into other tokens (AUDIT-010).
		[]byte("struct User {\n  1: required i64 id,\n  2: optional string name,\n\nenum Role {\n  ADMIN = 1,\n  GUEST = 2,\n}\n"),
		[]byte("const i32 X = 1 / / 2\nconst i32 Y = 3\n"),
		[]byte("const double X = 1 . 5\n"),
	} {
		f.Add(s)
	}

	if cases, err := testutil.FormatGoldenCases(); err == nil {
		for _, c := range cases {
			f.Add(testutil.ReadFile(f, c.InputPath))
		}
	}
}

func fuzzSpan(src []byte) text.Span {
	if len(src) == 0 {
		return text.Span{}
	}
	start := 0
	end := len(src)
	if len(src) >= 1 {
		start = int(src[0]) % len(src)
	}
	if len(src) >= 2 {
		end = int(src[1]) % (len(src) + 1)
	}
	if end < start {
		start, end = end, start
	}
	return text.Span{Start: text.ByteOffset(start), End: text.ByteOffset(end)}
}
