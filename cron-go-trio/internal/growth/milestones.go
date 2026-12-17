package growth

import (
	"math"
	"regexp"

	"dimacron/internal/doc"
)

// Built-in functions from reservedcommands.json at bb6f4075. The editable
// defaults still count as built-in even when their reserved flag is false.
const shipped = "amor anuncio cancelpoll cancelpredi clearChat commands createClip createCommand createCommandTimer deleteCommand deleteCommandTimer disableCommand duel editCommand editCommandTimer enableCommand endpoll endpredi followage game lockpredi mecabe memide mod onlyemotes poll ponerla predi promo ruletarusa shoutout speach sumimetro title unmod unvip vanish vip"

func CommandKind(command any) string {
	if doc.Bool(command, "reserved") || in(doc.String(command, "func"), shipped) {
		return "built_in"
	}
	return "custom"
}

func (c *Client) transition(channel, module, name string, id any) {
	receipt := Receipt(id)
	if name != "created" {
		receipt = Receipt(id, doc.NewUUID())
	}
	if receipt != "" {
		c.RecordChannel(channel, M{"type": "module_metric", "module": module, "metric": name, "value": 1, "receipt": receipt})
	}
}

func (c *Client) RecordCommandCreated(channel string, id any) {
	c.transition(channel, "commands", "created", id)
}

func (c *Client) RecordCommandEnabled(channel string, id any) {
	c.transition(channel, "commands", "enabled", id)
}

func (c *Client) RecordTimerActive(channel string, id any) {
	c.transition(channel, "timers", "active", id)
}

func SpamProtectionReason(scores any) string {
	best, score := "spam", math.Inf(-1)
	for _, reason := range []string{"spam", "ads", "self_promotion", "profanity", "insults"} {
		if n := number(doc.Get(scores, reason)); doc.IsFinite(n) && n > score {
			best, score = reason, n
		}
	}
	return best
}

func ModerationRuleReason(rule string) string {
	if rule == "emote_spam" {
		return "spam"
	}
	return "rule"
}

func ModerationApplied(action string, seconds float64) string {
	switch action {
	case "delete":
		return "message_deleted"
	case "ban":
		return "ban"
	case "timeout":
		if seconds > 0 {
			return "timeout"
		}
		return "ban"
	}
	return ""
}

var twitchID = regexp.MustCompile(`^[A-Za-z0-9-]{1,100}$`)

func TriggerRunSource(event any) string {
	if id := doc.String(event, "message_id"); twitchID.MatchString(id) {
		return "chat:" + id
	}
	if _, ok := doc.Get(event, "redeemed_at").(string); ok {
		if id := doc.String(event, "id"); twitchID.MatchString(id) {
			return "redemption:" + id
		}
	}
	return ""
}

func (c *Client) RecordTriggerSent(channel, source string) {
	if channel == "" || c.key == "" {
		return
	}
	c.mu.Lock()
	first := !c.runs[source]
	if source != "" && first {
		if c.runs == nil || len(c.runs) >= 10000 {
			c.runs = map[string]bool{}
		}
		c.runs[source] = true
	}
	c.mu.Unlock()
	if first {
		if source == "" {
			source = doc.NewUUID()
		}
		receipt := "trigger-run:" + source
		c.RecordChannel(channel, M{"type": "module_used", "module": "triggers", "receipt": receipt})
		c.RecordChannel(channel, M{"type": "module_metric", "module": "triggers", "metric": "activated", "receipt": receipt, "value": 1})
	}
	c.RecordChannel(channel, M{"type": "module_metric", "module": "triggers", "metric": "actions", "receipt": "trigger-action:" + doc.NewUUID(), "value": 1})
}
