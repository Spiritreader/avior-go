package media

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/Spiritreader/avior-go/config"
	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/tools"
	"github.com/kpango/glg"
)

/*
Probability values:
> 0 MULTI, < 0 STEREO
None in log: 0
STEREO only in tuner: -3
MULTI only in tuner: +3
MULTI + STEREO in log, STEREO tag in meta: -2
MULTI + STEREO in log, No Tag: +1
MULTI + STEREO in log, MULTI tag in meta: +2
Probability High: Only tuner
Probability Med: tuner + tags
Probability Low: tuner + meta without tag
*/ //

type AudioFormat int

const (
	STEREO          = AudioFormat(-3)
	STEREO_PROBABLY = AudioFormat(-2)
	STEREO_MAYBE    = AudioFormat(-1)
	AUDIO_UNKNOWN   = AudioFormat(0)
	MULTI_MAYBE     = AudioFormat(1)
	MULTI_PROBABLY  = AudioFormat(2)
	MULTI           = AudioFormat(3)
)

// QualityLabel returns the standardized channel-family label used in file
// names ("STEREO" or "5.1"). The internal certainty levels (MAYBE/PROBABLY) are
// deliberately not exposed: the name must stay stable when detection improves.
func (a AudioFormat) QualityLabel() string {
	switch {
	case a < AUDIO_UNKNOWN:
		return "STEREO"
	case a > AUDIO_UNKNOWN:
		return "5.1"
	}
	return ""
}

func (a AudioFormat) String() string {
	switch a {
	case STEREO:
		return "STEREO"
	case STEREO_PROBABLY:
		return "STEREO_PROBABLY"
	case STEREO_MAYBE:
		return "STEREO_MAYBE"
	case MULTI_PROBABLY:
		return "MULTI_PROBABLY"
	case MULTI_MAYBE:
		return "MULTI_MAYBE"
	case MULTI:
		return "MULTI"
	}
	return "UNKNOWN"
}

type Resolution struct {
	Tag   string
	Value string
}

func (r *Resolution) GetPixels() (int64, error) {
	strSlice := strings.Split(r.Value, "x")
	intSlice := make([]int64, len(strSlice))
	for idx, str := range strSlice {
		i, err := strconv.ParseInt(str, 10, 32)
		if err != nil {
			_ = glg.Errorf("could not convert resolution %s to pixel value: %s", r.Value, err)
			return 0, err
		}
		intSlice[idx] = i
	}
	var out int64 = 1
	for _, dim := range intSlice {
		out *= dim
	}
	return out, nil
}

type File struct {
	Path       string
	Name       string
	Subtitle   string
	Resolution Resolution
	// duration the tuner spent recording this file
	RecordedLength int
	// duration provided by epg
	Length int
	//
	// Probability values:
	//
	// > 0 MULTI, < 0 STEREO
	//
	// None in log: 0
	//
	// STEREO only in tuner: -3
	//
	// MULTI only in tuner: +3
	//
	// MULTI + STEREO in log, STEREO tag in meta: -2
	//
	// MULTI + STEREO in log, No Tag: +1
	//
	// MULTI + STEREO in log, MULTI tag in meta: +2
	//
	// Probability High: Only tuner
	//
	// Probability Med: tuner + tags
	//
	// Probability Low: tuner + meta without tag
	AudioFormat      AudioFormat
	Errors           int
	CustomParams     []string
	MetadataLog      []string
	TunerLog         []string
	LogPaths         []string
	AllowReplacement bool
	// QualitySuffix, when set, is appended to the output name in parentheses
	// ("720p, STEREO") to keep a second quality version of the same work next to
	// an existing one (Shared.LowerQualityAction/HigherQualityAction = "keep").
	QualitySuffix string
	legacy        bool
}

// Updates the struct to fill out all remaining fields
func (f *File) Update() error {
	f.RecordedLength = -1
	f.Length = -1
	if err := f.readLogs(); err != nil {
		return err
	}
	f.getAudio()
	f.getResolution()
	f.getLength()
	f.getErrors()
	f.trimName()
	found, _, idx := find(f.CustomParams, []string{consts.MODULE_FLAG_SKIP, "lengthOverride"}, nil)
	if found {
		f.AllowReplacement = true
		f.CustomParams = append(f.CustomParams[:idx], f.CustomParams[idx+1:]...)
	}
	return nil
}

