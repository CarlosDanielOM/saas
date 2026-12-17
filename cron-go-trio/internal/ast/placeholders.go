package ast

import (
	"strconv"
	"strings"
)

// PlaceholderResult is template text with &pN / &t resolved.
type PlaceholderResult struct {
	Text string
	// Variables holds literal argument values bound as %(cmd_arg_…) names.
	Variables map[string]string
	Error     string
}

// ResolveArgumentPlaceholders replaces &pN (Nth argument word) and &t (the
// rest after the highest &pN used so far). With literal set, values are
// bound to fresh memory variables so argument text is never evaluated.
// newID supplies the 32-hex prefix (nil uses NewUUID).
func ResolveArgumentPlaceholders(template, argument string, literal bool, newID func() string) PlaceholderResult {
	if !strings.Contains(template, "&p") && !strings.Contains(template, "&t") {
		return PlaceholderResult{Text: template}
	}
	if newID == nil {
		newID = NewUUID
	}
	vars := map[string]string{}
	prefix := "cmd_arg_" + strings.ReplaceAll(newID(), "-", "")
	bind := func(value string) string {
		if !literal {
			return value
		}
		name := prefix + "_" + strconv.Itoa(len(vars))
		vars[name] = value
		return "%(" + name + ")"
	}
	tokens := SplitSpace(Trim(argument))
	created := map[int]bool{}
	maxCreated := 0
	textMode := false
	textTail := ""
	invalidOrder := false

	var out strings.Builder
	i := 0
	for i < len(template) {
		if template[i] != '&' || i+1 >= len(template) {
			out.WriteByte(template[i])
			i++
			continue
		}
		next := template[i+1]
		if next == 'p' {
			j := i + 2
			for j < len(template) && isDigit(template[j]) {
				j++
			}
			if j == i+2 {
				out.WriteByte('&')
				i++
				continue
			}
			position, ok := parseIntPrefix(template[i+2 : j])
			i = j
			if !ok || position < 1 {
				continue
			}
			already := created[position]
			if textMode && !already {
				invalidOrder = true
				continue
			}
			if !already {
				created[position] = true
				if position > maxCreated {
					maxCreated = position
				}
			}
			value := ""
			if position-1 < len(tokens) {
				value = tokens[position-1]
			}
			out.WriteString(bind(value))
			continue
		}
		if next == 't' && (i+2 >= len(template) || !isWordByte(template[i+2])) {
			if !textMode {
				textMode = true
				if maxCreated < len(tokens) {
					textTail = strings.Join(tokens[maxCreated:], " ")
				}
			}
			out.WriteString(bind(textTail))
			i += 2
			continue
		}
		out.WriteByte('&')
		i++
	}
	if invalidOrder {
		return PlaceholderResult{Text: out.String(), Error: "cannot create new &pN after &t"}
	}
	return PlaceholderResult{Text: out.String(), Variables: vars}
}
