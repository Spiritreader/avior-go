package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/db"
	"github.com/Spiritreader/avior-go/media"
	"github.com/Spiritreader/avior-go/structs"
	"github.com/kpango/glg"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var (
	ErrNotFound       = errors.New("scan job not found")
	ErrWrongInstance  = errors.New("scan job is bound to another instance")
	ErrAlreadyRunning = errors.New("scan job already running")
	ErrNotStarted     = errors.New("scanner service not started")
)

// Service runs scan job definitions on this instance. One instance is the
// fixed executing instance of a definition; a per-definition mutex excludes
// parallel runs of the same definition (cron vs. manual vs. repeated clicks).
type Service struct {
	ds   *db.DataStore
	own  *structs.Client
	mu   sync.Mutex
	lock map[string]*sync.Mutex
}

var Default *Service

// Init creates the process-wide scanner service for this instance.
func Init(ds *db.DataStore, own *structs.Client) {
	Default = &Service{ds: ds, own: own, lock: make(map[string]*sync.Mutex)}
}

func (s *Service) lockFor(id string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.lock[id]
	if !ok {
		m = &sync.Mutex{}
		s.lock[id] = m
	}
	return m
}

// Start begins a run of one definition in the background. The per-definition
// lock is held for the whole run; a second start is rejected. The returned run
// is the persisted record (status running) of this attempt.
func (s *Service) Start(defID bson.ObjectID, trigger string) (*structs.ScanRun, error) {
	if s == nil || s.ds == nil || s.own == nil {
		return nil, ErrNotStarted
	}
	def, err := s.ds.GetScanJob(defID)
	if err != nil {
		return nil, err
	}
	if def == nil {
		return nil, ErrNotFound
	}
	if def.ExecutingClientID != s.own.ID {
		return nil, fmt.Errorf("%w: executing instance is %s", ErrWrongInstance, def.ExecutingClientID.Hex())
	}
	lock := s.lockFor(defID.Hex())
	if !lock.TryLock() {
		return nil, ErrAlreadyRunning
	}
	run := &structs.ScanRun{
		ScanJobID:   defID,
		ScanJobName: def.Name,
		Trigger:     trigger,
		StartedAt:   time.Now(),
		Status:      "running",
	}
	if err := s.ds.InsertScanRun(run); err != nil {
		lock.Unlock()
		return nil, err
	}
	go func() {
		defer lock.Unlock()
		s.execute(run, def)
	}()
	return run, nil
}

func (s *Service) finish(run *structs.ScanRun, status string, errText string) {
	now := time.Now()
	run.FinishedAt = &now
	run.Status = status
	run.Error = errText
	_ = s.ds.FinishScanRun(run)
}

