package functions

import (
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Only pre-queue "accepted" requests can need admission on redelivery.
// Fresh requests leave the active slot and cooldown entirely to the API.
func petResolveLegacy(store petStore, id bson.ObjectID, channel string, row bson.M) error {
	owner := id.Hex()
	cfg, err := petConfiguration(store, id, channel)
	if err != nil {
		return err
	}
	runtime, err := store.runtime(owner, channel)
	if err != nil {
		return err
	}
	now := store.now()
	request := row["_id"]
	generation := row["generation"]
	guard := bson.M{"_id": request, "status": "accepted", "admitted": false}
	linked := bson.M{"_id": owner, "activeRequestId": request, "generation": generation}
	reject := func(code string) error {
		status := "expired"
		if code == "busy" {
			status = "failed"
		}
		rejected, err := store.change(petRequests, guard, petReject(status, code), true)
		if err != nil {
			return err
		}
		if rejected != nil {
			_, err = store.change(petRuntimes, linked, bson.M{"$set": bson.M{"activeRequestId": nil}, "$unset": bson.M{"admissionClaimId": 1}}, false)
			if err != nil {
				return err
			}
			store.notify(owner)
			return petOutcome(rejected)
		}
		current, err := store.one(petRequests, bson.M{"_id": request})
		if err != nil {
			return err
		}
		return petResolved(current)
	}
	if cfg.unavailable != "" || doc.Int(cfg.revision) != doc.Int(row, "settingsRevision") || doc.Int(runtime, "generation") != doc.Int(row, "generation") || !doc.Time(runtime, "lease.expiresAt").After(now) {
		return reject("admission_expired")
	}
	claimID, lease := doc.NewUUID(), doc.String(runtime, "lease.leaseId")
	filter := bson.M{"_id": owner, "activeRequestId": nil, "generation": generation,
		"ttsReservation.expiresAt": bson.M{"$not": bson.M{"$gt": now}},
		"lease.leaseId":            lease, "lease.expiresAt": bson.M{"$gt": now},
		"$or": bson.A{bson.M{"lastAcceptedAt": nil}, bson.M{"lastAcceptedAt": bson.M{"$lte": now.Add(-cfg.cooldown)}}}}
	before, err := store.change(petRuntimes, filter, bson.M{"$set": bson.M{"activeRequestId": request, "lastAcceptedAt": now, "admissionClaimId": claimID}}, false)
	if err != nil {
		return err
	}
	if before == nil {
		active, err := store.one(petRuntimes, linked, "_id")
		if err != nil {
			return err
		}
		if active == nil {
			return reject("busy")
		}
	}
	admitted, err := store.change(petRequests, guard, bson.M{"$set": bson.M{"admitted": true}}, true)
	if err != nil {
		return err
	}
	current := admitted
	if admitted == nil {
		current, err = store.one(petRequests, bson.M{"_id": request})
		if err != nil {
			return err
		}
	}
	wake := admitted != nil
	if before != nil {
		// Restore only this resolver's claim and the atomic cooldown preimage.
		// A benign lease renewal must not stop cleanup, a replacement must.
		claim := bson.M{"_id": owner, "activeRequestId": request, "generation": generation, "admissionClaimId": claimID, "lease.leaseId": lease}
		update := bson.M{"$unset": bson.M{"admissionClaimId": 1}}
		terminal := current == nil
		switch doc.String(current, "status") {
		case "completed", "cancelled", "failed", "expired":
			terminal = true
		}
		if admitted == nil && terminal {
			claim["lastAcceptedAt"] = now
			update["$set"] = bson.M{"activeRequestId": nil, "lastAcceptedAt": before["lastAcceptedAt"]}
			wake = true
		}
		if wake || doc.Bool(current, "admitted") {
			if _, err = store.change(petRuntimes, claim, update, false); err != nil {
				return err
			}
		}
	}
	if wake {
		store.notify(owner)
	}
	return petResolved(current)
}

func petResolved(row bson.M) error {
	if row != nil && (doc.Bool(row, "admitted") || doc.String(row, "status") != "accepted") {
		return petOutcome(row)
	}
	return petError("admission_expired")
}
