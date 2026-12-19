package functions

import (
	"errors"
	"math"
	"regexp"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type ttsSettings struct {
	enabled, skipEmotes, stripLinks, normalizeWhitespace, freeform bool
	language, provider                                             string
	maxLength, maxItems                                            int
	tags                                                           bson.M
}

func ttsReadSettings(c *ast.Call, d Deps) (ttsSettings, error) {
	db, err := database(c, d)
	if err != nil {
		return ttsSettings{}, err
	}
	var raw bson.M
	err = db.Collection("channel_tts_settings").FindOne(c.Ctx, bson.M{"channelID": c.Exec.BroadcasterID}).Decode(&raw)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return ttsSettings{}, err
	}
	return ttsNormalizeSettings(raw), nil
}

func ttsNormalizeSettings(raw bson.M) ttsSettings {
	on := func(path string) bool { v := doc.Get(raw, path); return v == nil || doc.Truthy(v) }
	limit := func(path string, low, high, def int) int {
		v, present := doc.Lookup(raw, path)
		n := doc.Number(v)
		if !present || math.IsNaN(n) || math.IsInf(n, 0) {
			return def
		}
		return int(max(float64(low), min(float64(high), n)))
	}
	s := ttsSettings{enabled: on("enabled"), language: "es", provider: "kokoro",
		skipEmotes: on("filters.skipEmotes"), stripLinks: on("filters.stripLinks"), normalizeWhitespace: on("filters.normalizeWhitespace"),
		freeform: doc.Bool(raw, "filters.freeformTags"), tags: doc.Map(raw, "filters.expressiveTags"),
		maxLength: limit("filters.maxLength", 30, 500, 280), maxItems: limit("queue.maxItems", 1, 20, 5)}
	switch doc.String(raw, "provider") {
	case "fish":
		s.provider = "fish"
	case "minimax", "quality":
		s.provider = "minimax"
	}
	if doc.String(raw, "defaultLanguage") == "en" {
		s.language = "en"
	}
	return s
}

func (s ttsSettings) tagEnabled(tag string) bool {
	legacy := tag
	if tag == "long-pause" {
		legacy = "longPause"
	}
	for _, key := range []string{tag, "inline." + legacy, "wrapping." + legacy} {
		if v := doc.Get(s.tags, key); v != nil {
			return v != false
		}
	}
	return true
}

const ttsSpace = "[\\s\\v\\p{Z}\\x{FEFF}]"
const ttsNonSpace = "[^\\s\\v\\p{Z}\\x{FEFF}]"

var (
	ttsCue      = regexp.MustCompile("(?i)<" + ttsSpace + "*(/?)" + ttsSpace + "*([a-z][a-z -]*?)" + ttsSpace + "*>|\\[([^\\[\\]]*)\\]")
	ttsHyphen   = regexp.MustCompile(ttsSpace + "*-" + ttsSpace + "*")
	ttsSpaces   = regexp.MustCompile(" {2,}")
	ttsToken    = regexp.MustCompile(ttsNonSpace + "+")
	ttsLink     = regexp.MustCompile("(?i)((http|https)://)?(www\\.)?[a-z0-9-]+(\\.[a-z0-9-]{2,})+(:[0-9]+)?(/" + ttsNonSpace + "*)?(\\?" + ttsNonSpace + "+)?")
	ttsControls = regexp.MustCompile("[\\x00-\\x08\\x0B\\x0C\\x0E-\\x1F\\x7F]")
)

func ttsCollapse(s string) string { return strings.Join(strings.FieldsFunc(s, doc.IsJSSpace), " ") }

func (s ttsSettings) filterCues(l ttsLine) string {
	text := ttsCue.ReplaceAllStringFunc(l.text, func(match string) string {
		angle := match[0] == '<'
		if l.provider == "fish" {
			parts := ttsCue.FindStringSubmatch(match)
			cue := parts[3]
			if angle {
				cue = ttsHyphen.ReplaceAllString(parts[2], "-")
			}
			cue = ttsCollapse(cue)
			tag := strings.ToLower(cue)
			if alias, ok := ttsAliases[tag]; ok {
				tag = alias
			}
			if ttsTags[tag] {
				if s.tagEnabled(tag) {
					if angle {
						return "<" + parts[1] + tag + ">"
					}
					return "[" + tag + "]"
				}
			} else if !angle && s.freeform && cue != "" {
				return "[" + cue + "]"
			}
		}
		if angle {
			return ""
		}
		return " "
	})
	return ast.Trim(ttsSpaces.ReplaceAllString(text, " "))
}

func (s ttsSettings) normalize(l ttsLine, names []string) string {
	text := s.filterCues(l)
	if s.skipEmotes && len(names) > 0 {
		emotes := make(map[string]bool, len(names))
		for _, name := range names {
			emotes[ast.Trim(name)] = true
		}
		text = ttsToken.ReplaceAllStringFunc(text, func(token string) string {
			if emotes[token] {
				return ""
			}
			return token
		})
	}
	if s.stripLinks {
		text = ttsLink.ReplaceAllString(text, "[link]")
	}
	text = ttsControls.ReplaceAllString(text, " ")
	if s.normalizeWhitespace {
		text = ttsCollapse(text)
	}
	return ast.Trim(doc.LimitRunes(ast.Trim(text), s.maxLength))
}

// A present but empty list is authoritative. Only untagged inputs consult Helix.
func ttsEventEmotes(event map[string]any) []string {
	fragments := doc.Array(event, "message.fragments")
	if fragments == nil {
		return nil
	}
	names := []string{}
	for _, fragment := range fragments {
		if text, ok := doc.Get(fragment, "text").(string); ok && doc.String(fragment, "type") == "emote" {
			names = append(names, text)
		}
	}
	return names
}