// execute performs one scan: traverse (top level only, like avior-dis), apply
// the skip rules, distribute new jobs to the eligible target clients.
func (s *Service) execute(run *structs.ScanRun, def *structs.ScanJob) {
	if run.Distribution == nil {
		run.Distribution = make(map[string]int)
	}
	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		_ = glg.Errorf("scan job %s: %s", def.Name, msg)
		s.finish(run, "error", msg)
	}

	clients, err := s.ds.GetClients()
	if err != nil {
		fail("could not load clients: %s", err)
		return
	}
	targets := eligibleTargets(clients, def)
	if len(targets) == 0 {
		fail("no eligible target clients")
		return
	}
	counts, err := s.ds.MachineJobCounts()
	if err != nil {
		fail("could not load job counts: %s", err)
		return
	}

	entries, err := os.ReadDir(def.Path)
	if err != nil {
		fail("could not scan directory %s: %s", def.Path, err)
		return
	}
	filetypes := normalizedSet(def.Filetypes, "ts", "mpg", "mkv")

	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(entry.Name())), ".")
		if !filetypes[ext] {
			continue
		}
		run.Found++
		path := filepath.Join(def.Path, entry.Name())

		siblings := existingIgnored(path, def.IgnoredFiletypes)
		if len(siblings) > 0 && !def.DeleteIgnored {
			run.SkippedIgnored++
			continue
		}

		if def.MinAgeDays > 0 {
			info, err := entry.Info()
			if err != nil {
				continue
			}
			ageDays := int(time.Since(info.ModTime()) / (24 * time.Hour))
			if ageDays < def.MinAgeDays {
				run.SkippedTooNew++
				continue
			}
		}

		exists, err := s.ds.JobExists(path)
		if err != nil {
			_ = glg.Warnf("scan job %s: could not check job for %s: %s", def.Name, path, err)
			continue
		}
		if exists {
			run.SkippedExists++
			continue
		}

		client := pickClient(targets, counts)
		if client == nil {
			fail("no eligible target client left for %s", path)
			return
		}

		// The definition asks for the blocking sidecars (typically
		// *.INFO.log from a previous avior-go run) to be removed immediately
		// before the job is inserted. If any removal fails, leave the source
		// unqueued so the remaining sidecar cannot block a later retry.
		deleted, deleteErr := deleteIgnoredFiles(siblings)
		run.DeletedIgnored += deleted
		if deleted > 0 {
			_ = glg.Infof("scan job %s: deleted %d ignored sidecar(s) for %s", def.Name, deleted, path)
		}
		if deleteErr != nil {
			_ = glg.Warnf("scan job %s: could not delete ignored sidecars for %s: %s", def.Name, path, deleteErr)
			continue
		}

		name, subtitle := fileTitles(path)
		job := structs.Job{Path: path, Name: name, Subtitle: subtitle}
		if err := s.ds.ModifyJob(&job, client.ID, consts.INSERT); err != nil {
			_ = glg.Warnf("scan job %s: could not insert job for %s: %s", def.Name, path, err)
			continue
		}
		counts[client.ID.Hex()]++
		run.Distribution[client.Name]++
		run.Inserted++
	}
	_ = glg.Infof("scan job %s finished: found=%d ignored=%d deletedIgnored=%d tooNew=%d exists=%d inserted=%d",
		def.Name, run.Found, run.SkippedIgnored, run.DeletedIgnored, run.SkippedTooNew, run.SkippedExists, run.Inserted)
	s.finish(run, "ok", "")
}

type target struct {
	client structs.Client
	count  int
}

// eligibleTargets returns the positive selection of a definition, restricted
// to clients that may receive jobs (online or IgnoreOnline), grouped by
// priority (lowest first), tie-broken by name for determinism.
func eligibleTargets(clients []structs.Client, def *structs.ScanJob) []target {
	selected := make(map[string]bool, len(def.TargetClientIDs))
	for _, id := range def.TargetClientIDs {
		selected[id.Hex()] = true
	}
	out := make([]target, 0, len(def.TargetClientIDs))
	for _, c := range clients {
		if !selected[c.ID.Hex()] {
			continue
		}
		out = append(out, target{client: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].client.Priority != out[j].client.Priority {
			return out[i].client.Priority < out[j].client.Priority
		}
		return out[i].client.Name < out[j].client.Name
	})
	return out
}

// pickClient chooses the least loaded eligible client of the best priority
// group that still has capacity (avior-dis semantics). Returns nil when no
// target is eligible.
func pickClient(targets []target, counts map[string]int) *structs.Client {
	ordered := append([]target(nil), targets...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].client.Priority != ordered[j].client.Priority {
			return ordered[i].client.Priority < ordered[j].client.Priority
		}
		return ordered[i].client.Name < ordered[j].client.Name
	})
	targets = ordered
	// first priority group with an eligible client wins
	for i := 0; i < len(targets); {
		groupEnd := i
		for groupEnd < len(targets) && targets[groupEnd].client.Priority == targets[i].client.Priority {
			groupEnd++
		}
		var best *structs.Client
		bestCount := 0
		for j := i; j < groupEnd; j++ {
			c := targets[j].client
			if !c.Online && !c.IgnoreOnline {
				continue
			}
			count := counts[c.ID.Hex()]
			if best != nil && count >= bestCount {
				continue
			}
			if int32(count) >= c.MaximumJobs {
				continue
			}
			best = &targets[j].client
			bestCount = count
		}
		if best != nil {
			return best
		}
		i = groupEnd
	}
	return nil
}

