package wire

import (
	"bytes"
	"encoding/json"
)

// MarshalJSON matches JSON.stringify for the values workers serialize:
// compact output, no HTML escaping, literal UTF-8 and no trailing newline.
// encoding/json always escapes U+2028 and U+2029, so they are restored to
// their literal UTF-8 bytes afterwards without touching escaped backslashes
// or literal `\u2028`/`\u2029` text.
func MarshalJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	out := buffer.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return unescapeJSONLineSeparators(out), nil
}

func unescapeJSONLineSeparators(input []byte) []byte {
	if !bytes.Contains(input, []byte(`\u2028`)) && !bytes.Contains(input, []byte(`\u2029`)) {
		return input
	}
	out := make([]byte, 0, len(input))
	for i := 0; i < len(input); {
		if input[i] != '\\' || i+1 >= len(input) {
			out = append(out, input[i])
			i++
			continue
		}
		switch input[i+1] {
		case '\\':
			out = append(out, input[i], input[i+1])
			i += 2
		case 'u':
			if i+6 <= len(input) {
				switch string(input[i : i+6]) {
				case `\u2028`:
					out = append(out, 0xe2, 0x80, 0xa8)
					i += 6
					continue
				case `\u2029`:
					out = append(out, 0xe2, 0x80, 0xa9)
					i += 6
					continue
				}
			}
			out = append(out, input[i])
			i++
		default:
			out = append(out, input[i], input[i+1])
			i += 2
		}
	}
	return out
}
