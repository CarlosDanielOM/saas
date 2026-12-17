package main

import (
	"go/ast"
	"go/token"
	"path"
	"regexp"
	"strconv"
	"strings"
)

func engine(p string) bool {
	if p == "syscall/js" {
		return true
	}
	for _, segment := range strings.Split(strings.ToLower(p), "/") {
		switch segment {
		case "goja", "goja_nodejs", "otto", "v8go", "go-v8", "quickjs-go", "go-quickjs", "quickjs", "duktape", "go-duktape", "sobek", "go-node", "nodejs", "javascriptcore", "go-javascriptcore", "gopherjs":
			return true
		}
	}
	return false
}

func script(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs", ".cjs", ".ts", ".cts", ".mts", ".jsx", ".tsx":
		return true
	}
	return false
}

var runtimeName = regexp.MustCompile(`^(node(js)?([0-9]+)?|npm|npx|ts-node(-esm)?|tsx|deno|bunx?|yarn|pnpm|qjs|js|d8)(\.exe)?$`)

// Only examine programs and launcher arguments. ffmpeg input filenames,
// supervisor flags, Redis Lua Eval and fixture data are not programs.
func (s source) bridge(call *ast.CallExpr) bool {
	var pkg, fn string
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id, ok := f.X.(*ast.Ident)
		if !ok || id.Obj != nil {
			return false
		}
		pkg, fn = s.imports[id.Name], f.Sel.Name
	case *ast.Ident:
		pkg, fn = s.imports["."], f.Name
	default:
		return false
	}
	args := call.Args
	switch pkg + "." + fn {
	case "os/exec.CommandContext":
		if len(args) == 0 {
			return false
		}
		args = args[1:]
	case "os/exec.Command", "os.StartProcess", "syscall.Exec", "syscall.ForkExec", "syscall.StartProcess", "golang.org/x/sys/unix.Exec":
	default:
		return false
	}
	return len(args) > 0 && runsScript(args[0], args[1:])
}

func (s source) commandStruct(v *ast.CompositeLit) bool {
	sel, ok := v.Type.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Cmd" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || s.imports[id.Name] != "os/exec" {
		return false
	}
	for _, field := range v.Elts {
		if pair, ok := field.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Path" {
				return runsScript(pair.Value, nil)
			}
		}
	}
	return false
}

func runsScript(executable ast.Expr, args []ast.Expr) bool {
	program := strings.ToLower(path.Base(literal(executable, 0)))
	if runtimeName.MatchString(program) || script(program) {
		return true
	}
	switch program {
	case "sh", "bash", "dash", "zsh", "env", "timeout", "nice", "busybox", "cmd", "cmd.exe", "powershell":
		for _, arg := range args {
			for _, word := range strings.FieldsFunc(literal(arg, 0), shellSeparator) {
				if runtimeName.MatchString(strings.ToLower(path.Base(word))) || script(word) {
					return true
				}
			}
		}
	}
	return false
}

func shellSeparator(r rune) bool {
	return strings.ContainsRune(" \t\r\n;|&()'\"\x60", r)
}

// Follow simple local initializers and concatenations. Bound both recursion
// and expanded text even for cyclic or repeatedly doubled constants.
func literal(e ast.Expr, depth int) string {
	if depth > 8 {
		return ""
	}
	switch v := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING && len(v.Value) <= 4096 {
			value, _ := strconv.Unquote(v.Value)
			return value
		}
	case *ast.BinaryExpr:
		if v.Op == token.ADD {
			x, y := literal(v.X, depth+1), literal(v.Y, depth+1)
			if x != "" && y != "" && len(x)+len(y) <= 4096 {
				return x + y
			}
		}
	case *ast.Ident:
		if v.Obj == nil {
			return ""
		}
		switch decl := v.Obj.Decl.(type) {
		case *ast.ValueSpec:
			if len(decl.Values) == 1 {
				return literal(decl.Values[0], depth+1)
			}
		case *ast.AssignStmt:
			if len(decl.Rhs) == 1 {
				return literal(decl.Rhs[0], depth+1)
			}
		}
	}
	return ""
}
