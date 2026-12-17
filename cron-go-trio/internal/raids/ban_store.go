package raids

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// BanStore supplies the journal and defense state used by both command and
// carryover requests. A read of the session must be scoped to its channel.
type BanStore interface {
	Now() time.Time
	FindActiveSession(ctx context.Context, channel, session string, now time.Time) (M, error)
	FindSettings(ctx context.Context, channel string) (M, error)
	HasFollower(ctx context.Context, channel, session, user string) (bool, error)
	GetStatus(ctx context.Context, channel string) (M, error)
	FindRequest(ctx context.Context, id string) (M, error)
	FindOwnerPlanTier(ctx context.Context, channel string) (string, error)
	InsertRequest(ctx context.Context, id string, values M) error
	CancelledThrough(ctx context.Context, channel string) (int64, error)
	SetSessionManualRequest(ctx context.Context, session, request string) error
	ProjectState(ctx context.Context, channel string, mutation M) (Projection, error)
	MarkFollowersEligible(ctx context.Context, channel, session, request string, from, to time.Time) error
	UpdateRequest(ctx context.Context, filter, values M) error
}

func (s *Sessions) Now() time.Time { return s.now() }

func (s *Sessions) FindActiveSession(ctx context.Context, channel, session string, now time.Time) (M, error) {
	return one(s.sessions.FindOne(ctx, M{"_id": session, "channelID": channel, "expiresAt": activeAt(now)}))
}

func (s *Sessions) FindSettings(ctx context.Context, channel string) (M, error) {
	return one(s.settings.FindOne(ctx, M{"channelID": channel}))
}

func (s *Sessions) HasFollower(ctx context.Context, channel, session, user string) (bool, error) {
	return exists(ctx, s.followers, M{"sessionID": session, "channelID": channel, "userID": user})
}

func (s *Sessions) GetStatus(ctx context.Context, channel string) (M, error) {
	return GetFollowDefenseStatus(ctx, s.env, channel)
}

func (s *Sessions) FindRequest(ctx context.Context, id string) (M, error) {
	return one(s.requests.FindOne(ctx, M{"_id": id}))
}

func (s *Sessions) FindOwnerPlanTier(ctx context.Context, channel string) (string, error) {
	owner, err := one(s.users.FindOne(ctx, M{"accounts": M{"$elemMatch": M{"type": "twitch", "id": channel}}}, options.FindOne().SetProjection(M{"plan_tier": 1})))
	return str(owner["plan_tier"]), err
}

func (s *Sessions) InsertRequest(ctx context.Context, id string, values M) error {
	return insert(ctx, s.requests, id, values)
}

func (s *Sessions) CancelledThrough(ctx context.Context, channel string) (int64, error) {
	return s.cancelledThrough(ctx, channel)
}

func (s *Sessions) SetSessionManualRequest(ctx context.Context, session, request string) error {
	return set(ctx, s.sessions, M{"_id": session}, M{"manualRequestID": request})
}

func (s *Sessions) ProjectState(ctx context.Context, channel string, mutation M) (Projection, error) {
	return ProjectFollowDefenseState(ctx, s.env, channel, mutation)
}

func (s *Sessions) MarkFollowersEligible(ctx context.Context, channel, session, request string, from, to time.Time) error {
	_, err := s.followers.UpdateMany(ctx, M{"channelID": channel, "sessionID": session, "recordedAt": M{"$gte": from, "$lte": to}}, M{"$addToSet": M{"eligibleRequestIDs": request}})
	return err
}

func (s *Sessions) UpdateRequest(ctx context.Context, filter, values M) error {
	return set(ctx, s.requests, filter, values)
}
