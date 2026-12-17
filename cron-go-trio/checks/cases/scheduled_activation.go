package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"strings"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const scheduledSigningKey = "fixture-signing-material-only-123456789"
const scheduledLogin = "Ágata🌵"
const scheduledAuthLink = "https://api.domdimabot.com/email/auth?token="

func scheduledJWT(text, markup string, id bson.ObjectID, start time.Time) error {
	token := regexp.MustCompile(regexp.QuoteMeta(scheduledAuthLink) + `([\w-]+)\.([\w-]+)\.([\w-]+)`).FindStringSubmatch(markup)
	if len(token) != 4 || strings.Count(markup, token[0]) < 3 || !strings.Contains(text, token[0]) {
		return fmt.Errorf("missing activation link in HTML or text")
	}
	mac := hmac.New(sha256.New, []byte(scheduledSigningKey))
	mac.Write([]byte(token[1] + "." + token[2]))
	decode := base64.RawURLEncoding.DecodeString
	head, e1 := decode(token[1])
	payload, e2 := decode(token[2])
	sig, e3 := decode(token[3])
	var header struct{ Alg, Typ string }
	var claims struct {
		Sub, Login string
		Iat, Exp   int64
	}
	if e1 != nil || e2 != nil || e3 != nil || !hmac.Equal(mac.Sum(nil), sig) ||
		json.Unmarshal(head, &header) != nil || header.Alg != "HS256" || header.Typ != "JWT" ||
		json.Unmarshal(payload, &claims) != nil || claims.Sub != id.Hex() || claims.Login != scheduledLogin ||
		claims.Iat < start.Unix() || claims.Iat > time.Now().Unix() || claims.Exp-claims.Iat != 3600 {
		return fmt.Errorf("activation JWT signature, account or lifetime mismatch")
	}
	return nil
}

func scheduledReminders(ctx context.Context, s *lab.Suite) error {
	const key = "worker:activation-reminder:lock"
	start := time.Now().UTC().Truncate(time.Millisecond)
	old := start.Add(-4 * 24 * time.Hour)
	ids := map[string]bson.ObjectID{}
	for _, name := range []string{"retry", "spanish", "active", "young", "sent", "empty", "missing"} {
		id := bson.NewObjectID()
		ids[name] = id
		user := bson.M{"_id": id, "created_at": old, "updated_at": old, "name": "other", "email": name + "@example.invalid",
			"accounts": bson.A{bson.M{"actived": true, "name": "primary"}, bson.M{"actived": name == "active", "name": scheduledLogin, "email": "other@example.invalid"}}}
		switch name {
		case "spanish":
			user["language"] = "es"
			user["reminder_sent_at"] = nil
		case "young":
			user["created_at"] = start.Add(-71 * time.Hour)
		case "sent":
			user["reminder_sent_at"] = old
		case "empty":
			user["email"] = ""
		case "missing":
			delete(user, "email")
		}
		if _, err := s.DB.Collection("users").InsertOne(ctx, user); err != nil {
			return err
		}
	}
	if err := s.Redis.Set(ctx, key, "peer", time.Minute).Err(); err != nil {
		return err
	}
	if err := s.Once(ctx); err != nil {
		return err
	}
	if owner, err := s.Redis.Get(ctx, key).Result(); err != nil || owner != "peer" {
		return fmt.Errorf("foreign activation lock overwritten")
	}
	vars := map[string]string{"RESEND_API_KEY": "fixture-resend", "EMAIL_FROM": "fixture@example.invalid", "EMAIL_AUTH_JWT_SECRET": scheduledSigningKey}
	if err := s.Injected(ctx, vars, nil); err != nil {
		return err
	}
	if owner, err := s.Redis.Get(ctx, key).Result(); err != nil || owner != "peer" {
		return fmt.Errorf("foreign activation lock released")
	}
	if err := s.Redis.Del(ctx, key).Err(); err != nil {
		return err
	}
	type timestamps struct {
		Sent    bson.DateTime `bson:"reminder_sent_at"`
		Updated bson.DateTime `bson:"updated_at"`
	}
	delivered := map[string]timestamps{}
	for pass, calls := range []int{2, 1, 0} {
		seen := map[string]bool{}
		err := scheduledPass(ctx, s, vars, calls, func(w http.ResponseWriter, r *http.Request) error {
			var mail struct {
				To                        []string
				From, Subject, Text, HTML string
			}
			if r.Method != "POST" || r.URL.String() != "https://api.resend.com/emails" || r.Header.Get("Authorization") != "Bearer fixture-resend" ||
				json.NewDecoder(r.Body).Decode(&mail) != nil || len(mail.To) != 1 || mail.From != vars["EMAIL_FROM"] || !strings.Contains(html.UnescapeString(mail.HTML), scheduledLogin) {
				return fmt.Errorf("incorrect Resend envelope or inactive account")
			}
			name := strings.TrimSuffix(mail.To[0], "@example.invalid")
			if mail.To[0] != name+"@example.invalid" || seen[name] || (name != "retry" && (pass != 0 || name != "spanish")) {
				return fmt.Errorf("duplicate or ineligible reminder")
			}
			seen[name] = true
			subject, button := "One step left: activate your DomDimaBot", "Activate my bot"
			if name == "spanish" {
				subject, button = "Te falta un paso: activa tu DomDimaBot", "Activar mi bot"
			}
			if mail.Subject != subject || !strings.Contains(mail.HTML, button) ||
				!strings.Contains(mail.Text, button) || !strings.Contains(mail.Text, scheduledLogin) {
				return fmt.Errorf("wrong reminder localization")
			}
			if err := scheduledJWT(mail.Text, mail.HTML, ids[name], start); err != nil {
				return err
			}
			if name == "retry" && pass == 0 {
				w.WriteHeader(503)
				fmt.Fprint(w, `{"message":"temporarily unavailable"}`)
			} else {
				fmt.Fprint(w, `{"id":"fixture"}`)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if err := scheduledCount(ctx, s, "users", bson.M{}, 7); err != nil {
			return err
		}
		if err := scheduledCount(ctx, s, "users", bson.M{"updated_at": old, "reminder_sent_at": nil}, int64(4+max(0, 1-pass))); err != nil {
			return err
		}
		if err := scheduledCount(ctx, s, "users", bson.M{"_id": ids["sent"], "reminder_sent_at": old, "updated_at": old}, 1); err != nil {
			return err
		}
		window := bson.M{"$type": "date", "$gte": start, "$lte": time.Now()}
		for _, name := range []string{"spanish", "retry"} {
			if pass == 0 && name == "retry" {
				if err := scheduledCount(ctx, s, "users", bson.M{
					"_id": ids[name], "created_at": old, "updated_at": old, "reminder_sent_at": bson.M{"$exists": false},
				}, 1); err != nil {
					return err
				}
				continue
			}
			var row timestamps
			if err := s.DB.Collection("users").FindOne(ctx, bson.M{"_id": ids[name], "created_at": old, "updated_at": window, "reminder_sent_at": window}).Decode(&row); err != nil {
				return fmt.Errorf("missing successful reminder timestamps: %w", err)
			}
			if previous, ok := delivered[name]; ok && row != previous {
				return fmt.Errorf("reminder timestamps changed on replay")
			}
			delivered[name] = row
		}
	}
	return nil
}