// existingIgnored returns the present sidecar files of a recording for the
// configured ignored suffixes (e.g. path + ".INFO.log"). Directories never
// count, so the delete path can never remove one.
func existingIgnored(path string, suffixes []string) []string {
	var found []string
	for _, suffix := range suffixes {
		sibling := path + "." + suffix
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			found = append(found, sibling)
		}
	}
	return found
}

// deleteIgnoredFiles removes ignored sidecars in order and stops at the first
// failure. The caller must not queue the media file unless all were removed.
func deleteIgnoredFiles(paths []string) (int, error) {
	deleted := 0
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			return deleted, fmt.Errorf("%s: %w", path, err)
		}
		deleted++
	}
	return deleted, nil
}

func normalizedSet(values []string, fallback ...string) map[string]bool {
	if len(values) == 0 {
		values = fallback
	}
	out := make(map[string]bool, len(values))
	for _, v := range values {
		v = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), ".")))
		if v != "" {
			out[v] = true
		}
	}
	return out
}

// fileTitles uses the shared metadata extractor for current .txt and legacy .log
// sidecars. When no usable metadata exists, it keeps the filename fallback.
func fileTitles(mediaPath string) (string, string) {
	stem := strings.TrimSuffix(mediaPath, filepath.Ext(mediaPath))
	_, txtErr := os.Stat(stem + ".txt")
	_, logErr := os.Stat(stem + ".log")
	if txtErr == nil || logErr == nil {
		metadata, err := media.MetadataFromLibrary(mediaPath)
		if err != nil {
			_ = glg.Warnf("could not extract scan job titles for %s: %s", mediaPath, err)
		} else {
			return fileTitlesFromMetadata(mediaPath, metadata)
		}
	}
	return fileTitlesFromMetadata(mediaPath, media.LibraryMetadata{})
}

func fileTitlesFromMetadata(mediaPath string, metadata media.LibraryMetadata) (string, string) {
	name := strings.TrimSpace(metadata.Title)
	subtitle := strings.TrimSpace(metadata.Info)
	if name != "" || subtitle != "" {
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(mediaPath), filepath.Ext(mediaPath))
		}
		return name, subtitle
	}
	base := strings.TrimSuffix(filepath.Base(mediaPath), filepath.Ext(mediaPath))
	if i := strings.Index(base, " - "); i >= 0 {
		return base[:i], base[i+3:]
	}
	return base, ""
}

// StartScheduler evaluates cron definitions bound to this instance. It blocks
// until ctx is done.
func (s *Service) StartScheduler(ctx context.Context) {
	if s == nil {
		return
	}
	if err := s.ds.AbortStaleScanRuns(s.own.ID); err != nil {
		_ = glg.Warnf("could not abort stale scan runs on startup: %s", err)
	}
	invalid := make(map[string]bool)
	lastFired := make(map[string]string)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		defs, err := s.ds.GetScanJobs()
		if err != nil {
			continue
		}
		now := time.Now()
		for i := range defs {
			def := &defs[i]
			if !def.Enabled || def.Cron == "" || def.ExecutingClientID != s.own.ID {
				continue
			}
			schedule, err := ParseCron(def.Cron)
			if err != nil {
				if !invalid[def.Cron] {
					invalid[def.Cron] = true
					_ = glg.Warnf("scan job %s: invalid cron %q: %s", def.Name, def.Cron, err)
				}
				continue
			}
			if !schedule.Matches(now) {
				continue
			}
			key := def.ID.Hex()
			minuteKey := now.Format("2006-01-02 15:04")
			if lastFired[key] == minuteKey {
				continue
			}
			lastFired[key] = minuteKey
			if _, err := s.Start(def.ID, "cron"); err != nil {
				if errors.Is(err, ErrAlreadyRunning) {
					_ = glg.Infof("scan job %s: cron fired but a run is already in progress, skipping", def.Name)
				} else {
					_ = glg.Warnf("scan job %s: cron start failed: %s", def.Name, err)
				}
			}
		}
	}
}
