package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var binaryExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".ico": true, ".avif": true, ".bmp": true, ".pdf": true, ".zip": true,
	".gz": true, ".tgz": true, ".bz2": true, ".xz": true, ".7z": true,
	".rar": true, ".wasm": true, ".so": true, ".dll": true, ".dylib": true,
	".exe": true, ".bin": true, ".o": true, ".a": true, ".class": true,
	".jar": true, ".mp3": true, ".mp4": true, ".webm": true, ".mov": true,
	".avi": true, ".wav": true, ".ogg": true, ".ttf": true, ".otf": true,
	".woff": true, ".woff2": true, ".sqlite": true, ".db": true,
}

var (
	embeddedJSRe        = regexp.MustCompile(`(?i)\.(?:mjs|cjs|js|tsx|ts)(?:[^a-z0-9]|$)`)
	todoCommentRe       = regexp.MustCompile(`(?i)\b(?:todo|fixme|xxx|hack|placeholder|stub|not[ _-]?implemented|unimplemented)\b`)
	placeholderStringRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:todo|fixme|placeholder|not[ _-]?implemented|unimplemented|stub)(?:[^a-z0-9]|$)`)
)

type fileEntry struct {
	rel  string
	data []byte
}

type parsedFile struct {
	rel  string
	pkg  string
	dir  string
	data []byte
	fset *token.FileSet
	ast  *ast.File
}

type funcInfo struct {
	Name       string
	BaseName   string
	File       string
	Dir        string
	Pkg        string
	Line       int
	Norm       string
	Shape      string
	Tokens     int
	Stmts      int
	Meaningful bool
	IsMethod   bool
}

type litSite struct {
	pos   token.Pos
	value string
}

type auditor struct {
	root     string
	excludes []string
	findings []Finding
	stats    Stats
}

// Audit walks root deterministically, validates raw UTF-8 and Go source, and
// returns hard policy errors plus non-failing review candidates.
func Audit(root string, opts Options) ([]Finding, Stats, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, Stats{}, fmt.Errorf("resolve root: %w", err)
	}
	info, err := os.Stat(rootAbs)
	if err != nil {
		return nil, Stats{}, fmt.Errorf("root %s: %w", root, err)
	}
	if !info.IsDir() {
		return nil, Stats{}, fmt.Errorf("root %s is not a directory", root)
	}
	a := &auditor{root: rootAbs, excludes: opts.Excludes}

	var entries []fileEntry
	err = filepath.WalkDir(rootAbs, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, relErr := filepath.Rel(rootAbs, p)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if a.skipDir(p, rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if a.isExcluded(p, rel) {
			return nil
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "read-error",
				Path:     rel,
				Message:  fmt.Sprintf("cannot read file: %v", readErr),
			})
			return nil
		}
		a.stats.Files++
		entries = append(entries, fileEntry{rel: rel, data: data})
		return nil
	})
	if err != nil {
		return nil, Stats{}, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	var parsed []parsedFile
	for _, entry := range entries {
		if skipBinaryFile(entry.rel, entry.data) {
			continue
		}
		valid := utf8.Valid(entry.data)
		if !valid {
			offset := firstInvalidUTF8(entry.data)
			line, col := offsetLineCol(entry.data, offset)
			bad := byte(0)
			if offset < len(entry.data) {
				bad = entry.data[offset]
			}
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "utf8-invalid",
				Path:     entry.rel,
				Line:     line,
				Col:      col,
				Message:  fmt.Sprintf("invalid UTF-8 byte 0x%02x at offset %d", bad, offset),
			})
		}
		if !strings.HasSuffix(entry.rel, ".go") {
			continue
		}
		a.stats.GoFiles++
		if !valid {
			continue
		}
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, entry.rel, entry.data, parser.ParseComments)
		if parseErr != nil {
			line, col := 1, 1
			msg := parseErr.Error()
			if list, ok := parseErr.(scanner.ErrorList); ok && len(list) > 0 {
				line, col = list[0].Pos.Line, list[0].Pos.Column
				msg = list[0].Msg
			}
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "go-parse",
				Path:     entry.rel,
				Line:     line,
				Col:      col,
				Message:  msg,
			})
			continue
		}
		parsed = append(parsed, parsedFile{
			rel:  entry.rel,
			pkg:  file.Name.Name,
			dir:  cleanDir(pathpkg.Dir(entry.rel)),
			data: entry.data,
			fset: fset,
			ast:  file,
		})
	}

	var allFuncs []funcInfo
	for _, pf := range parsed {
		allFuncs = append(allFuncs, a.inspectGoFile(pf)...)
	}
	a.checkReviewCandidates(allFuncs)
	return normalizeFindings(a.findings), a.stats, nil
}

func (a *auditor) add(f Finding) {
	a.findings = append(a.findings, f)
}

func cleanDir(dir string) string {
	dir = pathpkg.Clean(filepath.ToSlash(dir))
	if dir == "." {
		return ""
	}
	return dir
}

var auditSourceDir = func() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	abs, err := filepath.Abs(filepath.Dir(file))
	if err != nil {
		return ""
	}
	return abs
}()

func isOwnAuditPath(abs string) bool {
	if auditSourceDir == "" || abs == "" {
		return false
	}
	return abs == auditSourceDir || strings.HasPrefix(abs, auditSourceDir+string(filepath.Separator))
}

func (a *auditor) skipDir(abs, rel, name string) bool {
	if isAuditPath(rel) || isOwnAuditPath(abs) {
		return true
	}
	if abs != a.root && strings.HasPrefix(name, ".") {
		return true
	}
	switch name {
	case "vendor", "node_modules", "testdata", "tests":
		return true
	}
	return false
}

func isAuditPath(rel string) bool {
	segs := strings.Split(filepath.ToSlash(rel), "/")
	for i := 0; i+1 < len(segs); i++ {
		if segs[i] == "checks" && segs[i+1] == "sourceaudit" {
			return true
		}
	}
	return false
}

func (a *auditor) isExcluded(abs, rel string) bool {
	if strings.HasSuffix(rel, "_test.go") {
		return true
	}
	if isAuditPath(rel) || isOwnAuditPath(abs) {
		return true
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "testdata" || seg == "tests" {
			return true
		}
	}
	for _, pat := range a.excludes {
		if matchExclude(rel, pat) {
			return true
		}
	}
	return false
}

func matchExclude(rel, pattern string) bool {
	pat := filepath.ToSlash(strings.TrimSpace(pattern))
	pat = strings.TrimPrefix(pat, "./")
	if pat == "" {
		return false
	}
	if strings.HasSuffix(pat, "/**") {
		prefix := strings.TrimSuffix(pat, "/**")
		return rel == prefix || strings.HasPrefix(rel, prefix+"/")
	}
	pat = strings.TrimSuffix(pat, "/")
	if pat == "" {
		return false
	}
	if strings.ContainsAny(pat, "*?[") {
		if ok, _ := pathpkg.Match(pat, rel); ok {
			return true
		}
		if !strings.Contains(pat, "/") {
			for _, seg := range strings.Split(rel, "/") {
				if ok, _ := pathpkg.Match(pat, seg); ok {
					return true
				}
			}
		}
		return false
	}
	if rel == pat || strings.HasPrefix(rel, pat+"/") {
		return true
	}
	if !strings.Contains(pat, "/") {
		for _, seg := range strings.Split(rel, "/") {
			if seg == pat {
				return true
			}
		}
	}
	return false
}

func skipBinaryFile(rel string, data []byte) bool {
	ext := strings.ToLower(filepath.Ext(rel))
	if ext == ".go" {
		return false
	}
	if binaryExts[ext] {
		return true
	}
	return bytes.IndexByte(data, 0) >= 0
}

func firstInvalidUTF8(data []byte) int {
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			return i
		}
		i += size
	}
	return len(data)
}

func offsetLineCol(data []byte, offset int) (int, int) {
	line, col := 1, 1
	limit := offset
	if limit > len(data) {
		limit = len(data)
	}
	for i := 0; i < limit; i++ {
		if data[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return line, col
}

func posLineCol(fset *token.FileSet, pos token.Pos) (int, int) {
	if !pos.IsValid() {
		return 0, 0
	}
	p := fset.Position(pos)
	return p.Line, p.Column
}

func (a *auditor) inspectGoFile(pf parsedFile) []funcInfo {
	rel, fset, file := pf.rel, pf.fset, pf.ast
	utf16Aliases := map[string]bool{}
	hasSubprocess := false
	subprocessPos := token.NoPos
	jsIdent := ""
	var literals []litSite

	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		line, col := posLineCol(fset, imp.Pos())
		lowerPath := strings.ToLower(importPath)
		if importPath == "unicode/utf16" || strings.Contains(lowerPath, "utf16") {
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "utf16-import",
				Path:     rel,
				Line:     line,
				Col:      col,
				Message:  fmt.Sprintf("forbidden import %q; use native UTF-8 strings", importPath),
			})
			if importPath == "unicode/utf16" {
				alias := "utf16"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				if alias != "_" && alias != "." {
					utf16Aliases[alias] = true
				}
			}
		}
		if isJSRuntimeImport(importPath) {
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "js-runtime",
				Path:     rel,
				Line:     line,
				Col:      col,
				Message:  fmt.Sprintf("forbidden JS runtime import %q", importPath),
			})
		}
		if importPath == "os/exec" {
			hasSubprocess = true
			if !subprocessPos.IsValid() {
				subprocessPos = imp.Pos()
			}
		}
	}

	for _, group := range file.Comments {
		for _, comment := range group.List {
			line, col := posLineCol(fset, comment.Pos())
			trimmed := strings.TrimSpace(comment.Text)
			if strings.HasPrefix(trimmed, "//go:embed") && embeddedJSRe.MatchString(trimmed) {
				a.add(Finding{
					Severity: SeverityError,
					Rule:     "js-runtime",
					Path:     rel,
					Line:     line,
					Col:      col,
					Message:  "embedded JS/TS asset is not allowed in the native Go port",
				})
			}
			if todoCommentRe.MatchString(comment.Text) {
				a.add(Finding{
					Severity: SeverityReview,
					Rule:     "todo-placeholder",
					Path:     rel,
					Line:     line,
					Col:      col,
					Message:  fmt.Sprintf("placeholder/TODO marker: %q", excerpt(comment.Text, 100)),
				})
			}
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.Ident:
			if utf16Aliases[node.Name] {
				break
			}
			if isUTF16Identifier(node.Name) {
				line, col := posLineCol(fset, node.Pos())
				a.add(Finding{
					Severity: SeverityError,
					Rule:     "utf16-emulation",
					Path:     rel,
					Line:     line,
					Col:      col,
					Symbol:   node.Name,
					Message:  "UTF-16 emulation identifier; use native UTF-8 runes/strings",
				})
			}
			if isPlaceholderIdentifier(node.Name) {
				line, col := posLineCol(fset, node.Pos())
				a.add(Finding{
					Severity: SeverityReview,
					Rule:     "todo-placeholder",
					Path:     rel,
					Line:     line,
					Col:      col,
					Symbol:   node.Name,
					Message:  "placeholder-style identifier in production Go code",
				})
			}
		case *ast.ArrayType:
			if isUint16Type(node.Elt) {
				line, col := posLineCol(fset, node.Pos())
				a.add(Finding{
					Severity: SeverityError,
					Rule:     "utf16-emulation",
					Path:     rel,
					Line:     line,
					Col:      col,
					Message:  "uint16 array/slice emulates UTF-16 code units; use native UTF-8",
				})
			}
		case *ast.BasicLit:
			switch node.Kind {
			case token.STRING:
				value, err := strconv.Unquote(node.Value)
				if err != nil {
					value = node.Value
				}
				literals = append(literals, litSite{pos: node.Pos(), value: value})
				lowerValue := strings.ToLower(value)
				if strings.Contains(lowerValue, "charcodeat") ||
					strings.Contains(lowerValue, "fromcharcode") ||
					strings.Contains(lowerValue, "codepointat") {
					line, col := posLineCol(fset, node.Pos())
					a.add(Finding{
						Severity: SeverityError,
						Rule:     "utf16-emulation",
						Path:     rel,
						Line:     line,
						Col:      col,
						Message:  "JavaScript UTF-16 string API emulation in Go code",
					})
				}
				if placeholderStringRe.MatchString(value) {
					line, col := posLineCol(fset, node.Pos())
					a.add(Finding{
						Severity: SeverityReview,
						Rule:     "todo-placeholder",
						Path:     rel,
						Line:     line,
						Col:      col,
						Message:  fmt.Sprintf("placeholder/TODO string: %q", excerpt(value, 100)),
					})
				}
			case token.INT:
				if intLitIsSurrogate(node.Value) {
					line, col := posLineCol(fset, node.Pos())
					a.add(Finding{
						Severity: SeverityError,
						Rule:     "utf16-emulation",
						Path:     rel,
						Line:     line,
						Col:      col,
						Message:  fmt.Sprintf("UTF-16 surrogate constant %s", node.Value),
					})
				}
			case token.CHAR:
				if charLitIsSurrogate(node.Value) {
					line, col := posLineCol(fset, node.Pos())
					a.add(Finding{
						Severity: SeverityError,
						Rule:     "utf16-emulation",
						Path:     rel,
						Line:     line,
						Col:      col,
						Message:  fmt.Sprintf("UTF-16 surrogate rune literal %s", node.Value),
					})
				}
			}
		case *ast.CallExpr:
			detectSubprocessCall(node, &hasSubprocess, &subprocessPos, &jsIdent)
		}
		return true
	})

	if hasSubprocess {
		var matchedLit *litSite
		matchedToken := ""
		for i := range literals {
			if tok, ok := jsRuntimeLiteralToken(literals[i].value); ok {
				matchedLit = &literals[i]
				matchedToken = tok
				break
			}
		}
		if matchedLit != nil {
			line, col := posLineCol(fset, matchedLit.pos)
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "js-subprocess",
				Path:     rel,
				Line:     line,
				Col:      col,
				Message:  fmt.Sprintf("Node/JS/TS subprocess reference %q", matchedToken),
			})
		} else if jsIdent != "" {
			line, col := posLineCol(fset, subprocessPos)
			a.add(Finding{
				Severity: SeverityError,
				Rule:     "js-subprocess",
				Path:     rel,
				Line:     line,
				Col:      col,
				Symbol:   jsIdent,
				Message:  "subprocess may bridge to a Node/JS/TS runtime",
			})
		} else {
			line, col := posLineCol(fset, subprocessPos)
			a.add(Finding{
				Severity: SeverityReview,
				Rule:     "subprocess-review",
				Path:     rel,
				Line:     line,
				Col:      col,
				Message:  "subprocess usage; confirm it does not invoke Node/JS/TS",
			})
		}
	}

	var funcs []funcInfo
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		funcs = append(funcs, buildFuncInfo(pf, fd))
	}
	return funcs
}

func detectSubprocessCall(call *ast.CallExpr, hasSubprocess *bool, subprocessPos *token.Pos, jsIdent *string) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok {
		return
	}
	name := sel.Sel.Name
	isSub := false
	switch pkgIdent.Name {
	case "exec":
		isSub = name == "Command" || name == "CommandContext" || name == "LookPath"
	case "os":
		isSub = name == "StartProcess"
	case "syscall":
		isSub = name == "Exec" || name == "ForkExec" || name == "StartProcess"
	}
	if !isSub {
		return
	}
	if !*hasSubprocess {
		*hasSubprocess = true
		*subprocessPos = call.Pos()
	}
	if *jsIdent != "" {
		return
	}
	ast.Inspect(call, func(n ast.Node) bool {
		if *jsIdent != "" {
			return false
		}
		if id, ok := n.(*ast.Ident); ok && isJSIdentifierName(id.Name) {
			*jsIdent = id.Name
			return false
		}
		return true
	})
}

func isJSIdentifierName(name string) bool {
	lower := strings.ToLower(strings.ReplaceAll(name, "_", ""))
	if lower == "node" || strings.HasPrefix(lower, "nodejs") ||
		strings.HasPrefix(lower, "nodebin") || strings.HasPrefix(lower, "nodepath") ||
		strings.HasPrefix(lower, "nodeexec") || strings.HasPrefix(lower, "nodeprogram") ||
		strings.HasPrefix(lower, "nodecmd") || strings.HasPrefix(lower, "deno") ||
		strings.HasPrefix(lower, "bun") || strings.Contains(lower, "jsruntime") ||
		strings.Contains(lower, "javascript") || strings.Contains(lower, "typescript") {
		return true
	}
	return false
}

func isJSRuntimeImport(importPath string) bool {
	lower := strings.ToLower(importPath)
	for _, seg := range strings.Split(lower, "/") {
		switch seg {
		case "node", "nodejs", "deno", "bun", "otto", "v8go", "goja", "quickjs",
			"sobek", "duktape", "jerryscript", "javascript", "typescript", "esbuild", "jsvm":
			return true
		}
		for _, key := range []string{
			"v8go", "goja", "quickjs", "sobek", "duktape", "jerryscript",
			"javascript", "nodejs", "typescript", "esbuild", "ts-node",
		} {
			if strings.Contains(seg, key) {
				return true
			}
		}
	}
	return false
}

func jsRuntimeLiteralToken(value string) (string, bool) {
	lower := strings.ToLower(value)
	replacer := strings.NewReplacer(
		"/", " ", "\\", " ", "\"", " ", "'", " ", "`", " ",
		";", " ", "|", " ", "&", " ", "\n", " ", "\t", " ", "\r", " ",
		"_", " ", "-", " ",
	)
	for _, field := range strings.Fields(replacer.Replace(lower)) {
		field = strings.Trim(field, ".,:()[]{}")
		if strings.HasSuffix(field, ".exe") {
			field = strings.TrimSuffix(field, ".exe")
		}
		switch field {
		case "node", "nodejs", "npm", "npx", "pnpm", "yarn", "tsx", "ts-node", "tsc", "deno", "bun", "qjs", "quickjs", "d8", "jsc":
			return field, true
		}
		for _, ext := range []string{".mjs", ".cjs", ".js", ".tsx", ".ts"} {
			if strings.HasSuffix(field, ext) && len(field) > len(ext) {
				return field, true
			}
		}
	}
	if strings.Contains(lower, "child_process") {
		return "child_process", true
	}
	if strings.Contains(lower, "require(") {
		return "javascript-code", true
	}
	return "", false
}

