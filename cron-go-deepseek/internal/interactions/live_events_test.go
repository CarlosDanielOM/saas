package interactions

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func liveTime(offsetMs int64) string {
	base := time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC)
	return wire.FormatISO(time.UnixMilli(base.UnixMilli() + offsetMs))
}

func hypeBeginRaw(extra map[string]any) map[string]any {
	raw := map[string]any{
		"id":         "train-ñ😀",
		"type":       "golden_kappa",
		"total":      "137",
		"progress":   "137",
		"goal":       int64(500),
		"level":      int64(0),
		"started_at": liveTime(0),
		"expires_at": liveTime(300_000),
		"top_contributions": []any{
			map[string]any{"user_id": "1", "user_login": "ame", "user_name": "Áme😀", "type": "bits", "total": "100"},
			map[string]any{"user_login": "nobody"},
			map[string]any{"user_id": "3", "user_login": "weird", "type": "weird", "total": int64(5)},
		},
		"all_time_high_level": "4",
		"all_time_high_total": "900",
		"shared_train_participants": []any{
			map[string]any{"broadcaster_user_id": "7", "broadcaster_user_login": "friend", "broadcaster_user_name": "Friend😀"},
		},
		"is_shared_train":   "true",
		"requester_user_id": "private-requester",
	}
	for key, value := range extra {
		if value == nil {
			delete(raw, key)
		} else {
			raw[key] = value
		}
	}
	return raw
}

func hypeEndRaw(extra map[string]any) map[string]any {
	raw := map[string]any{
		"id":                        "train-1",
		"type":                      "golden_kappa",
		"total":                     int64(900),
		"level":                     int64(3),
		"top_contributions":         []any{},
		"shared_train_participants": nil,
		"started_at":                liveTime(0),
		"ended_at":                  liveTime(400_000),
		"cooldown_ends_at":          liveTime(400_000 + 3_600_000),
		"is_shared_train":           false,
	}
	for key, value := range extra {
		if value == nil {
			delete(raw, key)
		} else {
			raw[key] = value
		}
	}
	return raw
}

func TestParseHypeTrainUTF8PrivacyAndQuotedCounts(t *testing.T) {
	train, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(nil), liveTime(1000))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if train.Phase != "active" || train.Level != 1 || train.Total != 137 || train.Progress == nil || *train.Progress != 137 {
		t.Fatalf("train = %#v", train)
	}
	if train.Type != "golden_kappa" || !train.Shared || len(train.SharedParticipants) != 1 || train.SharedParticipants[0].Name != "Friend😀" {
		t.Fatalf("shared fields = %#v", train)
	}
	if train.AllTimeHigh == nil || train.AllTimeHigh.Level != 4 || train.AllTimeHigh.Total != 900 {
		t.Fatalf("all time high = %#v", train.AllTimeHigh)
	}
	if len(train.TopContributions) != 2 || train.TopContributions[0].Type != "bits" ||
		train.TopContributions[0].Total != 100 || train.TopContributions[1].Type != "other" ||
		train.TopContributions[0].User.Name != "Áme😀" {
		t.Fatalf("contributions = %#v", train.TopContributions)
	}
	if train.StartedAt != liveTime(0) || train.ExpiresAt == nil || *train.ExpiresAt != liveTime(300_000) || train.EndedAt != nil {
		t.Fatalf("times = %#v", train)
	}
	if strings.Contains(encodedJSON(train), "private-requester") || strings.Contains(encodedJSON(train), "requester") {
		t.Fatalf("requester leaked: %s", encodedJSON(train))
	}

	longName := strings.Repeat("😀", 70)
	truncated := parseHypeUser(map[string]any{
		"user_id": "id-ñ", "user_login": "login-ñ", "user_name": longName,
	}, "user")
	if truncated == nil || !utf8.ValidString(truncated.Name) || doc.RuneLen(truncated.Name) != 64 {
		t.Fatalf("rune-limited name = %q len=%d", truncated.Name, doc.RuneLen(truncated.Name))
	}
	if truncated.Name != strings.Repeat("😀", 64) {
		t.Fatalf("name was not sliced by runes")
	}

	ended, err := ParseHypeTrain("channel.hype_train.end", hypeEndRaw(nil), liveTime(9))
	if err != nil {
		t.Fatalf("end error: %v", err)
	}
	if ended.Phase != "ended" || ended.Progress != nil || ended.Goal != nil || ended.ExpiresAt != nil {
		t.Fatalf("ended = %#v", ended)
	}
	if ended.EndedAt == nil || *ended.EndedAt != liveTime(400_000) || ended.CooldownEndsAt == nil || *ended.CooldownEndsAt != liveTime(400_000+3_600_000) {
		t.Fatalf("ended times = %#v", ended)
	}
	fallbackEnd, err := ParseHypeTrain("channel.hype_train.end", hypeEndRaw(map[string]any{"ended_at": nil, "cooldown_ends_at": nil}), liveTime(9))
	if err != nil {
		t.Fatalf("fallback end error: %v", err)
	}
	if fallbackEnd.EndedAt == nil || *fallbackEnd.EndedAt != liveTime(9) || fallbackEnd.CooldownEndsAt != nil {
		t.Fatalf("fallback ended times = %#v", fallbackEnd)
	}

	if _, err := ParseHypeTrain("channel.poll.begin", hypeBeginRaw(nil), liveTime(1)); err == nil || err.Error() != "Invalid hype train event" {
		t.Fatalf("wrong type err = %v", err)
	}
	if _, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(map[string]any{"id": nil}), liveTime(1)); err == nil || err.Error() != "Invalid live event text" {
		t.Fatalf("missing id err = %v", err)
	}
	if _, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(map[string]any{"total": int64(-1)}), liveTime(1)); err == nil || err.Error() != "Invalid live event count" {
		t.Fatalf("negative total err = %v", err)
	}
	if _, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(map[string]any{"total": "abc"}), liveTime(1)); err == nil || err.Error() != "Invalid live event count" {
		t.Fatalf("bad total err = %v", err)
	}
}

