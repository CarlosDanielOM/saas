package duels

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
)

// MongoStore implements ChannelStore over the baseline collections.
type MongoStore struct {
	channels *mongo.Collection
	restores *mongo.Collection
	results  *mongo.Collection
}

// NewMongoStore builds the duel completion MongoDB adapter.
func NewMongoStore(db *mongo.Database) *MongoStore {
	return &MongoStore{
		channels: db.Collection(DuelWidgetsCollection),
		restores: db.Collection(ModeratorRestoresCollection),
		results:  db.Collection(DuelResultsCollection),
	}
}

func (s *MongoStore) FindDueChannelIDs(ctx context.Context, nowMs int64) ([]string, error) {
	cursor, err := s.channels.Find(
		ctx,
		bson.D{
			{Key: "dueAt", Value: bson.D{{Key: "$ne", Value: nil}, {Key: "$lte", Value: float64(nowMs)}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: float64(nowMs)}}},
		},
		options.Find().
			SetProjection(bson.D{{Key: "_id", Value: 1}}).
			SetSort(bson.D{{Key: "dueAt", Value: 1}}).
			SetLimit(DueBatchLimit),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	ids := make([]string, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		ids = append(ids, doc.String(raw, "_id"))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (s *MongoStore) ClaimDueChannel(ctx context.Context, channelID string, nowMs, leaseUntilMs int64) (*DuelDocument, error) {
	var raw bson.M
	err := s.channels.FindOneAndUpdate(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "dueAt", Value: bson.D{{Key: "$ne", Value: nil}, {Key: "$lte", Value: float64(nowMs)}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: float64(nowMs)}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: float64(leaseUntilMs)}}}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseDuelDocument(raw), nil
}

func (s *MongoStore) ClearChallenge(ctx context.Context, channelID, challengeID string) error {
	_, err := s.channels.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}, {Key: "challenge.id", Value: challengeID}},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "challenge", Value: nil}, {Key: "dueAt", Value: nil}}},
			{Key: "$inc", Value: bson.D{{Key: "revision", Value: float64(1)}}},
		},
	)
	return err
}

func (s *MongoStore) ClearDueAt(ctx context.Context, channelID string) error {
	_, err := s.channels.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "dueAt", Value: nil}}}},
	)
	return err
}

func (s *MongoStore) SetPhraseIndex(ctx context.Context, channelID, runID string, phraseIndex, dueAtMs int64) error {
	_, err := s.channels.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}, {Key: "run.id", Value: runID}},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "run.phraseIndex", Value: float64(phraseIndex)},
				{Key: "dueAt", Value: float64(dueAtMs)},
			}},
			{Key: "$inc", Value: bson.D{{Key: "revision", Value: float64(1)}}},
		},
	)
	return err
}

func (s *MongoStore) ClaimAnnouncement(ctx context.Context, channelID, runID string) (bool, error) {
	result, err := s.channels.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "run.id", Value: runID},
			{Key: "run.announcementAttempted", Value: false},
		},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "run.announcementAttempted", Value: true}}},
			{Key: "$inc", Value: bson.D{{Key: "revision", Value: float64(1)}}},
		},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) ClaimTimeout(ctx context.Context, channelID, runID string) (bool, error) {
	result, err := s.channels.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "run.id", Value: runID},
			{Key: "run.timeoutAttempted", Value: false},
		},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "run.timeoutAttempted", Value: true}}},
			{Key: "$inc", Value: bson.D{{Key: "revision", Value: float64(1)}}},
		},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) ReportRunField(ctx context.Context, channelID, runID, field, message string) error {
	_, err := s.channels.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}, {Key: "run.id", Value: runID}},
		bson.D{
			{Key: "$set", Value: bson.D{{Key: "run." + field, Value: message}}},
			{Key: "$inc", Value: bson.D{{Key: "revision", Value: float64(1)}}},
		},
	)
	return err
}

func (s *MongoStore) RecordResult(ctx context.Context, channelID string, run DuelRun) error {
	var streamer any
	if run.Enraged != "" {
		if run.Enraged == "left" {
			streamer = run.Challenger
		} else {
			streamer = run.Opponent
		}
	}
	_, err := s.results.InsertOne(ctx, bson.D{
		{Key: "_id", Value: run.ID},
		{Key: "channel", Value: channelID},
		{Key: "winner", Value: WinnerLogin(&run)},
		{Key: "loser", Value: LoserLogin(&run)},
		{Key: "streamer", Value: streamer},
		{Key: "at", Value: float64(run.EndsAt)},
	})
	if err != nil && mongo.IsDuplicateKeyError(err) {
		return nil
	}
	return err
}

