package scan

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Spiritreader/avior-go/media"
	"github.com/Spiritreader/avior-go/structs"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func mustParse(t *testing.T, expr string) *Schedule {
	t.Helper()
	s, err := ParseCron(expr)
	if err != nil {
		t.Fatalf("ParseCron(%q): %v", expr, err)
	}
	return s
}

func TestCronMatches(t *testing.T) {
	at := func(y int, m time.Month, d, h, min int) time.Time {
		return time.Date(y, m, d, h, min, 0, 0, time.UTC)
	}
	daily := mustParse(t, "0 3 * * *")
	if !daily.Matches(at(2026, 12, 7, 3, 0)) {
		t.Error("0 3 * * * should match 03:00")
	}
	if daily.Matches(at(2026, 12, 7, 3, 1)) {
		t.Error("0 3 * * * should not match 03:01")
	}

	quarter := mustParse(t, "*/15 9-17 * * 1-5")
	// 2026-12-07 is a Monday
	if !quarter.Matches(at(2026, 12, 7, 9, 15)) {
		t.Error("*/15 9-17 * * 1-5 should match Mon 09:15")
	}
	if quarter.Matches(at(2026, 12, 6, 9, 15)) {
		t.Error("should not match Sunday")
	}

	// both dom and dow restricted: either may match (standard cron)
	or := mustParse(t, "0 0 1 * 1")
	if !or.Matches(at(2026, 12, 7, 0, 0)) {
		t.Error("dow match (Monday) should suffice even when dom != 1")
	}
	if !or.Matches(at(2026, 12, 1, 0, 0)) {
		t.Error("dom match (1st) should suffice even when dow != Monday")
	}
	if or.Matches(at(2026, 12, 8, 0, 0)) {
		t.Error("neither dom=1 nor Monday should not match")
	}

	list := mustParse(t, "0 0,12 * * *")
	if !list.Matches(at(2026, 12, 7, 12, 0)) || list.Matches(at(2026, 12, 7, 6, 0)) {
		t.Error("list hours 0,12 misparsed")
	}
}

func TestCronInvalid(t *testing.T) {
	for _, expr := range []string{"", "* * * *", "61 * * * *", "* 24 * * *", "a b c d e", "*/0 * * * *", "5-2 * * * *"} {
		if err := ValidateCron(expr); err == nil {
			t.Errorf("expected error for %q", expr)
		}
	}
}

func client(name string, prio, maxJobs int32, online bool, ignore bool) structs.Client {
	return structs.Client{ID: bson.NewObjectID(), Name: name, Priority: prio, MaximumJobs: maxJobs, Online: online, IgnoreOnline: ignore}
}

func TestPickClientPrefersLowestPriorityGroup(t *testing.T) {
	low := client("low", 2, 10, true, false)
	high := client("high", 1, 10, true, false)
	targets := []target{{client: low}, {client: high}}
	got := pickClient(targets, map[string]int{})
	if got == nil || got.Name != "high" {
		t.Fatalf("pickClient = %v, want high (lowest priority value first)", got)
	}
}

func TestPickClientLeastLoadedWithinGroup(t *testing.T) {
	a := client("a", 1, 10, true, false)
	b := client("b", 1, 10, true, false)
	targets := []target{{client: a}, {client: b}}
	counts := map[string]int{a.ID.Hex(): 5, b.ID.Hex(): 2}
	got := pickClient(targets, counts)
	if got == nil || got.Name != "b" {
		t.Fatalf("pickClient = %v, want b (least loaded)", got)
	}
	// a reaches its cap -> b still eligible
	counts[b.ID.Hex()] = 10
	if got := pickClient(targets, counts); got == nil || got.Name != "a" {
		t.Fatalf("pickClient at cap = %v, want a", got)
	}
	counts[a.ID.Hex()] = 10
	if got := pickClient(targets, counts); got != nil {
		t.Fatalf("pickClient with all at cap = %v, want nil", got)
	}
}

func TestPickClientSkipsOffline(t *testing.T) {
	off := client("off", 1, 10, false, false)
	on := client("on", 1, 10, true, false)
	targets := []target{{client: off}, {client: on}}
	if got := pickClient(targets, map[string]int{}); got == nil || got.Name != "on" {
		t.Fatalf("pickClient = %v, want on", got)
	}
	ign := client("ign", 1, 10, false, true)
	targets = []target{{client: ign}}
	if got := pickClient(targets, map[string]int{}); got == nil || got.Name != "ign" {
		t.Fatalf("IgnoreOnline client should be eligible, got %v", got)
	}
}

func TestFileTitlesFromSharedMetadataAndFallback(t *testing.T) {
	mediaPath := filepath.Join(t.TempDir(), "Film_2026-01-01.ts")
	metadata := media.LibraryMetadata{Title: "Mein Film", Info: "Drama Deutschland 2020"}
	name, sub := fileTitlesFromMetadata(mediaPath, metadata)
	if name != "Mein Film" || sub != "Drama Deutschland 2020" {
		t.Fatalf("fileTitlesFromMetadata = %q/%q", name, sub)
	}

	plain := filepath.Join(filepath.Dir(mediaPath), "Serie - Folge 1.ts")
	name, sub = fileTitlesFromMetadata(plain, media.LibraryMetadata{})
	if name != "Serie" || sub != "Folge 1" {
		t.Fatalf("fallback fileTitlesFromMetadata = %q/%q", name, sub)
	}
}

func TestDeleteIgnoredFilesStopsAfterFailure(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.INFO.log")
	if err := os.WriteFile(first, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "blocked.INFO.log")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blocked, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	last := filepath.Join(dir, "last.INFO.log")
	if err := os.WriteFile(last, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	deleted, err := deleteIgnoredFiles([]string{first, blocked, last})
	if err == nil {
		t.Fatal("deleteIgnoredFiles error = nil, want failure")
	}
	if deleted != 1 {
		t.Fatalf("deleteIgnoredFiles deleted = %d, want 1", deleted)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatalf("first sidecar still exists or stat failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(blocked, "keep")); err != nil {
		t.Fatalf("blocked sidecar content changed: %v", err)
	}
	if _, err := os.Stat(last); err != nil {
		t.Fatalf("later sidecar should not be touched: %v", err)
	}
}

func TestExistingIgnored(t *testing.T) {
	dir := t.TempDir()
	media := filepath.Join(dir, "Film_2026.ts")
	if err := os.WriteFile(media, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := existingIgnored(media, []string{"INFO.log"})
	if len(got) != 0 {
		t.Fatalf("without sidecar got %v, want none", got)
	}
	sidecar := media + ".INFO.log"
	if err := os.WriteFile(sidecar, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got = existingIgnored(media, []string{"INFO.log"})
	if len(got) != 1 || got[0] != sidecar {
		t.Fatalf("with sidecar got %v, want [%s]", got, sidecar)
	}
	// directories never count
	dirMedia := filepath.Join(dir, "Dir_2026.ts")
	if err := os.Mkdir(dirMedia+".INFO.log", 0o755); err != nil {
		t.Fatal(err)
	}
	if got := existingIgnored(dirMedia, []string{"INFO.log"}); len(got) != 0 {
		t.Fatalf("directory sidecar got %v, want none", got)
	}
}