// LogsContain returns true once the first term matches.
//
// It also includes the term that was matched against
func (f *File) LogsContain(terms []string, ignoredLines []string) (bool, string) {
	tunerContains, tMatch, _ := find(f.TunerLog, terms, ignoredLines)
	if tunerContains {
		return true, tMatch
	}
	metadataContains, mMatch, _ := find(f.MetadataLog, terms, ignoredLines)
	if metadataContains {
		return true, mMatch
	}
	return false, ""
}

func (f *File) OutName() string {
	name := f.Name
	if len(f.Subtitle) != 0 {
		name += " - " + f.Subtitle
	}
	// QualitySuffix marks a second version of the same work kept next to the
	// existing one: "Name - Subtitle (720p, STEREO)".
	if f.QualitySuffix != "" {
		name += " (" + f.QualitySuffix + ")"
	}
	return name
}

// VerticalResolution returns the vertical part of a resolution value in the
// "720p" form ("1280x720" -> "720p"). Returns "" when it cannot be derived.
func VerticalResolution(value string) string {
	idx := strings.LastIndex(value, "x")
	if idx < 0 || idx+1 >= len(value) {
		return ""
	}
	height := strings.TrimSpace(value[idx+1:])
	if height == "" {
		return ""
	}
	return height + "p"
}

// QualitySuffixFor builds the suffix that marks a kept second version, e.g.
// "720p, STEREO". Unknown parts are omitted.
func QualitySuffixFor(f File) string {
	parts := make([]string, 0, 2)
	if v := VerticalResolution(f.Resolution.Value); v != "" {
		parts = append(parts, v)
	}
	if a := f.AudioFormat.QualityLabel(); a != "" {
		parts = append(parts, a)
	}
	return strings.Join(parts, ", ")
}

// DuplicateNameKey returns a comparison key containing only lowercase
// Unicode letters and digits. It does not modify the original name.
func DuplicateNameKey(name string) string {
	var key strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			key.WriteRune(unicode.ToLower(r))
		}
	}
	return key.String()
}

// stripPatternCache caches compiled DuplicateStripPatterns. The library scan
// runs this for every file in the library, so compiling per call would be
// wasteful. The cache is keyed by the pattern list, so a config reload with
// changed patterns recompiles automatically.
var stripPatternCache struct {
	mu  sync.RWMutex
	key string
	res []*regexp.Regexp
}

// compileStripPatterns compiles the configured patterns once per pattern list.
// Invalid expressions are logged and skipped: a typo must not disable the whole
// duplicate detection.
func compileStripPatterns(patterns []string) []*regexp.Regexp {
	key := strings.Join(patterns, "\x00")
	stripPatternCache.mu.RLock()
	if stripPatternCache.key == key && stripPatternCache.res != nil {
		res := stripPatternCache.res
		stripPatternCache.mu.RUnlock()
		return res
	}
	stripPatternCache.mu.RUnlock()

	res := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		if strings.TrimSpace(p) == "" {
			continue
		}
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			_ = glg.Warnf("invalid duplicate strip pattern %q, ignoring: %s", p, err)
			continue
		}
		res = append(res, re)
	}

	stripPatternCache.mu.Lock()
	stripPatternCache.key = key
	stripPatternCache.res = res
	stripPatternCache.mu.Unlock()
	return res
}

// StripNamePatterns removes every configured pattern from stem. Patterns are
// case-insensitive and applied in order. It never mutates the caller's slice.
func StripNamePatterns(stem string, patterns []string) string {
	for _, re := range compileStripPatterns(patterns) {
		stem = re.ReplaceAllString(stem, "")
	}
	return strings.TrimSpace(stem)
}

var qualitySuffixPattern = regexp.MustCompile(`(?i)\s+\((?:\d+p|stereo|5\.1)(?:,\s*(?:\d+p|stereo|5\.1))*\)$`)

// QualitySuffixFromName returns the quality variant suffix of a file name
// ("The Straight Story (720p, 5.1).mkv" -> "720p, 5.1"), or "" when the name
// has none. Used so a replacement is encoded under the same variant name as
// the duplicate it replaces instead of the bare base name.
func QualitySuffixFromName(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	loc := qualitySuffixPattern.FindStringIndex(stem)
	if loc == nil {
		return ""
	}
	inner := strings.TrimSpace(stem[loc[0]:loc[1]])
	inner = strings.TrimSuffix(strings.TrimPrefix(inner, "("), ")")
	return strings.TrimSpace(inner)
}