func TestReduceHypeTrainOrderingAndClearing(t *testing.T) {
	train, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(map[string]any{
		"id": "train-1", "total": int64(137), "level": int64(1),
	}), liveTime(1000))
	if err != nil {
		t.Fatalf("begin error: %v", err)
	}
	stored := ReduceHypeTrain(nil, train, liveTime(1000), "m1")
	if stored == nil || stored.Train == nil || len(stored.Receipts) != 1 || stored.Cleared != nil {
		t.Fatalf("stored = %#v", stored)
	}
	if ReduceHypeTrain(stored, train, liveTime(1000), "m1") != nil {
		t.Fatalf("duplicate receipt must be ignored")
	}
	progressRaw := hypeBeginRaw(map[string]any{
		"id": "train-1", "total": int64(300), "progress": int64(300), "level": int64(1), "all_time_high_level": nil,
	})
	progress, err := ParseHypeTrain("channel.hype_train.progress", progressRaw, liveTime(2000))
	if err != nil {
		t.Fatalf("progress error: %v", err)
	}
	stored = ReduceHypeTrain(stored, progress, liveTime(2000), "m2")
	if stored == nil || stored.Train.Total != 300 || stored.Train.AllTimeHigh == nil || stored.Train.AllTimeHigh.Level != 4 {
		t.Fatalf("progress stored = %#v", stored)
	}
	delayedRaw := hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(200), "progress": int64(200)})
	delayed, err := ParseHypeTrain("channel.hype_train.progress", delayedRaw, liveTime(3000))
	if err != nil {
		t.Fatalf("delayed parse error: %v", err)
	}
	if ReduceHypeTrain(stored, delayed, liveTime(3000), "m3") != nil {
		t.Fatalf("delayed lower total must be ignored")
	}
	equalRaw := hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(300), "progress": int64(300)})
	equal, err := ParseHypeTrain("channel.hype_train.progress", equalRaw, liveTime(2000))
	if err != nil {
		t.Fatalf("equal parse error: %v", err)
	}
	if ReduceHypeTrain(stored, equal, liveTime(2000), "m4") != nil {
		t.Fatalf("equal time and total must be ignored")
	}
	higherSameTimeRaw := hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(350), "progress": int64(350), "level": int64(2)})
	higherSameTime, err := ParseHypeTrain("channel.hype_train.progress", higherSameTimeRaw, liveTime(2000))
	if err != nil {
		t.Fatalf("higher parse error: %v", err)
	}
	stored = ReduceHypeTrain(stored, higherSameTime, liveTime(2000), "m5")
	if stored == nil || stored.Train.Total != 350 || stored.Train.Level != 2 {
		t.Fatalf("higher same time = %#v", stored)
	}

	end, err := ParseHypeTrain("channel.hype_train.end", hypeEndRaw(map[string]any{"id": "train-1"}), liveTime(4000))
	if err != nil {
		t.Fatalf("end parse error: %v", err)
	}
	ended := ReduceHypeTrain(stored, end, liveTime(4000), "m6")
	if ended == nil || ended.Train.Phase != "ended" || ended.Train.Total != 900 || ended.Train.AllTimeHigh == nil {
		t.Fatalf("ended = %#v", ended)
	}
	afterEndRaw := hypeBeginRaw(map[string]any{"id": "train-1", "total": int64(950)})
	afterEnd, err := ParseHypeTrain("channel.hype_train.progress", afterEndRaw, liveTime(5000))
	if err != nil {
		t.Fatalf("after end parse error: %v", err)
	}
	if ReduceHypeTrain(ended, afterEnd, liveTime(5000), "m7") != nil {
		t.Fatalf("progress after end must be ignored")
	}
	if ReduceHypeTrain(ended, end, liveTime(6000), "m8") != nil {
		t.Fatalf("second end must be ignored")
	}
	nextRaw := hypeBeginRaw(map[string]any{"id": "train-2", "started_at": liveTime(8_000_000), "total": int64(5)})
	next, err := ParseHypeTrain("channel.hype_train.begin", nextRaw, liveTime(8_000_000))
	if err != nil {
		t.Fatalf("next parse error: %v", err)
	}
	replaced := ReduceHypeTrain(ended, next, liveTime(8_000_000), "n1")
	if replaced == nil || replaced.Train.ID != "train-2" {
		t.Fatalf("newer train replacement = %#v", replaced)
	}
	if ReduceHypeTrain(replaced, progress, liveTime(9_000_000), "n2") != nil {
		t.Fatalf("older train arriving late must be ignored")
	}

	active, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(map[string]any{"id": "train-1"}), liveTime(1000))
	if err != nil {
		t.Fatalf("active parse error: %v", err)
	}
	activeStored := ReduceHypeTrain(nil, active, liveTime(1000), "c1")
	cleared := ClearHypeTrain(activeStored, liveTime(600_000))
	if cleared == nil || cleared.Train != nil || cleared.Cleared == nil || cleared.Cleared.ID != "train-1" || cleared.Cleared.At != liveTime(600_000) {
		t.Fatalf("cleared = %#v", cleared)
	}
	if len(cleared.Receipts) != 1 {
		t.Fatalf("clear must keep receipts: %#v", cleared.Receipts)
	}
	if ReduceHypeTrain(cleared, active, liveTime(500_000), "late") != nil {
		t.Fatalf("update from before clear must be refused")
	}
	olderTrainRaw := hypeBeginRaw(map[string]any{"id": "old", "started_at": liveTime(-50_000)})
	olderTrain, err := ParseHypeTrain("channel.hype_train.begin", olderTrainRaw, liveTime(700_000))
	if err != nil {
		t.Fatalf("older train parse error: %v", err)
	}
	if ReduceHypeTrain(cleared, olderTrain, liveTime(700_000), "older") != nil {
		t.Fatalf("train started before clear must be refused")
	}
	afterClearStored := ReduceHypeTrain(cleared, active, liveTime(700_000), "after")
	if afterClearStored == nil || afterClearStored.Train == nil || afterClearStored.Cleared != nil {
		t.Fatalf("update after clear = %#v", afterClearStored)
	}
	if ClearHypeTrain(ended, liveTime(700_000)) != nil || ClearHypeTrain(nil, liveTime(1)) != nil {
		t.Fatalf("clearing an ended or missing train must do nothing")
	}
}

