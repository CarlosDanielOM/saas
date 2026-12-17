package functions

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"dimacron/internal/ast"
	"dimacron/internal/doc"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

func registerString(r *ast.Registry, d Deps) error {
	for _, name := range []string{"upper", "lower", "title", "capitalize", "trim", "length", "slice", "replace"} {
		if err := registerBuiltin(r, name, stringValue); err != nil {
			return err
		}
	}
	return nil
}

func stringValue(c *ast.Call) (ast.Value, error) {
	switch c.Name {
	case "slice":
		return stringSlice(c), nil
	case "replace":
		from, text := textArg(c, 0), join(c, 2)
		if from == "" {
			return text, nil
		}
		return strings.ReplaceAll(text, from, textArg(c, 1)), nil
	}
	text := join(c, 0)
	switch c.Name {
	case "upper":
		return cases.Upper(language.Und).String(text), nil
	case "lower":
		return ast.Lower(text), nil
	case "title":
		upper := cases.Upper(language.Und)
		var out strings.Builder
		start := true
		for _, ch := range ast.Lower(text) {
			if start && unicode.IsLetter(ch) {
				out.WriteString(upper.String(string(ch)))
			} else {
				out.WriteRune(ch)
			}
			start = ast.IsSpace(ch)
		}
		return out.String(), nil
	case "capitalize":
		_, n := utf8.DecodeRuneInString(text)
		return cases.Upper(language.Und).String(text[:n]) + text[n:], nil
	case "trim":
		return ast.Trim(text), nil
	default:
		return strconv.Itoa(utf8.RuneCountInString(text)), nil
	}
}

var stringIndex = regexp.MustCompile("^-?[0-9]+$")

func stringSlice(c *ast.Call) string {
	i := 0
	take := func() string {
		token := ast.Trim(textArg(c, i))
		if token == "-" {
			next := ast.Trim(textArg(c, i+1))
			if stringIndex.MatchString(next) {
				i += 2
				return "-" + next
			}
		}
		if stringIndex.MatchString(token) {
			i++
			return token
		}
		return ""
	}
	start := take()
	if start == "" {
		return ""
	}
	end := take()
	text := []rune(join(c, i))
	index := func(raw string, fallback int) int {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || !doc.IsFinite(n) {
			return fallback
		}
		if n < 0 {
			n += float64(len(text))
		}
		return int(max(0, min(float64(len(text)), n)))
	}
	a, b := index(start, 0), index(end, len(text))
	return string(text[a:max(a, b)])
}