// DuplicateKeyFor resolves the comparison key for a file name: known patterns
// (framing prefixes, module suffixes) are stripped from the base name before
// the alphanumeric key is built. The extension is removed first so patterns can
// anchor on the end of the stem.
func DuplicateKeyFor(name string, patterns []string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	stem = qualitySuffixPattern.ReplaceAllString(stem, "")
	return DuplicateNameKey(StripNamePatterns(stem, patterns))
}

func (f *File) SanitizeLog() error {
	found, term, idx := find(f.TunerLog, []string{consts.LOG_DELIM, "VDRAvior:"}, nil)
	save := false
	if found {
		if (idx - 1) < 0 {
			idx = 0
		} else {
			idx = idx - 1
		}
		f.TunerLog = f.TunerLog[:idx]
		_ = glg.Infof("removing previous statistics from log (term: %s)", term)
		save = true
	} else {
		found, _, idx := find(f.TunerLog, []string{"OriginalPath: "}, nil)
		if found {
			if (idx - 2) < 0 {
				idx = 0
			} else {
				idx = idx - 2
			}
			f.TunerLog = f.TunerLog[:idx]
			_ = glg.Infof("removing previous statistics from log without header")
			save = true
		}
	}

	if save {
		file, err := os.OpenFile(f.LogPaths[0], os.O_RDWR|os.O_TRUNC, 0666)
		if err != nil {
			_ = glg.Errorf("could not sanitize tuner log file for %s, error: %s", f.LogPaths[0], err)
			_ = glg.Errorf("dumping tuner log file contents: %+v", f.TunerLog)
			return err
		}
		defer file.Close()
		for _, line := range f.TunerLog {
			_, err = file.WriteString(line)
			if err != nil {
				_ = glg.Errorf("failed while sanitizing tuner log file for %s, error: %s", f.LogPaths[0], err)
				_ = glg.Errorf("dumping tuner log file contents: %+v", f.TunerLog)
				return err
			}
		}
	}
	return nil
}

// getAudio retrieves the audio file from the log files and updates the struct
func (f *File) getAudio() {

	f.getAudioFromLogs()

	// Ask ffprobe when the logs leave the format uncertain. A recording whose PID
	// changes layout is only classified from the log timeline when the log has a
	// stop line; otherwise the tags can only say "maybe".
	if f.AudioFormat == AUDIO_UNKNOWN || f.AudioFormat == MULTI_MAYBE || f.AudioFormat == STEREO_MAYBE {
		channels, channel_layout, err := tools.FfProbeChannelsDeep(f.Path)
		if err != nil {
			if f.AudioFormat == AUDIO_UNKNOWN {
				return
			}
			glg.Infof("detected audio format: %s", f.AudioFormat.String())
			return
		}
		glg.Logf("ffprobe reports %d channels with layout %s for %s", channels, channel_layout, f.Path)
		if probed := audioFormatFromProbe(channels, channel_layout); probed != AUDIO_UNKNOWN {
			f.AudioFormat = probed
		}
	}

	glg.Infof("detected audio format: %s", f.AudioFormat.String())
}

// audioFormatFromProbe maps an ffprobe channel count/layout to the format family.
//
// 8 channels is not "more" than 5.1: our encoder maps a 5.1(side) source into a
// 7.1 layout where BL/BR stay silent, so the file carries 8 channels but only 6
// with signal. It has to count as multichannel exactly like 6 channels, both when
// checking a library file for replacement and when guarding against a downgrade.
func audioFormatFromProbe(channels int, layout string) AudioFormat {
	switch {
	case channels > 2:
		return MULTI
	case channels == 2:
		return STEREO
	}
	switch strings.ToLower(strings.TrimSpace(layout)) {
	case "5.1(side)", "5.1", "7.1":
		return MULTI
	case "stereo":
		return STEREO
	}
	return AUDIO_UNKNOWN
}

