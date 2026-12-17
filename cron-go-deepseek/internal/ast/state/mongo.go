package state

import (
	"context"
	"errors"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	// AST.md names this `ast_variables` after the schema file, but the baseline
	// Mongoose model AstVariables, migration scripts and acceptance checks all
	// use the collection `astvariables`.
	variablesCollection = "astvariables"
	globalScopeType     = "global"
	globalScopeName     = "global"
	freeOperationLimit  = 1500 * time.Millisecond
	mongoCaller         = "AST parser"
)

// variableRepository is the persistence boundary used by the store. The
// production implementation is mongoRepository; tests inject an in-memory fake.
type variableRepository interface {
	ReadGlobal(ctx context.Context, channelID, userID, name string) (string, bool, error)
	ReadLegacy(ctx context.Context, channelID, userID, name string) (string, bool, error)
	LegacyFieldExists(ctx context.Context, channelID, userID, name string) (bool, error)
	WriteField(ctx context.Context, channelID, userID, name, value string, upsert, tightTimeout bool, now time.Time) (bool, error)
	UnsetField(ctx context.Context, channelID, userID, name string, now time.Time) error
	ActiveNames(ctx context.Context, channelID string, viewer bool, name string) ([]string, error)
}

type mongoRepository struct {
	env *platform.Env
}

var _ variableRepository = (*mongoRepository)(nil)

func newMongoRepository(env *platform.Env) *mongoRepository {
	return &mongoRepository{env: env}
}

func (r *mongoRepository) collection(ctx context.Context) (*mongo.Collection, error) {
	if r == nil || r.env == nil || r.env.Mongo == nil {
		return nil, errors.New("ast state: MongoDB adapter is not configured")
	}
	db, err := r.env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("ast state: MongoDB database is unavailable")
	}
	return db.Collection(variablesCollection), nil
}

func (r *mongoRepository) ReadGlobal(ctx context.Context, channelID, userID, name string) (string, bool, error) {
	coll, err := r.collection(ctx)
	if err != nil {
		return "", false, err
	}
	var raw bson.M
	err = coll.FindOne(
		ctx,
		globalFilter(channelID, userID),
		options.FindOne().SetProjection(bson.D{{Key: "variables", Value: 1}}),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	variables := doc.Map(raw, "variables")
	if variables == nil {
		return "", false, nil
	}
	value, ok := variables[name]
	if !ok {
		return "", false, nil
	}
	return doc.String(value), true, nil
}

func (r *mongoRepository) ReadLegacy(ctx context.Context, channelID, userID, name string) (string, bool, error) {
	coll, err := r.collection(ctx)
	if err != nil {
		return "", false, err
	}
	opts := options.FindOne().
		SetSort(bson.D{{Key: "updatedAt", Value: -1}, {Key: "_id", Value: -1}}).
		SetProjection(bson.D{{Key: "variables", Value: 1}})
	var raw bson.M
	err = coll.FindOne(ctx, legacyLoadFilter(channelID, userID, name), opts).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	variables := doc.Map(raw, "variables")
	if variables == nil {
		return "", false, nil
	}
	value, ok := variables[name]
	if !ok {
		return "", false, nil
	}
	return doc.String(value), true, nil
}

func (r *mongoRepository) LegacyFieldExists(ctx context.Context, channelID, userID, name string) (bool, error) {
	coll, err := r.collection(ctx)
	if err != nil {
		return false, err
	}
	var raw bson.M
	err = coll.FindOne(
		ctx,
		legacyFieldExistsFilter(channelID, userID, name),
		options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}}),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (r *mongoRepository) WriteField(
	ctx context.Context,
	channelID, userID, name, value string,
	upsert, tightTimeout bool,
	now time.Time,
) (bool, error) {
	if tightTimeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, freeOperationLimit)
		defer cancel()
	}
	coll, err := r.collection(ctx)
	if err != nil {
		return false, err
	}
	result, err := coll.UpdateOne(
		ctx,
		globalFilter(channelID, userID),
		variableUpdate(channelID, userID, name, value, now),
		options.UpdateOne().SetUpsert(upsert),
	)
	if err != nil {
		return false, err
	}
	if result == nil {
		return false, nil
	}
	return result.MatchedCount > 0 || result.UpsertedCount > 0, nil
}

func (r *mongoRepository) UnsetField(ctx context.Context, channelID, userID, name string, now time.Time) error {
	coll, err := r.collection(ctx)
	if err != nil {
		return err
	}
	_, err = coll.UpdateOne(
		ctx,
		globalFilter(channelID, userID),
		variableUnsetUpdate(name, now),
	)
	return err
}

