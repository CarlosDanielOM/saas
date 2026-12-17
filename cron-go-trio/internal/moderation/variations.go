package moderation

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"dimacron/internal/doc"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

const (
	VariationVersion = "spelling-variants-v1"
	VariationModel   = "meta/muse-spark-1.3-contributor"
	symbolVersion    = "symbol-families-v1"
)

type Variation struct {
	Term          string   `bson:"term"`
	Spellings     []string `bson:"spellings"`
	Pattern       Pattern  `bson:"pattern"`
	Version       string   `bson:"version"`
	AllowSpaces   *bool    `bson:"allowSpaces,omitempty"`
	SymbolVersion string   `bson:"symbolVersion,omitempty"`
}

func VariationTerm(term string) string {
	text := strings.Join(strings.FieldsFunc(norm.NFC.String(term), doc.IsJSSpace), " ")
	return cases.Lower(language.Und).String(text)
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func VariationKey(channel, term string) string {
	key, _ := doc.Marshal([]string{channel, VariationTerm(term), VariationVersion})
	return digest(key)
}

func editDistance(a, b string) int {
	right := []rune(b)
	row := make([]int, len(right)+1)
	for i := range row {
		row[i] = i
	}
	for _, r := range a {
		diagonal := row[0]
		row[0]++
		for j, v := range right {
			cost := 0
			if r != v {
				cost = 1
			}
			diagonal, row[j+1] = row[j+1], min(row[j]+1, row[j+1]+1, diagonal+cost)
		}
	}
	return row[len(right)]
}

var symbols = map[rune]string{
	'a': "[a4@]", 'b': "[b8]", 'e': "[e3]", 'g': "[g9]", 'i': "[i1!¡|]",
	'l': "[l1!¡|]", 'o': "[o0]", 's': "[s5$]", 't': "[t7+]", 'z': "[z2]",
}

// Model output is always quoted as literal text. Only this compiler creates
// repetition, gaps and symbol classes.
func spellingSource(text string, short, spaces, broad bool) string {
	if short && !spaces {
		return regexp.QuoteMeta(text)
	}
	var out strings.Builder
	var prior rune
	for _, r := range text {
		repeat := !short && unicode.IsLetter(r)
		if repeat && prior == r {
			continue
		}
		prior = 0
		token := regexp.QuoteMeta(string(r))
		if repeat {
			prior = r
			if broad && symbols[r] != "" {
				token = symbols[r]
			}
		} else if r == ' ' {
			token = `\s+`
		}
		switch {
		case !spaces:
			out.WriteString(token)
			if repeat {
				out.WriteByte('+')
			}
		case broad && repeat && out.Len() > 0:
			out.WriteString(`(?:\s*` + token + ")+")
		default:
			if out.Len() > 0 {
				out.WriteString(`\s*`)
			}
			out.WriteString(token)
			if repeat {
				out.WriteString(`(?:\s*` + token + ")*")
			}
		}
	}
	return out.String()
}

func compileSpellings(spellings []string, short, spaces, broad bool, limit int) (string, error) {
	var sources []string
	for _, s := range spellings {
		source := spellingSource(s, short, spaces, broad)
		if !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	pattern := "(?:" + strings.Join(sources, "|") + ")"
	if doc.RuneCount(pattern) > limit {
		return "", errors.New("Generated pattern is too long")
	}
	return pattern, nil
}

func BuildVariation(term string, suggestions []string) (Variation, error) {
	term = VariationTerm(term)
	size := doc.RuneCount(term)
	if size == 0 || size > 100 || len(suggestions) > 8 {
		return Variation{}, errors.New("Invalid generated variations")
	}
	folded := fold(term)
	spellings := []string{term}
	if folded != term {
		spellings = append(spellings, folded)
	}
	for _, s := range suggestions {
		candidate := VariationTerm(s)
		if candidate == "" || doc.RuneCount(candidate) > 100 || size < 3 && candidate != term ||
			(candidate != term+"ing" && candidate != term+"ed" && editDistance(folded, fold(candidate)) > 2) {
			return Variation{}, errors.New("Generated spelling is too far from its blocked word")
		}
		if !slices.Contains(spellings, candidate) {
			spellings = append(spellings, candidate)
		}
	}
	source, err := compileSpellings(spellings, size < 3, false, false, 2000)
	if err != nil {
		return Variation{}, err
	}
	if size >= 3 {
		for i, r := range term {
			if !unicode.IsLetter(r) {
				continue
			}
			repeated := term[:i] + strings.Repeat(string(r), 2) + term[i:]
			if !slices.Contains(spellings, repeated) {
				spellings = append(spellings, repeated)
			}
			break
		}
	}
	return Variation{Term: term, Spellings: spellings, Version: VariationVersion, Pattern: Pattern{
		ID: "auto-" + VariationKey("", term)[:24], Source: source, Boundary: "whole_word", IgnoreCase: true,
	}}, nil
}

func (v Variation) WithSpacing(spaces, broad bool) (Variation, error) {
	short := doc.RuneCount(v.Term) < 3
	broad = broad && !short
	if (v.AllowSpaces != nil && *v.AllowSpaces) == spaces && (v.SymbolVersion == symbolVersion) == broad {
		return v, nil
	}
	source, err := compileSpellings(v.Spellings, short, spaces, broad, 16000)
	if err != nil {
		return Variation{}, err
	}
	v.Pattern.Source = source
	v.AllowSpaces = &spaces
	v.SymbolVersion = ""
	if broad {
		v.SymbolVersion = symbolVersion
	}
	return v, nil
}

func VariationPattern(entries []Variation, spaces, broad bool, overrides map[string]string) (Pattern, error) {
	sources := make([]string, 0, len(entries))
	for _, entry := range entries {
		source, ok := overrides[entry.Term]
		if !ok {
			v, err := entry.WithSpacing(spaces, broad)
			if err != nil {
				return Pattern{}, err
			}
			source = v.Pattern.Source
		} else {
			re, err := regexp.Compile("(?i)" + source)
			if err != nil || doc.TrimSpace(source) == "" || doc.RuneCount(source) > 16000 || re.MatchString("") {
				return Pattern{}, errors.New("Invalid variation regex. Use RE2 without lookaround, backreferences, or empty matches.")
			}
		}
		sources = append(sources, "(?:"+source+")")
	}
	source := "(?:" + strings.Join(sources, "|") + ")"
	return Pattern{"auto-all-" + digest([]byte(source))[:24], source, "whole_word", true}, nil
}

func validateVariations(entries []Variation) error {
	if len(entries) == 0 {
		return nil
	}
	pattern, err := VariationPattern(entries, false, false, nil)
	if err != nil {
		return err
	}
	var terms []string
	for _, entry := range entries {
		terms = append(terms, entry.Term)
	}
	matches, err := FindBlacklistMatches(strings.Join(terms, " "), nil, []Pattern{pattern})
	if err != nil || len(matches) == 0 {
		return errors.New("Generated pattern failed validation")
	}
	return nil
}
