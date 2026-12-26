package db

import (
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestRunningScanRunsFilterLimitsRecoveryToOwnedJobs(t *testing.T) {
	ids := []bson.ObjectID{bson.NewObjectID(), bson.NewObjectID()}
	got := runningScanRunsFilter(ids)
	want := bson.M{
		"ScanJobID": bson.M{"$in": ids},
		"Status":    "running",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runningScanRunsFilter = %#v, want %#v", got, want)
	}
}
