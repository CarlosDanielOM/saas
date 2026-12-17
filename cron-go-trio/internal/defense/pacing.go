package defense

import (
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
)

const reserve = 20

var alreadyBanned = regexp.MustCompile(`(?i)^(The user specified in the user_id field is already banned|user is already banned)\.?$`)

type response struct {
	failed            bool
	status            int
	message           string
	remaining         *float64
	reset, retryAfter int64
}

func headerNumber(h http.Header, name string) *float64 {
	v := strings.TrimSpace(h.Get(name))
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || !doc.IsFinite(n) || n < 0 {
		return nil
	}
	return &n
}

func (r *response) limits(h http.Header, now time.Time) {
	r.remaining = headerNumber(h, "Ratelimit-Remaining")
	if reset := headerNumber(h, "Ratelimit-Reset"); reset != nil {
		r.reset = int64(*reset * 1000)
	}
	if seconds := headerNumber(h, "Retry-After"); seconds != nil {
		r.retryAfter = int64(*seconds * 1000)
	} else if date, err := http.ParseTime(h.Get("Retry-After")); err == nil {
		r.retryAfter = max(0, date.Sub(now).Milliseconds())
	}
}

type outcome struct {
	status                             string
	failures                           int
	globalPause, channelPause, retryAt int64
}

func classify(r response, failures int, now int64) outcome {
	succeeded := !r.failed || r.status == 400 && alreadyBanned.MatchString(r.message)
	limited := r.status == 429
	if !succeeded && !limited {
		failures++
	}
	o := outcome{status: "pending", failures: failures}
	if succeeded {
		o.status = "succeeded"
	} else if r.status == 400 || r.status == 404 || r.status == 422 || failures >= 8 {
		o.status = "failed"
	}
	reset := max(r.reset, now+r.retryAfter)
	endpoint := limited && r.remaining != nil && *r.remaining > reserve
	pause := max(now+30000, reset+1000)
	switch {
	case limited && !endpoint:
		o.globalPause = pause
	case r.status == 401:
		o.globalPause = now + 60000
	case r.remaining != nil && *r.remaining <= reserve:
		o.globalPause = max(now+1000, reset+1000)
	}
	backoff := min(int64(60000), int64(1000)<<min(max(0, failures), 6))
	if r.status == 403 {
		backoff = 60000
	}
	o.retryAt = max(o.globalPause, now+backoff)
	if endpoint {
		o.retryAt = max(o.retryAt, pause)
	}
	if endpoint || r.status == 403 {
		o.channelPause = o.retryAt
	}
	return o
}

func currentRate(state M) float64 {
	n := num(state["ratePerSecond"])
	if n == 0 || math.IsNaN(n) {
		return 5
	}
	return max(1, min(10, n))
}

func interval(rate float64) int64 { return int64(math.Ceil(1000 / rate)) }

type pace struct {
	rate     float64
	streak   int
	interval int64
}

func adaptive(state M, r response, now int64, global bool) pace {
	rate := currentRate(state)
	streak := int(integer(state["successStreak"]))
	headers := r.remaining != nil && r.reset > now
	switch {
	case r.status == 429 && (!global || r.remaining == nil || *r.remaining <= reserve):
		rate = max(1, rate/2)
		streak = 0
	case !r.failed && headers && *r.remaining > reserve:
		streak++
		if streak >= 20 {
			rate = min(10, rate+1)
			streak = 0
		}
	default:
		streak = 0
		if !headers {
			rate = min(5, rate)
		}
	}
	spacing := interval(rate)
	if global && headers {
		spacing = max(spacing, int64(math.Ceil(float64(r.reset-now)/max(1, *r.remaining-reserve))))
	}
	return pace{rate, streak, spacing}
}

func (p pace) update(completed, pause int64) M {
	return M{"$set": M{"ratePerSecond": doc.NumberValue(p.rate), "successStreak": p.streak},
		"$max": M{"nextAllowedAt": time.UnixMilli(max(pause, completed+p.interval))}}
}
