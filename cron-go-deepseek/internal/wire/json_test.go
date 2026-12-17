package wire

import (
	"bytes"
	"strings"
	"testing"
)

func TestMarshalJSONPreservesLiteralUTF8AndHTML(t *testing.T) {
	value := struct {
		HTML    string `json:"html"`
		Line    string `json:"line"`
		Literal string `json:"literal"`
		Control string `json:"control"`
		Unicode string `json:"unicode"`
	}{
		HTML:    `<a href="x">&</a>`,
		Line:    "a\u2028b\u2029c",
		Literal: `x\u2028y\u2029z`,
		Control: "\x01",
		Unicode: "ñ😀",
	}
	got, err := MarshalJSON(value)
	if err != nil {
		t.Fatalf("MarshalJSON error: %v", err)
	}
	want := `{"html":"<a href=\"x\">&</a>","line":"a` + "\u2028" + `b` + "\u2029" + `c","literal":"x\\u2028y\\u2029z","control":"\u0001","unicode":"ñ😀"}`
	if string(got) != want {
		t.Fatalf("MarshalJSON =\n got: %q\nwant: %q", got, want)
	}
	if !bytes.Contains(got, []byte{0xe2, 0x80, 0xa8}) || !bytes.Contains(got, []byte{0xe2, 0x80, 0xa9}) {
		t.Fatalf("line separators were escaped: %q", got)
	}
	if strings.Contains(string(got), "\n") {
		t.Fatalf("MarshalJSON emitted trailing newline: %q", got)
	}
}

func TestMarshalJSONPreservesEscapedBackslashesBeforeLineSeparators(t *testing.T) {
	value := []any{`\u2028`, `\\` + "\u2028"}
	got, err := MarshalJSON(value)
	if err != nil {
		t.Fatalf("MarshalJSON error: %v", err)
	}
	want := `["\\u2028","\\\\` + "\u2028" + `"]`
	if string(got) != want {
		t.Fatalf("MarshalJSON = %q, want %q", got, want)
	}
}

func TestMarshalJSONErrorsOnUnsupportedValues(t *testing.T) {
	if _, err := MarshalJSON(map[string]any{"bad": func() {}}); err == nil {
		t.Fatal("expected error for unsupported function value")
	}
}