func (r *mongoRepository) ActiveNames(ctx context.Context, channelID string, viewer bool, name string) ([]string, error) {
	coll, err := r.collection(ctx)
	if err != nil {
		return nil, err
	}
	if !viewer {
		hasLegacy, err := r.hasQuotaLegacyDocument(ctx, coll, channelID)
		if err != nil {
			return nil, err
		}
		if !hasLegacy {
			return r.globalActiveNames(ctx, coll, channelID)
		}
	} else {
		hit, found, err := r.viewerConflictHit(ctx, coll, channelID, name)
		if err != nil {
			return nil, err
		}
		if found && hit.global {
			return []string{hit.name}, nil
		}
	}
	return r.fullActiveNames(ctx, coll, channelID, viewer, name)
}

func (r *mongoRepository) hasQuotaLegacyDocument(ctx context.Context, coll *mongo.Collection, channelID string) (bool, error) {
	qctx, cancel := context.WithTimeout(ctx, freeOperationLimit)
	defer cancel()
	opts := options.FindOne().
		SetHint(quotaLegacyHint()).
		SetProjection(bson.D{{Key: "_id", Value: 1}})
	var raw bson.M
	err := coll.FindOne(qctx, quotaLegacyDocumentFilter(channelID), opts).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (r *mongoRepository) globalActiveNames(ctx context.Context, coll *mongo.Collection, channelID string) ([]string, error) {
	qctx, cancel := context.WithTimeout(ctx, freeOperationLimit)
	defer cancel()
	var raw bson.M
	err := coll.FindOne(
		qctx,
		globalFilter(channelID, ""),
		options.FindOne().SetProjection(bson.D{{Key: "variables", Value: 1}}),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	return variableNamesFromMap(doc.Map(raw, "variables")), nil
}

type viewerConflict struct {
	global bool
	name   string
}

func (r *mongoRepository) viewerConflictHit(ctx context.Context, coll *mongo.Collection, channelID, name string) (viewerConflict, bool, error) {
	qctx, cancel := context.WithTimeout(ctx, freeOperationLimit)
	defer cancel()
	base := quotaCandidatePipeline(channelID, true, name)
	pipeline := make(mongo.Pipeline, 0, len(base)+2)
	pipeline = append(pipeline, base...)
	pipeline = append(pipeline,
		bson.D{{Key: "$match", Value: bson.D{{Key: "entries.v", Value: bson.D{{Key: "$ne", Value: ""}}}}}},
		bson.D{{Key: "$limit", Value: int64(1)}},
	)
	cur, err := coll.Aggregate(qctx, pipeline, options.Aggregate())
	if err != nil {
		return viewerConflict{}, false, err
	}
	defer func() { _ = cur.Close(qctx) }()
	if !cur.Next(qctx) {
		return viewerConflict{}, false, cur.Err()
	}
	var raw bson.M
	if err := cur.Decode(&raw); err != nil {
		return viewerConflict{}, false, err
	}
	return viewerConflict{
		global: doc.Bool(raw, "global"),
		name:   doc.String(raw, "entries", "k"),
	}, true, nil
}

func (r *mongoRepository) fullActiveNames(ctx context.Context, coll *mongo.Collection, channelID string, viewer bool, name string) ([]string, error) {
	qctx, cancel := context.WithTimeout(ctx, freeOperationLimit)
	defer cancel()
	pipeline := quotaFullPipeline(channelID, viewer, name)
	cur, err := coll.Aggregate(qctx, pipeline, options.Aggregate())
	if err != nil {
		return nil, err
	}
	defer func() { _ = cur.Close(qctx) }()
	names := make([]string, 0)
	for cur.Next(qctx) {
		var raw bson.M
		if err := cur.Decode(&raw); err != nil {
			return nil, err
		}
		if id := doc.String(raw, "_id"); id != "" {
			names = append(names, id)
		}
	}
	if err := cur.Err(); err != nil {
		return nil, err
	}
	return names, nil
}

func globalFilter(channelID, userID string) bson.D {
	return bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "scopeType", Value: globalScopeType},
		{Key: "scopeName", Value: globalScopeName},
		{Key: "userId", Value: userID},
	}
}

func legacyLoadFilter(channelID, userID, name string) bson.D {
	return bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "userId", Value: userID},
		{Key: "scopeType", Value: bson.D{{Key: "$ne", Value: globalScopeType}}},
		{Key: "scopeName", Value: bson.D{{Key: "$exists", Value: true}}},
		{Key: variableField(name), Value: bson.D{{Key: "$exists", Value: true}}},
	}
}

