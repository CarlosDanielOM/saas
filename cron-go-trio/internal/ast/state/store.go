// Package state stores channel and viewer AST variables. A global empty
// string masks the newest legacy trigger value during migration.
package state

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type Store struct {
	env     *core.Env
	channel string
	paid    bool
	quota   *Quota
}

func (q *Quota) Store(channel, plan string) *Store {
	return &Store{q.env, channel, plan == "premium" || plan == "pro", q}
}

func validName(name string) bool {
	switch name {
	case "", "__proto__", "constructor", "prototype":
		return false
	}
	return utf8.ValidString(name) && !strings.ContainsAny(name, ".\x00") && name[0] != '$'
}

func (s *Store) collection(ctx context.Context) (*mongo.Collection, error) {
	db, err := s.env.Mongo.Database(ctx, "AST variables")
	if err != nil {
		return nil, err
	}
	// AstVariables is pluralized as in migrate_ast_variables_global.script.ts.
	return db.Collection("astvariables"), nil
}

func global(channel, user string) bson.M {
	return bson.M{"channelID": channel, "scopeType": "global", "scopeName": "global", "userId": user}
}

// The engine records errors verbatim. Keep Mongo command details (which
// can contain variable values) and Redis transport diagnostics out of logs.
func storeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ast.ErrQuotaBusy):
		return ast.ErrQuotaBusy
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return errors.New("AST variable store unavailable")
	}
}

func (s *Store) Load(ctx context.Context, name, user string) (string, error) {
	value, err := s.load(ctx, name, user)
	return value, storeError(err)
}

func (s *Store) load(ctx context.Context, name, user string) (string, error) {
	if s.channel == "" || !validName(name) {
		return "", nil
	}
	col, err := s.collection(ctx)
	if err != nil {
		return "", err
	}
	field := "variables." + name
	opt := options.FindOne().SetProjection(bson.M{field: 1})
	var row bson.M
	err = col.FindOne(ctx, global(s.channel, user), opt).Decode(&row)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return "", err
	}
	if value, ok := doc.Lookup(row, field); ok {
		return doc.String(value), nil
	}
	legacy := bson.M{"channelID": s.channel, "userId": user, "scopeType": bson.M{"$ne": "global"}, "scopeName": bson.M{"$exists": true}, field: bson.M{"$exists": true}}
	opt.SetSort(bson.D{{Key: "updatedAt", Value: -1}, {Key: "_id", Value: -1}})
	err = col.FindOne(ctx, legacy, opt).Decode(&row)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}
	return doc.String(row, field), err
}

const queryLimit = 1500 * time.Millisecond

func (s *Store) Save(ctx context.Context, name, value, user string) (bool, error) {
	ok, err := s.save(ctx, name, value, user)
	return ok, storeError(err)
}

func (s *Store) save(ctx context.Context, name, value, user string) (bool, error) {
	if s.channel == "" || !validName(name) {
		return false, nil
	}
	col, err := s.collection(ctx)
	if err != nil {
		return false, err
	}
	field := "variables." + name
	filter := global(s.channel, user)
	write := func() (bool, error) {
		now := s.env.Clock.Now()
		insert := global(s.channel, user)
		login := ""
		if user != "" {
			login = "id:" + user
		}
		insert["userLogin"] = login
		insert["createdAt"] = now
		insert["__v"] = 0
		update := bson.M{"$set": bson.M{field: value, "updatedAt": now}, "$setOnInsert": insert}
		attempt := func(upsert bool) error {
			op := ctx
			if !s.paid {
				var cancel context.CancelFunc
				op, cancel = context.WithTimeout(ctx, queryLimit)
				defer cancel()
			}
			return col.FindOneAndUpdate(op, filter, update, options.FindOneAndUpdate().SetUpsert(upsert).SetReturnDocument(options.After).SetProjection(bson.M{"_id": 1})).Err()
		}
		err := attempt(true)
		var server mongo.ServerError
		if errors.As(err, &server) && server.HasErrorCode(11000) {
			err = attempt(false)
		}
		return err == nil, err
	}
	if value == "" {
		legacy := bson.M{"channelID": s.channel, "userId": user, "scopeType": bson.M{"$ne": "global"}, field: bson.M{"$exists": true}}
		err := col.FindOne(ctx, legacy, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
		if err == nil {
			return write()
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return false, err
		}
		_, err = col.UpdateOne(ctx, filter, bson.M{"$unset": bson.M{field: 1}, "$set": bson.M{"updatedAt": s.env.Clock.Now()}})
		return err == nil, err
	}
	if s.paid {
		return write()
	}
	return s.quota.save(ctx, slot{s.channel, user != "", name}, func() (bool, error) { return activeSlot(ctx, col, s.channel, user != "", name) }, write)
}