func (s *MongoStore) CompleteRun(ctx context.Context, channelID, runID string, completedAtMs int64, tracked bool) (bool, error) {
	statsIncrement := float64(0)
	if tracked {
		statsIncrement = 1
	}
	result, err := s.channels.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: channelID},
			{Key: "run.id", Value: runID},
			{Key: "run.completedAt", Value: nil},
		},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "run.completedAt", Value: float64(completedAtMs)},
				{Key: "dueAt", Value: nil},
			}},
			{Key: "$inc", Value: bson.D{
				{Key: "revision", Value: float64(1)},
				{Key: "statsRevision", Value: statsIncrement},
			}},
		},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) ReleaseChannelLease(ctx context.Context, channelID string) error {
	_, err := s.channels.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: channelID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: float64(0)}}}},
	)
	return err
}

func (s *MongoStore) EnsureDuel(ctx context.Context, channelID string) (*DuelDocument, error) {
	if err := ValidateChannelID(channelID); err != nil {
		return nil, err
	}
	document, err := s.findDuel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if document != nil {
		return document, nil
	}
	if _, err := s.channels.InsertOne(ctx, DefaultDuelDocumentBSON(channelID)); err != nil && !mongo.IsDuplicateKeyError(err) {
		return nil, err
	}
	document, err = s.findDuel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if document == nil {
		return nil, errors.New("duel document was not created")
	}
	return document, nil
}

func (s *MongoStore) findDuel(ctx context.Context, channelID string) (*DuelDocument, error) {
	var raw bson.M
	err := s.channels.FindOne(ctx, bson.D{{Key: "_id", Value: channelID}}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return ParseDuelDocument(raw), nil
}

func (s *MongoStore) FindDueRestores(ctx context.Context, dueAtLteMs, leaseUntilLteMs int64) ([]Restore, error) {
	cursor, err := s.restores.Find(
		ctx,
		bson.D{
			{Key: "dueAt", Value: bson.D{{Key: "$lte", Value: float64(dueAtLteMs)}}},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: float64(leaseUntilLteMs)}}},
		},
		options.Find().SetLimit(RestoreBatchLimit),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	rows := make([]Restore, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		rows = append(rows, ParseRestore(raw))
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *MongoStore) ClaimRestore(ctx context.Context, restoreID string, nowMs, leaseUntilMs int64) (bool, error) {
	result, err := s.restores.UpdateOne(
		ctx,
		bson.D{
			{Key: "_id", Value: restoreID},
			{Key: "leaseUntil", Value: bson.D{{Key: "$lte", Value: float64(nowMs)}}},
		},
		bson.D{{Key: "$set", Value: bson.D{{Key: "leaseUntil", Value: float64(leaseUntilMs)}}}},
	)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount > 0, nil
}

func (s *MongoStore) InsertRestore(ctx context.Context, restore Restore) error {
	_, err := s.restores.InsertOne(ctx, bson.D{
		{Key: "_id", Value: restore.ID},
		{Key: "channel", Value: restore.Channel},
		{Key: "userId", Value: restore.UserID},
		{Key: "dueAt", Value: float64(restore.DueAt)},
		{Key: "leaseUntil", Value: float64(restore.LeaseUntil)},
	})
	return err
}

func (s *MongoStore) UpdateRestoreDue(ctx context.Context, restoreID string, dueAtMs int64) error {
	_, err := s.restores.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: restoreID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "dueAt", Value: float64(dueAtMs)}}}},
	)
	return err
}

func (s *MongoStore) RescheduleRestore(ctx context.Context, restoreID string, dueAtMs, leaseUntilMs int64) error {
	_, err := s.restores.UpdateOne(
		ctx,
		bson.D{{Key: "_id", Value: restoreID}},
		bson.D{{Key: "$set", Value: bson.D{
			{Key: "dueAt", Value: float64(dueAtMs)},
			{Key: "leaseUntil", Value: float64(leaseUntilMs)},
		}}},
	)
	return err
}

func (s *MongoStore) DeleteRestore(ctx context.Context, restoreID string) error {
	_, err := s.restores.DeleteOne(ctx, bson.D{{Key: "_id", Value: restoreID}})
	return err
}