// legacyFieldExistsFilter matches the deletion tombstone check exactly: it has
// no scopeName condition.
func legacyFieldExistsFilter(channelID, userID, name string) bson.D {
	return bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "userId", Value: userID},
		{Key: "scopeType", Value: bson.D{{Key: "$ne", Value: globalScopeType}}},
		{Key: variableField(name), Value: bson.D{{Key: "$exists", Value: true}}},
	}
}

func quotaLegacyDocumentFilter(channelID string) bson.D {
	return bson.D{
		{Key: "channelID", Value: channelID},
		{Key: "userId", Value: ""},
		{Key: "scopeType", Value: bson.D{{Key: "$ne", Value: globalScopeType}}},
		{Key: "scopeName", Value: bson.D{{Key: "$exists", Value: true}}},
	}
}

func quotaLegacyHint() bson.D {
	return bson.D{
		{Key: "channelID", Value: 1},
		{Key: "scopeType", Value: 1},
		{Key: "scopeName", Value: 1},
		{Key: "userId", Value: 1},
	}
}

func variableField(name string) string {
	return "variables." + name
}

func variableUpdate(channelID, userID, name, value string, now time.Time) bson.D {
	return bson.D{
		{Key: "$set", Value: bson.D{
			{Key: variableField(name), Value: value},
			{Key: "updatedAt", Value: now},
		}},
		{Key: "$setOnInsert", Value: bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "scopeType", Value: globalScopeType},
			{Key: "scopeName", Value: globalScopeName},
			{Key: "userId", Value: userID},
			{Key: "userLogin", Value: userLoginMarker(userID)},
			{Key: "createdAt", Value: now},
		}},
	}
}

func variableUnsetUpdate(name string, now time.Time) bson.D {
	return bson.D{
		{Key: "$unset", Value: bson.D{{Key: variableField(name), Value: 1}}},
		{Key: "$set", Value: bson.D{{Key: "updatedAt", Value: now}}},
	}
}

func userLoginMarker(userID string) string {
	if userID == "" {
		return ""
	}
	return "id:" + userID
}

func quotaCandidatePipeline(channelID string, viewer bool, name string) mongo.Pipeline {
	var userMatch any = ""
	if viewer {
		userMatch = bson.D{
			{Key: "$gt", Value: ""},
			{Key: "$not", Value: bson.Regex{Pattern: "^login:"}},
		}
	}
	return mongo.Pipeline{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "channelID", Value: channelID},
			{Key: "userId", Value: userMatch},
			{Key: "$or", Value: bson.A{
				bson.D{
					{Key: "scopeType", Value: globalScopeType},
					{Key: "scopeName", Value: globalScopeName},
				},
				bson.D{
					{Key: "scopeType", Value: bson.D{{Key: "$ne", Value: globalScopeType}}},
					{Key: "scopeName", Value: bson.D{{Key: "$exists", Value: true}}},
				},
			}},
		}}},
		bson.D{{Key: "$project", Value: bson.D{
			{Key: "userId", Value: 1},
			{Key: "updatedAt", Value: 1},
			{Key: "global", Value: bson.D{{Key: "$eq", Value: bson.A{"$scopeType", globalScopeType}}}},
			{Key: "entries", Value: bson.D{{Key: "$objectToArray", Value: "$variables"}}},
		}}},
		bson.D{{Key: "$unwind", Value: "$entries"}},
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "entries.k", Value: bson.D{{Key: "$ne", Value: name}}},
		}}},
	}
}

func quotaFullPipeline(channelID string, viewer bool, name string) mongo.Pipeline {
	base := quotaCandidatePipeline(channelID, viewer, name)
	pipeline := make(mongo.Pipeline, 0, len(base)+4)
	pipeline = append(pipeline, base...)
	limit := int64(3)
	if viewer {
		limit = 1
	}
	pipeline = append(pipeline,
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "user", Value: "$userId"},
				{Key: "name", Value: "$entries.k"},
			}},
			{Key: "value", Value: bson.D{{Key: "$top", Value: bson.D{
				{Key: "sortBy", Value: bson.D{
					{Key: "global", Value: -1},
					{Key: "updatedAt", Value: -1},
					{Key: "_id", Value: -1},
				}},
				{Key: "output", Value: "$entries.v"},
			}}}},
		}}},
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "value", Value: bson.D{{Key: "$ne", Value: ""}}},
		}}},
		bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$_id.name"}}}},
		bson.D{{Key: "$limit", Value: limit}},
	)
	return pipeline
}

func variableNamesFromMap(variables bson.M) []string {
	if len(variables) == 0 {
		return []string{}
	}
	names := make([]string, 0, len(variables))
	for name, value := range variables {
		if doc.String(value) != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func isDuplicateKeyError(err error) bool {
	return mongo.IsDuplicateKeyError(err)
}
