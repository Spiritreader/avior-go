package worker

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Spiritreader/avior-go/comparator"
	"github.com/Spiritreader/avior-go/config"
	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/joblog"
	"github.com/Spiritreader/avior-go/media"
)

func TestTranslatePathRequiresSegmentBoundary(t *testing.T) {
	path := `\\UMS\media\transcoded2\Film.ts`
	mappings := map[string]string{`\\UMS\media\transcoded`: "/media/transcoded"}
	if got := translatePath(path, mappings); got != path {
		t.Fatalf("translatePath(%q) = %q, want unchanged path", path, got)
	}

	mapped := `\\ums/media/transcoded/Film.ts`
	if got := translatePath(mapped, mappings); got != "/media/transcoded/Film.ts" {
		t.Fatalf("translatePath(%q) = %q, want /media/transcoded/Film.ts", mapped, got)
	}
}

func TestMoveLogsReturnsPartialMovesOnFailure(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "first.log")
	if err := os.WriteFile(source, []byte("log"), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "obsolete")
	missing := filepath.Join(dir, "missing.log")

	err, moved := moveLogs(media.File{LogPaths: []string{source, missing}}, destination, nil)
	if err == nil {
		t.Fatal("moveLogs() error = nil, want failure for missing second sidecar")
	}
	wantDestination := filepath.Join(destination, "first.log")
	if len(moved) != 1 || moved[source] != wantDestination {
		t.Fatalf("partial move map = %#v, want %q -> %q", moved, source, wantDestination)
	}
}

func TestTraverse(t *testing.T) {
	file := media.File{
		Path: "\\\\UMS\\media\\transcoded\\2075 - Verbrannte Erde.mkv",
		Name: "2075 - Verbrannte Erde",
	}
	traverseDir(&file, "\\\\UMS\\media\\transcoded", false)
}

// A fully readable directory must traverse without error. godirwalk v1.17.0
// regressed here on Windows: its scanner stores the io.EOF that ends a normal
// Readdir loop as the scan error, and Walk returns it without consulting
// ErrorCallback, so every successful walk looked like a failure.
func TestTraverseDirCleanDirHasNoError(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatalf("setup: %s", err)
	}
	for _, name := range []string{"a.mkv", filepath.Join("sub", "b.mkv")} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("setup: %s", err)
		}
	}

	file := media.File{Path: filepath.Join(root, "a.mkv"), Name: "a"}
	if _, err := traverseDir(&file, root, false); err != nil {
		t.Errorf("traverseDir() over a clean directory returned error = %v, want nil", err)
	}
}

func TestTraverseDirMatchesPunctuationVariants(t *testing.T) {
	root := t.TempDir()
	existing := "aktiv und gesund _ Faszientherapie _ Poolkeime _ Stand-up-Paddling.mkv"
	path := filepath.Join(root, existing)
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("write existing file: %s", err)
	}
	file := media.File{
		Name: "aktiv und gesund - Faszientherapie - Poolkeime - Stand-up-Paddling",
	}
	matches, err := traverseDir(&file, root, false)
	if err != nil {
		t.Fatalf("traverseDir() returned error: %s", err)
	}
	if len(matches) != 1 || matches[0].Path != path {
		t.Fatalf("traverseDir() matches = %#v, want original path %q", matches, path)
	}
}

// The configured strip patterns must also apply during a real directory scan,
// not just in the pure key helper: a "Terra X - " source must match the plain
// library file.
func TestTraverseDirMatchesStrippedPrefix(t *testing.T) {
	cfg := config.Instance()
	prev := cfg.Shared.DuplicateStripPatterns
	cfg.Shared.DuplicateStripPatterns = []string{`terra\s*x\s*-\s*`}
	t.Cleanup(func() { cfg.Shared.DuplicateStripPatterns = prev })

	root := t.TempDir()
	existing := "Die Reise zum Mars.mkv"
	path := filepath.Join(root, existing)
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("write existing file: %s", err)
	}
	file := media.File{Name: "Terra X - Die Reise zum Mars"}
	matches, err := traverseDir(&file, root, false)
	if err != nil {
		t.Fatalf("traverseDir() returned error: %s", err)
	}
	if len(matches) != 1 || matches[0].Path != path {
		t.Fatalf("traverseDir() matches = %#v, want %q", matches, path)
	}
}

