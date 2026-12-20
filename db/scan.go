package db

import (
	"context"
	"fmt"
	"time"

	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/structs"
	"github.com/kpango/glg"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const scanJobsCollection = "scan_jobs"
const scanRunsCollection = "scan_runs"

// GetScanJobs returns all scan job definitions, sorted by name.
func (ds *DataStore) GetScanJobs() ([]structs.ScanJob, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	opts := options.Find().SetSort(bson.D{{Key: "Name", Value: 1}})
	cursor, err := ds.Db().Collection(scanJobsCollection).Find(ctx, bson.D{}, opts)
	if err != nil {
		_ = glg.Errorf("could not retrieve scan jobs: %s", err)
		return nil, err
	}
	defer cursor.Close(ctx)
	var jobs []structs.ScanJob
	if err := cursor.All(ctx, &jobs); err != nil {
		_ = glg.Errorf("could not read scan jobs: %s", err)
		return nil, err
	}
	return jobs, nil
}

// GetScanJob returns one scan job definition by id.
func (ds *DataStore) GetScanJob(id bson.ObjectID) (*structs.ScanJob, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var job structs.ScanJob
	err := ds.Db().Collection(scanJobsCollection).FindOne(ctx, bson.M{"_id": id}).Decode(&job)
	if err == mongo.ErrNoDocuments {
		return nil, nil
	}
	if err != nil {
		_ = glg.Errorf("could not retrieve scan job %s: %s", id.Hex(), err)
		return nil, err
	}
	return &job, nil
}

// ModifyScanJob inserts or replaces one scan job definition.
func (ds *DataStore) ModifyScanJob(job *structs.ScanJob, mode string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	coll := ds.Db().Collection(scanJobsCollection)
	var err error
	switch mode {
	case consts.INSERT:
		job.ID = bson.NewObjectID()
		_, err = coll.InsertOne(ctx, job)
	case consts.UPDATE:
		_, err = coll.ReplaceOne(ctx, bson.M{"_id": job.ID}, job)
	default:
		err = fmt.Errorf("unknown mode %s", mode)
	}
	if err != nil {
		_ = glg.Errorf("could not %s scan job %s: %s", mode, job.Name, err)
		return err
	}
	_ = glg.Infof("%sd scan job %s", mode, job.Name)
	return nil
}

// DeleteScanJob removes one scan job definition (runs are kept as history).
func (ds *DataStore) DeleteScanJob(id string) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	oid, err := bson.ObjectIDFromHex(id)
	if err != nil {
		return 0, err
	}
	res, err := ds.Db().Collection(scanJobsCollection).DeleteOne(ctx, bson.M{"_id": oid})
	if err != nil {
		_ = glg.Errorf("could not delete scan job %s: %s", id, err)
		return 0, err
	}
	if res.DeletedCount == 0 {
		_ = glg.Warnf("scan job %s to be deleted not found", id)
		return 0, fmt.Errorf("scan job %s to be deleted not found", id)
	}
	_ = glg.Infof("deleted scan job %s", id)
	return res.DeletedCount, nil
}

// InsertScanRun persists a new run record and returns it with its id set.
func (ds *DataStore) InsertScanRun(run *structs.ScanRun) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	run.ID = bson.NewObjectID()
	_, err := ds.Db().Collection(scanRunsCollection).InsertOne(ctx, run)
	if err != nil {
		_ = glg.Errorf("could not insert scan run for %s: %s", run.ScanJobName, err)
	}
	return err
}

// FinishScanRun replaces a run record, typically with its final outcome.
func (ds *DataStore) FinishScanRun(run *structs.ScanRun) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := ds.Db().Collection(scanRunsCollection).ReplaceOne(ctx, bson.M{"_id": run.ID}, run)
	if err != nil {
		_ = glg.Errorf("could not finish scan run %s: %s", run.ID.Hex(), err)
	}
	return err
}

// AbortStaleScanRuns marks unfinished runs owned by this instance as errors.
func (ds *DataStore) AbortStaleScanRuns(own bson.ObjectID) error {
	jobs, err := ds.GetScanJobs()
	if err != nil {
		return err
	}
	jobIDs := make([]bson.ObjectID, 0, len(jobs))
	for _, job := range jobs {
		if job.ExecutingClientID == own {
			jobIDs = append(jobIDs, job.ID)
		}
	}
	if len(jobIDs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	update := bson.M{"$set": bson.M{
		"FinishedAt": time.Now(),
		"Status":     "error",
		"Error":      "aborted: instance restarted",
	}}
	result, err := ds.Db().Collection(scanRunsCollection).UpdateMany(ctx, runningScanRunsFilter(jobIDs), update)
	if err != nil {
		_ = glg.Errorf("could not abort stale scan runs: %s", err)
		return err
	}
	if result.ModifiedCount > 0 {
		_ = glg.Warnf("aborted %d stale scan run(s) for instance %s", result.ModifiedCount, own.Hex())
	}
	return nil
}

func runningScanRunsFilter(jobIDs []bson.ObjectID) bson.M {
	return bson.M{
		"ScanJobID": bson.M{"$in": jobIDs},
		"Status":    "running",
	}
}

// GetScanRuns returns recent runs, newest first. scanJobID == Nil returns all.
func (ds *DataStore) GetScanRuns(scanJobID bson.ObjectID, limit int64) ([]structs.ScanRun, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	filter := bson.M{}
	if !scanJobID.IsZero() {
		filter = bson.M{"ScanJobID": scanJobID}
	}
	if limit <= 0 {
		limit = 100
	}
	opts := options.Find().SetSort(bson.D{{Key: "StartedAt", Value: -1}}).SetLimit(limit)
	cursor, err := ds.Db().Collection(scanRunsCollection).Find(ctx, filter, opts)
	if err != nil {
		_ = glg.Errorf("could not retrieve scan runs: %s", err)
		return nil, err
	}
	defer cursor.Close(ctx)
	var runs []structs.ScanRun
	if err := cursor.All(ctx, &runs); err != nil {
		_ = glg.Errorf("could not read scan runs: %s", err)
		return nil, err
	}
	return runs, nil
}

// JobExists reports whether a job with this exact path already exists.
func (ds *DataStore) JobExists(path string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	count, err := ds.Db().Collection("jobs").CountDocuments(ctx, bson.M{"Path": path})
	if err != nil {
		_ = glg.Errorf("could not count jobs for path %s: %s", path, err)
		return false, err
	}
	return count > 0, nil
}

// MachineJobCounts returns the current job count per client id (hex).
func (ds *DataStore) MachineJobCounts() (map[string]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pipeline := mongo.Pipeline{
		{{Key: "$group", Value: bson.M{"_id": "$AssignedClient.$id", "count": bson.M{"$sum": 1}}}},
	}
	cursor, err := ds.Db().Collection("jobs").Aggregate(ctx, pipeline)
	if err != nil {
		_ = glg.Errorf("could not aggregate job counts: %s", err)
		return nil, err
	}
	defer cursor.Close(ctx)
	counts := make(map[string]int)
	for cursor.Next(ctx) {
		var row struct {
			ID    bson.ObjectID `bson:"_id"`
			Count int           `bson:"count"`
		}
		if err := cursor.Decode(&row); err != nil {
			_ = glg.Errorf("could not decode job count: %s", err)
			continue
		}
		if !row.ID.IsZero() {
			counts[row.ID.Hex()] = row.Count
		}
	}
	return counts, nil
}
