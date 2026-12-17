package queue

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type indexSpec struct {
	Keys   bson.D
	Unique bool
	Sparse bool
}

// collectionIndexSpecs mirrors the Mongoose schema indexes. There is no TTL:
// accepted automatic jobs and ambiguous outcomes are permanent evidence.
var collectionIndexSpecs = []indexSpec{
	{Keys: bson.D{{Key: "jobID", Value: 1}}, Unique: true},
	{Keys: bson.D{{Key: "automaticKey", Value: 1}}, Unique: true, Sparse: true},
	{Keys: bson.D{{Key: "activeKey", Value: 1}}, Unique: true, Sparse: true},
	{Keys: bson.D{{Key: "queueKey", Value: 1}, {Key: "status", Value: 1}, {Key: "nextPublishAt", Value: 1}, {Key: "_id", Value: 1}}},
	{Keys: bson.D{{Key: "queueKey", Value: 1}, {Key: "status", Value: 1}, {Key: "leaseUntil", Value: 1}, {Key: "_id", Value: 1}}},
}

func schemaIndexModels() []mongo.IndexModel {
	models := make([]mongo.IndexModel, len(collectionIndexSpecs))
	for i, spec := range collectionIndexSpecs {
		builder := options.Index()
		if spec.Unique {
			builder.SetUnique(true)
		}
		if spec.Sparse {
			builder.SetSparse(true)
		}
		models[i] = mongo.IndexModel{Keys: spec.Keys, Options: builder}
	}
	return models
}
