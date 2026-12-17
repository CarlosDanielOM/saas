package activationreminder

import (
	"context"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/email"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Account holds the subset of an embedded user account needed for reminder eligibility.
type Account struct {
	Type    string
	Name    string
	Email   string
	Actived bool
}

// User holds the subset of a Mongo users document needed for activation reminders.
type User struct {
	RawID          any
	ID             string
	Name           string
	Email          string
	Language       string
	CreatedAt      time.Time
	ReminderSentAt time.Time
	Accounts       []Account
}

// Candidate holds resolved personalization and routing fields for an eligible user.
type Candidate struct {
	UserID       string
	RawID        any
	StreamerName string
	TwitchLogin  string
	Email        string
	Language     string
}

// UserStore reads eligible users and persists reminder_sent_at.
type UserStore interface {
	FindEligibleUsers(ctx context.Context, cutoff time.Time, limit int) ([]User, error)
	MarkReminderSent(ctx context.Context, rawID any, sentAt time.Time) error
}

// EligibleUsersFilter builds the MongoDB query matching activation-reminder.worker.ts.
func EligibleUsersFilter(cutoff time.Time) bson.D {
	return bson.D{
		{Key: "accounts.actived", Value: false},
		{Key: "created_at", Value: bson.D{{Key: "$lt", Value: cutoff.UTC()}}},
		{Key: "reminder_sent_at", Value: bson.D{{Key: "$in", Value: bson.A{nil}}}},
		{Key: "email", Value: bson.D{{Key: "$exists", Value: true}, {Key: "$ne", Value: ""}}},
	}
}

// EvaluateEligibility validates one user against every eligibility guard and
// resolves personalization fields matching activation-reminder.worker.ts.
func EvaluateEligibility(u User, cutoff time.Time) (Candidate, bool, string) {
	if !u.ReminderSentAt.IsZero() {
		return Candidate{}, false, "already_reminded"
	}
	if !u.CreatedAt.IsZero() && !u.CreatedAt.Before(cutoff) {
		return Candidate{}, false, "not_old_enough"
	}

	var inactive *Account
	for i := range u.Accounts {
		if !u.Accounts[i].Actived {
			inactive = &u.Accounts[i]
			break
		}
	}
	if inactive == nil {
		return Candidate{}, false, "no_inactive_account"
	}

	recipient := doc.TrimSpace(u.Email)
	if recipient == "" {
		recipient = doc.TrimSpace(inactive.Email)
	}
	if recipient == "" {
		return Candidate{}, false, "no_email"
	}

	streamerName := inactive.Name
	if streamerName == "" {
		streamerName = u.Name
	}
	if streamerName == "" {
		streamerName = "Streamer"
	}

	twitchLogin := inactive.Name
	if twitchLogin == "" {
		twitchLogin = u.Name
	}

	rawID := u.RawID
	if rawID == nil {
		rawID = u.ID
	}

	return Candidate{
		UserID:       u.ID,
		RawID:        rawID,
		StreamerName: streamerName,
		TwitchLogin:  twitchLogin,
		Email:        recipient,
		Language:     email.ResolveLanguage(u.Language),
	}, true, ""
}

type mongoUserStore struct {
	users *mongo.Collection
}

func newMongoUserStore(db *mongo.Database) UserStore {
	return &mongoUserStore{users: db.Collection("users")}
}

func (s *mongoUserStore) FindEligibleUsers(ctx context.Context, cutoff time.Time, limit int) ([]User, error) {
	opts := options.Find().
		SetLimit(int64(limit)).
		SetProjection(bson.D{
			{Key: "_id", Value: 1},
			{Key: "name", Value: 1},
			{Key: "email", Value: 1},
			{Key: "language", Value: 1},
			{Key: "created_at", Value: 1},
			{Key: "reminder_sent_at", Value: 1},
			{Key: "accounts.type", Value: 1},
			{Key: "accounts.name", Value: 1},
			{Key: "accounts.email", Value: 1},
			{Key: "accounts.actived", Value: 1},
		})
	cursor, err := s.users.Find(ctx, EligibleUsersFilter(cutoff), opts)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var rawDocs []bson.M
	if err := cursor.All(ctx, &rawDocs); err != nil {
		return nil, err
	}
	users := make([]User, 0, len(rawDocs))
	for _, raw := range rawDocs {
		users = append(users, parseUserDoc(raw))
	}
	return users, nil
}

func (s *mongoUserStore) MarkReminderSent(ctx context.Context, rawID any, sentAt time.Time) error {
	_, err := s.users.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: rawID}},
		reminderSentUpdate(sentAt),
	)
	return err
}

// UsersSchema.updateOne adds updated_at through Mongoose timestamps.
func reminderSentUpdate(sentAt time.Time) bson.D {
	return bson.D{{Key: "$set", Value: bson.D{
		{Key: "reminder_sent_at", Value: sentAt.UTC()},
		{Key: "updated_at", Value: sentAt.UTC()},
	}}}
}

func parseUserDoc(raw bson.M) User {
	rawID := raw["_id"]
	accountsRaw := doc.Array(raw, "accounts")
	accounts := make([]Account, 0, len(accountsRaw))
	for _, item := range accountsRaw {
		accounts = append(accounts, Account{
			Type:    doc.String(item, "type"),
			Name:    doc.String(item, "name"),
			Email:   doc.String(item, "email"),
			Actived: doc.Truthy(doc.Get(item, "actived")),
		})
	}
	return User{
		RawID:          rawID,
		ID:             shared.FormatDocumentID(rawID),
		Name:           doc.String(raw, "name"),
		Email:          doc.String(raw, "email"),
		Language:       doc.String(raw, "language"),
		CreatedAt:      doc.Time(raw, "created_at"),
		ReminderSentAt: doc.Time(raw, "reminder_sent_at"),
		Accounts:       accounts,
	}
}