func TestHypeTrainPublicViewAndOverdue(t *testing.T) {
	active, err := ParseHypeTrain("channel.hype_train.begin", hypeBeginRaw(map[string]any{"id": "train-1"}), liveTime(1000))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	stored := ReduceHypeTrain(nil, active, liveTime(1000), "m1")
	view := PublicHypeTrain(stored, time.Date(2026, 11, 6, 20, 0, 2, 0, time.UTC).UnixMilli())
	if view == nil || view["phase"] != "active" || view["startedAt"] != time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("view = %#v", view)
	}
	if strings.Contains(encodedJSON(view), "requester") {
		t.Fatalf("public view leaked requester")
	}
	expires := time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC).UnixMilli() + 300_000
	if HypeTrainOverdue(stored, expires+5_000) {
		t.Fatalf("not overdue inside grace")
	}
	if !HypeTrainOverdue(stored, expires+15_000) {
		t.Fatalf("overdue outside grace")
	}
	end, err := ParseHypeTrain("channel.hype_train.end", hypeEndRaw(map[string]any{"id": "train-1"}), liveTime(400_000))
	if err != nil {
		t.Fatalf("end parse error: %v", err)
	}
	ended := ReduceHypeTrain(stored, end, liveTime(400_000), "m2")
	if PublicHypeTrain(ended, time.Date(2026, 11, 6, 20, 0, 400, 0, time.UTC).UnixMilli()+3_000_000) == nil {
		t.Fatalf("ended train visible during cooldown")
	}
	cooldownEnds := time.Date(2026, 11, 6, 20, 0, 400, 0, time.UTC).UnixMilli() + 3_600_000
	if PublicHypeTrain(ended, cooldownEnds) != nil {
		t.Fatalf("ended train must hide after cooldown")
	}
	longCooldownRaw := hypeEndRaw(map[string]any{"id": "train-1", "cooldown_ends_at": liveTime(400_000 + 5*3_600_000)})
	longCooldown, err := ParseHypeTrain("channel.hype_train.end", longCooldownRaw, liveTime(400_000))
	if err != nil {
		t.Fatalf("long cooldown parse error: %v", err)
	}
	longEnded := ReduceHypeTrain(stored, longCooldown, liveTime(400_000), "m3")
	if PublicHypeTrain(longEnded, time.Date(2026, 11, 6, 20, 0, 400, 0, time.UTC).UnixMilli()+2*3_600_000) != nil {
		t.Fatalf("ended train visible at most two hours")
	}
	if PublicHypeTrain(nil, 0) != nil {
		t.Fatalf("nil stored must have no public view")
	}
}

