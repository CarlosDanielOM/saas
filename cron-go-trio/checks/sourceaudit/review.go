package main

import (
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/scanner"
	"go/token"
	"regexp"
)

var marker = regexp.MustCompile(`(?i)\b(todo|fixme|stub(bed)?|placeholder|unimplemented|not[ -]implemented)\b`)

func (s source) marker(n ast.Node, value string) {
	if match := marker.FindString(value); match != "" {
		s.finding(n, false, "implementation marker "+match)
	}
}

func (s source) review(fn *ast.FuncDecl, src []byte) {
	body := fn.Body
	if len(body.List) == 0 || len(body.List) == 1 && trivial(body.List[0]) {
		s.finding(fn, false, "possible stub "+fn.Name.Name)
		return
	}
	start, end := s.pos.Offset(body.Pos()), s.pos.Offset(body.End())
	if end-start < 64 {
		return
	}
	// Hash the token stream without comments or formatting. Keep literals
	// and names significant, and suppress short idiomatic wrappers.
	var lex scanner.Scanner
	lex.Init(token.NewFileSet().AddFile("", -1, end-start), src[start:end], nil, 0)
	h := sha256.New()
	for count := 0; ; count++ {
		_, tok, lit := lex.Scan()
		if tok == token.EOF {
			if count < 32 {
				return
			}
			break
		}
		if tok == token.SEMICOLON {
			lit = ""
		}
		h.Write([]byte{byte(tok)})
		h.Write([]byte(lit))
		h.Write([]byte{0})
	}
	var key [sha256.Size]byte
	h.Sum(key[:0])
	if first, ok := s.bodies[key]; ok {
		s.finding(fn, false, "duplicate body "+fn.Name.Name+" matches "+first)
	} else {
		s.bodies[key] = fmt.Sprintf("%s:%d %s", s.name, s.pos.Line(fn.Pos()), fn.Name.Name)
	}
}

func trivial(stmt ast.Stmt) bool {
	switch v := stmt.(type) {
	case *ast.ExprStmt:
		if call, ok := v.X.(*ast.CallExpr); ok {
			id, ok := call.Fun.(*ast.Ident)
			return ok && id.Name == "panic"
		}
	case *ast.ReturnStmt:
		for _, result := range v.Results {
			switch x := result.(type) {
			case *ast.Ident:
				if x.Name != "nil" && x.Name != "false" {
					return false
				}
			case *ast.BasicLit:
				if x.Value != "0" && x.Value != "\"\"" {
					return false
				}
			case *ast.CompositeLit:
				if len(x.Elts) != 0 {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	return false
}