// The strip patterns must be applied to BOTH sides of the comparison: the newly
// derived output name (Name + Subtitle after excludes/char replacement) and the
// existing library file. The output naming itself stays unchanged.
func TestDuplicateNameMatchStripsPrefixFromOutputName(t *testing.T) {
	cfg := config.Instance()
	prev := cfg.Shared.DuplicateStripPatterns
	cfg.Shared.DuplicateStripPatterns = []string{`terra\s*x\s*-\s*`, `^erlebnis\s+erde\s*-?\s*`}
	t.Cleanup(func() { cfg.Shared.DuplicateStripPatterns = prev })

	tests := []struct {
		name      string
		file      media.File
		existing  string
		wantMatch bool
	}{
		{
			name: "prefix only in output name",
			file: media.File{
				Name:     "Terra X - Die Reise zum Mars",
				Subtitle: "Dokumentation Deutschland 2024",
			},
			existing:  "Die Reise zum Mars - Dokumentation Deutschland 2024.mkv",
			wantMatch: true,
		},
		{
			name: "prefix in both names",
			file: media.File{
				Name:     "Terra X - Die Reise zum Mars",
				Subtitle: "Dokumentation Deutschland 2024",
			},
			existing:  "Terra X - Die Reise zum Mars - Dokumentation Deutschland 2024.mkv",
			wantMatch: true,
		},
		{
			name:      "quality suffix does not hide duplicate",
			file:      media.File{Name: "Nur mit Euch!"},
			existing:  "Nur mit Euch! (720p, 5.1).mkv",
			wantMatch: true,
		},
		{
			name:      "erlebnis erde prefix",
			file:      media.File{Name: "Erlebnis Erde - Wölfe", Subtitle: "Dokumentation Deutschland 2022"},
			existing:  "Wölfe - Dokumentation Deutschland 2022.mkv",
			wantMatch: true,
		},
		{
			name:      "different episode does not match",
			file:      media.File{Name: "Terra X - Die Reise zum Mars", Subtitle: "Dokumentation Deutschland 2024"},
			existing:  "Die Reise zur Venus - Dokumentation Deutschland 2024.mkv",
			wantMatch: false,
		},
		{
			name:      "output name stays unchanged",
			file:      media.File{Name: "Terra X - Die Reise zum Mars", Subtitle: "Dokumentation Deutschland 2024"},
			existing:  "Unrelated.mkv",
			wantMatch: false,
		},
	}
	for _, tt := range tests {
		candidate := tt.file.OutName() + ".mkv"
		got := duplicateNameMatch(candidate, tt.existing, ".mkv")
		if got != tt.wantMatch {
			t.Errorf("%s: duplicateNameMatch(%q, %q) = %v, want %v", tt.name, candidate, tt.existing, got, tt.wantMatch)
		}
	}

	// The output name used for encoding must remain the original one.
	f := media.File{Name: "Terra X - Die Reise zum Mars", Subtitle: "Dokumentation Deutschland 2024"}
	if got := f.OutName(); got != "Terra X - Die Reise zum Mars - Dokumentation Deutschland 2024" {
		t.Errorf("OutName() changed: %q", got)
	}
}

func TestFindExactDuplicatePathAcrossQualityVariants(t *testing.T) {
	duplicates := []media.File{
		{Path: `\\media\\FilmeHD3\\1080\\Slumdog Millionär.mkv`},
		{Path: `\\media\\FilmeHD1\\Slumdog Millionär (720p, STEREO).mkv`},
	}
	want := duplicates[1].Path
	if got := findExactDuplicatePath(duplicates, "Slumdog Millionär (720p, STEREO).mkv"); got != want {
		t.Fatalf("findExactDuplicatePath() = %q, want %q", got, want)
	}
}

