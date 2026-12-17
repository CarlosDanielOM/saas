package defense

import (
	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

var defenseMessages = map[string]map[string]string{
	"en": {
		"protection": "⚠️ Follow flood detected! Follow protection enabled. Use !defmode to activate attack mode.",
		"attack":     "🚨 Attack mode activated! Banning all followers from this wave.",
	},
	"es": {
		"protection": "⚠️ ¡Avalancha de follows detectada! Protección de follows activada. Usa !defmode para activar el modo ataque.",
		"attack":     "🚨 ¡Modo ataque activado! Baneando todos los follows de esta ola.",
	},
}

const defaultModerationReasonAttack = "DimaBot follow defense attack mode"

// marshalNoEscape matches JSON.stringify's UTF-8 output, including literal
// HTML characters and U+2028/U+2029.
func marshalNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

// jsStringOrEmpty mirrors String(value || ”): falsy values become empty.
func jsStringOrEmpty(value any) string {
	return doc.JSStringOrEmpty(value)
}

func trimRunes(s string, n int) string {
	return doc.LimitRunes(s, n)
}

func stringsTrim(s string) string {
	return wire.TrimSpace(s)
}
