// Build within a disposable copy of the dimacron module, with its locked driver.
package main

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/indexes"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func check(err error) {
	if err != nil {
		panic("synthetic Go client check failed")
	}
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	raw, err := os.ReadFile("users.json")
	check(err)
	var users map[string]string
	check(json.Unmarshal(raw, &users))
	uri := "mongodb://app:" + users["app"] + "@localhost:27018/domdimabot?authSource=admin&replicaSet=rs0&tls=true&tlsCAFile=/app/ca.pem"
	database := "domdimabot"
	if lab := users["scratch"]; lab != "" {
		if !regexp.MustCompile("^saas_lab_[0-9a-f]{24}$").MatchString(lab) {
			panic("expected scratch database")
		}
		database = lab
		uri = "mongodb://" + lab + "_app:" + users["app"] + "@10.10.0.21:27017/" + lab + "?authSource=admin&replicaSet=rs0"
	} else {
		wrong, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.2:27018/?tls=true&tlsCAFile=/app/ca.pem").SetServerSelectionTimeout(time.Second))
		check(err)
		if err := wrong.Ping(ctx, nil); err == nil || !strings.Contains(err.Error(), "certificate") {
			panic("expected TLS identity refusal")
		}
		check(wrong.Disconnect(ctx))
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	check(err)
	defer client.Disconnect(ctx)
	check(client.Ping(ctx, nil))
	db := client.Database(database)
	schemas := indexes.ForCaller("ActivityLog")
	schemas = append(schemas, indexes.ForWorker([]string{"--worker=domain-events", "--consumer=stream-timeline-v1"}, "")...)
	for _, worker := range []string{"stream-activity", "dashboard-activity", "raid-analytics", "follow-defense", "follow-defense-baseline", "temporary-roles", "semantic-moderation", "ai-usage-receipts", "tts-usage", "credit-gifts", "goals", "timer", "duel", "widgets", "roulette-actions"} {
		schemas = append(schemas, indexes.ForWorker([]string{"--worker=" + worker}, "")...)
	}
	for _, schema := range schemas {
		check(schema.Ensure(ctx, db))
	}
}