func isUTF16Identifier(name string) bool {
	lower := strings.ToLower(strings.ReplaceAll(name, "_", ""))
	return strings.Contains(lower, "utf16") ||
		strings.Contains(lower, "ucs2") ||
		strings.Contains(lower, "surrogate") ||
		strings.Contains(lower, "charcodeat") ||
		strings.Contains(lower, "fromcharcode") ||
		strings.Contains(lower, "codepointat")
}

func isPlaceholderIdentifier(name string) bool {
	lower := strings.ToLower(strings.ReplaceAll(name, "_", ""))
	if strings.Contains(lower, "placeholder") ||
		strings.Contains(lower, "unimplemented") ||
		strings.Contains(lower, "notimplemented") ||
		strings.Contains(lower, "todo") ||
		strings.Contains(lower, "fixme") {
		return true
	}
	return lower == "stub" || strings.HasPrefix(lower, "stub")
}

func isUint16Type(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "uint16"
}

func intLitIsSurrogate(lit string) bool {
	clean := strings.ReplaceAll(lit, "_", "")
	v, err := strconv.ParseUint(clean, 0, 64)
	if err != nil {
		return false
	}
	return v >= 0xD800 && v <= 0xDFFF
}

func charLitIsSurrogate(lit string) bool {
	value, err := strconv.Unquote(lit)
	if err != nil {
		return false
	}
	for _, r := range value {
		if r >= 0xD800 && r <= 0xDFFF {
			return true
		}
	}
	return false
}