func TestAdBreakParseReduceAndSchedule(t *testing.T) {
	raw := map[string]any{
		"started_at": liveTime(0), "duration_seconds": "60", "is_automatic": "false",
		"requester_user_id": "9", "requester_user_login": "editor",
		"broadcaster_user_login": "private-broadcaster-login",
	}
	ad, err := ParseAdBreak(raw)
	if err != nil {
		t.Fatalf("ad parse error: %v", err)
	}
	if ad.StartedAt != liveTime(0) || ad.Duration != 60 || ad.Automatic {
		t.Fatalf("ad = %#v", ad)
	}
	stored := ReduceAdBreak(nil, ad, liveTime(0), "a1")
	if stored == nil || len(stored.Receipts) != 1 {
		t.Fatalf("stored ad = %#v", stored)
	}
	if strings.Contains(encodedJSON(encodeStoredAdBreak(stored)), "editor") || strings.Contains(encodedJSON(encodeStoredAdBreak(stored)), "requester") {
		t.Fatalf("ad requester leaked: %s", encodedJSON(encodeStoredAdBreak(stored)))
	}
	if ReduceAdBreak(stored, ad, liveTime(0), "a1") != nil {
		t.Fatalf("duplicate ad receipt must be ignored")
	}
	older, err := ParseAdBreak(map[string]any{"started_at": liveTime(-60_000), "duration_seconds": int64(30), "is_automatic": true})
	if err != nil {
		t.Fatalf("older ad parse error: %v", err)
	}
	if ReduceAdBreak(stored, older, liveTime(1), "a0") != nil {
		t.Fatalf("older delayed ad must be ignored")
	}
	newer, err := ParseAdBreak(map[string]any{"started_at": liveTime(900_000), "duration_seconds": int64(601), "is_automatic": true})
	if err != nil {
		t.Fatalf("newer ad parse error: %v", err)
	}
	if newer.Duration != 600 {
		t.Fatalf("ad duration clamp = %d", newer.Duration)
	}
	updated := ReduceAdBreak(stored, newer, liveTime(900_000), "a2")
	if updated == nil || updated.Ad.Duration != 600 || !updated.Ad.Automatic {
		t.Fatalf("updated ad = %#v", updated)
	}
	if _, err := ParseAdBreak(map[string]any{"started_at": liveTime(0), "duration_seconds": -1}); err == nil || err.Error() != "Invalid live event count" {
		t.Fatalf("negative duration err = %v", err)
	}

	activeAd := ReduceAdBreak(nil, ad, liveTime(0), "a1")
	ads := PublicAds(activeAd, nil, time.Date(2026, 11, 6, 20, 0, 30, 0, time.UTC).UnixMilli())
	active := ads["active"].(map[string]any)
	if active["duration"] != int64(60) || active["automatic"] != false || ads["schedule"] != nil {
		t.Fatalf("public ads = %#v", ads)
	}
	if ads := PublicAds(activeAd, nil, time.Date(2026, 11, 6, 20, 1, 0, 0, time.UTC).UnixMilli()); ads["active"] != nil {
		t.Fatalf("ad should end against now: %#v", ads)
	}

	fetchedAt := time.Date(2026, 11, 6, 20, 0, 0, 0, time.UTC).UnixMilli()
	schedule, err := ParseAdSchedule(map[string]any{
		"next_ad_at": liveTime(1_200_000), "last_ad_at": "", "duration": "60", "preroll_free_time": "90",
		"snooze_count": int64(1), "snooze_refresh_at": liveTime(3_600_000),
	}, fetchedAt)
	if err != nil {
		t.Fatalf("schedule error: %v", err)
	}
	if schedule.NextAt == nil || *schedule.NextAt != fetchedAt+1_200_000 || schedule.Duration == nil || *schedule.Duration != 60 ||
		schedule.LastAt != nil || schedule.Snoozes == nil || *schedule.Snoozes != 1 ||
		schedule.SnoozeRefreshAt == nil || schedule.PrerollFreeUntil == nil || *schedule.PrerollFreeUntil != fetchedAt+90_000 {
		t.Fatalf("schedule = %#v", schedule)
	}
	emptySchedule, err := ParseAdSchedule(map[string]any{
		"next_ad_at": "", "last_ad_at": "", "duration": int64(0), "preroll_free_time": int64(0), "snooze_count": int64(0), "snooze_refresh_at": "",
	}, fetchedAt)
	if err != nil {
		t.Fatalf("empty schedule error: %v", err)
	}
	if emptySchedule.NextAt != nil || emptySchedule.Duration == nil || *emptySchedule.Duration != 0 ||
		emptySchedule.LastAt != nil || emptySchedule.Snoozes == nil || *emptySchedule.Snoozes != 0 ||
		emptySchedule.SnoozeRefreshAt != nil || emptySchedule.PrerollFreeUntil != nil {
		t.Fatalf("empty schedule = %#v", emptySchedule)
	}
	if schedule, err := ParseAdSchedule(nil, fetchedAt); err != nil || schedule != nil {
		t.Fatalf("nil schedule = %#v err=%v", schedule, err)
	}
	adsWithSchedule := PublicAds(nil, schedule, fetchedAt)
	if adsWithSchedule["active"] != nil || adsWithSchedule["schedule"] == nil {
		t.Fatalf("ads with schedule = %#v", adsWithSchedule)
	}
}
