package ast

import (
	"context"
	"strings"
)

// SegmentKind is a piece of command text as the renderer splits it.
type SegmentKind string

const (
	SegmentText     SegmentKind = "text"
	SegmentExpr     SegmentKind = "expr"
	SegmentUnclosed SegmentKind = "unclosed"
)

// SourceSegment is plain text (copied), one top-level expression (parsed
// and evaluated on its own), or an unclosed start token (rendering stops).
type SourceSegment struct {
	Kind SegmentKind
	Text string
}

func isEscapedAt(input string, i int) bool {
	n := 0
	for j := i - 1; j >= 0 && input[j] == '\\'; j-- {
		n++
	}
	return n%2 == 1
}

// findExpressionEnd returns the index of the ')' closing an expression
// whose body starts at start, or -1.
func findExpressionEnd(input string, start int) int {
	depth := 1
	var quote byte
	for i := start; i < len(input); i++ {
		c := input[i]
		if quote != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"', '\'':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// ScanSourceSegments splits command text exactly like Render. Adjacent
// text is merged.
func (s *Syntax) ScanSourceSegments(input string) []SourceSegment {
	starts := s.startTokensLongestFirst()
	var segments []SourceSegment
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			segments = append(segments, SourceSegment{Kind: SegmentText, Text: text.String()})
			text.Reset()
		}
	}
	i := 0
	for i < len(input) {
		token := ""
		for _, t := range starts {
			if hasPrefixAt(input, i, t) {
				token = t
				break
			}
		}
		if token == "" || isEscapedAt(input, i) {
			size := runeSize(input, i)
			text.WriteString(input[i : i+size])
			i += size
			continue
		}
		end := findExpressionEnd(input, i+len(token))
		flush()
		if end == -1 {
			segments = append(segments, SourceSegment{Kind: SegmentUnclosed, Text: input[i:]})
			return segments
		}
		segments = append(segments, SourceSegment{Kind: SegmentExpr, Text: input[i : end+1]})
		i = end + 1
	}
	flush()
	return segments
}

// Rendered is rendered text and the context the render left.
type Rendered struct {
	Text    string
	Context *ExecutionContext
}

// Render evaluates every top-level expression of command text in order,
// threading the context, and copies plain text unchanged.
func (e *Engine) Render(ctx context.Context, input string, ec *ExecutionContext) (Rendered, error) {
	ec.ensure()
	var out strings.Builder
	cur := ec
	for _, seg := range e.syntax.ScanSourceSegments(input) {
		switch seg.Kind {
		case SegmentText:
			out.WriteString(seg.Text)
			continue
		case SegmentUnclosed:
			out.WriteString("[Parse error: Unclosed expression]")
			return Rendered{Text: out.String(), Context: cur}, nil
		}
		parsed := e.syntax.Parse(seg.Text)
		if parsed.Error != "" {
			out.WriteString("[Parse error: " + parsed.Error + "]")
			continue
		}
		v, next, err := e.eval(ctx, parsed.AST, cur)
		if next != nil {
			cur = next
		}
		if err != nil {
			return Rendered{Text: out.String(), Context: cur}, err
		}
		out.WriteString(Text(v))
	}
	return Rendered{Text: out.String(), Context: cur}, nil
}

// UnescapeRenderedText is the final pass over a reply: \$ \% \* \# \^ lose
// their backslash (how chat shows a literal "$(").
func UnescapeRenderedText(input string) string {
	if !strings.Contains(input, "\\") {
		return input
	}
	var b strings.Builder
	for i := 0; i < len(input); i++ {
		if input[i] == '\\' && i+1 < len(input) {
			switch input[i+1] {
			case '$', '%', '*', '#', '^':
				b.WriteByte(input[i+1])
				i++
				continue
			}
		}
		b.WriteByte(input[i])
	}
	return b.String()
}
