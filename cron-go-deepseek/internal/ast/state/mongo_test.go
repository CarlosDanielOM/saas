package state

import (
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func entryValue(t *testing.T, d bson.D, key string) any {
	t.Helper()
	for _, elem := range d {
		if elem.Key == key {
			return elem.Value
		}
	}
	t.Fatalf("missing key %q in %#v", key, d)
	return nil
}

func entryDoc(t *testing.T, d bson.D, key string) bson.D {
	t.Helper()
	value, ok := entryValue(t, d, key).(bson.D)
	if !ok {
		t.Fatalf("key %q is %T, want bson.D", key, value)
	}
	return value
}

func TestMongoFiltersAndCollection(t *testing.T) {
	if variablesCollection != "astvariables" {
		t.Fatalf("collection = %q, want astvariables", variablesCollection)
	}
	got := globalFilter("ch", "101")
	want := bson.D{
		{Key: "channelID", Value: "ch"},
		{Key: "scopeType", Value: "global"},
		{Key: "scopeName", Value: "global"},
		{Key: "userId", Value: "101"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("globalFilter = %#v", got)
	}

	legacy := legacyLoadFilter("ch", "101", "score")
	if len(legacy) != 5 {
		t.Fatalf("legacyLoadFilter entries = %d", len(legacy))
	}
	if got := entryDoc(t, legacy, "scopeType")[0]; got.Key != "$ne" || got.Value != "global" {
		t.Fatalf("legacy scopeType = %+v", got)
	}
	if got := entryDoc(t, legacy, "scopeName")[0]; got.Key != "$exists" || got.Value != true {
		t.Fatalf("legacy scopeName = %+v", got)
	}
	if got := entryDoc(t, legacy, "variables.score")[0]; got.Key != "$exists" || got.Value != true {
		t.Fatalf("legacy variable field = %+v", got)
	}

	exists := legacyFieldExistsFilter("ch", "101", "score")
	if len(exists) != 4 {
		t.Fatalf("legacyFieldExistsFilter entries = %d", len(exists))
	}
	if entryValue(t, exists, "variables.score") == nil {
		t.Fatal("legacyFieldExistsFilter missing variable field")
	}
	for _, elem := range exists {
		if elem.Key == "scopeName" {
			t.Fatal("legacyFieldExistsFilter must not filter scopeName")
		}
	}

	quotaLegacy := quotaLegacyDocumentFilter("ch")
	if value := entryValue(t, quotaLegacy, "userId"); value != "" {
		t.Fatalf("quota legacy userId = %#v", value)
	}
	if got := entryDoc(t, quotaLegacy, "scopeType")[0]; got.Key != "$ne" || got.Value != "global" {
		t.Fatalf("quota legacy scopeType = %+v", got)
	}
	if got := entryDoc(t, quotaLegacy, "scopeName")[0]; got.Key != "$exists" || got.Value != true {
		t.Fatalf("quota legacy scopeName = %+v", got)
	}

	hint := quotaLegacyHint()
	wantHint := bson.D{
		{Key: "channelID", Value: 1},
		{Key: "scopeType", Value: 1},
		{Key: "scopeName", Value: 1},
		{Key: "userId", Value: 1},
	}
	if !reflect.DeepEqual(hint, wantHint) {
		t.Fatalf("quotaLegacyHint = %#v", hint)
	}
}

func TestMongoVariableUpdateAndUnset(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	update := variableUpdate("canal-ñ", "101", "puntuación😀", "ñandú 😀", now)
	set := entryDoc(t, update, "$set")
	if value := entryValue(t, set, "variables.puntuación😀"); value != "ñandú 😀" {
		t.Fatalf("$set variable = %#v", value)
	}
	if value := entryValue(t, set, "updatedAt"); value != now {
		t.Fatalf("$set updatedAt = %#v", value)
	}
	insert := entryDoc(t, update, "$setOnInsert")
	wantInsert := bson.D{
		{Key: "channelID", Value: "canal-ñ"},
		{Key: "scopeType", Value: "global"},
		{Key: "scopeName", Value: "global"},
		{Key: "userId", Value: "101"},
		{Key: "userLogin", Value: "id:101"},
		{Key: "createdAt", Value: now},
	}
	if !reflect.DeepEqual(insert, wantInsert) {
		t.Fatalf("$setOnInsert = %#v", insert)
	}
	if _, err := bson.Marshal(update); err != nil {
		t.Fatalf("variableUpdate marshal error = %v", err)
	}

	channelUpdate := variableUpdate("ch", "", "score", "", now)
	channelInsert := entryDoc(t, channelUpdate, "$setOnInsert")
	if marker := entryValue(t, channelInsert, "userLogin"); marker != "" {
		t.Fatalf("channel userLogin marker = %#v", marker)
	}
	if marker := userLoginMarker("42"); marker != "id:42" {
		t.Fatalf("userLoginMarker = %q", marker)
	}
	if field := variableField("score"); field != "variables.score" {
		t.Fatalf("variableField = %q", field)
	}

	unset := variableUnsetUpdate("score", now)
	unsetDoc := entryDoc(t, unset, "$unset")
	if value := entryValue(t, unsetDoc, "variables.score"); value != 1 {
		t.Fatalf("$unset variable = %#v", value)
	}
	unsetSet := entryDoc(t, unset, "$set")
	if value := entryValue(t, unsetSet, "updatedAt"); value != now {
		t.Fatalf("unset updatedAt = %#v", value)
	}
	if _, err := bson.Marshal(unset); err != nil {
		t.Fatalf("variableUnsetUpdate marshal error = %v", err)
	}
}

func TestQuotaPipelines(t *testing.T) {
	pipeline := quotaCandidatePipeline("ch", false, "score")
	if len(pipeline) != 4 {
		t.Fatalf("candidate stages = %d", len(pipeline))
	}
	match := entryDoc(t, pipeline[0], "$match")
	if got := entryValue(t, match, "channelID"); got != "ch" {
		t.Fatalf("candidate channelID = %#v", got)
	}
	if got := entryValue(t, match, "userId"); got != "" {
		t.Fatalf("channel candidate userId = %#v", got)
	}
	or := entryValue(t, match, "$or").(bson.A)
	if len(or) != 2 {
		t.Fatalf("candidate $or branches = %d", len(or))
	}
	project := entryDoc(t, pipeline[1], "$project")
	global := entryDoc(t, project, "global")
	if value := entryValue(t, global, "$eq"); !reflect.DeepEqual(value, bson.A{"$scopeType", "global"}) {
		t.Fatalf("global $eq = %#v", value)
	}
	entries := entryDoc(t, project, "entries")
	if value := entryValue(t, entries, "$objectToArray"); value != "$variables" {
		t.Fatalf("entries projection = %#v", entries)
	}
	if value := entryValue(t, pipeline[2], "$unwind"); value != "$entries" {
		t.Fatalf("unwind = %#v", value)
	}
	entryMatch := entryDoc(t, pipeline[3], "$match")
	entryName := entryDoc(t, entryMatch, "entries.k")
	if value := entryValue(t, entryName, "$ne"); value != "score" {
		t.Fatalf("entry name match = %#v", value)
	}

	viewerPipeline := quotaCandidatePipeline("ch", true, "score")
	viewerMatch := entryDoc(t, viewerPipeline[0], "$match")
	viewerUser, ok := entryValue(t, viewerMatch, "userId").(bson.D)
	if !ok {
		t.Fatal("viewer userId is not a bson.D")
	}
	if value := entryValue(t, viewerUser, "$gt"); value != "" {
		t.Fatalf("viewer $gt = %#v", value)
	}
	if value := entryValue(t, viewerUser, "$not"); !reflect.DeepEqual(value, bson.Regex{Pattern: "^login:"}) {
		t.Fatalf("viewer $not = %#v", value)
	}

	channelFull := quotaFullPipeline("ch", false, "score")
	if len(channelFull) != 8 {
		t.Fatalf("full channel stages = %d", len(channelFull))
	}
	if value := entryValue(t, channelFull[7], "$limit"); value != int64(3) {
		t.Fatalf("channel limit = %#v", value)
	}
	viewerFull := quotaFullPipeline("ch", true, "score")
	if value := entryValue(t, viewerFull[7], "$limit"); value != int64(1) {
		t.Fatalf("viewer limit = %#v", value)
	}
	group := entryDoc(t, channelFull[4], "$group")
	groupID := entryDoc(t, group, "_id")
	if value := entryValue(t, groupID, "user"); value != "$userId" {
		t.Fatalf("group user = %#v", value)
	}
	if value := entryValue(t, groupID, "name"); value != "$entries.k" {
		t.Fatalf("group name = %#v", value)
	}
	top := entryDoc(t, entryDoc(t, group, "value"), "$top")
	if value := entryValue(t, top, "output"); value != "$entries.v" {
		t.Fatalf("top output = %#v", value)
	}
	sortBy := entryDoc(t, top, "sortBy")
	wantSort := bson.D{
		{Key: "global", Value: -1},
		{Key: "updatedAt", Value: -1},
		{Key: "_id", Value: -1},
	}
	if !reflect.DeepEqual(sortBy, wantSort) {
		t.Fatalf("top sortBy = %#v", sortBy)
	}
	valueMatch := entryDoc(t, channelFull[5], "$match")
	valueNe := entryDoc(t, valueMatch, "value")
	if value := entryValue(t, valueNe, "$ne"); value != "" {
		t.Fatalf("tombstone filter = %#v", value)
	}
	if value := entryValue(t, channelFull[6], "$group"); !reflect.DeepEqual(value, bson.D{{Key: "_id", Value: "$_id.name"}}) {
		t.Fatalf("final group = %#v", value)
	}
	if _, err := bson.Marshal(bson.M{"pipeline": channelFull}); err != nil {
		t.Fatalf("pipeline marshal error = %v", err)
	}
}

func TestVariableNamesFromMap(t *testing.T) {
	got := variableNamesFromMap(bson.M{
		"b":     "2",
		"a":     "1",
		"tomb":  "",
		"ñ😀":    "ñandú",
		"empty": "",
	})
	want := []string{"a", "b", "ñ😀"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("variableNamesFromMap = %#v, want %#v", got, want)
	}
	empty := variableNamesFromMap(bson.M{"tomb": ""})
	if len(empty) != 0 {
		t.Fatalf("variableNamesFromMap(tombstone) = %#v", empty)
	}
}
