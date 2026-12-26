package structs

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ScanJob is one persistent avior-dis style directory scan definition. It is
// edited once in the GUI and then started manually or by its cron schedule; the
// per-run parameters are never chosen again.
type ScanJob struct {
	ID                bson.ObjectID   `bson:"_id,omitempty"`
	Name              string          `bson:"Name"`
	Path              string          `bson:"Path"`
	TargetClientIDs   []bson.ObjectID `bson:"TargetClientIDs"`
	ExecutingClientID bson.ObjectID   `bson:"ExecutingClientID"`
	Filetypes         []string        `bson:"Filetypes"`
	IgnoredFiletypes  []string        `bson:"IgnoredFiletypes"`
	MinAgeDays        int             `bson:"MinAgeDays"`
	DeleteIgnored     bool            `bson:"DeleteIgnored"`
	Cron              string          `bson:"Cron,omitempty"`
	Enabled           bool            `bson:"Enabled"`
}

// ScanRun records one execution of a ScanJob for the history view.
type ScanRun struct {
	ID             bson.ObjectID  `bson:"_id,omitempty"`
	ScanJobID      bson.ObjectID  `bson:"ScanJobID"`
	ScanJobName    string         `bson:"ScanJobName"`
	Trigger        string         `bson:"Trigger"` // manual | cron
	StartedAt      time.Time      `bson:"StartedAt"`
	FinishedAt     *time.Time     `bson:"FinishedAt,omitempty"`
	Status         string         `bson:"Status"` // running | ok | error | skipped
	Found          int            `bson:"Found"`
	SkippedIgnored int            `bson:"SkippedIgnored"`
	SkippedTooNew  int            `bson:"SkippedTooNew"`
	SkippedExists  int            `bson:"SkippedExists"`
	DeletedIgnored int            `bson:"DeletedIgnored"`
	Inserted       int            `bson:"Inserted"`
	Distribution   map[string]int `bson:"Distribution,omitempty"`
	Error          string         `bson:"Error,omitempty"`
}
