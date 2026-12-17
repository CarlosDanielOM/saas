package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// Severity distinguishes hard policy failures from findings that only need
// human review. Review candidates never change the process exit status.
type Severity string

const (
	SeverityError  Severity = "error"
	SeverityReview Severity = "review"
)

// Finding is one deterministic audit result. Paths are always relative to the
// audited root and use forward slashes so output is portable and concise.
type Finding struct {
	Severity Severity
	Rule     string
	Path     string
	Line     int
	Col      int
	Symbol   string
	Message  string
}

// Options controls an audit run. Built-in exclusions for Go tests and the
// audit package itself are always applied.
type Options struct {
	Excludes []string
}

// Stats reports how many files the audit inspected.
type Stats struct {
	Files   int
	GoFiles int
}

type stringListFlag []string

func (s *stringListFlag) String() string {
	return strings.Join(*s, ",")
}

func (s *stringListFlag) Set(value string) error {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			*s = append(*s, part)
		}
	}
	return nil
}

func main() {
	os.Exit(runMain(os.Args[1:], os.Stdout, os.Stderr))
}

func runMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sourceaudit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var excludes stringListFlag
	fs.Var(&excludes, "exclude", "comma-separated relative path or glob to exclude (repeatable)")
	rootFlag := fs.String("root", ".", "module root to audit")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: sourceaudit [-root dir] [-exclude pattern]... [root]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	root := *rootFlag
	if fs.NArg() > 0 {
		if fs.NArg() > 1 {
			fmt.Fprintln(stderr, "sourceaudit: too many arguments")
			return 2
		}
		root = fs.Arg(0)
	}

	findings, stats, err := Audit(root, Options{Excludes: excludes})
	if err != nil {
		fmt.Fprintf(stderr, "sourceaudit: %v\n", err)
		return 2
	}
	for _, f := range findings {
		fmt.Fprintln(stdout, formatFinding(f))
	}
	errCount, reviewCount := 0, 0
	for _, f := range findings {
		if f.Severity == SeverityError {
			errCount++
		} else {
			reviewCount++
		}
	}
	fmt.Fprintf(stdout, "sourceaudit: %d errors, %d review candidates (%d files, %d Go files)\n", errCount, reviewCount, stats.Files, stats.GoFiles)
	if errCount > 0 {
		return 1
	}
	return 0
}

func formatFinding(f Finding) string {
	loc := f.Path
	if f.Line > 0 {
		loc += fmt.Sprintf(":%d", f.Line)
		if f.Col > 0 {
			loc += fmt.Sprintf(":%d", f.Col)
		}
	}
	symbol := ""
	if f.Symbol != "" {
		symbol = " [" + f.Symbol + "]"
	}
	return fmt.Sprintf("%s %s %s%s: %s", f.Severity, f.Rule, loc, symbol, f.Message)
}

func normalizeFindings(findings []Finding) []Finding {
	seen := make(map[string]bool, len(findings))
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		key := strings.Join([]string{
			string(f.Severity), f.Rule, f.Path,
			fmt.Sprintf("%d", f.Line), fmt.Sprintf("%d", f.Col),
			f.Symbol, f.Message,
		}, "\x00")
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, f)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Col != b.Col {
			return a.Col < b.Col
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		return a.Message < b.Message
	})
	return out
}
