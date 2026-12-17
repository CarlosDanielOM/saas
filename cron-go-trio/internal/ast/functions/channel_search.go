package functions

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

var channelRoman = strings.Split(" i ii iii iv v vi vii viii ix x xi xii xiii xiv xv xvi xvii xviii xix xx xxi xxii xxiii xxiv xxv xxvi xxvii xxviii xxix xxx xxxi xxxii xxxiii xxxiv xxxv xxxvi xxxvii xxxviii xxxix", " ")
var channelDigits = regexp.MustCompile("^[0-9]+$")

func channelTokens(s string) []string {
	var b strings.Builder
	var prev rune
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		if unicode.IsMark(r) || r == '\'' || r == '’' {
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			r = ' '
		}
		if unicode.IsLetter(prev) && r >= '0' && r <= '9' || prev >= '0' && prev <= '9' && unicode.IsLetter(r) {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
		prev = r
	}
	tokens := strings.Fields(b.String())
	for i, t := range tokens {
		if n := slices.Index(channelRoman, t); i > 0 && n > 0 {
			tokens[i] = strconv.Itoa(n)
		} else if channelDigits.MatchString(t) {
			tokens[i] = doc.FormatNumber(ast.StringToNumber(t))
		}
	}
	return tokens
}

func channelQueries(query string) []string {
	tokens := channelTokens(query)
	var base, roman, out []string
	for _, t := range tokens {
		if channelDigits.MatchString(t) {
			if n, err := strconv.Atoi(t); err == nil && n > 0 && n < len(channelRoman) {
				t = channelRoman[n]
			}
		} else {
			base = append(base, t)
		}
		roman = append(roman, t)
	}
	raw := strings.Join(strings.FieldsFunc(strings.ToLower(query), doc.IsJSSpace), " ")
	for _, q := range []string{raw, strings.Join(tokens, " "), strings.Join(roman, " "), strings.Join(base, " ")} {
		if q != "" && !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

func channelScore(query, title string) int {
	need, have := channelTokens(query), channelTokens(title)
	if len(need) == 0 {
		return 0
	}
	numbers := func(words []string) []string {
		var nums []string
		for _, w := range words {
			if channelDigits.MatchString(w) {
				nums = append(nums, w)
			}
		}
		return nums
	}
	if n := numbers(need); len(n) > 0 && !slices.Equal(n, numbers(have)) {
		return 0
	}
	if ast.Lower(ast.Trim(query)) == ast.Lower(ast.Trim(title)) {
		return 4
	}
	if slices.Equal(need, have) {
		return 3
	}
	for _, t := range need {
		index := slices.IndexFunc(have, func(word string) bool {
			return word == t || !channelDigits.MatchString(t) && strings.HasPrefix(word, t)
		})
		if index < 0 {
			return 0
		}
		have = slices.Delete(have, index, index+1)
	}
	if len(have) == 0 {
		return 2
	}
	return 1
}

type channelGame struct {
	id, name string
	score    int
}

func channelSearch(c *ast.Call, d Deps, query string) (channelGame, string) {
	games := map[string]channelGame{}
	best := 0
	for _, s := range channelQueries(query) {
		resp := twitchRequest(c, d, twitch.RoleApp, "GET", "search/categories", url.Values{"query": {s}, "first": {"100"}}, nil)
		if resp.problem != "" {
			return channelGame{}, resp.problem
		}
		if resp.data == nil {
			return channelGame{}, twitchInternal
		}
		for _, row := range resp.data {
			id, name := doc.String(row, "id"), doc.String(row, "name")
			if id == "" || name == "" {
				continue
			}
			score := channelScore(query, name)
			games[id] = channelGame{id, name, score}
			best = max(best, score)
		}
		if best >= 3 {
			break
		}
	}
	var matches []channelGame
	for _, game := range games {
		if game.score == best && best > 0 {
			matches = append(matches, game)
		}
	}
	if len(matches) == 0 {
		return channelGame{}, "No matching game found"
	}
	if len(matches) > 1 {
		var names []string
		for _, g := range matches {
			names = append(names, g.name)
		}
		collate.New(language.English).SortStrings(names)
		return channelGame{}, "Multiple games match. Please use a more specific title: " + strings.Join(names[:min(len(names), 5)], "; ")
	}
	return matches[0], ""
}
