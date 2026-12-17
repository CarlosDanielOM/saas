// Command sourceaudit inspects a cron source tree offline. Run from the Go
// module with go run ./checks/sourceaudit [root]. REVIEW is advisory.
// This is a source check, not a proof about dynamically constructed programs.
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"unicode/utf8"
)

const (
	maxFile    = 2 << 20
	maxTotal   = 64 << 20
	maxEntries = 25000
	maxReports = 200
)

type audit struct {
	out                                    io.Writer
	entries, bytes, files, errors, reviews int
	bodies                                 map[[sha256.Size]byte]string
}

func main() {
	root := flag.String("root", ".", "project directory")
	flag.Parse()
	if flag.NArg() > 1 {
		fmt.Fprintln(os.Stderr, "usage: sourceaudit [project-directory]")
		os.Exit(2)
	}
	if flag.NArg() == 1 {
		*root = flag.Arg(0)
	}
	if !scan(os.DirFS(*root), os.Stdout) {
		os.Exit(1)
	}
}

func scan(tree fs.FS, out io.Writer) bool {
	a := &audit{out: out, bodies: make(map[[sha256.Size]byte]string)}
	// WalkDir visits paths in lexical order. Parse one file at a time and
	// retain only a digest and the first location for each substantial body.
	err := fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		a.entries++
		if a.entries > maxEntries {
			return fmt.Errorf("entry limit exceeded")
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules":
				return fs.SkipDir
			}
			return nil
		}
		tool := strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "checks/") ||
			strings.HasPrefix(name, "tools/") || strings.HasPrefix(name, "scripts/") || strings.Contains("/"+name, "/testdata/")
		if script(name) && !tool {
			a.report(true, name, 1, "JavaScript/TypeScript source")
			return nil
		}
		if !strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".lua") {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: non-regular source", name)
		}
		f, err := tree.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		src, err := io.ReadAll(io.LimitReader(f, maxFile+1))
		if err != nil {
			return err
		}
		a.bytes += len(src)
		if len(src) > maxFile || a.bytes > maxTotal {
			return fmt.Errorf("%s: source size limit exceeded", name)
		}
		if !utf8.Valid(src) {
			a.report(true, name, 1, "invalid UTF-8")
			return nil
		}
		if path.Ext(name) != ".go" {
			return nil
		}
		a.files++
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, name, src, parser.ParseComments)
		if err != nil {
			a.report(true, name, 1, "Go syntax: "+err.Error())
			return nil
		}
		a.inspect(name, set.File(file.Pos()), file, src, tool)
		return nil
	})
	if err != nil {
		fmt.Fprintln(out, "ERROR sourceaudit:", err)
		return false
	}
	if a.files == 0 {
		a.report(true, ".", 1, "no Go sources")
	}
	fmt.Fprintf(out, "sourceaudit: %d Go files, %d errors, %d review candidates\n", a.files, a.errors, a.reviews)
	return a.errors == 0
}

func (a *audit) report(fail bool, name string, line int, reason string) {
	level, count := "REVIEW", &a.reviews
	if fail {
		level, count = "ERROR", &a.errors
	}
	(*count)++
	if *count <= maxReports {
		fmt.Fprintf(a.out, "%s %s:%d: %s\n", level, name, line, reason)
	} else if *count == maxReports+1 {
		fmt.Fprintln(a.out, level, "further findings omitted")
	}
}