func buildFuncInfo(pf parsedFile, fd *ast.FuncDecl) funcInfo {
	fset, data := pf.fset, pf.data
	start := fset.Position(fd.Body.Pos()).Offset
	end := fset.Position(fd.Body.End()).Offset
	norm, shape, tokens := normalizeBody(data, start, end)
	name := fd.Name.Name
	isMethod := fd.Recv != nil && len(fd.Recv.List) > 0
	if isMethod {
		if recv := receiverName(fd.Recv.List[0].Type); recv != "" {
			name = recv + "." + name
		}
	}
	stmts := countStatements(fd.Body)
	return funcInfo{
		Name:       name,
		BaseName:   fd.Name.Name,
		File:       pf.rel,
		Dir:        pf.dir,
		Pkg:        pf.pkg,
		Line:       fset.Position(fd.Pos()).Line,
		Norm:       norm,
		Shape:      shape,
		Tokens:     tokens,
		Stmts:      stmts,
		Meaningful: tokens >= 16 && stmts >= 2,
		IsMethod:   isMethod,
	}
}

func receiverName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return receiverName(t.X)
	case *ast.IndexExpr:
		return receiverName(t.X)
	case *ast.IndexListExpr:
		return receiverName(t.X)
	case *ast.SelectorExpr:
		return t.Sel.Name
	case *ast.ParenExpr:
		return receiverName(t.X)
	}
	return ""
}

func normalizeBody(data []byte, start, end int) (string, string, int) {
	if start < 0 || end > len(data) || start >= end {
		return "", "", 0
	}
	src := data[start:end]
	tf := token.NewFileSet().AddFile("body.go", -1, len(src))
	var s scanner.Scanner
	s.Init(tf, src, nil, 0)
	var norm, shape strings.Builder
	tokens := 0
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON {
			continue
		}
		if tokens > 0 {
			norm.WriteByte(' ')
			shape.WriteByte(' ')
		}
		if lit != "" {
			norm.WriteString(lit)
		} else {
			norm.WriteString(tok.String())
		}
		switch tok {
		case token.IDENT:
			shape.WriteString("I")
		case token.INT, token.FLOAT, token.IMAG, token.CHAR, token.STRING:
			shape.WriteString("L")
		default:
			shape.WriteString(tok.String())
		}
		tokens++
	}
	return norm.String(), shape.String(), tokens
}

func countStatements(body *ast.BlockStmt) int {
	if body == nil {
		return 0
	}
	count := 0
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if _, isBlock := n.(*ast.BlockStmt); isBlock {
			return true
		}
		if _, ok := n.(ast.Stmt); ok {
			count++
		}
		return true
	})
	return count
}

func excerpt(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}
