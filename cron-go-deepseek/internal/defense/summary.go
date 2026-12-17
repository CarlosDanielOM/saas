package defense

import (
	"context"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/wire"
)

const followSummaryRetentionSeconds = 48 * 60 * 60

// FollowSummaryMessage builds the exact en/es aggregate acknowledgement text.
// attack is nil for a silent/protection summary and non-nil for an attack.
func FollowSummaryMessage(count int64, language string, attack *SummaryOutcome) string {
	lang := languageOf(language)
	if attack != nil {
		formattedCount := formatSummaryCount(count, lang)
		formattedBanned := formatSummaryCount(attack.Banned, lang)
		if lang == LanguageSpanish {
			pending := ""
			if attack.Pending != 0 {
				pending = formatSummaryCount(attack.Pending, lang) + " bans en cola."
			}
			return "Ataque: " + formattedCount + " anuncios de follow bloqueados; " + formattedBanned +
				" cuentas baneadas hasta ahora. " + pending
		}
		pending := ""
		if attack.Pending != 0 {
			pending = formatSummaryCount(attack.Pending, "en") + " bans queued."
		}
		return "Attack: " + formattedCount + " follow announcements blocked; " + formattedBanned +
			" accounts banned so far. " + pending
	}
	formatted := formatSummaryCount(count, lang)
	if lang == LanguageSpanish {
		if count == 1 {
			return "Recibimos 1 follow adicional mientras los anuncios estaban en pausa. ¡Gracias por seguir el canal!"
		}
		return "Recibimos " + formatted + " follows adicionales mientras los anuncios estaban en pausa. ¡Gracias por seguir el canal!"
	}
	verb := "follows were"
	if count == 1 {
		verb = "follow was"
	}
	return formatted + " additional " + verb + " received while announcements were paused. Thanks for following!"
}

// formatSummaryCount mirrors the integer output of Intl.NumberFormat('en'|'es')
// in Node's ICU: English always groups by commas; Spanish's CLDR
// minimumGroupingDigits=2 leaves 4-digit numbers ungrouped and uses dots once a
// leading group has at least two digits.
func formatSummaryCount(count int64, language FollowDefenseLanguage) string {
	negative := count < 0
	var digits string
	if negative {
		// Avoid overflowing on MinInt64.
		digits = strconv.FormatUint(uint64(-(count+1))+1, 10)
	} else {
		digits = strconv.FormatUint(uint64(count), 10)
	}
	separator := ","
	if language == LanguageSpanish {
		separator = "."
	}
	if len(digits) <= 3 {
		if negative {
			return "-" + digits
		}
		return digits
	}
	firstGroup := len(digits) % 3
	if firstGroup == 0 {
		firstGroup = 3
	}
	// Spanish CLDR minimumGroupingDigits=2 suppresses grouping only for
	// four-digit numbers; larger numbers still group after the first digit.
	if language == LanguageSpanish && len(digits) == 4 {
		if negative {
			return "-" + digits
		}
		return digits
	}
	var b strings.Builder
	if negative {
		b.WriteByte('-')
	}
	b.WriteString(digits[:firstGroup])
	for i := firstGroup; i < len(digits); i += 3 {
		b.WriteString(separator)
		b.WriteString(digits[i : i+3])
	}
	return b.String()
}

// SuppressFollowAnnouncement records one suppressed announcement decision for
// eventID. Its receipt makes a durable-event retry idempotent.
func (s *Service) SuppressFollowAnnouncement(ctx context.Context, channelID, eventID string) (bool, error) {
	return s.store.SuppressAnnouncement(ctx, channelID, eventID)
}

// ShouldSuppressFollowAlerts mirrors shouldSuppressFollowAlerts(channelID,eventID).
// With a stable event identity storage failures propagate so a durable event
// retries; without one errors conservatively allow the alert.
func (s *Service) ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error) {
	if eventID != "" {
		return s.store.SuppressAnnouncement(ctx, channelID, eventID)
	}
	disabled, err := s.store.CachedSettingsDisabled(ctx, channelID)
	if err != nil {
		return false, nil
	}
	if disabled {
		return false, nil
	}
	state, err := s.store.CachedState(ctx, channelID)
	if err != nil {
		return false, nil
	}
	if state == nil || state.Mode == "normal" {
		return false, nil
	}
	if state.ExpiresAt > 0 && state.ExpiresAt <= s.nowMs() {
		return false, nil
	}
	return state.Mode == "silent" || state.Mode == "protection" || state.Mode == "attack", nil
}

// SendPendingFollowDefenseSummaries acknowledges at most 25 channels whose
// summary cooldown elapsed. Failed sends leave the same snapshot pending with a
// 30-second backoff; successful sends subtract only the delivered snapshot.
func (s *Service) SendPendingFollowDefenseSummaries(ctx context.Context) (int, error) {
	now := s.nowMs()
	channels, err := s.store.DueSummaries(ctx, now, SummaryBatchSize)
	if err != nil {
		return 0, err
	}
	if len(channels) > SummaryBatchSize {
		channels = channels[:SummaryBatchSize]
	}
	sent := 0
	for _, channelID := range channels {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return sent, err
			}
		}
		token := wire.UUIDv4()
		preferences, err := s.store.Preferences(ctx, channelID)
		if err != nil {
			return sent, err
		}
		summary, claimed, err := s.store.ClaimSummary(ctx, channelID, token)
		if err != nil {
			return sent, err
		}
		if !claimed || summary == nil {
			continue
		}
		completed := !preferences.Enabled
		ackErr := s.finishSummaryClaim(ctx, channelID, token, summary, preferences, &completed, &sent)
		if ackErr != nil {
			return sent, ackErr
		}
	}
	return sent, nil
}

func (s *Service) finishSummaryClaim(
	ctx context.Context,
	channelID, token string,
	summary *StoredSummary,
	preferences SummaryPreferences,
	completed *bool,
	sent *int,
) (err error) {
	defer func() {
		finalizeCtx := ctx
		if ctx == nil {
			finalizeCtx = context.Background()
		} else if ctx.Err() != nil {
			var cancel context.CancelFunc
			finalizeCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
		}
		finalizeErr := s.store.FinalizeSummary(finalizeCtx, channelID, token, summary.ID, summary.Count, *completed)
		if finalizeErr != nil {
			err = finalizeErr
		}
	}()
	if s.nowMs() > summary.NotBefore+SummaryStaleMs {
		*completed = true
	}
	if *completed {
		return nil
	}
	var outcomes *SummaryOutcome
	if summary.Attack {
		startedAt := summary.NotBefore - 60_000
		if summary.StartedAt != nil && *summary.StartedAt != 0 {
			startedAt = *summary.StartedAt
		}
		endedAt := summary.NotBefore
		if summary.LastAt != nil && *summary.LastAt != 0 {
			endedAt = *summary.LastAt
		}
		value, outcomesErr := s.store.Outcomes(ctx, channelID, startedAt, endedAt)
		if outcomesErr != nil {
			return outcomesErr
		}
		outcomes = &value
	}
	message := FollowSummaryMessage(summary.Count, preferences.Language, outcomes)
	result, sendErr := s.store.SendChat(ctx, channelID, message)
	if sendErr != nil {
		return sendErr
	}
	*completed = !result.Error
	if *completed {
		*sent++
	}
	return nil
}
