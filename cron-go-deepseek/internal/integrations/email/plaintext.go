package email

import (
	"html"
	"regexp"
	"strings"
)

var (
	hrefPattern     = regexp.MustCompile(`(?is)(?:^|\s)href\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)
	skipTextPattern = regexp.MustCompile(`(?is)(?:^|\s)data-skip-in-text\s*=\s*(?:"true"|'true'|true)(?:\s|$)`)
)

// htmlToText builds a plain-text Resend alternative for HTML bodies without
// adding a dependency on Node or a browser DOM. It preserves UTF-8 text,
// skips style/script/head content and images, and mirrors the baseline
// hideLinkHrefIfSameAsText behavior for anchors.
func htmlToText(input string) string {
	var out strings.Builder
	var anchor strings.Builder
	skipTag := ""
	skipDepth := 0
	inAnchor := false
	anchorHref := ""

	for i := 0; i < len(input); {
		if input[i] == '<' {
			if strings.HasPrefix(input[i:], "<!--") {
				end := strings.Index(input[i+4:], "-->")
				if end < 0 {
					break
				}
				i += 4 + end + 3
				continue
			}
			end := strings.IndexByte(input[i:], '>')
			if end < 0 {
				break
			}
			rawTag := input[i+1 : i+end]
			i += end + 1

			closing := strings.HasPrefix(rawTag, "/")
			body := rawTag
			if closing {
				body = rawTag[1:]
			}
			body = strings.TrimSpace(body)
			if body == "" || strings.HasPrefix(body, "!") || strings.HasPrefix(body, "?") {
				continue
			}

			nameEnd := 0
			for nameEnd < len(body) {
				c := body[nameEnd]
				if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
					nameEnd++
				} else {
					break
				}
			}
			if nameEnd == 0 {
				continue
			}
			name := strings.ToLower(body[:nameEnd])
			attributes := body[nameEnd:]

			if skipTag != "" {
				if name == skipTag {
					if closing {
						skipDepth--
						if skipDepth <= 0 {
							skipTag = ""
							skipDepth = 0
						}
					} else if !isVoidHTMLTag(name) && !strings.HasSuffix(strings.TrimSpace(attributes), "/") {
						skipDepth++
					}
				}
				continue
			}

			if !closing && (name == "head" || name == "style" || name == "script" || name == "title" ||
				name == "noscript" || name == "template" || skipTextPattern.MatchString(attributes)) {
				skipTag = name
				skipDepth = 1
				continue
			}

			switch name {
			case "br":
				writeNewline(&out, &anchor, inAnchor)
			case "hr":
				writeNewline(&out, &anchor, inAnchor)
				writeRawText(&out, &anchor, inAnchor, "----")
				writeNewline(&out, &anchor, inAnchor)
			case "img", "meta", "link", "input", "base", "area", "source", "wbr":
				// Skipped tags contribute no plain text.
			case "a":
				if !closing {
					if inAnchor {
						writeRawText(&out, &anchor, inAnchor, anchor.String())
						anchor.Reset()
					}
					inAnchor = true
					anchor.Reset()
					anchorHref = extractHref(attributes)
				} else if inAnchor {
					text := normalizeInline(anchor.String())
					anchor.Reset()
					writeInline(&out, text)
					href := strings.TrimSpace(html.UnescapeString(anchorHref))
					if href != "" && href != text {
						if text != "" {
							out.WriteString(" ")
						}
						writeInline(&out, href)
					}
					inAnchor = false
					anchorHref = ""
				}
			case "p", "div", "section", "article", "header", "footer", "main", "nav",
				"table", "thead", "tbody", "tfoot", "h1", "h2", "h3", "h4", "h5", "h6", "blockquote", "pre":
				writeNewline(&out, &anchor, inAnchor)
			case "tr":
				writeNewline(&out, &anchor, inAnchor)
			case "li":
				if !inAnchor && !closing {
					out.WriteString("\n * ")
				}
			case "td", "th":
				if !inAnchor && !closing {
					out.WriteString(" ")
				}
			}
			continue
		}

		start := i
		for i < len(input) && input[i] != '<' {
			i++
		}
		if skipTag != "" {
			continue
		}
		decoded := html.UnescapeString(input[start:i])
		decoded = strings.ReplaceAll(decoded, "\u00a0", " ")
		if inAnchor {
			anchor.WriteString(decoded)
		} else {
			out.WriteString(decoded)
		}
	}

	if inAnchor {
		writeInline(&out, normalizeInline(anchor.String()))
	}
	return normalizeLines(out.String())
}

func isVoidHTMLTag(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "param", "source", "track", "wbr":
		return true
	default:
		return false
	}
}

func extractHref(attributes string) string {
	match := hrefPattern.FindStringSubmatch(attributes)
	if match == nil {
		return ""
	}
	for _, group := range match[1:] {
		if group != "" {
			return html.UnescapeString(group)
		}
	}
	return ""
}

func writeNewline(out, anchor *strings.Builder, inAnchor bool) {
	if inAnchor {
		anchor.WriteByte('\n')
		return
	}
	out.WriteByte('\n')
}

func writeRawText(out, anchor *strings.Builder, inAnchor bool, text string) {
	if inAnchor {
		anchor.WriteString(text)
		return
	}
	out.WriteString(text)
}

func writeInline(out *strings.Builder, text string) {
	if text == "" {
		return
	}
	out.WriteString(text)
}

func normalizeInline(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func normalizeLines(raw string) string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		cleaned = append(cleaned, line)
	}
	return strings.Join(cleaned, "\n")
}
