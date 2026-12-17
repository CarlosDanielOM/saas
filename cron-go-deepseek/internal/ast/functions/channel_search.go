package functions

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"dimacron/internal/platform"
)

var twitchRomanInstallments = []string{
	"", "i", "ii", "iii", "iv", "v", "vi", "vii", "viii", "ix",
	"x", "xi", "xii", "xiii", "xiv", "xv", "xvi", "xvii", "xviii", "xix",
	"xx", "xxi", "xxii", "xxiii", "xxiv", "xxv", "xxvi", "xxvii", "xxviii", "xxix",
	"xxx", "xxxi", "xxxii", "xxxiii", "xxxiv", "xxxv", "xxxvi", "xxxvii", "xxxviii", "xxxix",
}

func twitchAsciiDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func twitchNormalizeDigits(token string) string {
	number, ok := twitchNumber(token)
	if !ok {
		return token
	}
	return ValueString(number)
}

func twitchCategoryTokens(title string) []string {
	decomposed := norm.NFKD.String(title)
	var stripped strings.Builder
	for _, r := range decomposed {
		if unicode.IsMark(r) {
			continue
		}
		stripped.WriteRune(r)
	}
	lowered := strings.ToLower(stripped.String())
	lowered = strings.ReplaceAll(lowered, "'", "")
	lowered = strings.ReplaceAll(lowered, "’", "")

	runes := []rune(lowered)
	var spaced strings.Builder
	for i, r := range runes {
		if i > 0 {
			prev := runes[i-1]
			if (unicode.IsLetter(prev) && unicode.IsDigit(r)) || (unicode.IsDigit(prev) && unicode.IsLetter(r)) {
				spaced.WriteByte(' ')
			}
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			spaced.WriteRune(r)
		} else {
			spaced.WriteByte(' ')
		}
	}
	tokens := strings.Fields(spaced.String())
	for index, token := range tokens {
		roman := -1
		if index > 0 {
			for i, candidate := range twitchRomanInstallments {
				if candidate == token {
					roman = i
					break
				}
			}
		}
		if roman > 0 {
			tokens[index] = fmt.Sprintf("%d", roman)
		} else if twitchAsciiDigits(token) {
			tokens[index] = twitchNormalizeDigits(token)
		}
	}
	return tokens
}

func twitchCollapseSpaces(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func twitchCategoryQueries(query string) []string {
	tokens := twitchCategoryTokens(query)
	arabic := strings.Join(tokens, " ")
	romanTokens := make([]string, len(tokens))
	hasNumber := false
	for i, token := range tokens {
		if twitchAsciiDigits(token) {
			hasNumber = true
			number, ok := twitchNumber(token)
			if ok && number >= 0 && number < float64(len(twitchRomanInstallments)) {
				if roman := twitchRomanInstallments[int(number)]; roman != "" {
					romanTokens[i] = roman
					continue
				}
			}
			romanTokens[i] = token
			continue
		}
		romanTokens[i] = token
	}
	roman := strings.Join(romanTokens, " ")
	nonNumeric := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if !twitchAsciiDigits(token) {
			nonNumeric = append(nonNumeric, token)
		}
	}
	base := strings.Join(nonNumeric, " ")
	candidates := []string{
		twitchCollapseSpaces(strings.ToLower(query)),
		arabic,
		roman,
	}
	if hasNumber {
		candidates = append(candidates, base)
	}
	seen := make(map[string]struct{})
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}
		seen[candidate] = struct{}{}
		out = append(out, candidate)
	}
	return out
}

func twitchCategoryMatchScore(query, title string) int64 {
	requested := twitchCategoryTokens(query)
	candidate := twitchCategoryTokens(title)
	if len(requested) == 0 {
		return 0
	}
	numbers := make([]string, 0)
	for _, token := range requested {
		if twitchAsciiDigits(token) {
			numbers = append(numbers, token)
		}
	}
	candidateNumbers := make([]string, 0)
	for _, token := range candidate {
		if twitchAsciiDigits(token) {
			candidateNumbers = append(candidateNumbers, token)
		}
	}
	if len(numbers) > 0 && strings.Join(numbers, " ") != strings.Join(candidateNumbers, " ") {
		return 0
	}
	if strings.ToLower(strings.TrimSpace(query)) == strings.ToLower(strings.TrimSpace(title)) {
		return 4
	}
	if strings.Join(requested, " ") == strings.Join(candidate, " ") {
		return 3
	}
	remaining := make([]string, len(candidate))
	copy(remaining, candidate)
	for _, token := range requested {
		found := -1
		for i, word := range remaining {
			if word == token || (!twitchAsciiDigits(token) && strings.HasPrefix(word, token)) {
				found = i
				break
			}
		}
		if found < 0 {
			return 0
		}
		remaining = append(remaining[:found], remaining[found+1:]...)
	}
	if len(remaining) == 0 {
		return 2
	}
	return 1
}