func TestPreferExactQualityDuplicate(t *testing.T) {
	duplicates := []media.File{
		{Path: `\\media\\FilmeHD3\\1080\\Slumdog Millionär.mkv`},
		{Path: `\\media\\FilmeHD1\\Slumdog Millionär (720p, STEREO).mkv`},
	}
	file := media.File{
		Name:        "Slumdog Millionär",
		Resolution:  media.Resolution{Value: "1280x720"},
		AudioFormat: media.STEREO,
	}
	want := duplicates[1].Path
	preferExactQualityDuplicate(duplicates, file, ".mkv")
	if got := duplicates[0].Path; got != want {
		t.Fatalf("preferred duplicate = %q, want %q", got, want)
	}
}

func TestAppendReleaseYearAfterCompleteName(t *testing.T) {
	withSubtitle := media.File{Name: "1491 - Amerika vor Kolumbus", Subtitle: "Die ersten Menschen"}
	appendReleaseYear(&withSubtitle, "2026")
	if got, want := withSubtitle.OutName(), "1491 - Amerika vor Kolumbus - Die ersten Menschen (2026)"; got != want {
		t.Fatalf("OutName() = %q, want %q", got, want)
	}

	withoutSubtitle := media.File{Name: "Die Löwin"}
	appendReleaseYear(&withoutSubtitle, "2024")
	if got, want := withoutSubtitle.OutName(), "Die Löwin (2024)"; got != want {
		t.Fatalf("OutName() without subtitle = %q, want %q", got, want)
	}
}

// The .INFO.log files must be world-readable/writable on Unraid so every
// user (nobody:users) can read/write/delete them. joblog.AppendTo must fix the
// mode before and after lumberjack creates or rotates the file.
func TestWriteSkippedLogInfoPerms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file permissions do not exist on windows")
	}
	path := filepath.Join(t.TempDir(), "test.ts")
	f := media.File{Path: path}
	writeSkippedLog(&f, new(joblog.Data), false)
	fi, err := os.Stat(path + ".INFO.log")
	if err != nil {
		t.Fatalf("stat INFO.log: %s", err)
	}
	if got := fi.Mode().Perm(); got != 0o666 {
		t.Errorf("INFO.log mode = %o, want 666", got)
	}
}

// The quality actions decide whether both versions are kept. Defaults keep the
// previous behaviour (discard on lower quality, replace on higher quality).
func TestKeepBothFor(t *testing.T) {
	tests := []struct {
		name         string
		res          string
		module       string
		lower        string
		higher       string
		wantKeepBoth bool
	}{
		{"lower quality, discard (default)", comparator.DISC, consts.MODULE_NAME_RESOLUTION, consts.QUALITY_ACTION_DISCARD, consts.QUALITY_ACTION_REPLACE, false},
		{"lower quality, keep", comparator.DISC, consts.MODULE_NAME_RESOLUTION, consts.QUALITY_ACTION_KEEP, consts.QUALITY_ACTION_REPLACE, true},
		{"lower audio, keep", comparator.DISC, consts.MODULE_NAME_AUDIO, consts.QUALITY_ACTION_KEEP, consts.QUALITY_ACTION_REPLACE, true},
		{"higher quality, replace (default)", comparator.REPL, consts.MODULE_NAME_RESOLUTION, consts.QUALITY_ACTION_DISCARD, consts.QUALITY_ACTION_REPLACE, false},
		{"higher quality, keep", comparator.REPL, consts.MODULE_NAME_RESOLUTION, consts.QUALITY_ACTION_DISCARD, consts.QUALITY_ACTION_KEEP, true},
		{"higher audio, keep", comparator.REPL, consts.MODULE_NAME_AUDIO, consts.QUALITY_ACTION_DISCARD, consts.QUALITY_ACTION_KEEP, true},
		{"other module is never affected (discard)", comparator.DISC, consts.MODULE_NAME_LENGTH, consts.QUALITY_ACTION_KEEP, consts.QUALITY_ACTION_KEEP, false},
		{"other module is never affected (replace)", comparator.REPL, consts.MODULE_NAME_ERRORREPLACE, consts.QUALITY_ACTION_KEEP, consts.QUALITY_ACTION_KEEP, false},
		{"no decision", comparator.NOCH, consts.MODULE_NAME_RESOLUTION, consts.QUALITY_ACTION_KEEP, consts.QUALITY_ACTION_KEEP, false},
	}
	for _, tt := range tests {
		got := keepBothFor(tt.res, tt.module, tt.lower, tt.higher)
		if got != tt.wantKeepBoth {
			t.Errorf("%s: keepBothFor(%q,%q,%q,%q) = %v, want %v",
				tt.name, tt.res, tt.module, tt.lower, tt.higher, got, tt.wantKeepBoth)
		}
	}
}

