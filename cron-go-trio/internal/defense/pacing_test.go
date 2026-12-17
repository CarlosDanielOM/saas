package defense

import (
	"net/http"
	"testing"
	"time"
)

func TestOutcomeRetryAndBudget(t *testing.T) {
	r := response{failed: true, status: 429}
	r.limits(http.Header{"Ratelimit-Reset": {"100"}, "Retry-After": {"150"}}, time.UnixMilli(1000))
	o := classify(r, 7, 1000)
	if o.status != "pending" || o.failures != 7 || o.globalPause != 152000 || o.retryAt != 152000 {
		t.Fatal(o)
	}
	r.limits(http.Header{"Ratelimit-Reset": {"60"}, "Ratelimit-Remaining": {"700"}, "Retry-After": {"Thu, 01 Jan 1970 00:00:20 GMT"}}, time.UnixMilli(1000))
	o = classify(r, 0, 1000)
	if r.retryAfter != 19000 || o.globalPause != 0 || o.channelPause != 61000 {
		t.Fatal(o)
	}
	state := M{"ratePerSecond": 10}
	if adaptive(state, r, 0, false).rate != 5 || adaptive(state, r, 0, true).rate != 10 {
		t.Fatal("endpoint throttle affected global speed")
	}
	for _, test := range []struct {
		status  int
		message string
		prior   int
		want    string
		delay   int64
	}{
		{400, "The user specified in the user_id field is already banned.", 0, "succeeded", 1000},
		{400, "user is already banned", 0, "succeeded", 1000},
		{400, "Unclear if user is already banned", 0, "failed", 2000},
		{403, "Forbidden", 0, "pending", 60000},
		{401, "", 0, "pending", 60000},
		{503, "", 0, "pending", 2000},
		{503, "", 7, "failed", 60000},
	} {
		o := classify(response{failed: true, status: test.status, message: test.message}, test.prior, 0)
		if o.status != test.want || o.retryAt != test.delay || test.status == 403 && o.channelPause != 60000 || test.status == 401 && o.globalPause != 60000 {
			t.Error(test, o)
		}
	}
}

func TestAdaptivePacing(t *testing.T) {
	remaining := 800.0
	r := response{remaining: &remaining, reset: 60000}
	var state M
	for i := 1; i <= 250; i++ {
		p := adaptive(state, r, 0, true)
		if p.rate != float64(min(10, 5+i/20)) {
			t.Fatal(i, p)
		}
		state = p.update(0, 0)["$set"].(M)
	}
	remaining = 40
	if p := adaptive(state, r, 0, true); p.interval != 3000 {
		t.Fatal(p)
	}
	remaining = 0
	if o := classify(r, 0, 1000); o.status != "succeeded" || o.globalPause != 61000 {
		t.Fatal(o)
	}
	if p := adaptive(state, response{}, 0, true); p.rate != 5 || p.streak != 0 {
		t.Fatal(p)
	}
}
