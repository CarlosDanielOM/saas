package moderation

import (
	"regexp"
	"sort"
	"strings"
	"unicode"

	"dimacron/internal/doc"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

type Pattern struct {
	ID         string `bson:"id"`
	Source     string `bson:"source"`
	Boundary   string `bson:"boundary"`
	IgnoreCase bool   `bson:"ignoreCase"`
}

// Match offsets count Unicode code points in the original message.
type Match struct {
	MatcherID, Text string
	Start, End      int
}

func fold(s string) string {
	decomposed := norm.NFD.String(s)
	stripped := strings.Map(func(r rune) rune {
		if unicode.IsMark(r) {
			return -1
		}
		return r
	}, decomposed)
	return cases.Lower(language.Und).String(stripped)
}

// RE2 consumes the separators. Extracting the second capture keeps the
// returned span independent of the width of surrounding Unicode characters.
func (p Pattern) find(text string) (int, int, error) {
	source := p.Source
	if p.Boundary == "whole_word" {
		source = "(^|[^\\p{L}\\p{N}])(" + source + ")($|[^\\p{L}\\p{N}])"
	}
	if p.IgnoreCase {
		source = "(?i)" + source
	}
	re, err := regexp.Compile(source)
	if err != nil {
		return 0, 0, err
	}
	span := re.FindStringSubmatchIndex(text)
	if span == nil {
		return 0, 0, nil
	}
	if p.Boundary == "whole_word" {
		return span[4], span[5], nil
	}
	return span[0], span[1], nil
}

func literalMatch(text string, terms []string) (Match, error) {
	var sources []string
	for _, term := range terms {
		normalized := doc.TrimSpace(fold(term))
		if normalized != "" {
			sources = append(sources, normalized)
		}
	}
	if len(sources) == 0 {
		return Match{}, nil
	}
	sort.SliceStable(sources, func(i, j int) bool { return doc.RuneCount(sources[i]) > doc.RuneCount(sources[j]) })
	for i, s := range sources {
		sources[i] = strings.Join(strings.FieldsFunc(regexp.QuoteMeta(s), doc.IsJSSpace), "[\\s\\v\\p{Z}\\x{FEFF}]+")
	}
	original := []rune(text)
	var folded strings.Builder
	var offsets []int
	for i, r := range original {
		part := fold(string(r))
		folded.WriteString(part)
		for range part {
			offsets = append(offsets, i)
		}
	}
	s := folded.String()
	p := Pattern{Source: strings.Join(sources, "|"), Boundary: "whole_word", IgnoreCase: true}
	start, end, err := p.find(s)
	if err != nil || start == end {
		return Match{}, err
	}
	a, b := offsets[doc.RuneCount(s[:start])], offsets[doc.RuneCount(s[:end])-1]+1
	return Match{"literal", string(original[a:b]), a, b}, nil
}

func FindBlacklistMatches(text string, terms []string, patterns []Pattern) ([]Match, error) {
	matches := []Match{}
	literal, err := literalMatch(text, terms)
	if err != nil {
		return nil, err
	}
	if literal.Text != "" {
		matches = append(matches, literal)
	}
	for _, p := range patterns {
		a, b, err := p.find(text)
		if err != nil {
			return nil, err
		}
		if a == b {
			continue
		}
		matches = append(matches, Match{p.ID, text[a:b], doc.RuneCount(text[:a]), doc.RuneCount(text[:b])})
	}
	return matches, nil
}
