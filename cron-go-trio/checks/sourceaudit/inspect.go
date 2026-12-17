package main

import (
	"go/ast"
	"go/token"
	"path"
	"strconv"
	"strings"
)

type source struct {
	*audit
	name    string
	pos     *token.File
	imports map[string]string
}

func (s source) finding(n ast.Node, fail bool, reason string) {
	s.report(fail, s.name, s.pos.Line(n.Pos()), reason)
}

func (a *audit) inspect(name string, pos *token.File, file *ast.File, src []byte, tool bool) {
	s := source{a, name, pos, make(map[string]string)}
	for _, spec := range file.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		id := path.Base(p)
		if spec.Name != nil {
			id = spec.Name.Name
		}
		s.imports[id] = p
		if p == "unicode/utf16" || strings.HasSuffix(p, "/utf16") {
			s.finding(spec, true, "UTF-16 import")
		}
		if engine(p) {
			s.finding(spec, true, "JavaScript runtime import")
		}
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if strings.HasPrefix(comment.Text, "//go:embed ") {
				for _, item := range strings.Fields(comment.Text) {
					if script(strings.Trim(item, "\"\x60")) {
						s.finding(comment, true, "embedded JavaScript/TypeScript")
					}
				}
			}
			if !tool {
				s.marker(comment, comment.Text)
			}
		}
	}
	ranged := make(map[*ast.Object]bool)
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CompositeLit:
			if s.commandStruct(v) {
				s.finding(v, true, "JavaScript/TypeScript subprocess")
			}
		case *ast.CallExpr:
			if s.bridge(v) {
				s.finding(v, true, "JavaScript/TypeScript subprocess")
			}
		case *ast.SelectorExpr:
			switch v.Sel.Name {
			case "JavaScript", "CodeWithScope", "RunJavaScript", "EvaluateJavaScript", "ExecuteJavaScript", "RunString":
				s.finding(v, true, "JavaScript execution API")
			case "ExecuteScript", "RunScript":
				if id, ok := v.X.(*ast.Ident); ok {
					switch strings.ToLower(id.Name) {
					case "vm", "js", "javascript", "v8", "isolate":
						s.finding(v, true, "JavaScript execution API")
					}
				}
			}
		case *ast.Ident:
			if !tool && strings.Contains(strings.ToLower(strings.ReplaceAll(v.Name, "_", "")), "utf16") {
				s.finding(v, true, "UTF-16 identifier")
			}
		case *ast.RangeStmt:
			if id, ok := v.Value.(*ast.Ident); ok && id.Obj != nil {
				ranged[id.Obj] = true
			}
		case *ast.BinaryExpr:
			if !tool && codeUnits(v, ranged) {
				s.finding(v, true, "UTF-16 code unit arithmetic")
			}
		case *ast.BasicLit:
			if tool || v.Kind != token.STRING {
				break
			}
			value, _ := strconv.Unquote(v.Value)
			switch value {
			case "$function", "$where", "$accumulator":
				s.finding(v, true, "MongoDB JavaScript execution")
			default:
				s.marker(v, value)
			}
		case *ast.FuncDecl:
			if !tool && v.Body != nil {
				s.review(v, src)
			}
		}
		return true
	})
}

// Look for hand-rolled supplementary-plane counting on ranged characters
// and surrogate construction. A byte budget or port limit alone is unrelated.
func codeUnits(b *ast.BinaryExpr, ranged map[*ast.Object]bool) bool {
	x, y := b.X, b.Y
	if _, ok := x.(*ast.BasicLit); ok {
		x, y = y, x
	}
	lit, ok := y.(*ast.BasicLit)
	if !ok {
		return false
	}
	var v int64
	switch lit.Kind {
	case token.CHAR:
		r, _, _, err := strconv.UnquoteChar(lit.Value[1:], '\'')
		if err != nil {
			return false
		}
		v = int64(r)
	case token.INT:
		var err error
		v, err = strconv.ParseInt(lit.Value, 0, 64)
		if err != nil {
			return false
		}
	default:
		return false
	}
	if v == 0xd800 || v == 0xdc00 || v == 0xdbff || v == 0xdfff {
		return b.Op == token.ADD || b.Op == token.OR || b.Op == token.SUB
	}
	if id, ok := x.(*ast.Ident); ok && ranged[id.Obj] {
		return v == 0xffff || v == 0x10000
	}
	return false
}
