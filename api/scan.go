package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Spiritreader/avior-go/scan"
	"github.com/Spiritreader/avior-go/structs"
	"github.com/gorilla/mux"
	"github.com/kpango/glg"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func getScanJobs(w http.ResponseWriter, r *http.Request) {
	_ = glg.Log("endpoint hit: all scan jobs")
	jobs, err := aviorDb.GetScanJobs()
	if err != nil {
		_ = glg.Errorf("error getting scan jobs, %s", err)
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	if jobs == nil {
		jobs = []structs.ScanJob{}
	}
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	_ = enc.Encode(jobs)
}

func insertScanJob(w http.ResponseWriter, r *http.Request) {
	_ = glg.Log("endpoint hit: insert scan job")
	modifyScanJob(w, r, "insert")
}

func updateScanJob(w http.ResponseWriter, r *http.Request) {
	_ = glg.Log("endpoint hit: update scan job")
	modifyScanJob(w, r, "update")
}

func deleteScanJob(w http.ResponseWriter, r *http.Request) {
	_ = glg.Log("endpoint hit: delete scan job")
	keys := mux.Vars(r)
	delAmnt, err := aviorDb.DeleteScanJob(keys["id"])
	if err != nil {
		if delAmnt == 0 {
			w.WriteHeader(http.StatusNotFound)
		} else {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	w.WriteHeader(http.StatusOK)
}

func getScanRuns(w http.ResponseWriter, r *http.Request) {
	_ = glg.Log("endpoint hit: scan runs")
	var jobID bson.ObjectID
	if raw := r.URL.Query().Get("job"); raw != "" {
		oid, err := bson.ObjectIDFromHex(raw)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode("invalid job id")
			return
		}
		jobID = oid
	}
	limit := int64(50)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			limit = n
		}
	}
	runs, err := aviorDb.GetScanRuns(jobID, limit)
	if err != nil {
		_ = glg.Errorf("error getting scan runs, %s", err)
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	if runs == nil {
		runs = []structs.ScanRun{}
	}
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	_ = enc.Encode(runs)
}

func runScanJob(w http.ResponseWriter, r *http.Request) {
	_ = glg.Log("endpoint hit: run scan job")
	keys := mux.Vars(r)
	oid, err := bson.ObjectIDFromHex(keys["id"])
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode("invalid scan job id")
		return
	}
	if scan.Default == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode("scanner not started")
		return
	}
	run, err := scan.Default.Start(oid, "manual")
	if err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, scan.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, scan.ErrWrongInstance), errors.Is(err, scan.ErrAlreadyRunning):
			status = http.StatusConflict
		case errors.Is(err, scan.ErrNotStarted):
			status = http.StatusServiceUnavailable
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	w.WriteHeader(http.StatusAccepted)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	_ = enc.Encode(run)
}

func modifyScanJob(w http.ResponseWriter, r *http.Request, mode string) {
	reqBody, _ := io.ReadAll(r.Body)
	var job structs.ScanJob
	if err := json.Unmarshal(reqBody, &job); err != nil {
		_ = glg.Errorf("could not unmarshal scan job %+v: %s", string(reqBody), err)
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	if err := validateScanJob(&job); err != nil {
		_ = glg.Warnf("invalid scan job %q: %s", job.Name, err)
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	if err := aviorDb.ModifyScanJob(&job, mode); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(err.Error())
		return
	}
	status := http.StatusOK
	if mode == "insert" {
		status = http.StatusCreated
	}
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", " ")
	_ = enc.Encode(job)
}

func validateScanJob(job *structs.ScanJob) error {
	job.Name = strings.TrimSpace(job.Name)
	job.Path = strings.TrimSpace(job.Path)
	if job.Name == "" {
		return errors.New("name is required")
	}
	if job.Path == "" {
		return errors.New("path is required")
	}
	if job.ExecutingClientID.IsZero() {
		return errors.New("executing instance is required")
	}
	if len(job.TargetClientIDs) == 0 {
		return errors.New("at least one target client is required")
	}
	job.Cron = strings.TrimSpace(job.Cron)
	if job.Cron != "" {
		if err := scan.ValidateCron(job.Cron); err != nil {
			return err
		}
	}
	if len(job.Filetypes) == 0 {
		job.Filetypes = []string{"ts", "mpg", "mkv"}
	}
	for i, ft := range job.Filetypes {
		job.Filetypes[i] = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ft), ".")))
	}
	if job.IgnoredFiletypes == nil {
		job.IgnoredFiletypes = []string{"INFO.log"}
	}
	clients, err := aviorDb.GetClients()
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(clients))
	for _, c := range clients {
		known[c.ID.Hex()] = true
	}
	if !known[job.ExecutingClientID.Hex()] {
		return errors.New("executing instance does not exist")
	}
	seen := make(map[string]bool)
	targets := job.TargetClientIDs[:0]
	for _, id := range job.TargetClientIDs {
		if !known[id.Hex()] {
			return errors.New("target client " + id.Hex() + " does not exist")
		}
		if !seen[id.Hex()] {
			seen[id.Hex()] = true
			targets = append(targets, id)
		}
	}
	job.TargetClientIDs = targets
	if job.MinAgeDays < 0 {
		job.MinAgeDays = 0
	}
	return nil
}