func TestKeptBothAlreadyPresent(t *testing.T) {
	tests := []struct {
		exitCode int
		suffix   string
		want     bool
	}{
		{107, "720p, STEREO", true},
		{107, "", false}, // ordinary "file already exists" stays an error
		{108, "720p, STEREO", false},
		{0, "720p, STEREO", false},
	}
	for _, tt := range tests {
		if got := keptBothAlreadyPresent(tt.exitCode, tt.suffix); got != tt.want {
			t.Errorf("keptBothAlreadyPresent(%d, %q) = %v, want %v", tt.exitCode, tt.suffix, got, tt.want)
		}
	}
}

// A kept-both variant must carry the library file's metadata sidecar, otherwise
// the second quality version has no .nfo for the scraper/frontend.
func TestCopyNfoSidecar(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "Little Big Man.mkv")
	existingNfo := filepath.Join(dir, "Little Big Man.nfo")
	newOut := filepath.Join(dir, "Little Big Man (720p, 5.1).mkv")
	for path, content := range map[string]string{
		existing:    "x",
		existingNfo: "<movie><title>Little Big Man</title></movie>",
		newOut:      "y",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("setup %s: %s", path, err)
		}
	}

	copyNfoSidecar(existing, newOut)

	want := filepath.Join(dir, "Little Big Man (720p, 5.1).nfo")
	data, err := os.ReadFile(want)
	if err != nil {
		t.Fatalf("sidecar not created at %s: %s", want, err)
	}
	if string(data) != "<movie><title>Little Big Man</title></movie>" {
		t.Errorf("sidecar content = %q", string(data))
	}
}

// No .nfo next to the existing file: nothing to copy, no error, no empty file.
func TestCopyNfoSidecarWithoutSource(t *testing.T) {
	dir := t.TempDir()
	existing := filepath.Join(dir, "Little Big Man.mkv")
	newOut := filepath.Join(dir, "Little Big Man (720p, 5.1).mkv")
	for _, p := range []string{existing, newOut} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("setup: %s", err)
		}
	}

	copyNfoSidecar(existing, newOut)

	if _, err := os.Stat(filepath.Join(dir, "Little Big Man (720p, 5.1).nfo")); !os.IsNotExist(err) {
		t.Errorf("no sidecar expected when the source has none, stat err = %v", err)
	}
}

func TestDescriptionComparisonWithoutAdapter(t *testing.T) {
	t.Setenv("AVIOR_LLM_ADAPTER", "")
	same, score, _, err := compareDescriptions("A missing witness. 2025", "A missing witness! 2026")
	if err != nil || !same || score != 1 {
		t.Fatalf("normalized match: same=%t score=%v err=%v", same, score, err)
	}

	dir := t.TempDir()
	source := filepath.Join(dir, "recording.ts")
	logPath := filepath.Join(dir, "recording.log")
	existing := filepath.Join(dir, "Film.mkv")
	for path, content := range map[string]string{
		source:                         "recording",
		logPath:                        "recorder log\n",
		existing:                       "original",
		filepath.Join(dir, "Film.txt"): "Description=A missing witness.\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	file := &media.File{
		Path: source, Name: "Film", LogPaths: []string{logPath},
		MetadataLog: []string{"Description=A different account of the investigation."},
	}
	renamed, proven, ok := decideDuplicateIdentity(new(joblog.Data), file, media.File{Path: existing}, "2025", "2024")
	if renamed || proven || ok || file.OutName() != "Film" {
		t.Fatalf("missing adapter must abort without a year suffix: %s (%t, %t, %t)", file.OutName(), renamed, proven, ok)
	}
	for _, path := range []string{logPath, source + ".INFO.log"} {
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), "LLM adapter not configured") {
			t.Errorf("%s: expected adapter failure, got %q (err=%v)", path, data, err)
		}
	}
}

