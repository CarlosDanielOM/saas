// Package clips runs a VOD analysis or reconciles one historical effect.
package clips

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/email"
	"dimacron/internal/media"
	"dimacron/internal/objectstore"
	"dimacron/internal/queue"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type Service struct {
	env     *core.Env
	db      *mongo.Database
	store   repository
	cache   checkpointCache
	twitch  *twitch.Client
	media   *media.Toolkit
	billing billingClient
	mail    *email.Client
	objects previews
}

func New(env *core.Env, db *mongo.Database, cache *redis.Client) *Service {
	return &Service{env: env, db: db, store: mongoRepo{db}, cache: redisCache{cache}, twitch: twitch.New(env), media: media.New(env),
		billing: billing.New(env), mail: email.New(env), objects: objectstore.New(env)}
}

type flow struct {
	*Service
	job                         queue.Job
	active                      func(context.Context) error
	key, channel, vodID, vodURL string
	minutes                     float64
	rec, user                   bson.M
	completed, recovery         bool
}

type Disposition int

const (
	Complete Disposition = iota
	Retry
	Dead
)

var durationParts = regexp.MustCompile(`([0-9]+)([hms])`)

func durationMinutes(s string) float64 {
	if doc.TrimSpace(s) == "" {
		return 0
	}
	units := map[string]float64{}
	for _, part := range durationParts.FindAllStringSubmatch(s, -1) {
		if _, seen := units[part[2]]; !seen {
			units[part[2]], _ = strconv.ParseFloat(part[1], 64)
		}
	}
	return max(1, math.Ceil(units["h"]*60+units["m"]+units["s"]/60))
}
func ceilMinutes(n float64) float64 {
	if !doc.IsFinite(n) {
		return 0
	}
	return math.Ceil(n)
}

func (f *flow) latest(ctx context.Context) error {
	cred, err := f.twitch.AppCredential(ctx)
	if err != nil {
		return errors.New("Twitch app credential unavailable")
	}
	resp, err := f.twitch.Helix(ctx, cred, twitch.Request{Path: "videos", RawQuery: "user_id=" + url.QueryEscape(f.channel) + "&type=archive&first=1", Timeout: 30 * time.Second})
	if err != nil || !resp.OK() {
		return errors.New("Failed to fetch Twitch VODs")
	}
	data, err := doc.Parse(resp.Body)
	if err != nil {
		return errors.New("Invalid Twitch videos response")
	}
	vod := doc.Get(data, "data.0")
	f.vodURL = doc.Trimmed(vod, "url")
	f.vodID = doc.Trimmed(vod, "id")
	if owner := doc.Trimmed(vod, "user_id"); owner != "" && owner != f.channel {
		f.vodURL = ""
	}
	if d := durationMinutes(doc.String(vod, "duration")); d != 0 {
		f.minutes = d
	}
	return nil
}

// Process consumes the canonical Mongo job. A returned error denotes an
// unexpected or unfenced outcome; it must never become an automatic retry.
func (s *Service) Process(ctx context.Context, j queue.Job, active func(context.Context) error) (Disposition, error) {
	origin := doc.Trimmed(j.Data, "recommendationQueueJobID")
	f := &flow{Service: s, job: j, active: active, key: cmp.Or(origin, j.ID), channel: j.Channel(), recovery: origin != "",
		vodURL: doc.Trimmed(j.Data, "vodUrl"), vodID: doc.Trimmed(j.Data, "vodID"), minutes: doc.Number(j.Data, "vodDurationMinutes")}
	if err := active(ctx); err != nil {
		return Retry, err
	}
	if f.vodURL == "twitch-latest:"+f.channel {
		if err := f.latest(ctx); err != nil {
			return Retry, err
		}
	}
	if f.channel == "" || f.vodURL == "" {
		return Retry, nil
	}
	result, err := f.run(ctx)
	if err == nil {
		return result, nil
	}
	if err = f.handleFailure(ctx, err); err != nil {
		return Retry, err
	}
	return result, nil
}

