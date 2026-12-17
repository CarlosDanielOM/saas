package functions

import (
	"context"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"dimacron/internal/ast"
)

// stringSurfaceAuthoring mirrors the baseline `surfaces: ['authoring']` on
// every string function.
func stringSurfaceAuthoring() []string { return []string{"authoring"} }

func upperHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	return strings.ToUpper(JoinArgs(args, 0)), nil
}

func lowerHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	return strings.ToLower(JoinArgs(args, 0)), nil
}

func titleHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	return titleCase(JoinArgs(args, 0)), nil
}

// titleCase mirrors `joinArgs(args).toLowerCase().replace(/(?:^|\s)(\p{L})/gu,
// (match, letter) => match.replace(letter, letter.toUpperCase()))` using
// native UTF-8 runes and Unicode letter/space categories.
func titleCase(text string) string {
	lowered := strings.ToLower(text)
	var out strings.Builder
	out.Grow(len(lowered))
	atWordStart := true
	for _, r := range lowered {
		if atWordStart && unicode.IsLetter(r) {
			out.WriteRune(unicode.ToUpper(r))
		} else {
			out.WriteRune(r)
		}
		atWordStart = unicode.IsSpace(r)
	}
	return out.String()
}

func capitalizeHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	text := JoinArgs(args, 0)
	if text == "" {
		return "", nil
	}
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:], nil
}

func trimHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	return strings.TrimSpace(JoinArgs(args, 0)), nil
}

func lengthHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	return strconv.Itoa(RuneLength(JoinArgs(args, 0))), nil
}

func takeSliceNumber(args []any, idx int) (string, int, bool) {
	token := strings.TrimSpace(ValueString(Arg(args, idx)))
	if token == "-" && IsNumericArg(Arg(args, idx+1)) {
		return "-" + strings.TrimSpace(ValueString(Arg(args, idx+1))), idx + 2, true
	}
	if IsNumericArg(token) {
		return token, idx + 1, true
	}
	return "", idx, false
}

func sliceHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	startRaw, next, ok := takeSliceNumber(args, 0)
	if !ok {
		return "", nil
	}
	endRaw, next, hasEnd := takeSliceNumber(args, next)
	text := JoinArgs(args, next)
	runes := []rune(text)
	length := len(runes)
	start := ResolveSliceIndex(startRaw, length, 0)
	end := length
	if hasEnd {
		end = ResolveSliceIndex(endRaw, length, length)
	}
	if end < start {
		return "", nil
	}
	return string(runes[start:end]), nil
}

func replaceHandler(_ context.Context, _ *ast.Call, args []ast.Value) (ast.Value, error) {
	search := ValueString(Arg(args, 0))
	replacement := ValueString(Arg(args, 1))
	text := JoinArgs(args, 2)
	if search == "" || text == "" {
		return text, nil
	}
	return strings.ReplaceAll(text, search, replacement), nil
}

func registerStringFunctions(r *ast.Registry, deps Adapters) error {
	functions := []struct {
		name    string
		handler ast.Handler
		meta    ast.FunctionMeta
	}{
		{
			name:    "upper",
			handler: upperHandler,
			meta: ast.FunctionMeta{
				Description: "Converts text to UPPERCASE.",
				Syntax:      "upper text",
				Category:    "string",
				Examples:    []string{"upper hello"},
				Keywords:    []string{"uppercase", "mayusculas", "caps"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "lower",
			handler: lowerHandler,
			meta: ast.FunctionMeta{
				Description: "Converts text to lowercase.",
				Syntax:      "lower text",
				Category:    "string",
				Examples:    []string{"lower HELLO"},
				Keywords:    []string{"lowercase", "minusculas"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "title",
			handler: titleHandler,
			meta: ast.FunctionMeta{
				Description: "Converts text to Title Case (first letter of each word capitalized).",
				Syntax:      "title text",
				Category:    "string",
				Examples:    []string{"title hello world"},
				Keywords:    []string{"title case", "capitalizar palabras"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "capitalize",
			handler: capitalizeHandler,
			meta: ast.FunctionMeta{
				Description: "Capitalizes only the first character of the text.",
				Syntax:      "capitalize text",
				Category:    "string",
				Examples:    []string{"capitalize hello world"},
				Keywords:    []string{"capitalize", "primera letra mayuscula"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "trim",
			handler: trimHandler,
			meta: ast.FunctionMeta{
				Description: "Removes leading and trailing whitespace from text.",
				Syntax:      "trim text",
				Category:    "string",
				Examples:    []string{"trim $(touser)"},
				Keywords:    []string{"trim", "whitespace", "espacios"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "length",
			handler: lengthHandler,
			meta: ast.FunctionMeta{
				Description: "Returns the character count of the text.",
				Syntax:      "length text",
				Category:    "string",
				Examples:    []string{"length hello"},
				Keywords:    []string{"length", "count characters", "longitud", "cuantas letras"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "slice",
			handler: sliceHandler,
			meta: ast.FunctionMeta{
				Description: "Extracts a substring by index. Negative indexes wrap from the end. Numeric args come first, then the text.",
				Syntax:      "slice start [end] text",
				Category:    "string",
				Examples:    []string{"slice 0 5 hello world", "slice -5 hello world"},
				Keywords:    []string{"substring", "slice", "cut", "recortar", "parte del texto"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
		{
			name:    "replace",
			handler: replaceHandler,
			meta: ast.FunctionMeta{
				Description: "Literal replace-all of a search string with a replacement (no regex). Quote multi-word search/replacement.",
				Syntax:      "replace search replacement text",
				Category:    "string",
				Examples:    []string{"replace a o banana"},
				Keywords:    []string{"replace", "sustituir", "reemplazar", "cambiar texto"},
				Surfaces:    stringSurfaceAuthoring(),
			},
		},
	}
	for _, fn := range functions {
		if err := r.Register(fn.name, fn.handler, fn.meta); err != nil {
			return err
		}
	}
	return nil
}