func (f *File) getAudioFromLogs() {
	cfg := config.Instance()

	tunerStereo, _, _ := find(f.TunerLog, cfg.Local.AudioFormats.StereoTags, nil)
	tunerMulti, _, _ := find(f.TunerLog, cfg.Local.AudioFormats.MultiTags, nil)

	if tunerStereo && !tunerMulti {
		// guaranteed to be stereo if tuner only picks up one audio codec
		f.AudioFormat = STEREO
	} else if !tunerStereo && tunerMulti {
		// guaranteed to be multichannel if tuner only picks up one audio codec
		f.AudioFormat = MULTI
	} else if tunerStereo && tunerMulti {
		// Both tags appear in the log because the PID changes format during the
		// recording. The timeline states when each format applies, so the format
		// covering the most seconds is the recording's real one (e.g. a stereo
		// lead-in followed by 5.1 for the film).
		if fmt, ok := dominantAudioFormat(f.TunerLog); ok {
			f.AudioFormat = fmt
			return
		}
		// No usable timeline: complement info with tags if available
		metaStereo, _, _ := find(f.MetadataLog, cfg.Local.AudioFormats.StereoTags, nil)
		metaMulti, _, _ := find(f.MetadataLog, cfg.Local.AudioFormats.MultiTags, nil)

		if metaMulti {
			// if tags include multichannel audio, it's still likely to be multichannel
			f.AudioFormat = MULTI_PROBABLY
		} else if metaStereo {
			f.AudioFormat = STEREO_PROBABLY
		} else if !metaMulti && !metaStereo {
			f.AudioFormat = MULTI_MAYBE
		}
	}
}

// updates the struct based on the resolution tag that's been mapped in the config file
func (f *File) getResolution() {
	cfg := config.Instance()
	k, v := matchMap(f.TunerLog, cfg.Local.Resolutions)
	if k != nil && v != nil {
		f.Resolution.Tag = *k
		f.Resolution.Value = *v
	}
}

// retrieves the recorded length and the expected length from the metadata
func (f *File) getLength() {
	for _, line := range f.TunerLog {
		if strings.Contains(line, ") Stop") {
			startIndex := strings.Index(line, "/")
			endIndex := strings.Index(line, "(")
			if startIndex != -1 && endIndex != -1 {
				slice := strings.Trim(line[startIndex+1:endIndex], " ")
				time := strings.Split(slice, ":")
				if len(time) < 2 {
					continue
				}
				hours, _ := strconv.ParseInt(time[0], 10, 32)
				minutes, _ := strconv.ParseInt(time[1], 10, 32)
				f.RecordedLength = int(minutes + (hours * 60))
			}
		}
	}
	for _, line := range f.MetadataLog {
		if strings.Contains(line, "Duration=") {
			slice := strings.Split(line, "=")[1]
			time := strings.Split(slice, ":")
			if len(time) < 2 {
				continue
			}
			hours, _ := strconv.ParseInt(time[0], 10, 32)
			minutes, _ := strconv.ParseInt(time[1], 10, 32)
			f.Length = int(minutes + (hours * 60))
		}
	}
}

// collect the amount of errors found in the recording
func (f *File) getErrors() {
	f.Errors = -1
	// disable legacy error counting for now, needs more investigation
	if f.legacy {
		return
	}
	errors := findAllLines(f.TunerLog, []string{"Errors:"})
	errorCount := 0
	for _, line := range errors {
		countString := strings.Split(line[strings.Index(line, "Errors:"):], ":")[1]
		count, err := strconv.ParseInt(strings.Trim(countString, " \n"), 10, 32)
		if err == nil {
			errorCount += int(count)
		}
	}
	f.Errors = errorCount
}

// Removes unwanted strings from the Output file name
func (f *File) trimName() {
	cfg := config.Instance()
	terms := findAllTerms([]string{f.Name}, cfg.Shared.NameExclude)
	sort.Slice(terms, func(i, j int) bool {
		return len(terms[i]) > len(terms[j])
	})
	for _, term := range terms {
		if idx := strings.Index(f.Name, term); idx != -1 {
			f.Name = strings.Trim(f.Name[idx+len(term):], " ")
		}
	}
	terms = findAllTerms([]string{f.Subtitle}, cfg.Shared.SubExclude)
	sort.Slice(terms, func(i, j int) bool {
		return len(terms[i]) > len(terms[j])
	})
	trimPerformed := false
	for _, term := range terms {
		if idx := strings.Index(f.Subtitle, term); idx != -1 {
			trimPerformed = true
			f.Subtitle = strings.Trim(f.Subtitle[:idx], " ")
		}
	}
	if trimPerformed && strings.HasSuffix(f.Subtitle, "-") {
		f.Subtitle = f.Subtitle[:len(f.Subtitle)-1]
	}
	f.Name = strings.Trim(tools.RemoveIllegalChars(f.Name), " ")
	f.Subtitle = strings.Trim(tools.RemoveIllegalChars(f.Subtitle), " ")
}

