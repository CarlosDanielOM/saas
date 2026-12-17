package main

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	gameRouletteDueAtIndexName       = "dueAt_1"
	gameRouletteActionDueAtIndexName = "actionDueAt_1"
	// A non-_id key with a unique field ensures the seed actually creates the
	// named index with a key spec that conflicts with the worker's index.
	gameRouletteConflictField = "fixtureIndexConflict"
)

// gameRouletteConflictIndexModel builds a real conflicting index: it uses the
// exact name the worker requests for startup reconciliation, but a different
// key. Seeding on {_id: 1} is not reliable evidence because MongoDB treats the
// automatic _id index specially.
func gameRouletteConflictIndexModel(name string) mongo.IndexModel {
	return mongo.IndexModel{
		Keys:    bson.D{{Key: gameRouletteConflictField, Value: 1}},
		Options: options.Index().SetName(name),
	}
}

func gameRouletteSeedConflictingIndex(g *gameCase, name string) {
	g.dropCollection("roulette_channels")
	if _, err := g.s.DB.Collection("roulette_channels").Indexes().CreateOne(g.ctx, gameRouletteConflictIndexModel(name)); err != nil {
		g.fail("seed conflicting %s index: %v", name, err)
	}
}