func TestDescriptionServiceScore(t *testing.T) {
	for _, raw := range []string{`{}`, `{"score":null}`, `{"score":-1}`, `{"score":1.1}`, `invalid`} {
		if _, _, _, err := comparisonResult([]byte(raw), 0.79); err == nil {
			t.Errorf("accepted invalid adapter response %s", raw)
		}
	}
	for _, tc := range []struct {
		raw   string
		match bool
	}{
		{`{"score":0}`, false},
		{`{"score":0.79}`, false},
		{`{"score":0.8}`, true},
	} {
		got, _, _, err := comparisonResult([]byte(tc.raw), 0.79)
		if err != nil || got != tc.match {
			t.Errorf("%s: matched=%t err=%v, want matched=%t", tc.raw, got, err, tc.match)
		}
	}
}

// Metadata-less channels (e.g. ANIXE) leave Description= empty on both sides.
// Identity then cannot be decided either way: the job must continue to the
// quality modules with proven=false (a later replacement is still refused),
// while a one-sided description remains an abort.
func TestDecideDuplicateIdentityBothDescriptionsMissing(t *testing.T) {
	dir := t.TempDir()
	newPath := filepath.Join(dir, "Film_2026.ts")
	existingPath := filepath.Join(dir, "Film.mkv")
	for _, p := range []string{newPath, existingPath} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	txt := "[0]\nTitle=Film\nInfo=\nDescription=\n"
	for _, p := range []string{newPath, existingPath} {
		sidecar := p[:len(p)-len(filepath.Ext(p))] + ".txt"
		if err := os.WriteFile(sidecar, []byte(txt), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mediaFile := &media.File{Path: newPath, Name: "Film"}
	existing := media.File{Path: existingPath, Name: "Film"}
	renamed, proven, ok := decideDuplicateIdentity(new(joblog.Data), mediaFile, existing, "", "")
	if renamed || proven || !ok {
		t.Fatalf("both missing: renamed=%t proven=%t ok=%t, want false/false/true", renamed, proven, ok)
	}

	// one-sided description still aborts
	mediaFile.MetadataLog = []string{"Description=Ein langer Plot ueber eine Familie."}
	renamed, proven, ok = decideDuplicateIdentity(new(joblog.Data), mediaFile, existing, "", "")
	if renamed || proven || ok {
		t.Fatalf("one-sided missing: renamed=%t proven=%t ok=%t, want false/false/false", renamed, proven, ok)
	}
}

// A kept-both variant "(720p, 5.1)" next to the base version: when the
// quality-suffixed duplicate is replaced, the new encode must reuse that
// variant name instead of the bare base name (which would collide with the
// base version kept beside it).
func TestReplacementInheritsQualityVariantName(t *testing.T) {
	duplicates := []media.File{
		{Path: filepath.Join("FilmeHD2", "The Straight Story - Eine wahre Geschichte.mkv")},
		{Path: filepath.Join("FilmeHD2", "The Straight Story - Eine wahre Geschichte (720p, 5.1).mkv")},
	}
	file := media.File{
		Name:        "The Straight Story - Eine wahre Geschichte",
		Resolution:  media.Resolution{Value: "1280x720"},
		AudioFormat: media.MULTI,
	}
	preferExactQualityDuplicate(duplicates, file, ".mkv")
	if filepath.Base(duplicates[0].Path) != "The Straight Story - Eine wahre Geschichte (720p, 5.1).mkv" {
		t.Fatalf("preferred duplicate = %q", duplicates[0].Path)
	}
	file.QualitySuffix = media.QualitySuffixFromName(filepath.Base(duplicates[0].Path))
	if got, want := file.OutName()+".mkv", filepath.Base(duplicates[0].Path); got != want {
		t.Fatalf("replacement output = %q, want %q", got, want)
	}
}
