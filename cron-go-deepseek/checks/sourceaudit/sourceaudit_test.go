package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, root, rel string, content []byte) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, content, 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func runAuditTest(t *testing.T, root string, opts Options) ([]Finding, Stats) {
	t.Helper()
	findings, stats, err := Audit(root, opts)
	if err != nil {
		t.Fatalf("Audit(%s): %v", root, err)
	}
	return findings, stats
}

func hasFinding(findings []Finding, rule string, sev Severity) bool {
	for _, f := range findings {
		if f.Rule == rule && f.Severity == sev {
			return true
		}
	}
	return false
}

func countSeverity(findings []Finding, sev Severity) int {
	n := 0
	for _, f := range findings {
		if f.Severity == sev {
			n++
		}
	}
	return n
}

func TestCleanMultibyteRepository(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "go.mod", []byte("module example.com/cron\n\ngo 1.25\n"))
	writeTestFile(t, root, "internal/jobs/greet/job.go", []byte(`package greet

import "strings"

// Greeting contains multibyte text: café 世界 🚀
func Greeting(name string) string {
	clean := strings.TrimSpace(name)
	if clean == "" {
		return "Olá, 世界 🚀"
	}
	return "Olá, " + clean + " — καλημέρα"
}
`))
	writeTestFile(t, root, "assets/notes.txt", []byte("café 世界 🚀\n"))
	// Tests are excluded from policy and raw checks.
	writeTestFile(t, root, "internal/jobs/greet/job_test.go", []byte(`package greet

import (
	"os/exec"
	"unicode/utf16"
)

// TODO: test fixture only
func badTest() []uint16 {
	_ = utf16.Encode
	_ = exec.Command("node", "x.js")
	return []uint16{0xD800}
}
`))

	findings, stats := runAuditTest(t, root, Options{})
	if len(findings) != 0 {
		t.Fatalf("expected clean audit, got %+v", findings)
	}
	if stats.GoFiles == 0 {
		t.Fatal("expected Go files to be counted")
	}
}

func TestInvalidUTF8InRawAndGoFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "data/raw.raw", []byte("é\n\xff\n"))
	writeTestFile(t, root, "internal/jobs/bad/job.go", []byte("package bad\n// \xff\n"))

	findings, _ := runAuditTest(t, root, Options{})
	foundRaw := false
	for _, f := range findings {
		if f.Rule == "utf8-invalid" && f.Path == "data/raw.raw" && f.Severity == SeverityError {
			foundRaw = true
			if f.Line != 2 || f.Col != 1 {
				t.Fatalf("unexpected raw UTF-8 location: line %d col %d", f.Line, f.Col)
			}
		}
		if strings.HasPrefix(f.Path, "/") {
			t.Fatalf("finding path is not concise/relative: %q", f.Path)
		}
	}
	if !foundRaw {
		t.Fatalf("expected raw invalid UTF-8 finding, got %+v", findings)
	}
	if !hasFinding(findings, "utf8-invalid", SeverityError) {
		t.Fatal("missing Go invalid UTF-8 error")
	}
}

func TestRejectsUTF16ImportAndEmulation(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/units/job.go", []byte(`package units

import "unicode/utf16"

func Decode(units []uint16) string {
	high := 0xD800
	_ = high
	return string(utf16.Decode(units))
}
`))
	writeTestFile(t, root, "internal/jobs/manual/job.go", []byte(`package manual

func toUTF16(s string) []uint16 {
	out := make([]uint16, 0)
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			out = append(out, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		} else {
			out = append(out, uint16(r))
		}
	}
	return out
}

func charCodeAt(s string, i int) int {
	return int(s[i])
}
`))

	findings, _ := runAuditTest(t, root, Options{})
	if !hasFinding(findings, "utf16-import", SeverityError) {
		t.Fatalf("expected utf16 import error, got %+v", findings)
	}
	if !hasFinding(findings, "utf16-emulation", SeverityError) {
		t.Fatalf("expected utf16 emulation error, got %+v", findings)
	}
	if countSeverity(findings, SeverityError) < 2 {
		t.Fatalf("expected multiple hard UTF-16 errors, got %+v", findings)
	}
}

func TestRejectsJSSubprocessAndRuntime(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/bridge/job.go", []byte(`package bridge

import "os/exec"

