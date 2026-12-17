package functions

import "dimacron/internal/ast"

// Metadata for the language helpers, in the same form as the command
// catalog. The evaluator owns lazy timer evaluation and reserves its name.
func registerBuiltin(r *ast.Registry, name string, handler ast.Handler) error {
	entry := builtinCatalog[name]
	return r.Register(name, handler, &entry)
}

var builtinCatalog = map[string]ast.Metadata{
	"user": {
		Description: "Returns the username of the caller / current chatter. Optional \"ignore\" filters strip characters from that name: \"symbols\" removes every character that is not a letter, combining mark or number, \"numbers\" removes numeric characters. Both filters can be combined in any order, and the name keeps its casing. Returns \"viewer\" when the filters leave no letters or numbers.",
		Syntax:      "user [ignore [symbols] [numbers]]",
		Category:    "user",
		Examples:    []string{"user", "user ignore symbols", "user ignore numbers", "user ignore symbols numbers"},
		Keywords:    []string{"caller", "username", "who", "usuario", "nombre", "quien", "ignore", "filter", "symbols", "numbers", "filtrar", "simbolos", "numeros"},
	},
	"touser": {
		Description: "Returns the target username from the first argument; falls back to the caller when no argument is given.",
		Syntax:      "touser [target]",
		Category:    "user",
		Examples:    []string{"touser", "touser $(randomuser)"},
		Keywords:    []string{"target", "argument", "objetivo", "destinatario"},
	},
	"randomuser": {
		Description: "Returns a random chatter, excluding the channel blacklist. Use unique to avoid earlier picks in this execution, ignore followed by logins for additional exclusions, or local to replace the shared blacklist with only those exclusions. Returns a placeholder if no eligible chatter remains.",
		Syntax:      "randomuser [unique] [local] [ignore login ...]",
		Category:    "user",
		Examples:    []string{"randomuser", "randomuser unique", "randomuser unique ignore nightbot", "randomuser unique local ignore nightbot"},
		Keywords:    []string{"random chatter", "random viewer", "usuario aleatorio", "alguien random"},
	},
	"random": {
		Description: "Returns a random integer from 0 up to max-1. Max defaults to 100.",
		Syntax:      "random [max]",
		Category:    "random",
		Examples:    []string{"random", "random 50"},
		Keywords:    []string{"dice", "random number", "numero aleatorio", "dado", "azar"},
	},
	"count": {
		Description: "Persistent per-command counter: adds the increment and returns the total. With no inline increment, a signed chat argument such as -3 is supported; inline signed numbers are not.",
		Syntax:      "count [increment]",
		Category:    "counters",
		Examples:    []string{"count", "count 5"},
		Keywords:    []string{"counter", "contador", "increment", "times used", "veces usado"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"scount": {
		Description: "Simple counter: increments the per-command count by 1 and returns the new value.",
		Syntax:      "scount",
		Category:    "counters",
		Examples:    []string{"scount"},
		Keywords:    []string{"counter", "contador", "increment by one"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"bits": {
		Description: "Returns the bits amount of the current cheer event context (0 outside cheer events).",
		Syntax:      "bits",
		Category:    "counters",
		Examples:    []string{"bits"},
		Keywords:    []string{"bits", "cheer", "cheer amount"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"delay": {
		Description: "Pauses execution for the given number of seconds (0-60). Used to sequence multi-step command flows.",
		Syntax:      "delay seconds",
		Category:    "flow",
		Examples:    []string{"delay 3"},
		Keywords:    []string{"delay", "wait", "pause", "esperar", "pausa", "segundos"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"break": {
		Description: "Exits the current loop immediately.",
		Syntax:      "break",
		Category:    "flow",
		Examples:    []string{"break"},
		Keywords:    []string{"break", "exit loop", "salir del bucle"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"continue": {
		Description: "Skips the rest of the current loop iteration and continues with the next one.",
		Syntax:      "continue",
		Category:    "flow",
		Examples:    []string{"continue"},
		Keywords:    []string{"continue", "skip iteration", "continuar bucle"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"upper": {
		Description: "Converts text to UPPERCASE.",
		Syntax:      "upper text",
		Category:    "string",
		Examples:    []string{"upper hello"},
		Keywords:    []string{"uppercase", "mayusculas", "caps"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"lower": {
		Description: "Converts text to lowercase.",
		Syntax:      "lower text",
		Category:    "string",
		Examples:    []string{"lower HELLO"},
		Keywords:    []string{"lowercase", "minusculas"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"title": {
		Description: "Converts text to Title Case (first letter of each word capitalized).",
		Syntax:      "title text",
		Category:    "string",
		Examples:    []string{"title hello world"},
		Keywords:    []string{"title case", "capitalizar palabras"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"capitalize": {
		Description: "Capitalizes only the first character of the text.",
		Syntax:      "capitalize text",
		Category:    "string",
		Examples:    []string{"capitalize hello world"},
		Keywords:    []string{"capitalize", "primera letra mayuscula"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"trim": {
		Description: "Removes leading and trailing whitespace from text.",
		Syntax:      "trim text",
		Category:    "string",
		Examples:    []string{"trim $(touser)"},
		Keywords:    []string{"trim", "whitespace", "espacios"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"length": {
		Description: "Returns the character count of the text.",
		Syntax:      "length text",
		Category:    "string",
		Examples:    []string{"length hello"},
		Keywords:    []string{"length", "count characters", "longitud", "cuantas letras"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"slice": {
		Description: "Extracts a substring by index. Negative indexes wrap from the end. Numeric args come first, then the text.",
		Syntax:      "slice start [end] text",
		Category:    "string",
		Examples:    []string{"slice 0 5 hello world", "slice -5 hello world"},
		Keywords:    []string{"substring", "slice", "cut", "recortar", "parte del texto"},
		Surfaces:    []ast.Surface{"authoring"},
	},
	"replace": {
		Description: "Literal replace-all of a search string with a replacement (no regex). Quote multi-word search/replacement.",
		Syntax:      "replace search replacement text",
		Category:    "string",
		Examples:    []string{"replace a o banana"},
		Keywords:    []string{"replace", "sustituir", "reemplazar", "cambiar texto"},
		Surfaces:    []ast.Surface{"authoring"},
	},
}