// reads both log files and updates the struct
func (f *File) readLogs() error {
	f.TunerLog, f.MetadataLog, f.LogPaths = nil, nil, nil
	stem := strings.TrimSuffix(f.Path, filepath.Ext(f.Path))
	tunerLogPath := stem + ".log"
	metadataLogPath := stem + ".txt"
	legacyLogPaths := []string{stem + ".mkv.log", stem + ".mpg.log"}

	mErr := readFileContent(&f.MetadataLog, metadataLogPath)
	if err := readFileContent(&f.TunerLog, tunerLogPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			for _, legacyLogPath := range legacyLogPaths {
				if err := readFileContent(&f.TunerLog, legacyLogPath); err == nil {
					_ = glg.Logf("legacy log file detected: %s", legacyLogPath)
					f.legacy = true
					f.LogPaths = append(f.LogPaths, legacyLogPath)
					return nil
				}
			}
		}
		return err
	}
	// mitigate empty files
	if len(f.TunerLog) <= 2 {
		_ = glg.Warnf("tuner log seems to be empty, marking file as legacy")
		f.legacy = true
	}
	f.LogPaths = append(f.LogPaths, tunerLogPath)

	if mErr != nil {
		_ = glg.Warnf("could not read metadata log for \"%s\": %s", metadataLogPath, mErr)
	} else {
		f.LogPaths = append(f.LogPaths, metadataLogPath)
	}
	return nil
}

// Use to determine whether this file has a legacy logfile attached to it.
//
// If this teturns true, the MetadataLog will be nil as it doesn't exist for legacy file types
func (f *File) Legacy() bool {
	return f.legacy
}

// find checks whether any string in terms is found in a slice.
//
// find returns once the first match is found.
//
// It returns three values. a boolean indicating whether a term occurred,
// the term it found and its index within the slice
func find(slice []string, terms []string, ignoredLines []string) (bool, string, int) {
	for idx, line := range slice {
		if ignoredLines != nil {
			skip := false
			for _, ignored := range ignoredLines {
				if strings.HasPrefix(line, ignored) {
					skip = true
				}
			}
			if skip {
				continue
			}
		}
		for _, term := range terms {
			if len(term) > 0 && strings.Contains(line, term) {
				return true, term, idx
			}
		}
	}
	return false, "", -1
}

// Returns all lines in the slice that match one of the terms in the terms slice
//
// Returns all terms that have been found
func findAllTerms(slice []string, terms []string) []string {
	found := make([]string, 0)
	for _, line := range slice {
		for _, term := range terms {
			if len(term) > 0 && strings.Contains(line, term) {
				found = append(found, term)
			}
		}
	}
	return found
}

// Returns all lines in the slice that match one of the terms in the terms slice
//
// Returns all lines where a match occurred
func findAllLines(slice []string, terms []string) []string {
	found := make([]string, 0)
	for _, line := range slice {
		for _, term := range terms {
			if len(term) > 0 && strings.Contains(line, term) {
				found = append(found, line)
			}
		}
	}
	return found
}

// Checks if the value of a map is present within any line within the slice.
//
// Returns the key and value if found
func matchMap(slice []string, terms map[string]string) (*string, *string) {
	for _, line := range slice {
		for k, v := range terms {
			if strings.Contains(line, v) {
				return &k, &v
			}
		}
	}
	return nil, nil
}

func readFileContent(out *[]string, filePath string) error {
	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		return err
	}
	fileHandle, err := os.Open(filePath)
	if err != nil {
		_ = glg.Errorf("could not open log with path \"%s\": %s", filePath, err)
		return err
	}
	defer fileHandle.Close()

	scanner := bufio.NewScanner(fileHandle)
	for scanner.Scan() {
		*out = append(*out, fmt.Sprintln(scanner.Text()))
	}
	if err := scanner.Err(); err != nil {
		_ = glg.Errorf("error reading tuner log with path \"%s\": %s", filePath, err)
		*out = nil
		return err
	}
	return nil
}