func Run() error {
	return exec.Command("node", "worker.js").Run()
}
`))
	writeTestFile(t, root, "internal/jobs/engine/job.go", []byte(`package engine

import "github.com/dop251/goja"

func Run() *goja.Runtime {
	return goja.New()
}
`))
	writeTestFile(t, root, "internal/jobs/embed/job.go", []byte("package embedjs\n\n//go:embed runtime.js\nvar source string\n"))

	findings, _ := runAuditTest(t, root, Options{})
	if !hasFinding(findings, "js-subprocess", SeverityError) {
		t.Fatalf("expected JS subprocess error, got %+v", findings)
	}
	if !hasFinding(findings, "js-runtime", SeverityError) {
		t.Fatalf("expected JS runtime error, got %+v", findings)
	}
}

func TestGenericSubprocessIsReviewOnly(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/tool/job.go", []byte(`package tool

import "os/exec"

func Run() error {
	return exec.Command("git", "status").Run()
}
`))
	findings, _ := runAuditTest(t, root, Options{})
	if countSeverity(findings, SeverityError) != 0 {
		t.Fatalf("generic subprocess must not fail hard: %+v", findings)
	}
	if !hasFinding(findings, "subprocess-review", SeverityReview) {
		t.Fatalf("expected subprocess review candidate, got %+v", findings)
	}
}

func TestDuplicateNormalizedFunctionsAreReviewCandidates(t *testing.T) {
	root := t.TempDir()
	bodyA := `package alpha

import "strings"

func parseValueAlpha(input string) string {
	value := strings.TrimSpace(input)
	if value == "" {
		return "default"
	}
	parts := strings.Split(value, ",")
	if len(parts) > 4 {
		parts = parts[:4]
	}
	return strings.Join(parts, ",")
}
`
	bodyB := `package beta

import "strings"

func parseValueBeta(input string) string {
	// copied with different formatting and comments
	value := strings.TrimSpace(input)
	if value == "" {
		return "default"
	}
	parts := strings.Split(value, ",")
	if len(parts) > 4 {
		parts = parts[:4]
	}
	return strings.Join(parts, ",")
}
`
	writeTestFile(t, root, "internal/jobs/alpha/a.go", []byte(bodyA))
	writeTestFile(t, root, "internal/jobs/beta/b.go", []byte(bodyB))

	findings, _ := runAuditTest(t, root, Options{})
	if countSeverity(findings, SeverityError) != 0 {
		t.Fatalf("duplicates must not fail hard: %+v", findings)
	}
	if !hasFinding(findings, "duplicate-function", SeverityReview) {
		t.Fatalf("expected duplicate-function candidate, got %+v", findings)
	}
	if !hasFinding(findings, "shared-helper", SeverityReview) {
		t.Fatalf("expected shared-helper candidate across job packages, got %+v", findings)
	}

	var out, errOut bytes.Buffer
	code := runMain([]string{root}, &out, &errOut)
	if code != 0 {
		t.Fatalf("review-only run exited %d: %s %s", code, out.String(), errOut.String())
	}
}

func TestTrivialDuplicatesAreIgnored(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/a/a.go", []byte("package a\n\nfunc OK() bool { return true }\n"))
	writeTestFile(t, root, "internal/jobs/b/b.go", []byte("package b\n\nfunc OK() bool { return true }\n"))
	findings, _ := runAuditTest(t, root, Options{})
	if hasFinding(findings, "duplicate-function", SeverityReview) {
		t.Fatalf("trivial duplicate flagged: %+v", findings)
	}
}

func TestSharedHelperNameAcrossJobPackages(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/one/job.go", []byte(`package one

func parseDelay(v string) int {
	if v == "fast" {
		return 1
	}
	return 10
}
`))
	writeTestFile(t, root, "internal/jobs/two/job.go", []byte(`package two

func parseDelay(v string) int {
	switch v {
	case "slow":
		return 60
	default:
		return 5
	}
}
`))
	findings, _ := runAuditTest(t, root, Options{})
	if !hasFinding(findings, "shared-helper", SeverityReview) {
		t.Fatalf("expected shared-helper candidate, got %+v", findings)
	}
	if countSeverity(findings, SeverityError) != 0 {
		t.Fatalf("shared helper is review only: %+v", findings)
	}
}

func TestTodoAndPlaceholderAreReviewCandidates(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/todo/job.go", []byte(`package todojob

