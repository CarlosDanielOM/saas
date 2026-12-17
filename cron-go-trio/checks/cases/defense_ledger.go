package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("follow-ledger", defenseCheckFollowLedger) }

func defenseSeedTwitchUser(ctx context.Context, s *lab.Suite, channelID, name, accessTok, refreshTok string, expiresAt int64, actived, hasPerms bool) error {
	encAcc, err := defenseEncryptToken(defenseSecretKey, accessTok)
	if err != nil {
		return err
	}
	encRef, err := defenseEncryptToken(defenseSecretKey, refreshTok)
	if err != nil {
		return err
	}
	_, err = s.DB.Collection("users").InsertOne(ctx, bson.M{
		"name": name, "plan_tier": "free",
		"accounts": bson.A{bson.M{
			"type":                    "twitch",
			"id":                      channelID,
			"name":                    name,
			"email":                   name + "@example.invalid",
			"access_token":            encAcc,
			"refresh_token":           encRef,
			"access_token_expires_at": expiresAt,
			"actived":                 actived,
			"chat_enabled":            true,
			"has_permissions":         hasPerms,
			"up_to_date_permissions":  hasPerms,
		}},
	})
	return err
}

func defenseCheckFollowLedger(ctx context.Context, s *lab.Suite) error {
	d := defenseCase{ctx, s}
	const (
		dailyLockKey = "worker:follow-ledger:daily:lock"
		chLockPrefix = "cron:follow-ledger:running:"
		chLocked     = "fl-locked-601"
		chSync       = "fl-sync-602"
		chRefresh    = "fl-401-603"
	)

	now := time.Now().UTC().Truncate(time.Millisecond)
	expUnix := now.Add(2 * time.Hour).Unix()
	baseVars := map[string]string{
		"SECRET_KEY":                     defenseSecretKey,
		"CLIENT_ID":                      defenseClientID,
		"CLIENT_SECRET":                  defenseClientSecret,
		"FOLLOW_LEDGER_WRITE_BATCH_SIZE": "2",
	}

	// 1. Real binary --once: live daily lock skips cleanly without touching lock;
	// absent daily lock skips ineligible accounts and channels held by a live per-channel lock.
	if err := defenseSeedTwitchUser(ctx, s, "fl-inact", "inactive_u", "a", "r", expUnix, false, true); err != nil {
		return err
	}
	if err := defenseSeedTwitchUser(ctx, s, "fl-noperm", "noperm_u", "a", "r", expUnix, true, false); err != nil {
		return err
	}
	if err := defenseSeedTwitchUser(ctx, s, "fl-noref", "noref_u", "a", "", expUnix, true, true); err != nil {
		return err
	}
	if err := defenseSeedTwitchUser(ctx, s, chLocked, "locked_u", "a", "r", expUnix, true, true); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, dailyLockKey, "live-daily-other", 60*time.Second).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx, baseVars); err != nil {
		return fmt.Errorf("once under live daily lock: %w", err)
	}
	if err := d.keyValue(dailyLockKey, "live-daily-other"); err != nil {
		return fmt.Errorf("live daily lock must stay untouched: %w", err)
	}

	// Release daily lock, hold live per-channel lock for chLocked -> zero HTTP needed, daily lock released, channel lock preserved.
	if err := s.Redis.Del(ctx, dailyLockKey).Err(); err != nil {
		return err
	}
	const chLockVal = `{"reason":"queue:manual_request","at":"2026-12-17T00:00:00Z"}`
	if err := s.Redis.Set(ctx, chLockPrefix+chLocked, chLockVal, 60*time.Second).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx, baseVars); err != nil {
		return fmt.Errorf("once with locked/ineligible channels: %w", err)
	}
	if err := errors.Join(
		d.absentKeys(dailyLockKey),
		d.keyValue(chLockPrefix+chLocked, chLockVal),
		d.count("follow_relationship_ledgers", bson.M{}, 0),
	); err != nil {
		return fmt.Errorf("lock and eligibility checks: %w", err)
	}

	// Only normal mode consumes the Redis queue. Start with no provider accounts.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	if err := defenseCheckLedgerQueue(ctx, s); err != nil {
		return fmt.Errorf("follow-ledger consumer: %w", err)
	}

	// 2. Injected HTTP provider: multi-page incoming & outgoing sync, UTF-8 multibyte names,
	// mutual reconciliation, unfollow endings + reverse mutual reset, 401 OAuth token refresh & rotation,
	// replay idempotency, and mid-pagination failure safety.
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	expUnix = now.Add(2 * time.Hour).Unix()

	if err := defenseSeedTwitchUser(ctx, s, chSync, "streamer_sync", "acc-sync-1", "ref-sync-1", expUnix, true, true); err != nil {
		return err
	}
	if err := defenseSeedTwitchUser(ctx, s, chRefresh, "streamer_401", "stale-tok-401", "ref-401-old", expUnix, true, true); err != nil {
		return err
	}

	// Pre-seed active mutual pairs that will become one-way when one side disappears from the scan.
	prior := now.Add(-24 * time.Hour)
	if _, err := s.DB.Collection("follow_relationship_ledgers").InsertMany(ctx, []bson.M{
		// gone-follower unfollowed chSync (missing in incoming scan, still in outgoing scan).
		{
			"platform": "twitch", "follower_id": "gone-follower", "follower_login": "gonef", "follower_name": "GoneF",
			"followed_id": chSync, "followed_login": "streamer_sync", "followed_name": "streamer_sync",
			"mutual": true, "status": "active", "followed_at": prior, "ended_at": nil, "ended_reason": nil, "last_event_at": prior,
		},
		{
			"platform": "twitch", "follower_id": chSync, "follower_login": "streamer_sync", "follower_name": "streamer_sync",
			"followed_id": "gone-follower", "followed_login": "gonef", "followed_name": "GoneF",
			"mutual": true, "status": "active", "followed_at": prior, "ended_at": nil, "ended_reason": nil, "last_event_at": prior,
		},
		// chSync unfollowed gone-target (missing in outgoing scan, still in incoming scan).
		{
			"platform": "twitch", "follower_id": chSync, "follower_login": "streamer_sync", "follower_name": "streamer_sync",
			"followed_id": "gone-target", "followed_login": "gonet", "followed_name": "GoneT",
			"mutual": true, "status": "active", "followed_at": prior, "ended_at": nil, "ended_reason": nil, "last_event_at": prior,
		},
		{
			"platform": "twitch", "follower_id": "gone-target", "follower_login": "gonet", "follower_name": "GoneT",
			"followed_id": chSync, "followed_login": "streamer_sync", "followed_name": "streamer_sync",
			"mutual": true, "status": "active", "followed_at": prior, "ended_at": nil, "ended_reason": nil, "last_event_at": prior,
		},
	}); err != nil {
		return err
	}

	t1 := now.Add(-4 * time.Hour).Format(time.RFC3339)
	t2 := now.Add(-3 * time.Hour).Format(time.RFC3339)
	t3 := now.Add(-2 * time.Hour).Format(time.RFC3339)

	var (
		mu         sync.Mutex
		failPage2  = false
		oauthCalls int
		helix401s  int
		httpErrs   []error
	)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Host == "id.twitch.tv" && r.Method == http.MethodPost && r.URL.Path == "/oauth2/token":
			if r.URL.RawQuery != "" {
				httpErrs = append(httpErrs, errors.New("OAuth refresh must not send credentials in URL query"))
			}
			rawBody, err := io.ReadAll(r.Body)
			if err != nil {
				httpErrs = append(httpErrs, err)
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			form, err := url.ParseQuery(string(rawBody))
			if err != nil || form.Get("grant_type") != "refresh_token" || form.Get("client_id") != defenseClientID || form.Get("client_secret") != defenseClientSecret {
				httpErrs = append(httpErrs, fmt.Errorf("unexpected OAuth refresh form: %q", string(rawBody)))
				defenseWriteJSON(w, http.StatusBadRequest, nil, map[string]any{"message": "bad refresh form"})
				return
			}
			if form.Get("refresh_token") != "ref-401-old" {
				httpErrs = append(httpErrs, fmt.Errorf("unexpected refresh_token %q", form.Get("refresh_token")))
				defenseWriteJSON(w, http.StatusBadRequest, nil, map[string]any{"message": "invalid refresh token"})
				return
			}
			oauthCalls++
			defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
				"access_token":  "fresh-tok-401",
				"refresh_token": "ref-401-new",
				"expires_in":    7200,
				"token_type":    "bearer",
			})

		case r.Host == "api.twitch.tv" && r.Method == http.MethodGet && r.URL.Path == "/helix/channels/followers":
			if r.Header.Get("Client-Id") != defenseClientID {
				httpErrs = append(httpErrs, errors.New("Helix followers missing Client-Id"))
			}
			broadcaster := r.URL.Query().Get("broadcaster_id")
			after := r.URL.Query().Get("after")
			auth := r.Header.Get("Authorization")
			switch broadcaster {
			case chSync:
				if auth != "Bearer acc-sync-1" {
					httpErrs = append(httpErrs, fmt.Errorf("wrong auth for %s followers: %q", chSync, auth))
					defenseWriteJSON(w, http.StatusUnauthorized, nil, map[string]any{"message": "unauthorized"})
					return
				}
				if after == "" {
					if failPage2 {
						defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
							"total":      4,
							"data":       []map[string]any{{"user_id": "mutual-user", "user_login": "mutual_u", "user_name": "友だち🌟Ñ", "followed_at": t1}},
							"pagination": map[string]any{"cursor": "fail-p2"},
						})
						return
					}
					defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
						"total": 4,
						"data": []map[string]any{
							{"user_id": "mutual-user", "user_login": "mutual_u", "user_name": "友だち🌟Ñ", "followed_at": t1},
							{"user_id": "only-in", "user_login": "onlyin", "user_name": "OnlyIn", "followed_at": t2},
							{"user_id": "gone-target", "user_login": "gonet", "user_name": "GoneT", "followed_at": t1},
						},
						"pagination": map[string]any{"cursor": "in-p2"},
					})
				} else if after == "in-p2" {
					defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
						"total": 4,
						"data": []map[string]any{
							{"user_id": "in-p2-user", "user_login": "delta2", "user_name": "Δelta_2", "followed_at": t3},
						},
						"pagination": map[string]any{},
					})
				} else if after == "fail-p2" {
					defenseWriteJSON(w, http.StatusInternalServerError, nil, map[string]any{"error": "Internal", "message": "page 2 outage"})
				} else {
					httpErrs = append(httpErrs, fmt.Errorf("unexpected followers cursor %q", after))
					defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				}
			case chRefresh:
				if auth == "Bearer stale-tok-401" {
					helix401s++
					defenseWriteJSON(w, http.StatusUnauthorized, nil, map[string]any{"error": "Unauthorized", "status": 401, "message": "Invalid OAuth token"})
					return
				}
				if auth != "Bearer fresh-tok-401" {
					httpErrs = append(httpErrs, fmt.Errorf("wrong auth for %s followers: %q", chRefresh, auth))
					defenseWriteJSON(w, http.StatusUnauthorized, nil, nil)
					return
				}
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"total": 1,
					"data": []map[string]any{
						{"user_id": "f-401", "user_login": "viewer401", "user_name": "Viewer401", "followed_at": t2},
					},
					"pagination": map[string]any{},
				})
			default:
				httpErrs = append(httpErrs, fmt.Errorf("unexpected followers broadcaster_id %q", broadcaster))
				defenseWriteJSON(w, http.StatusNotFound, nil, nil)
			}

		case r.Host == "api.twitch.tv" && r.Method == http.MethodGet && r.URL.Path == "/helix/channels/followed":
			if r.Header.Get("Client-Id") != defenseClientID {
				httpErrs = append(httpErrs, errors.New("Helix followed missing Client-Id"))
			}
			userID := r.URL.Query().Get("user_id")
			after := r.URL.Query().Get("after")
			auth := r.Header.Get("Authorization")
			switch userID {
			case chSync:
				if auth != "Bearer acc-sync-1" {
					httpErrs = append(httpErrs, fmt.Errorf("wrong auth for %s followed: %q", chSync, auth))
					defenseWriteJSON(w, http.StatusUnauthorized, nil, nil)
					return
				}
				if after == "" {
					defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
						"total": 3,
						"data": []map[string]any{
							{"broadcaster_id": "mutual-user", "broadcaster_login": "mutual_u", "broadcaster_name": "友だち🌟Ñ", "followed_at": t1},
							{"broadcaster_id": "gone-follower", "broadcaster_login": "gonef", "broadcaster_name": "GoneF", "followed_at": t1},
						},
						"pagination": map[string]any{"cursor": "out-p2"},
					})
				} else if after == "out-p2" {
					defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
						"total": 3,
						"data": []map[string]any{
							{"broadcaster_id": "only-out", "broadcaster_login": "cafestream", "broadcaster_name": "CaféStream", "followed_at": t3},
						},
						"pagination": map[string]any{},
					})
				} else {
					httpErrs = append(httpErrs, fmt.Errorf("unexpected followed cursor %q", after))
					defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				}
			case chRefresh:
				if auth == "Bearer stale-tok-401" {
					helix401s++
					defenseWriteJSON(w, http.StatusUnauthorized, nil, map[string]any{"error": "Unauthorized", "status": 401, "message": "Invalid OAuth token"})
					return
				}
				if auth != "Bearer fresh-tok-401" {
					httpErrs = append(httpErrs, fmt.Errorf("wrong auth for %s followed: %q", chRefresh, auth))
					defenseWriteJSON(w, http.StatusUnauthorized, nil, nil)
					return
				}
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{"total": 0, "data": []map[string]any{}, "pagination": map[string]any{}})
			default:
				httpErrs = append(httpErrs, fmt.Errorf("unexpected followed user_id %q", userID))
				defenseWriteJSON(w, http.StatusNotFound, nil, nil)
			}

		default:
			httpErrs = append(httpErrs, fmt.Errorf("unexpected HTTP request %s %s%s", r.Method, r.Host, r.URL.Path))
			defenseWriteJSON(w, http.StatusNotFound, nil, nil)
		}
	})

	fastClock := defenseNewFastClock()
	withClock := func(e *core.Env) { e.Clock = fastClock }

	if err := s.Injected(ctx, baseVars, handler, withClock); err != nil {
		return fmt.Errorf("injected follow-ledger sync: %w", err)
	}

	// Verify exact Mongo writes, BSON types, multibyte names, mutual reconciliation, unfollow endings, and rotated tokens.
	if err := errors.Join(
		d.absentKeys(dailyLockKey, chLockPrefix+chSync, chLockPrefix+chRefresh),
		// Mutual active pair (both directions mutual=true, UTF-8 display name preserved, BSON Dates + Nulls).
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": "mutual-user", "followed_id": chSync,
			"follower_name": "友だち🌟Ñ", "status": "active", "mutual": true,
			"followed_at": bson.M{"$type": "date"}, "last_event_at": bson.M{"$type": "date"},
			"ended_at": bson.M{"$type": "null"}, "ended_reason": bson.M{"$type": "null"},
		}, 1),
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": chSync, "followed_id": "mutual-user",
			"followed_name": "友だち🌟Ñ", "status": "active", "mutual": true,
		}, 1),
		// Page-2 paginated rows with UTF-8 names, one-way mutual=false.
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": "in-p2-user", "followed_id": chSync,
			"follower_name": "Δelta_2", "status": "active", "mutual": false,
		}, 1),
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": chSync, "followed_id": "only-out",
			"followed_name": "CaféStream", "status": "active", "mutual": false,
		}, 1),
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": "only-in", "followed_id": chSync,
			"status": "active", "mutual": false,
		}, 1),
		// Unfollow in incoming scan ended + reverse outgoing mutual reset to false.
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": "gone-follower", "followed_id": chSync,
			"status": "ended", "ended_reason": "missing_in_followers_scan",
			"ended_at": bson.M{"$type": "date"}, "mutual": false,
		}, 1),
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": chSync, "followed_id": "gone-follower",
			"status": "active", "mutual": false,
		}, 1),
		// Unfollow in outgoing scan ended + reverse incoming mutual reset to false.
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": chSync, "followed_id": "gone-target",
			"status": "ended", "ended_reason": "missing_in_following_scan",
			"ended_at": bson.M{"$type": "date"}, "mutual": false,
		}, 1),
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": "gone-target", "followed_id": chSync,
			"status": "active", "mutual": false,
		}, 1),
		// 401-refreshed channel synced its follower.
		d.count("follow_relationship_ledgers", bson.M{
			"platform": "twitch", "follower_id": "f-401", "followed_id": chRefresh,
			"status": "active", "mutual": false,
		}, 1),
		// Indexes on follow_relationship_ledgers including partial unique active index.
		d.partialUniqueIndex("follow_relationship_ledgers", "platform follower_id followed_id status", "status", "active"),
		d.index("follow_relationship_ledgers", "followed_id status", false, false),
		d.index("follow_relationship_ledgers", "followed_id mutual status", false, false),
		d.index("follow_relationship_ledgers", "follower_id status", false, false),
	); err != nil {
		return fmt.Errorf("sync assertions: %w", err)
	}

	// Verify rotated tokens persisted in both Redis hash and encrypted Mongo user account.
	cachedAcc, err := s.Redis.HGet(ctx, "accounts:twitch:"+chRefresh+":data", "access_token").Result()
	if err != nil || cachedAcc != "fresh-tok-401" {
		return fmt.Errorf("refreshed access_token in Redis: got %q err=%v", cachedAcc, err)
	}
	cachedRef, err := s.Redis.HGet(ctx, "accounts:twitch:"+chRefresh+":data", "refresh_token").Result()
	if err != nil || cachedRef != "ref-401-new" {
		return fmt.Errorf("refreshed refresh_token in Redis: got %q err=%v", cachedRef, err)
	}
	var refreshedUser struct {
		Accounts []struct {
			ID           string                       `bson:"id"`
			AccessToken  struct{ IV, Content string } `bson:"access_token"`
			RefreshToken struct{ IV, Content string } `bson:"refresh_token"`
		} `bson:"accounts"`
	}
	if err := d.findOne("users", bson.M{"accounts.id": chRefresh}, &refreshedUser); err != nil {
		return err
	}
	if len(refreshedUser.Accounts) != 1 {
		return fmt.Errorf("expected 1 account on %s", chRefresh)
	}
	decAcc, err := defenseDecryptToken(defenseSecretKey, refreshedUser.Accounts[0].AccessToken.IV, refreshedUser.Accounts[0].AccessToken.Content)
	if err != nil || decAcc != "fresh-tok-401" {
		return fmt.Errorf("Mongo encrypted access_token mismatch: got %q err=%v", decAcc, err)
	}
	decRef, err := defenseDecryptToken(defenseSecretKey, refreshedUser.Accounts[0].RefreshToken.IV, refreshedUser.Accounts[0].RefreshToken.Content)
	if err != nil || decRef != "ref-401-new" {
		return fmt.Errorf("Mongo encrypted refresh_token mismatch: got %q err=%v", decRef, err)
	}

	// 3. Replay idempotency: second sync pass must produce identical active & ended counts (no duplicate rows).
	if err := s.Injected(ctx, baseVars, handler, withClock); err != nil {
		return fmt.Errorf("injected replay sync: %w", err)
	}
	if err := errors.Join(
		d.count("follow_relationship_ledgers", bson.M{"status": "active"}, 8),
		d.count("follow_relationship_ledgers", bson.M{"status": "ended"}, 2),
		d.absentKeys(dailyLockKey, chLockPrefix+chSync, chLockPrefix+chRefresh),
	); err != nil {
		return fmt.Errorf("replay idempotency: %w", err)
	}

	// 4. Mid-pagination failure safety: HTTP 500 on page 2 of incoming followers must NOT end unseen active followers!
	mu.Lock()
	failPage2 = true
	mu.Unlock()
	if err := s.Injected(ctx, baseVars, handler, withClock); err != nil {
		return fmt.Errorf("injected page-2 failure pass: %w", err)
	}
	if err := errors.Join(
		d.count("follow_relationship_ledgers", bson.M{"followed_id": chSync, "status": "active"}, 4),
		d.count("follow_relationship_ledgers", bson.M{"followed_id": chSync, "status": "ended"}, 1),
		d.absentKeys(dailyLockKey, chLockPrefix+chSync),
	); err != nil {
		return fmt.Errorf("page-2 failure must not end existing active followers: %w", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(httpErrs) > 0 {
		return errors.Join(httpErrs...)
	}
	if oauthCalls < 1 || helix401s < 1 {
		return fmt.Errorf("expected 401 retry + OAuth refresh, got 401s=%d oauth=%d", helix401s, oauthCalls)
	}
	return nil
}