func twitchSearchCategories(ctx context.Context, env *platform.Env, query string) twitchAPIResult {
	queries := twitchCategoryQueries(query)
	if len(queries) == 0 {
		return twitchAPIResult{Err: true, Message: "Please provide a game name", Status: 400}
	}
	ordered := make([]map[string]any, 0)
	indexed := make(map[string]int)
	for _, searchQuery := range queries {
		params := url.Values{}
		params.Set("query", searchQuery)
		params.Set("first", "100")
		response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "search/categories", params, nil)
		if err != nil {
			twitchLog(ctx, env, platform.LogLevelError, "searchCategories", "searchCategories failed", map[string]any{
				"error": err.Error(),
			})
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		payload, decodeErr := twitchDecodeJSONObject(response.Body)
		if decodeErr != nil {
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		if (response.Status != 0 && (response.Status < 200 || response.Status >= 300)) || Truthy(twitchErrorField(payload)) {
			message := twitchMessageField(payload)
			if message == "" {
				message = "Error searching for game"
			}
			status, hasStatus := twitchStatusField(payload)
			if !hasStatus {
				status = response.Status
			}
			errorType := twitchNullishString(payload, "error", "error")
			if errorType == "" {
				errorType = "error"
			}
			return twitchAPIResult{Err: true, Message: message, Status: status, Type: errorType}
		}
		list := twitchArrayField(payload, "data")
		if list == nil {
			return twitchAPIResult{Err: true, Message: "Internal server error"}
		}
		conclusive := false
		for _, item := range list {
			category, ok := item.(map[string]any)
			if !ok || category == nil {
				return twitchAPIResult{Err: true, Message: "Internal server error"}
			}
			id := twitchStringField(category, "id")
			if position, exists := indexed[id]; exists {
				ordered[position] = category
			} else {
				indexed[id] = len(ordered)
				ordered = append(ordered, category)
			}
			if twitchCategoryMatchScore(query, twitchStringField(category, "name")) >= 3 {
				conclusive = true
			}
		}
		if conclusive {
			break
		}
	}
	type rankedCategory struct {
		category map[string]any
		score    int64
	}
	ranked := make([]rankedCategory, 0, len(ordered))
	for _, category := range ordered {
		score := twitchCategoryMatchScore(query, twitchStringField(category, "name"))
		if score > 0 {
			ranked = append(ranked, rankedCategory{category: category, score: score})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		left := strings.ToLower(twitchStringField(ranked[i].category, "name"))
		right := strings.ToLower(twitchStringField(ranked[j].category, "name"))
		return left < right
	})
	if len(ranked) > 0 {
		best := make([]map[string]any, 0)
		topScore := ranked[0].score
		for _, item := range ranked {
			if item.score == topScore {
				best = append(best, item.category)
			}
		}
		if len(best) > 1 {
			suggestions := make([]string, 0, 5)
			for _, category := range best {
				if len(suggestions) == 5 {
					break
				}
				suggestions = append(suggestions, twitchStringField(category, "name"))
			}
			return twitchAPIResult{
				Err:     true,
				Message: "Multiple games match. Please use a more specific title: " + strings.Join(suggestions, "; "),
				Status:  409,
				Type:    "ambiguous_game",
			}
		}
	}
	items := make([]map[string]any, 0, len(ranked))
	for _, item := range ranked {
		items = append(items, item.category)
	}
	message := "No matching game found"
	if len(items) > 0 {
		message = "Categories found"
	}
	return twitchAPIResult{Message: message, Items: items}
}

func twitchSearchGameByID(ctx context.Context, env *platform.Env, gameID string) (map[string]any, bool) {
	query := url.Values{}
	query.Set("id", gameID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodGet, "games", query, nil)
	if err != nil {
		return nil, false
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return nil, false
	}
	if Truthy(twitchErrorField(payload)) {
		return nil, false
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 {
		return nil, false
	}
	game, ok := list[0].(map[string]any)
	if !ok || game == nil {
		return nil, false
	}
	return game, true
}