// TODO: port retry loop from TypeScript.
func Run() error {
	panic("not implemented")
}
`))
	findings, _ := runAuditTest(t, root, Options{})
	if countSeverity(findings, SeverityError) != 0 {
		t.Fatalf("placeholders must not fail hard: %+v", findings)
	}
	if !hasFinding(findings, "todo-placeholder", SeverityReview) {
		t.Fatalf("expected todo-placeholder candidate, got %+v", findings)
	}
}

func TestExclusionsForTestsAuditAndCustomPatterns(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/good/job.go", []byte(`package good

func Greeting() string {
	return "Olá 世界 🚀"
}
`))
	writeTestFile(t, root, "checks/sourceaudit/self.go", []byte(`package sourceaudit

import "unicode/utf16"

// TODO audit itself
func bad() []uint16 { return []uint16{0xD800} }
`))
	writeTestFile(t, root, "internal/jobs/good/bad_test.go", []byte(`package good

import "os/exec"

// TODO test only
func badTest() { _ = exec.Command("node", "x.js") }
`))
	writeTestFile(t, root, "tests/invalid.txt", []byte{0xff, 0xfe})
	writeTestFile(t, root, "testdata/raw.txt", []byte{0xff, 0xfe})

	findings, _ := runAuditTest(t, root, Options{})
	if len(findings) != 0 {
		t.Fatalf("expected excluded files to be ignored, got %+v", findings)
	}

	writeTestFile(t, root, "legacy/bridge.go", []byte(`package legacy

import "github.com/dop251/goja"

func bad() *goja.Runtime { return nil }
`))
	findings, _ = runAuditTest(t, root, Options{})
	if !hasFinding(findings, "js-runtime", SeverityError) {
		t.Fatalf("legacy file should be audited without exclusions, got %+v", findings)
	}
	findings, _ = runAuditTest(t, root, Options{Excludes: []string{"legacy"}})
	if len(findings) != 0 {
		t.Fatalf("expected custom exclusion to ignore legacy, got %+v", findings)
	}
	findings, _ = runAuditTest(t, root, Options{Excludes: []string{"legacy/**"}})
	if len(findings) != 0 {
		t.Fatalf("expected glob exclusion to ignore legacy, got %+v", findings)
	}
	var out, errOut bytes.Buffer
	code := runMain([]string{"-exclude", "legacy", root}, &out, &errOut)
	if code != 0 {
		t.Fatalf("CLI custom exclusion failed: exit %d, %s %s", code, out.String(), errOut.String())
	}
}

func TestDeterminismAndConcisePaths(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/b/job.go", []byte(`package b

import "os/exec"

func Run() error { return exec.Command("node", "b.js").Run() }
`))
	writeTestFile(t, root, "internal/jobs/a/job.go", []byte(`package a

// TODO finish
func Run() error { return nil }
`))
	writeTestFile(t, root, "internal/jobs/a/raw.txt", []byte{0xff})

	first, _ := runAuditTest(t, root, Options{})
	second, _ := runAuditTest(t, root, Options{})
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("audit output is not deterministic:\n%+v\n%+v", first, second)
	}
	for i, f := range first {
		if filepath.IsAbs(f.Path) || strings.Contains(f.Path, "\\") {
			t.Fatalf("path is not concise relative slash path: %q", f.Path)
		}
		if i > 0 {
			prev := first[i-1]
			if prev.Severity > f.Severity ||
				(prev.Severity == f.Severity && prev.Path > f.Path) {
				t.Fatalf("findings are not sorted: %+v before %+v", prev, f)
			}
		}
	}

	var out, errOut bytes.Buffer
	code := runMain([]string{root}, &out, &errOut)
	if code != 1 {
		t.Fatalf("hard errors should exit 1, got %d (%s %s)", code, out.String(), errOut.String())
	}
	if strings.Contains(out.String(), root) {
		t.Fatalf("output leaked absolute temp root: %s", out.String())
	}
}

func TestParseErrorIsHardFailure(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "internal/jobs/broken/job.go", []byte("package broken\n\nfunc {\n"))
	findings, _ := runAuditTest(t, root, Options{})
	if !hasFinding(findings, "go-parse", SeverityError) {
		t.Fatalf("expected parse error, got %+v", findings)
	}
}