func (f *flow) run(ctx context.Context) (Disposition, error) {
	var err error
	if f.key != "" {
		f.rec, err = f.store.lookup(ctx, f.key)
		if err != nil {
			return Retry, err
		}
	}
	if f.rec == nil && f.recovery {
		return Dead, nil
	}
	if f.rec != nil {
		if f.rec["channelID"] != f.channel {
			return Dead, nil
		}
		f.completed = f.rec["analysisCompletedAt"] != nil
		charged := f.rec["billingStatus"] == "charged"
		if doc.String(f.job.Data, "recoveryMode") == "cleanup" {
			if f.rec["status"] != "failed" || f.completed || charged {
				return Complete, nil
			}
			if err = f.cleanup(ctx); err != nil {
				return Retry, err
			}
			return Complete, nil
		}
		if f.recovery && !f.completed {
			return Dead, nil
		}
		needsMail := f.rec["notificationStatus"] == "pending" || f.rec["notificationStatus"] == "failed"
		if !(f.completed && charged && needsMail) {
			if f.rec["status"] == "completed" && (!f.completed || charged) {
				return Complete, nil
			}
			if charged {
				return Dead, nil
			}
		}
		if !f.completed {
			if err = f.deletePreviews(ctx); err != nil {
				return Retry, err
			}
			if err = f.save(ctx, f.initial()); err != nil {
				return Retry, err
			}
		}
	} else {
		if err = f.active(ctx); err != nil {
			return Retry, err
		}
		if err = f.create(ctx, f.initial()); err != nil {
			return Retry, err
		}
	}
	f.user, err = f.store.user(ctx, f.channel)
	if err != nil {
		return Retry, err
	}
	if f.user == nil {
		return Retry, errors.New("User not found for channel")
	}
	if err = f.active(ctx); err != nil {
		return Retry, err
	}
	fresh := !f.completed
	if fresh {
		if err = f.checkCredits(ctx); err != nil {
			return Retry, err
		}
		if err = f.save(ctx, bson.M{"status": "processing", "startedAt": f.now()}); err != nil {
			return Retry, err
		}
		if err = f.analyzeVOD(ctx); err != nil {
			if errors.Is(err, errEmpty) {
				return Dead, nil
			}
			if _, ok := err.(permanent); ok {
				return Dead, err
			}
			return Retry, err
		}
	}
	if f.rec["billingStatus"] != "charged" {
		if err = f.charge(ctx, fresh); err != nil {
			if errors.Is(err, errBilling) {
				return Retry, nil
			}
			return Retry, err
		}
	}
	if err = f.notify(ctx); err != nil {
		return Retry, err
	}
	return Complete, nil
}

func (f *flow) handleFailure(ctx context.Context, cause error) error {
	if err := f.active(ctx); err != nil {
		return err
	}
	now := f.now()
	message := doc.LimitRunes(cause.Error(), 2000)
	f.env.Log.Error("VOD clip recommendation workflow failed", core.Fields{"worker": "clip_recommendations", "channelId": f.channel, "recommendationID": f.id(), "analysisCompleted": f.completed})
	if f.completed {
		if f.rec["billingStatus"] == "charged" {
			_ = f.save(ctx, bson.M{"notificationStatus": "failed", "notificationError": message, "notificationNextRetryAt": now.Add(f.delay("NOTIFICATION"))})
		} else {
			_ = f.save(ctx, bson.M{"billingStatus": "failed", "chargeError": message, "billingNextRetryAt": now.Add(f.delay("BILLING"))})
		}
		return nil
	}
	if f.rec == nil {
		if !f.recovery {
			fields := f.initial()
			fields["status"], fields["completedAt"], fields["errorMessage"] = "failed", now, message
			fields["notificationStatus"], fields["costCredits"], fields["vodDurationMinutes"] = "not_required", 0, doc.NumberValue(f.minutes)
			_ = f.create(ctx, fields)
		}
		return nil
	}
	// A final save can have committed despite response loss. Only the atomic
	// post-image of a still incomplete analysis may be used for compensation.
	failed, err := f.store.fail(ctx, f.incomplete(), bson.M{
		"status": "failed", "errorMessage": message, "completedAt": now, "updated_at": now,
		"previewCleanupPending": true, "previewCleanupNextRetryAt": now.Add(f.delay("NOTIFICATION")),
	})
	if err != nil || failed == nil {
		return err
	}
	f.rec = failed
	if err = f.cleanup(ctx); err != nil {
		return f.save(ctx, bson.M{"previewCleanupError": doc.LimitRunes(err.Error(), 2000)})
	}
	return nil
}
