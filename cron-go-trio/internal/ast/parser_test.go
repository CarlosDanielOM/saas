package ast

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestSyntaxErrors(t *testing.T) {
	s := NewSyntax()
	for _, src := range []string{"$(user", "%(x", `"unterminated`, "%[one,two"} {
		if err := s.Parse(src).Error; !strings.Contains(strings.ToLower(err), "unclosed") {
			t.Errorf("%q: error %q", src, err)
		}
	}
	for _, src := range []string{"$(user))", "%(x])", "*(1 + 2))"} {
		if err := s.Parse(src).Error; !strings.Contains(strings.ToLower(err), "unexpected closing") {
			t.Errorf("%q: error %q", src, err)
		}
	}
	for _, src := range []string{"$(say score (5-3))", "%(items[0])", "$(say https://example.com/path)", "$(say ¿qué tal? 🎉)"} {
		if err := s.Parse(src).Error; err != "" {
			t.Errorf("%q: unexpected error %q", src, err)
		}
	}
}

func TestTokenizeCases(t *testing.T) {
	s := NewSyntax()
	cases := map[string][]string{
		"$(say héllo 🎉)":          {"$(", "say", "héllo", "🎉", ")"},
		"*(5.5 > 5)":              {"*(", "5.5", ">", "5", ")"},
		"%(items[].length)":       {"%(", "items", "[", "]", ".", "length", ")"},
		"*(#i++)":                 {"*(", "#i", "++", ")"},
		"$(say hi \\:\\))":        {"$(", "say", "hi", "\\:\\)", ")"},
		"%(**score(alice) 7)":     {"%(", "**score", "(", "alice", ")", "7", ")"},
		"$(say https://x.io/a?b)": {"$(", "say", "https://x.io/a?b", ")"},
		"*(a!=b)":                 {"*(", "a", "!=", "b", ")"},
		"$(say +abc)":             {"$(", "say", "abc", ")"},
		"%[a, \"b,c\"][0]":        {"__ARRAY__:a, \"b,c\"", "[", "0", "]"},
		"$(say \"x ${%(y)} z\")":  {"$(", "say", "__TEMPLATE__:x ${%(y)} z", ")"},
		"$(say ñ\u3000日本\u00a0語)": {"$(", "say", "ñ", "日本", "語", ")"},
	}
	for src, want := range cases {
		got := s.Tokenize(src)
		if got.Error != "" || !reflect.DeepEqual(got.Tokens, want) {
			t.Errorf("Tokenize(%q) = %q (%s), want %q", src, got.Tokens, got.Error, want)
		}
	}
}

func TestParseShapes(t *testing.T) {
	s := NewSyntax()
	root := s.Parse("%(*a 1) %(**b(bob)[]) ^(#c) %del(##d[0]) #(Shout hi) *(for #i in %[1,2] { $(say #i) })").AST
	if len(root.Children) != 6 {
		t.Fatalf("children = %d\n%s", len(root.Children), Print(root))
	}
	if n := root.Children[0]; n.Type != NodeSetVar || n.Storage != StorageDB || n.Name != "*a" {
		t.Errorf("setVar = %+v", n)
	}
	if n := root.Children[1]; n.Type != NodeGetVar || n.Storage != StorageDBUser || n.Accessor.Type != AccessArray || n.UserSelector.Literal != "bob" {
		t.Errorf("getVar = %+v", n)
	}
	if n := root.Children[3]; n.Type != NodeDeleteVar || n.Accessor.Type != AccessRemove {
		t.Errorf("deleteVar = %+v", n)
	}
	if n := root.Children[4]; n.Type != NodeCommandRef || n.CommandName != "Shout" || len(n.Args) != 1 {
		t.Errorf("commandRef = %+v", n)
	}
	if n := root.Children[5]; n.Type != NodeForLoop || n.Mode != "foreach" || n.LoopVar != "i" || len(n.Body) != 1 {
		t.Errorf("forLoop = %+v", n)
	}
	bad := s.Parse("*(for x in %[1] { })").AST.Children[0]
	if bad.Literal != "[Loop error: invalid loop variable]" {
		t.Errorf("loop error = %q", bad.Literal)
	}
	sel := s.Parse("%(**x(alice bob) 1)").AST.Children[0]
	if sel.UserSelector == nil || sel.UserSelector.Literal != "(alicebob)" {
		t.Errorf("malformed selector = %+v", sel.UserSelector)
	}
}

func TestNodeJSONMatchesTSShape(t *testing.T) {
	s := NewSyntax()
	root := s.Parse(`$(say "a ${%(x)} <b>" %[1][0]) %(##v(&p1)[] ñ)`).AST
	raw, err := marshalNoEscape(root)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"type":"root","children":[{"type":"function","name":"say","args":[{"type":"template","segments":[{"type":"text","value":"a "},{"type":"expr","node":{"type":"getVar","name":"x","storage":"memory"}},{"type":"text","value":" <b>"}]},{"type":"arrayLiteral","items":[{"type":"literal","value":"1"}],"accessor":{"type":"index","index":{"type":"literal","value":"0"}}}]},{"type":"setVar","name":"##v","storage":"cacheUser","value":{"type":"literal","value":"ñ"},"accessor":{"type":"append"},"userSelector":{"type":"literal","value":"&p1"}}]}`
	if string(raw) != want {
		t.Fatalf("JSON\n got %s\nwant %s", raw, want)
	}
	var back Node
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	again, _ := marshalNoEscape(&back)
	if string(again) != want {
		t.Errorf("round trip changed JSON: %s", again)
	}
	for _, badJSON := range []string{`{"type":"nope"}`, `{"type":"binary","operator":"+"}`, `{"type":"getVar","name":"x","storage":"disk"}`} {
		var n Node
		if json.Unmarshal([]byte(badJSON), &n) == nil {
			t.Errorf("accepted %s", badJSON)
		}
	}
}

func TestScanSourceSegments(t *testing.T) {
	s := NewSyntax()
	got := s.ScanSourceSegments(`hi \$(no) ñ $(say a (b)) %del(x) tail $(open`)
	want := []SourceSegment{
		{SegmentText, `hi \$(no) ñ `}, {SegmentExpr, `$(say a (b))`}, {SegmentText, " "},
		{SegmentExpr, `%del(x)`}, {SegmentText, " tail "}, {SegmentUnclosed, `$(open`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("segments = %#v", got)
	}
	if UnescapeRenderedText(`\$(x) \%(y) \\a \^ \#`) != `$(x) %(y) \\a ^ #` {
		t.Errorf("unescape = %q", UnescapeRenderedText(`\$(x) \%(y) \\a \^ \#`))
	}
}
