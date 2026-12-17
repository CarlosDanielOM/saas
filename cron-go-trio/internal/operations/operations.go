// Package operations applies stream lifecycle effects independently of analytics.
package operations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type outcome struct {
	Status string    `bson:"status"`
	Reason string    `bson:"reason,omitempty"`
	At     time.Time `bson:"at"`
}

type effects interface {
	newer(context.Context, domain.Event) (bool, error)
	progress(context.Context, string) (map[string]outcome, error)
	record(context.Context, domain.Event, string, outcome) error
	auth(context.Context, string) (string, error)
	apply(context.Context, domain.Event, string) error
	live(context.Context, string) (bool, error)
}

type runner struct {
	effects
	clock core.Clock
}

func Operations(ctx context.Context, env *core.Env, e domain.Event) error {
	if e.Source == "twitch-eventsub-test" || (e.Type != "stream.started" && e.Type != "stream.ended") {
		return nil
	}
	if e.ChannelID == "" {
		return errors.New("Stream operations require a channel identity")
	}
	s, err := open(ctx, env)
	if err != nil {
		return err
	}
	return (runner{s, env.Clock}).transition(ctx, e)
}

var errAuth = errors.New("authorization required")

func (r runner) step(ctx context.Context, e domain.Event, name string) outcome {
	id := e.ChannelID
	external := name == "editors" || name == "vips" || name == "rewards"
	var reason string
	var err error
	if external {
		reason, err = r.auth(ctx, id)
	}
	if err == nil && reason == "" {
		err = r.apply(ctx, e, name)
	}
	if err != nil {
		msg := doc.LimitRunes(err.Error(), 8000)
		if errors.Is(err, errAuth) {
			reason = "auth_required: " + msg
		} else if external {
			// Token refresh can revoke an otherwise active account mid-operation.
			if check, checkErr := r.auth(ctx, id); checkErr == nil {
				reason = check
			}
		}
		if reason == "" {
			return outcome{"failed", msg, r.clock.Now()}
		}
	}
	if reason != "" {
		return outcome{"skipped", reason, r.clock.Now()}
	}
	return outcome{Status: "completed", At: r.clock.Now()}
}

type delivery struct {
	runner
	event    domain.Event
	progress map[string]outcome
	failures []string
}

func (d *delivery) done(name string) bool {
	status := d.progress[name].Status
	return status == "completed" || status == "skipped"
}

func (d *delivery) run(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.done(name) {
		return nil
	}
	result := d.step(ctx, d.event, name)
	if result.Status == "failed" {
		d.failures = append(d.failures, name+": "+result.Reason)
	}
	// An unacknowledged effect may repeat, but later effects must wait for this receipt.
	return d.record(ctx, d.event, name, result)
}

func (r runner) transition(ctx context.Context, e domain.Event) error {
	if stale, err := r.newer(ctx, e); err != nil || stale {
		return err
	}
	prior, err := r.progress(ctx, e.EventKey)
	if err != nil {
		return err
	}
	d := delivery{runner: r, event: e, progress: prior}
	names := []string{"timers", "editors", "admins", "vips"}
	if e.Type == "stream.ended" {
		names = []string{"timers", "rewards", "sumimetro", "channel_cache", "speech", "history", "editors", "admins"}
	}
	for _, name := range names {
		if d.done(name) {
			continue
		}
		if stale, err := r.newer(ctx, e); err != nil || stale {
			return err
		}
		if err := d.run(ctx, name); err != nil {
			return err
		}
	}
	if len(d.failures) > 0 {
		return errors.New(strings.Join(d.failures, "; "))
	}
	return nil
}

func (r runner) reconcile(ctx context.Context, id string, revision int64) error {
	e := domain.Event{ChannelID: id, EventKey: fmt.Sprintf("reauth:%s:%d", id, revision), ExpiresAt: r.clock.Now().Add(90 * 24 * time.Hour)}
	prior, err := r.progress(ctx, e.EventKey)
	if err != nil {
		return err
	}
	d := delivery{runner: r, event: e, progress: prior}
	for _, name := range []string{"admins", "editors"} {
		if err := d.run(ctx, name); err != nil {
			return err
		}
	}
	// Re-sample on every attempt. A stream may have ended since a prior VIP pass.
	if err := d.current(ctx); err != nil {
		d.failures = append(d.failures, "stream: "+err.Error())
	}
	if len(d.failures) > 0 {
		return errors.New(doc.LimitRunes(strings.Join(d.failures, "; "), 8000))
	}
	return nil
}

func (d *delivery) current(ctx context.Context) error {
	reason, err := d.auth(ctx, d.event.ChannelID)
	if err != nil {
		return err
	}
	if reason != "" {
		if d.progress["stream"].Status == "skipped" {
			return nil
		}
		return d.record(ctx, d.event, "stream", outcome{"skipped", reason, d.clock.Now()})
	}
	live, err := d.live(ctx, d.event.ChannelID)
	if err != nil {
		return err
	}
	if live {
		return d.run(ctx, "vips")
	}
	return d.run(ctx, "rewards")
}

func (s *service) live(ctx context.Context, id string) (bool, error) {
	res, err := s.tw.HelixApp(ctx, twitch.Request{Path: "streams", Operation: "reconcile_current_stream", Query: map[string][]string{"user_id": {id}}, Timeout: 10 * time.Second})
	if err != nil {
		return false, errors.New("Failed to get Twitch app token")
	}
	if !res.OK() {
		return false, fmt.Errorf("Twitch streams lookup failed (%d)", res.Status)
	}
	var body struct{ Data []any }
	if res.Decode(&body) != nil || body.Data == nil {
		return false, errors.New("Invalid Twitch streams response")
	}
	return len(body.Data) > 0, nil
}

func (s *service) apply(ctx context.Context, e domain.Event, name string) (err error) {
	defer func() {
		if err != nil && !errors.Is(err, errAuth) && ctx.Err() == nil {
			s.env.Log.Error("Stream operation failed", core.Fields{"worker": "domain_events", "operation": name, "errorCode": fmt.Sprintf("%T", err)})
		}
	}()
	id := e.ChannelID
	if !safeChannel(id) {
		return errors.New("Invalid channel identity")
	}
	switch name {
	case "editors":
		return s.editors(ctx, id)
	case "vips":
		return s.vips(ctx, id, doc.String(e.Payload, "event", "broadcaster_user_login"))
	case "rewards":
		return s.rewards(ctx, id)
	}
	c, err := s.env.Redis.Client(ctx, "stream_operations")
	if err != nil {
		return err
	}
	switch name {
	case "timers":
		return s.timers(ctx, c, id, e.Type == "stream.started")
	case "admins":
		return s.admins(ctx, c, id)
	case "history":
		return c.Del(ctx, "twitch:"+id+":chat:history").Err()
	case "channel_cache":
		return c.Del(ctx, id+":follows:count", id+":commands").Err()
	case "sumimetro":
		return clearMatches(ctx, c, id+":sumimetro:*")
	case "speech":
		return s.speech(ctx, c, id)
	}
	return fmt.Errorf("unknown stream operation %q", name)
}

func safeChannel(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/:*?[]\\\x00")
}

func accountFilter(id string) bson.M {
	return bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": id}}}
}
