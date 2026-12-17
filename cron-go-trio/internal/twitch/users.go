package twitch

import (
	"context"
	"errors"
	"math"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// userStore is the users collection surface this package uses.
type userStore interface {
	// TwitchUsers is find({'accounts.type': 'twitch'}) with the plan projection.
	TwitchUsers(ctx context.Context) ([]bson.Raw, error)
	// TwitchUser is findOne({accounts: {$elemMatch: {id, type: 'twitch'}}}); nil when missing.
	TwitchUser(ctx context.Context, accountID string) (bson.Raw, error)
	// UserExists is findOne({'accounts.id': id}) !== null.
	UserExists(ctx context.Context, accountID string) (bool, error)
	// UpdateAccount is updateOne({'accounts.id': id}, {$set}) plus Mongoose's updated_at.
	UpdateAccount(ctx context.Context, accountID string, set bson.D, now time.Time) error
}

// PLAN_ACCOUNT_FIELDS in twitch_streamers.class.ts.
var planAccountProjection = bson.D{
	{Key: "accounts", Value: 1},
	{Key: "plan_tier", Value: 1},
	{Key: "plan_tier_until", Value: 1},
	{Key: "polar_sh_customer_id", Value: 1},
	{Key: "polar_plan_event_at", Value: 1},
	{Key: "polar_plan_event_key", Value: 1},
}

type mongoUsers struct{ coll *mongo.Collection }

func (m mongoUsers) TwitchUsers(ctx context.Context) ([]bson.Raw, error) {
	cur, err := m.coll.Find(ctx, bson.D{{Key: "accounts.type", Value: "twitch"}}, options.Find().SetProjection(planAccountProjection))
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []bson.Raw
	for cur.Next(ctx) {
		out = append(out, append(bson.Raw(nil), cur.Current...))
	}
	return out, cur.Err()
}

func (m mongoUsers) TwitchUser(ctx context.Context, accountID string) (bson.Raw, error) {
	filter := bson.D{{Key: "accounts", Value: bson.D{{Key: "$elemMatch", Value: bson.D{
		{Key: "id", Value: accountID}, {Key: "type", Value: "twitch"},
	}}}}}
	raw, err := m.coll.FindOne(ctx, filter, options.FindOne().SetProjection(planAccountProjection)).Raw()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return raw, err
}

func (m mongoUsers) UserExists(ctx context.Context, accountID string) (bool, error) {
	err := m.coll.FindOne(ctx, bson.D{{Key: "accounts.id", Value: accountID}},
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (m mongoUsers) UpdateAccount(ctx context.Context, accountID string, set bson.D, now time.Time) error {
	fields := append(append(bson.D{}, set...), bson.E{Key: "updated_at", Value: now})
	_, err := m.coll.UpdateOne(ctx, bson.D{{Key: "accounts.id", Value: accountID}}, bson.D{{Key: "$set", Value: fields}})
	return err
}

// tokenDoc is the stored {iv, content} pair; nil clears both to null.
func tokenDoc(t *EncryptedToken) bson.D {
	if t == nil {
		return bson.D{{Key: "iv", Value: nil}, {Key: "content", Value: nil}}
	}
	return bson.D{{Key: "iv", Value: t.IV}, {Key: "content", Value: t.Content}}
}

// bsonNumber stores a JavaScript number the way the Node driver does:
// integers in int32 range as int32, everything else as double.
func bsonNumber(f float64) any {
	if f == math.Trunc(f) && f >= math.MinInt32 && f <= math.MaxInt32 {
		return int32(f)
	}
	return f
}

func lookupRaw(doc bson.Raw, key string) (bson.RawValue, bool) {
	rv, err := doc.LookupErr(key)
	if err != nil {
		return bson.RawValue{}, false
	}
	return rv, true
}

func nullish(rv bson.RawValue, ok bool) bool {
	return !ok || rv.Type == bson.TypeNull || rv.Type == bson.TypeUndefined
}

// rawTruthy is JavaScript truthiness of a lean Mongo value.
func rawTruthy(doc bson.Raw, key string) bool {
	rv, ok := lookupRaw(doc, key)
	if nullish(rv, ok) {
		return false
	}
	switch rv.Type {
	case bson.TypeBoolean:
		b, _ := rv.BooleanOK()
		return b
	case bson.TypeString:
		s, _ := rv.StringValueOK()
		return s != ""
	case bson.TypeInt32:
		n, _ := rv.Int32OK()
		return n != 0
	case bson.TypeInt64:
		n, _ := rv.Int64OK()
		return n != 0
	case bson.TypeDouble:
		f, _ := rv.DoubleOK()
		return f != 0 && !math.IsNaN(f)
	}
	return true
}

// rawString is `value ?? fallback`: keep=false when the value is not a
// string, because sanitizeCachePayload drops non-string fields.
func rawString(doc bson.Raw, key, fallback string) (value string, keep bool) {
	rv, ok := lookupRaw(doc, key)
	if nullish(rv, ok) {
		return fallback, true
	}
	if s, isString := rv.StringValueOK(); isString {
		return s, true
	}
	return "", false
}

// rawNumberText is String(value) for a truthy stored number or string.
func rawNumberText(doc bson.Raw, key string) (string, bool) {
	if !rawTruthy(doc, key) {
		return "", false
	}
	rv, _ := lookupRaw(doc, key)
	switch rv.Type {
	case bson.TypeInt32:
		n, _ := rv.Int32OK()
		return jsNumberString(float64(n)), true
	case bson.TypeInt64:
		n, _ := rv.Int64OK()
		return jsNumberString(float64(n)), true
	case bson.TypeDouble:
		f, _ := rv.DoubleOK()
		return jsNumberString(f), true
	case bson.TypeString:
		s, _ := rv.StringValueOK()
		return s, true
	case bson.TypeBoolean:
		return "true", true
	}
	return "", false
}

func rawDateMillis(doc bson.Raw, key string) (int64, bool) {
	rv, ok := lookupRaw(doc, key)
	if !ok || rv.Type != bson.TypeDateTime {
		return 0, false
	}
	return rv.DateTimeOK()
}

// rawDateString is new Date(value).toDateString() for a truthy value, else "".
func rawDateString(doc bson.Raw, key string) string {
	if !rawTruthy(doc, key) {
		return ""
	}
	rv, _ := lookupRaw(doc, key)
	switch rv.Type {
	case bson.TypeDateTime:
		ms, _ := rv.DateTimeOK()
		return jsDateString(time.UnixMilli(ms))
	case bson.TypeInt32:
		n, _ := rv.Int32OK()
		return jsDateString(time.UnixMilli(int64(n)))
	case bson.TypeInt64:
		n, _ := rv.Int64OK()
		return jsDateString(time.UnixMilli(n))
	case bson.TypeDouble:
		f, _ := rv.DoubleOK()
		return jsDateString(time.UnixMilli(int64(f)))
	case bson.TypeString:
		s, _ := rv.StringValueOK()
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z07:00", "2006-01-02"} {
			if t, err := time.Parse(layout, s); err == nil {
				return jsDateString(t)
			}
		}
	}
	return "Invalid Date"
}

// jsDateString is Date.prototype.toDateString in the process time zone.
func jsDateString(t time.Time) string { return t.In(time.Local).Format("Mon Jan 02 2006") }

// findTwitchAccount returns the first type 'twitch' account, with id when
// id is not empty.
func findTwitchAccount(user bson.Raw, id string) (bson.Raw, bool) {
	rv, ok := lookupRaw(user, "accounts")
	if !ok {
		return nil, false
	}
	arr, ok := rv.ArrayOK()
	if !ok {
		return nil, false
	}
	values, err := arr.Values()
	if err != nil {
		return nil, false
	}
	for _, v := range values {
		doc, isDoc := v.DocumentOK()
		if !isDoc {
			continue
		}
		accountType, _ := rawString(doc, "type", "")
		if accountType != "twitch" {
			continue
		}
		if id != "" {
			if accountID, _ := rawString(doc, "id", ""); accountID != id {
				continue
			}
		}
		return doc, true
	}
	return nil, false
}

func rawToken(doc bson.Raw, key string) EncryptedToken {
	rv, ok := lookupRaw(doc, key)
	if nullish(rv, ok) {
		return EncryptedToken{}
	}
	sub, isDoc := rv.DocumentOK()
	if !isDoc {
		return EncryptedToken{}
	}
	iv, _ := rawString(sub, "iv", "")
	content, _ := rawString(sub, "content", "")
	return EncryptedToken{IV: iv, Content: content}
}
