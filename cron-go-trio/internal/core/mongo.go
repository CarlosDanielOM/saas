package core

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type mongoProvider struct {
	env      *Env
	db       lazy[*mongo.Database]
	injected Mongo
	indexes  mongoIndexes
}

// IndexedMongo applies the process's normal startup to a caller-owned
// database. As with the real provider, the database is stable for this Env.
func IndexedMongo(env *Env, source Mongo) Mongo {
	if source == nil {
		panic("IndexedMongo requires an injected Mongo provider")
	}
	return &mongoProvider{env: env, injected: source}
}

// Only decode the database path. The driver validates the full connection
// string, including multi-host authorities and SRV options.
func mongoName(uri string) (string, error) {
	scheme, rest, ok := strings.Cut(uri, "://")
	if !ok || (scheme != "mongodb" && scheme != "mongodb+srv") {
		return "", errors.New("invalid MONGO_URI")
	}
	authorityAndPath, _, _ := strings.Cut(rest, "?")
	host, path, _ := strings.Cut(authorityAndPath, "/")
	if host == "" {
		return "", errors.New("invalid MONGO_URI")
	}
	if path == "" {
		return "test", nil
	}
	name, err := url.PathUnescape(path)
	if err != nil || strings.ContainsAny(name, "/\x00") {
		return "", errors.New("invalid MONGO_URI database")
	}
	return name, nil
}

func (p *mongoProvider) Database(ctx context.Context, caller string) (*mongo.Database, error) {
	if p.env.HasArg("--dry-run") {
		return nil, ErrDryRun
	}
	db, err := p.db.get(ctx, func() (*mongo.Database, error) {
		if p.injected != nil {
			return p.injected.Database(ctx, caller)
		}
		uri := p.env.Vars.Get("MONGO_URI")
		if uri == "" {
			return nil, errors.New("MONGO_URI is not set")
		}
		name, err := mongoName(uri)
		if err != nil {
			return nil, err
		}
		startTelemetry(p.env)
		opts := options.Client().ApplyURI(uri).SetMonitor(mongoMonitor(p.env))
		client, err := mongo.Connect(opts)
		if err != nil {
			return nil, errors.New("invalid MongoDB connection configuration")
		}
		if err := client.Ping(ctx, nil); err != nil {
			_ = client.Disconnect(ctx)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("MongoDB connection failed")
		}
		p.env.Log.Info("Connected to MongoDB", Fields{"caller": caller})
		return client.Database(name), nil
	})
	if err != nil {
		return nil, err
	}
	if err := p.indexes.prepare(ctx, p.env.Args, caller, db); err != nil {
		return nil, err
	}
	return db, nil
}

func (p *mongoProvider) close(ctx context.Context) error {
	return p.db.shutdown(ctx, func(db *mongo.Database) error {
		if p.injected != nil {
			return nil
		}
		return db.Client().Disconnect(ctx)
	})
}
