package moderation

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// BlacklistEvaluationResult is the legacy blacklist rule outcome.
type BlacklistEvaluationResult struct {
	Triggered   bool
	MatchedText string
	HasMatch    bool
}

// jsWhitespaceClass matches the code points treated as whitespace by
// ECMAScript \s: Unicode Z categories plus ASCII whitespace and the BOM, but
// not U+0085 NEL.
const jsWhitespaceClass = `[\t\n\x{000B}\f\r\x{FEFF}\p{Z}]`

func blacklistWhitespaceRuns(text string) string {
	var out strings.Builder
	out.Grow(len(text))
	inSpace := false
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if jsSpace(r) {
			if !inSpace {
				out.WriteString("(?:")
				out.WriteString(jsWhitespaceClass)
				out.WriteString(")+")
				inSpace = true
			}
			i += size
			continue
		}
		inSpace = false
		out.WriteRune(r)
		i += size
	}
	return out.String()
}

// BlacklistPattern is the compiled literal whole-word matcher.
type BlacklistPattern struct {
	re *regexp.Regexp
}

// CompileBlacklistPattern compiles folded literal terms into one whole-word
// expression with Unicode letter/number boundaries.
func CompileBlacklistPattern(terms []string) *BlacklistPattern {
	folded := make([]string, 0, len(terms))
	for _, term := range terms {
		value := TrimJS(FoldText(term))
		if value != "" {
			folded = append(folded, value)
		}
	}
	if len(folded) == 0 {
		return nil
	}
	sort.SliceStable(folded, func(i, j int) bool {
		return RuneCount(folded[i]) > RuneCount(folded[j])
	})
	parts := make([]string, len(folded))
	for i, term := range folded {
		parts[i] = blacklistWhitespaceRuns(EscapeRegExp(term))
	}
	alternation := strings.Join(parts, "|")
	source := `(?i)(^|[^\p{L}\p{N}])((?:` + alternation + `))([^\p{L}\p{N}]|$)`
	re, err := regexp.Compile(source)
	if err != nil {
		return nil
	}
	return &BlacklistPattern{re: re}
}

// Match reports whether the compiled terms match folded text.
func (p *BlacklistPattern) Match(text string) bool {
	if p == nil || p.re == nil {
		return false
	}
	return p.re.MatchString(FoldText(text))
}

// Find returns the first match term span in the source text as byte offsets.
func (p *BlacklistPattern) Find(source string) (string, int, int, bool) {
	if p == nil || p.re == nil {
		return "", 0, 0, false
	}
	folded, starts, spans := foldWithSourceSpans(source)
	loc := p.re.FindStringSubmatchIndex(folded)
	if loc == nil || len(starts) == 0 {
		return "", 0, 0, false
	}
	startIndex := sort.Search(len(starts), func(i int) bool { return starts[i] >= loc[4] })
	if startIndex >= len(starts) {
		return "", 0, 0, false
	}
	endIndex := sort.Search(len(starts), func(i int) bool { return starts[i] >= loc[5] }) - 1
	if endIndex < startIndex {
		endIndex = startIndex
	}
	start := spans[startIndex].start
	end := spans[endIndex].end
	if end < start {
		end = start
	}
	return source[start:end], start, end, true
}

type sourceSpan struct {
	start int
	end   int
}

func foldWithSourceSpans(source string) (string, []int, []sourceSpan) {
	var folded strings.Builder
	folded.Grow(len(source))
	starts := make([]int, 0, len(source))
	spans := make([]sourceSpan, 0, len(source))
	for index := 0; index < len(source); {
		r, size := utf8.DecodeRuneInString(source[index:])
		part := FoldText(string(r))
		for len(part) > 0 {
			foldedRune, runeSize := utf8.DecodeRuneInString(part)
			starts = append(starts, folded.Len())
			spans = append(spans, sourceSpan{start: index, end: index + size})
			folded.WriteRune(foldedRune)
			part = part[runeSize:]
		}
		index += size
	}
	return folded.String(), starts, spans
}

// EvaluateBlacklistRule evaluates a compiled pattern against folded text.
func EvaluateBlacklistRule(text string, pattern *BlacklistPattern) BlacklistEvaluationResult {
	if pattern == nil {
		return BlacklistEvaluationResult{}
	}
	folded := FoldText(text)
	loc := pattern.re.FindStringSubmatchIndex(folded)
	if loc == nil {
		return BlacklistEvaluationResult{}
	}
	matched := folded[loc[4]:loc[5]]
	return BlacklistEvaluationResult{Triggered: true, MatchedText: matched, HasMatch: true}
}
