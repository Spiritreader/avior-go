package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Spiritreader/avior-go/cache"
	"github.com/Spiritreader/avior-go/comparator"
	"github.com/Spiritreader/avior-go/config"
	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/db"
	"github.com/Spiritreader/avior-go/encoder"
	"github.com/Spiritreader/avior-go/globalstate"
	"github.com/Spiritreader/avior-go/joblog"
	"github.com/Spiritreader/avior-go/media"
	"github.com/Spiritreader/avior-go/redis"
	"github.com/Spiritreader/avior-go/structs"
	"github.com/Spiritreader/avior-go/tools"
	"github.com/karrick/godirwalk"
	"github.com/kpango/glg"
)

var (
	state                  *globalstate.Data = globalstate.Instance()
	previousEncoderLineOut []string
)

// translatePath maps UNC paths from DB jobs to local container paths using the
// configured mappings (longest prefix match, case-insensitive). Returns input
// unchanged when mappings is empty or no prefix matches.
func translatePath(path string, mappings map[string]string) string {
	if len(mappings) == 0 || path == "" {
		return path
	}
	// Normalize the input to backslash form so both / and \ separators compare equal.
	normalized := strings.ReplaceAll(path, "/", "\\")
	// Build normalized-key -> original-key index once.
	normToOrig := make(map[string]string, len(mappings))
	for orig, _ := range mappings {
		k := strings.TrimRight(strings.ReplaceAll(orig, "/", "\\"), "\\")
		if k != "" {
			normToOrig[k] = orig
		}
	}
	bestKey := ""
	bestLen := -1
	for k := range normToOrig {
		if len(k) > bestLen && len(normalized) >= len(k) &&
			strings.EqualFold(normalized[:len(k)], k) {
			bestKey = k
			bestLen = len(k)
		}
	}
	if bestKey == "" {
		return path
	}
	value := strings.TrimRight(strings.ReplaceAll(mappings[normToOrig[bestKey]], "\\", "/"), "/")
	remainder := strings.ReplaceAll(normalized[bestLen:], "\\", "/")
	return value + remainder
}

func ProcessJob(dataStore *db.DataStore, client *structs.Client, job *structs.Job, resumeChan chan string) {
	cfg := config.Instance()
	state.InFile = job.Path
	jobLog := new(joblog.Data)
	redis := redis.Get()
	_ = glg.Infof("processing job %s", job.Path)

	//reset global state after job, allow resume without pause
	defer func() {
		lineOut := state.Encoder.LineOut
		state.Clear()
		state.Encoder.LineOut = lineOut
		Resume(resumeChan)
	}()

	//populate media file
	translatedPath := translatePath(job.Path, cfg.Local.PathMappings)
	if translatedPath != job.Path {
		_ = glg.Infof("translated job path %s -> %s", job.Path, translatedPath)
	}
	mediaFile := &media.File{Path: translatedPath, Name: job.Name, Subtitle: job.Subtitle, CustomParams: job.CustomParameters}
	err := mediaFile.Update()
	if err != nil {
		_ = glg.Errorf("couldn't parse media file: %s", err)
		return
	}
	_ = glg.Logf("input file: %s", mediaFile.Path)
	_ = glg.Logf("trimmed name: %s", mediaFile.OutName())
	jobLog.AddFileProperties(*mediaFile)

	// Year-aware duplicates: if the exact name already exists in the library but
	// the release year differs, rename to "Title (YYYY)" so the two films are
	// treated as separate. The later exact-name duplicate scan then matches the
	// suffixed name and the existing modules decide replacement.
	// The year-aware scan doubles as the duplicate scan: checkForDuplicates
	// returns the same matches the later duplicate check would find, unless a
	// year collision renamed the file (then the new name needs a fresh scan).
	var duplicates []media.File
	// year/dupeYear stay in scope for the replacement gate below.
	year := ""
	dupeYear := ""
	// identityProven is true when the descriptions already established that the
	// recording and the duplicate are the same work.
	identityProven := false
	if cfg.Local.YearAwareDupes && !media.HasYearSuffix(mediaFile.Name) {
		year = mediaFile.ExtractYearFromFile()
		if year == "" {
			// A missing year is no evidence of sameness. The duplicate scan still
			// runs; identity then rests on the mandatory description comparison.
			_ = glg.Infof("year-aware dupes: no release year for %s, identity rests on the description", mediaFile.Name)
		}
		var matches []media.File
		dupeYear, matches = findDuplicateYear(mediaFile, dataStore)
		duplicates = matches
		if len(matches) > 0 {
			if year != "" && dupeYear == year {
				jobLog.Add(fmt.Sprintf("Year-aware duplicate: same release year %s; treating as same work", year))
			} else {
				// Years differ, or one of them is unknown: that points away from
				// sameness, so the descriptions must decide. Unavailable
				// descriptions abort the job instead of falling through to the
				// quality modules.
				_ = glg.Infof("year-aware dupes: description comparison required (new year=%q, existing year=%q)", year, dupeYear)
				renamed, proven, ok := decideDuplicateIdentity(jobLog, mediaFile, matches[0], year, dupeYear)
				if !ok {
					return
				}
				if renamed {
					duplicates = nil // name changed, previous matches are stale
				} else {
					identityProven = proven
				}
			}
		}
	}

	// run single file modules
	jobLog.Add("")
	res := runModules(jobLog, *mediaFile)
	switch res {
	case comparator.DISC:
		appendJobTemplate(*job, jobLog, false)
		writeSkippedLog(mediaFile, jobLog, false)
		return
	}

	// check for duplicates and run modules.
	// duplicates is nil when the year-aware check did not run (disabled, name
	// already suffixed, no year) or renamed the file — only then rescan.
	var redirectDir *string = nil
	var obsoleteMovedLogPaths map[string]string = nil
	var obsoleteMovedFilePath map[string]string = nil
	// keptBothSourcePath is the library file a kept-both variant was derived from;
	// its metadata sidecar is copied onto the new variant after the encode.
	var keptBothSourcePath string
	if duplicates == nil {
		duplicates, err = checkForDuplicates(mediaFile)
		if err != nil {
			_ = glg.Errorf("duplicate scan failed, please fix. Pausing service to prevent unwanted behavior: %s", err)
			state.Paused = true
			state.PauseReason = consts.PAUSE_REASON_DUPLICATE_SCAN
			appendJobTemplate(*job, jobLog, false)
			writeSkippedLog(mediaFile, jobLog, false)
			return
		}
	}
	preferExactQualityDuplicate(duplicates, *mediaFile, cfg.Local.Ext)
	if dupeLen := len(duplicates); dupeLen > 0 {
		_ = glg.Infof("found %d duplicates, selecting preferred first", dupeLen)

		// check if duplicate file actually exists
		if _, err := os.Stat(duplicates[0].Path); os.IsNotExist(err) {
			_ = glg.Warnf("duplicate file %s doesn't exist on disk, skipping", duplicates[0].Path)
			appendJobTemplate(*job, jobLog, false)
			writeSkippedLog(mediaFile, jobLog, false)
			return
		}

		err = duplicates[0].Update()
		if err != nil {
			_ = glg.Warnf("couldn't parse duplicate log file: %s", err)
		}

		// run dupe file modules and prevent replacement if necessary
		jobLog.Add("")
		res, moduleName := runDupeModules(jobLog, *mediaFile, duplicates[0])

		// Quality decisions (resolution/audio) can be configured to keep both
		// versions instead of discarding the new one or replacing the old one.
		keepBoth := keepBothFor(res, moduleName, cfg.Shared.LowerQualityAction, cfg.Shared.HigherQualityAction)
		if keepBoth {
			keptBothSourcePath = duplicates[0].Path
			mediaFile.QualitySuffix = media.QualitySuffixFor(*mediaFile)
			outputName := mediaFile.OutName() + cfg.Local.Ext
			if existingPath := findExactDuplicatePath(duplicates, outputName); existingPath != "" {
				_ = glg.Infof("keeping both target already exists: %s", existingPath)
				jobLog.Add(fmt.Sprintf("Keeping both target already exists: %s", existingPath))
				keepBoth = false
				res = comparator.NOCH
			} else {
				_ = glg.Infof("keeping both: encoding %s as %s", mediaFile.Path, mediaFile.OutName())
				jobLog.Add(fmt.Sprintf("Keeping both: new file encoded as %s (%s action)", mediaFile.OutName(), moduleName))
				duplicateDir := filepath.Dir(duplicates[0].Path)
				redirectDir = &duplicateDir
			}
		}

		if !keepBoth {
			switch res {
			case comparator.DISC, comparator.NOCH:
				appendJobTemplate(*job, jobLog, true)
				writeSkippedLog(mediaFile, jobLog, false)
				if filepath.Dir(mediaFile.Path) == consts.EXIST_DIR {
					return
				}
				existDir := filepath.Join(filepath.Dir(mediaFile.Path), consts.EXIST_DIR)
				err, _ = moveMediaFile(*mediaFile, existDir, nil)
				if err != nil {
					_ = glg.Warnf("couldn't move source media file to exist directory, err: %s", err)
				}
				err, _ = moveLogs(*mediaFile, existDir, nil)
				if err != nil {
					_ = glg.Warnf("couldn't move source log files to exist directory, err: %s", err)
				}
				return
			}

			// res == REPL: the existing file would be destroyed. The release years
			// alone are no proof (equal, unknown, or already disproved), so demand
			// the description comparison before anything is moved.
			replaceAllowed := true
			if !identityProven {
				if year == "" {
					year = mediaFile.ExtractYearFromFile()
				}
				renamed, proven, ok := decideDuplicateIdentity(jobLog, mediaFile, duplicates[0], year, dupeYear)
				if !ok {
					return
				}
				if renamed {
					replaceAllowed = false
					jobLog.Add("Replacement withheld: existing file is a different work; encoding the recording under its new name")
					_ = glg.Infof("replacement withheld for %s: different work, encoding as %s", mediaFile.Name, mediaFile.OutName())
				} else if !proven {
					// No identity proof exists (e.g. both descriptions are
					// missing for metadata-less channels). Replacing the
					// existing file is refused; the job stays retryable.
					abortIdentityDecision(mediaFile, jobLog, "Replacement withheld: identity cannot be proven (descriptions missing); job aborted without moving source")
					return
				}
			}

			if replaceAllowed {
				// A replacement takes over the variant name of the file it
				// replaces: a quality-suffixed duplicate ("(720p, 5.1)") must be
				// re-encoded under that same suffix, otherwise the bare base name
				// collides with the other version kept beside it.
				mediaFile.QualitySuffix = media.QualitySuffixFromName(filepath.Base(duplicates[0].Path))
				// if dupe file is eligible for replacement, move it to the .obsolete dir
				obsoleteDir := filepath.Join(cfg.Local.ObsoletePath, consts.OBSOLETE_DIR)
				var errL error = nil
				var errM error
				errM, obsoleteMovedFilePath = moveMediaFile(duplicates[0], obsoleteDir, &moduleName)
				if errM != nil {
					// roll back media file move if log move fails to ensure nothing was moved erroneously
					// map is structured in "original path": "moved path" pairs, so swap directions to move back
					src := obsoleteMovedFilePath[duplicates[0].Path]
					errRollback := tools.MoppyFile(src, duplicates[0].Path, true)
					if errRollback != nil {
						msg := fmt.Sprintf("failed to roll back media file move for %s, err: %s", src, errRollback)
						glg.Error(msg)
						jobLog.Add(fmt.Sprintf("error: %s", msg))
					}
				} else {
					errL, obsoleteMovedLogPaths = moveLogs(duplicates[0], obsoleteDir, &moduleName)
					if errL != nil {
						// roll back log move if media file move fails to ensure nothing was moved erroneously
						// map is structured in "original path": "moved path" pairs, so swap directions to move back
						for dst, src := range obsoleteMovedLogPaths {
							errRollback := tools.MoppyFile(src, dst, true)
							if errRollback != nil {
								msg := fmt.Sprintf("failed to roll back media file move for %s, err: %s", src, errRollback)
								glg.Error(msg)
								jobLog.Add(fmt.Sprintf("error: %s", msg))
							}
						}
					}
				}

				// cancel operation if any move failed
				if errM != nil || errL != nil {
					msg := "can't continue without moving duplicate files, skipping job"
					_ = glg.Error(msg)
					jobLog.Add("error:")
					if errM != nil {
						jobLog.Add(fmt.Sprintf("error: %s", errM.Error()))
					}
					if errL != nil {
						jobLog.Add(fmt.Sprintf("error: %s", errL.Error()))
					}
					jobLog.Add(msg)
					appendJobTemplate(*job, jobLog, false)
					writeSkippedLog(mediaFile, jobLog, false)
					return
				}
				// when everything is successful, set the redirect dir to the dupe dir so the media file encode
				// destination is the same as the dupe file
				duplicateDir := filepath.Dir(duplicates[0].Path)
				redirectDir = &duplicateDir
			}
		}
	}

	jobLog.Add("")
	// encode with one retry that overwrites (in case the old one failed)
	_ = glg.Infof("encoding file %s", mediaFile.Path)
	_ = glg.Logf("media struct: %+v", *mediaFile)
	jobLog.Add("Encoder Info:")

	// invalidate cache in non-redis mode as it won't be recent anymore after encoding a job
	if !redis.Handle.Running() {
		cache.Instance().Library.Valid = false
	}

	previousEncoderLineOut = make([]string, 0)
	stats, err := encoder.Encode(*mediaFile, 0, 0, false, redirectDir)
	jobLog.Add(fmt.Sprintf("OutputPath: %s", state.Encoder.OutPath))

	if err != nil {
		isBricked := false
		if errors.Is(err, encoder.ErrNoTag) {
			jobLog.Add(fmt.Sprintf("no encoder config found for tag %s, file %s", mediaFile.Resolution.Tag, mediaFile.Path))
			isBricked = true
		} else if stats.ExitCode == 108 {
			_ = glg.Errorf("encoding of %s failed, err: %s (file already exists)", state.Encoder.OutPath, err)
			jobLog.Add("encode error: ffmpeg exit code 1 (file already exists)")
			isBricked = true
		} else if stats.ExitCode == 107 {
			if keptBothAlreadyPresent(stats.ExitCode, mediaFile.QualitySuffix) {
				// The kept-both version is already in the library: the recording is
				// a duplicate of a duplicate. Park it like any other duplicate
				// instead of failing the job (and possibly pausing the instance).
				_ = glg.Infof("kept-both target %s already exists, treating recording as duplicate", state.Encoder.OutPath)
				jobLog.Add(fmt.Sprintf("kept-both target already exists: %s", state.Encoder.OutPath))
				appendJobTemplate(*job, jobLog, true)
				writeSkippedLog(mediaFile, jobLog, false)
				if filepath.Dir(mediaFile.Path) != consts.EXIST_DIR {
					existDir := filepath.Join(filepath.Dir(mediaFile.Path), consts.EXIST_DIR)
					if errMove, _ := moveMediaFile(*mediaFile, existDir, nil); errMove != nil {
						_ = glg.Warnf("couldn't move source media file to exist directory, err: %s", errMove)
					}
					if errLogs, _ := moveLogs(*mediaFile, existDir, nil); errLogs != nil {
						_ = glg.Warnf("couldn't move source log files to exist directory, err: %s", errLogs)
					}
				}
				return
			}
			_ = glg.Errorf("encoding of %s failed, err: %s (file already exists)", state.Encoder.OutPath, err)
			jobLog.Add("encode error: os.IsNotExist returned false and overwrite has been disabled")
			isBricked = true
		}
		if isBricked {
			_ = glg.Infof("skipping file")
			appendJobTemplate(*job, jobLog, false)
			writeSkippedLog(mediaFile, jobLog, false)
			if redirectDir != nil {
				rollbackAllDupMoves(jobLog, obsoleteMovedFilePath, obsoleteMovedLogPaths)
			}
			if cfg.Local.PauseOnEncodeError {
				state.Paused = true
				state.PauseReason = consts.PAUSE_REASON_ENCODE_ERROR
			}
			return
		}

		// if the error is non bricking, attempt a re-encode
		_ = glg.Warnf("encode failed, retrying")
		// allow overwrite for retry to avoid it failing immediately
		var errRetry error
		previousEncoderLineOut = state.Encoder.LineOut
		stats, errRetry = encoder.Encode(*mediaFile, 0, 0, true, redirectDir)
		if errRetry != nil {
			_ = glg.Errorf("retrying encode failed. ffmpeg output has been appended to info log, file path: %s, err: %s", job.Path, errRetry)
			_ = glg.Infof("skipping file")
			jobLog.Add("Encode retry error: " + errRetry.Error())
			appendJobTemplate(*job, jobLog, false)
			writeSkippedLog(mediaFile, jobLog, true)
			if redirectDir != nil {
				rollbackAllDupMoves(jobLog, obsoleteMovedFilePath, obsoleteMovedLogPaths)
			}
			if cfg.Local.PauseOnEncodeError {
				state.Paused = true
				state.PauseReason = consts.PAUSE_REASON_ENCODE_ERROR
			}
			return
		}
	}

	_ = glg.Infof("encode to %s done in %s", stats.OutputPath, stats.Duration)
	jobLog.Add(fmt.Sprintf("Duration: %s", stats.Duration))
	jobLog.Add(fmt.Sprintf("Parameters: %s", stats.Call))
	_ = jobLog.AppendTo(filepath.Join(globalstate.ReflectionPath(), "log", "processed.log"), false, true)

	// sanitize log before appending encoding information to remove previous encoding data
	mediaFile.SanitizeLog()
	_ = jobLog.AppendTo(mediaFile.LogPaths[0], true, false)

	// move source files, cleanup
	doneDir := filepath.Join(filepath.Dir(mediaFile.Path), consts.DONE_DIR)
	err, _ = moveMediaFile(*mediaFile, doneDir, nil)
	if err != nil {
		_ = glg.Errorf("couldn't move source media file to done directory, err: %s", err)
	}
	err = copyLogsToEncOut(*mediaFile, filepath.Dir(stats.OutputPath))
	if err != nil {
		_ = glg.Errorf("couldn't copy source log files to encoded file directory, err: %s", err)
	}
	// A kept-both variant gets the existing library file's metadata sidecar.
	if keptBothSourcePath != "" {
		copyNfoSidecar(keptBothSourcePath, stats.OutputPath)
	}
	err, _ = moveLogs(*mediaFile, doneDir, nil)
	if err != nil {
		_ = glg.Errorf("couldn't move source media file to done directory, err: %s", err)
	}

	// broadcast job if redis is enabled
	if redis.Handle.Running() {
		_ = glg.Infof("redis: broadcasting job %s", stats.OutputPath)
		err := redis.Handle.PushMessage(stats.OutputPath)
		if err != nil {
			_ = glg.Warnf("redis: couldn't broadcast job, err: %s", err)
		}
	}
}

func Resume(resumeChan chan string) {
	select {
	case resumeChan <- consts.RESUME:
		_ = glg.Log("sending resume event")
	default:
		_ = glg.Log("resume event already waiting for consumption")
	}
}

// rolls back existing files to the original location
func rollbackAllDupMoves(jobLog *joblog.Data, fileRollbackPath map[string]string, logsRollbackPaths map[string]string) {
	// rollback file move
	// originally moves the file from the source to the destination, since we want to reverse the process we need to
	// switch the destination and source while iterating over the map
	for destination, source := range fileRollbackPath {
		err := tools.MoppyFile(source, destination, true)
		if err != nil {
			msg := fmt.Sprintf("couldn't rollback media file %s, err %s", source, err)
			glg.Error(msg)
			glg.Warnf("log files have not been rolled back due to previous failure")
			jobLog.Add(fmt.Sprintf("error: %s", msg))
			return
		}
	}
	// destination and source are switched because the logsRollbackPaths are outputted from moveLogs, which
	// originally moves them from the source to the destination, since we want to reverse the process we need to
	// switch the destination and source while iterating over the map
	for destination, source := range logsRollbackPaths {
		err := tools.MoppyFile(source, destination, true)
		if err != nil {
			msg := fmt.Sprintf("couldn't rollback log %s, err %s", source, err)
			glg.Error(msg)
			jobLog.Add(fmt.Sprintf("error: %s", msg))
		}
	}
}

func appendJobTemplate(job structs.Job, jobLog *joblog.Data, moved bool) {
	skipFlagPresent := false
	for _, line := range job.CustomParameters {
		if line == consts.MODULE_FLAG_SKIP {
			skipFlagPresent = true
			break
		}
	}
	if !skipFlagPresent {
		job.CustomParameters = append(job.CustomParameters, consts.MODULE_FLAG_SKIP)
	}
	if moved {
		job.Path = filepath.Join(filepath.Dir(job.Path), consts.EXIST_DIR, filepath.Base(job.Path))
	}
	bytes, err := json.MarshalIndent([]structs.Job{job}, "", "  ")
	if err != nil {
		_ = glg.Warnf("couldn't attach database job to job log, err %s", err)
	} else {
		jobLog.Add("Job Database Template: ")
		jobLog.Add(string(bytes))
	}
}

func appendFfmpegOutput(jobLog *joblog.Data, encoderState globalstate.Encoder) {
	jobLog.Add("FFmpeg Output:")
	hasData := false
	if len(previousEncoderLineOut) > 0 {
		jobLog.Add("Initial Attempt:")
		jobLog.Add(fmt.Sprintf("%v", previousEncoderLineOut))
		hasData = true
	}
	if len(encoderState.LineOut) > 0 {
		jobLog.Add("\nRetry attempt:")
		jobLog.Add(fmt.Sprintf("%v", encoderState.LineOut))
		hasData = true
	}
	if !hasData {
		jobLog.Add("No output")
	}
}

func runModules(jobLog *joblog.Data, fileNew media.File) string {
	jobLog.Add("Module Results:")
	if fileNew.AllowReplacement {
		jobLog.Add("AllowReplacement: manual user override")
		_ = glg.Info("modules: manual user override, allow replacement")
		return comparator.REPL
	}
	modules := comparator.InitStandaloneModules()
	for idx := range modules {
		name, result, message := modules[idx].Run(fileNew)
		_ = glg.Infof("%s: %s - %s", name, result, message)
		jobLog.Add(fmt.Sprintf("%s: %s - %s", name, result, message))

		switch result {
		case comparator.NOCH:
			continue
		case comparator.DISC:
			return comparator.DISC
		case comparator.REPL:
			return comparator.REPL
		}
	}
	return comparator.NOCH
}

func runDupeModules(jobLog *joblog.Data, fileNew media.File, fileDup media.File) (string, string) {
	jobLog.Add("Dupe Module Results:")
	jobLog.Add(fmt.Sprintf("DupPath: %s", fileDup.Path))
	if fileNew.AllowReplacement {
		jobLog.Add("AllowReplacement: manual user override")
		return comparator.REPL, "AllowReplacement"
	}
	modules := comparator.InitDupeModules()
	for idx := range modules {
		name, result, message := modules[idx].Run(fileNew, fileDup)
		_ = glg.Infof("%s: %s - %s", name, result, message)
		jobLog.Add(fmt.Sprintf("%s: %s - %s", name, result, message))

		switch result {
		case comparator.NOCH:
			continue
		case comparator.DISC:
			return comparator.DISC, name
		case comparator.REPL:
			state.Encoder.ReplacementReason = fmt.Sprintf("%s: %s - %s", name, result, message)
			return comparator.REPL, name
		}
	}
	return comparator.NOCH, "none"
}

// Writes the skipped logs to the skipped log file and the media file info log.
//
// If the withFfmpegOut flag is set, the ffmpeg output will be appended to the info log, but not to the skipped log.
func writeSkippedLog(mediaFile *media.File, jobLog *joblog.Data, withFfmpegOut bool) {
	mediaFile.LogPaths = append(mediaFile.LogPaths, mediaFile.Path+".INFO.log")
	infoLogPath := mediaFile.Path + ".INFO.log"
	if withFfmpegOut {
		jobLogWithFfmpeg := *jobLog
		appendFfmpegOutput(&jobLogWithFfmpeg, state.Encoder)
		_ = jobLogWithFfmpeg.AppendTo(infoLogPath, false, false)
	} else {
		_ = jobLog.AppendTo(infoLogPath, false, false)
	}
	_ = jobLog.AppendTo(filepath.Join(globalstate.ReflectionPath(), "log", "skipped.log"), false, true)
}

// Moves the mediafile to the dstDir location.
//
// If moduleName is specified, it will be appended to the filename.
//
// # Returns
//
// the new path of the file it was moved to
//
// In case of an error, the path will still be returned for rollback purposes, but the error will be non-nil
func moveMediaFile(file media.File, dstDir string, moduleName *string) (error, map[string]string) {
	if err := os.MkdirAll(dstDir, 0777); err != nil {
		_ = glg.Errorf("could not create destination directory %s: %s", dstDir, err)
		return err, nil
	}
	fileOut := strings.TrimSuffix(filepath.Base(file.Path), filepath.Ext(file.Path))
	if moduleName != nil {
		fileOut += " "
		fileOut += *moduleName
		fileOut += " " + time.Now().Format("2006-01-02 1504")
	}
	fileOut += filepath.Ext(file.Path)
	fileOut = filepath.Join(dstDir, fileOut)
	err := tools.MoppyFile(file.Path, fileOut, true)
	if err != nil {
		return err, map[string]string{file.Path: fileOut}
	}
	return nil, map[string]string{file.Path: fileOut}
}

// Moves the logs of the mediafile to the dstDir location.
//
// If moduleName is specified, it will be appended to the filename.
//
// # Returns the new paths of the file it was moved to as a map of old path to new path
//
// In case of an error, the path of the failed move will still be returned for rollback purposes
func moveLogs(file media.File, dstDir string, moduleName *string) (error, map[string]string) {
	if err := os.MkdirAll(dstDir, 0777); err != nil {
		_ = glg.Errorf("could not create destination directory %s: %s", dstDir, err)
		return err, nil
	}
	toMovePaths := make(map[string]string)
	for _, log := range file.LogPaths {
		logOut := strings.TrimSuffix(filepath.Base(log), filepath.Ext(log))
		if moduleName != nil {
			logOut += " "
			logOut += *moduleName
			logOut += " " + time.Now().Format("2006-01-02 1504")
		}
		logOut += filepath.Ext(log)
		logOut = filepath.Join(dstDir, logOut)
		toMovePaths[log] = logOut
	}
	for src, dst := range toMovePaths {
		err := tools.MoppyFile(src, dst, true)
		if err != nil {
			return err, map[string]string{src: dst}
		}
	}
	return nil, toMovePaths
}

// copyNfoSidecar copies the metadata sidecar (.nfo) of an existing library file
// to a newly produced variant, so "keep both" versions carry the same metadata.
// A missing sidecar is not an error — most library files have none at first.
func copyNfoSidecar(existingPath, newOutputPath string) {
	if existingPath == "" || newOutputPath == "" {
		return
	}
	src := strings.TrimSuffix(existingPath, filepath.Ext(existingPath)) + ".nfo"
	if _, err := os.Stat(src); err != nil {
		return
	}
	dst := strings.TrimSuffix(newOutputPath, filepath.Ext(newOutputPath)) + ".nfo"
	if err := tools.MoppyFile(src, dst, false); err != nil {
		_ = glg.Warnf("couldn't copy metadata sidecar %s to %s, err: %s", src, dst, err)
		return
	}
	_ = glg.Infof("copied metadata sidecar %s to %s", src, dst)
}

func copyLogsToEncOut(file media.File, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0777); err != nil {
		_ = glg.Errorf("could not create destination directory %s: %s", dstDir, err)
		return err
	}
	toMovePaths := make(map[string]string)
	for _, log := range file.LogPaths {
		logOut := file.OutName()
		logOut += filepath.Ext(log)
		logOut = filepath.Join(dstDir, logOut)
		toMovePaths[log] = logOut
	}
	for src, dst := range toMovePaths {
		err := tools.MoppyFile(src, dst, false)
		if err != nil {
			return err
		}
	}
	return nil
}

// checkForDuplicates retrieves all duplicates for the given file,
//
// given a slice of media paths that should be searched
func checkForDuplicates(file *media.File) ([]media.File, error) {
	cfg := config.Instance()
	state.FileWalker.Active = true
	defer func() {
		state.FileWalker.Active = false
	}()

	state.FileWalker.Position = 0
	state.FileWalker.LibSize = cfg.Local.EstimatedLibSize
	matches := make([]media.File, 0)

	libCache := &cache.Instance().Library
	pathsFingerprint := strings.Join(cfg.Local.MediaPaths, "\x00")

	// CacheLibScan=false: always scan the MediaPaths fresh. Under Docker the walk
	// is a direct local FS access (<1s), so caching only adds staleness bugs.
	if !cfg.Local.CacheLibScan {
		libCache.Valid = false
	} else {
		// If the configured MediaPaths changed since the cache was built, the cache is
		// stale even if the TTL has not expired: files in newly added paths would never
		// be seen as duplicates until a restart. Fingerprint the path list and
		// invalidate on change.
		if libCache.ScannedPaths != "" && libCache.ScannedPaths != pathsFingerprint {
			_ = glg.Infof("invalidating shared cache because MediaPaths changed")
			libCache.Valid = false
		}

		// if redis is enabled the cache lifetime is determined by ttl
		if redis.Get().Handle.Running() && (time.Now().Add(-cfg.Local.Redis.CacheTtl)).After(libCache.LastUpdate) {
			_ = glg.Infof("invalidating shared cache after %s due to ttl", cfg.Local.Redis.CacheTtl)
			libCache.Valid = false
		} else if !redis.Get().Handle.Running() && (time.Now().Add(-time.Minute * 5)).After(libCache.LastUpdate) {
			_ = glg.Infof("auto invalidating local lib cache after 5 minutes")
			libCache.Valid = false
		}
	}

	fillCache := false
	if !libCache.Valid {
		fillCache = true
		previousLength := len(libCache.Data)
		libCache.Data = make([]string, 0, previousLength)
		for idx, path := range cfg.Local.MediaPaths {
			state.FileWalker.Directory = path
			_ = glg.Infof("scanning directory (%d/%d): %s", idx+1, len(cfg.Local.MediaPaths), path)
			dir_matches, err := traverseDir(file, path, fillCache)
			if err != nil {
				return []media.File{}, err
			}
			matches = append(matches, dir_matches...)
		}
		libCache.Valid = true
		libCache.LastUpdate = time.Now()
		libCache.ScannedPaths = pathsFingerprint
		cfg.Local.EstimatedLibSize = state.FileWalker.Position
	} else {
		_ = glg.Infof("scanning via memcache")
		state.FileWalker.Directory = "mem cache"
		matches = append(matches, traverseMemCache(file, libCache)...)
	}
	state.FileWalker.Position = 0
	// save the config file to update the library size
	_ = config.Save()
	return matches, nil
}

// keptBothAlreadyPresent reports whether an encode stopped because the
// kept-both target already exists. Only applies when a quality suffix was set,
// so the ordinary "file already exists" error keeps its meaning.
func keptBothAlreadyPresent(exitCode int, qualitySuffix string) bool {
	return exitCode == 107 && qualitySuffix != ""
}

// keepBothFor reports whether the new recording should be encoded under a
// quality suffix instead of the default action. Only the quality modules
// (resolution/audio) participate: their DISC means "existing is better"
// (LowerQualityAction, default discard) and REPL means "new is better"
// (HigherQualityAction, default replace). Other modules keep their behaviour.
func keepBothFor(res, moduleName, lowerAction, higherAction string) bool {
	if moduleName != consts.MODULE_NAME_RESOLUTION && moduleName != consts.MODULE_NAME_AUDIO {
		return false
	}
	switch res {
	case comparator.DISC:
		return lowerAction == consts.QUALITY_ACTION_KEEP
	case comparator.REPL:
		return higherAction == consts.QUALITY_ACTION_KEEP
	}
	return false
}

type descriptionComparisonRequest struct {
	Left      string  `json:"left"`
	Right     string  `json:"right"`
	Threshold float64 `json:"threshold"`
}

type descriptionComparisonResponse struct {
	Score          float64 `json:"score"`
	Explanation    string  `json:"explanation"`
	UsedInstance   string  `json:"used_instance"`
	UsedURL        string  `json:"used_url"`
	UsedModel      string  `json:"used_model"`
	MaxTokens      int     `json:"max_tokens"`
	TokensUsed     int     `json:"tokens_used"`
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	FinishReason   string  `json:"finish_reason"`
}

// descriptionFor resolves the plot used for duplicate identity checks. The .txt
// Description= line is used when present; legacy recorder logs carry the plot
// only as plain text, so they go through movie_nfo_lib's extract_txt_metadata
// (llm_compare/extract_log.py) instead of a second Go implementation.
func descriptionFor(f media.File) string {
	if d := media.DescriptionFromMetadata(f.MetadataLog); d != "" {
		return d
	}
	description, err := libraryDescription(f.Path)
	if err != nil {
		_ = glg.Warnf("could not extract description for %s: %s", f.Path, err)
		return ""
	}
	return description
}

// libraryDescription runs the Python adapter that wraps
// movie_metadata.metadata.extract_txt_metadata, so .txt/.log parsing stays in
// one place.
func libraryDescription(path string) (string, error) {
	script := filepath.Join("/opt/avior-go-llm-compare", "extract_log.py")
	if adapter := os.Getenv("AVIOR_LLM_ADAPTER"); adapter != "" {
		script = filepath.Join(filepath.Dir(adapter), "extract_log.py")
	}
	basePath := strings.TrimSuffix(path, filepath.Ext(path))
	reqBody, err := json.Marshal(map[string]string{"base_path": basePath})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", script)
	cmd.Stdin = strings.NewReader(string(reqBody) + "\n")
	out, err := cmd.Output()
	if err != nil {
		reason := err.Error()
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			reason += ": " + strings.TrimSpace(string(exitErr.Stderr))
		}
		return "", fmt.Errorf("log metadata adapter failed: %s", reason)
	}
	var response struct {
		Description string `json:"description"`
	}
	if err := json.Unmarshal(out, &response); err != nil {
		return "", fmt.Errorf("invalid log metadata adapter response: %w", err)
	}
	return response.Description, nil
}

// decideDuplicateIdentity resolves a same-name duplicate whose release years do
// not settle identity (they differ, or one is missing). The description
// comparison is mandatory: when exactly one description is unavailable, or the
// LLM comparison fails, the job is aborted and the source stays where it is.
// When both descriptions are missing (channels without EPG text), identity
// cannot be decided either way: the job continues to the quality modules with
// proven=false, and an actual replacement is refused later. A different plot
// means a different work: the new recording gets its release year appended so
// it is encoded under its own name. renamed reports whether the name changed;
// proven reports whether the descriptions established sameness; ok is false
// when the job must stop.
func decideDuplicateIdentity(jobLog *joblog.Data, mediaFile *media.File, existing media.File, year, dupeYear string) (renamed bool, proven bool, ok bool) {
	if err := existing.Update(); err != nil {
		_ = glg.Warnf("could not read existing duplicate metadata: %s", err)
	}
	left, right := descriptionFor(*mediaFile), descriptionFor(existing)
	if left == "" && right == "" {
		_ = glg.Infof("year-aware dupes: both descriptions missing for %s, identity unproven; continuing to duplicate quality checks", mediaFile.Name)
		jobLog.Add("Description comparison not possible (both descriptions missing); identity unproven, continuing duplicate quality checks")
		return false, false, true
	}
	if left == "" || right == "" {
		abortIdentityDecision(mediaFile, jobLog, fmt.Sprintf("Description comparison not possible (new description present=%t, existing present=%t); job aborted without moving source", left != "", right != ""))
		return false, false, false
	}
	sameDescription, score, reason, err := compareDescriptions(left, right)
	if err != nil {
		abortIdentityDecision(mediaFile, jobLog, fmt.Sprintf("Description comparison failed; job aborted without moving source: %s", reason))
		return false, false, false
	}
	jobLog.Add(fmt.Sprintf("Description comparison: score %.3f; content matched=%t; %s", score, sameDescription, reason))
	if sameDescription {
		_ = glg.Infof("year-aware dupes: descriptions identify existing content (score %.3f); keeping original name", score)
		jobLog.Add("Year-aware decision: same content; keeping original name and continuing duplicate quality checks")
		return false, true, true
	}
	if year == "" {
		abortIdentityDecision(mediaFile, jobLog, fmt.Sprintf("Different content but no release year to suffix (existing year=%q); job aborted without moving source", dupeYear))
		return false, false, false
	}
	_ = glg.Infof("year collision: appending (%s) to %s (existing year=%q; description score %.3f)", year, mediaFile.Name, dupeYear, score)
	appendReleaseYear(mediaFile, year)
	jobLog.Add(fmt.Sprintf("Year collision: renamed to %s (existing year=%q, description score %.3f)", mediaFile.OutName(), dupeYear, score))
	return true, false, true
}

// abortIdentityDecision records why duplicate identity could not be resolved and
// leaves the job retryable: the source is not moved, and the reason is written to
// main.log, the movie .log and the .INFO.log next to the recording.
func abortIdentityDecision(mediaFile *media.File, jobLog *joblog.Data, message string) {
	_ = glg.Errorf("%s", message)
	jobLog.Add(message)
	if len(mediaFile.LogPaths) > 0 {
		_ = jobLog.AppendTo(mediaFile.LogPaths[0], true, false)
	}
	writeSkippedLog(mediaFile, jobLog, false)
}

func compareDescriptions(left, right string) (bool, float64, string, error) {
	if media.DescriptionsEquivalent(left, right) {
		return true, 1, "normalized description match", nil
	}
	if strings.TrimSpace(left) == "" || strings.TrimSpace(right) == "" {
		return false, 0, "description missing", nil
	}
	adapter := os.Getenv("AVIOR_LLM_ADAPTER")
	if adapter == "" {
		return false, 0, "LLM adapter not configured", nil
	}
	threshold := config.Instance().Shared.DescriptionSimilarityThreshold
	if threshold < 0 || threshold > 1 {
		return false, 0, "invalid description similarity threshold", fmt.Errorf("description similarity threshold %.3f outside [0,1]", threshold)
	}
	reqBody, err := json.Marshal(descriptionComparisonRequest{Left: left, Right: right, Threshold: threshold})
	if err != nil {
		return false, 0, "request encoding failed", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", adapter)
	cmd.Stdin = strings.NewReader(string(reqBody) + "\n")
	out, err := cmd.Output()
	if err != nil {
		reason := "LLM adapter failed: " + err.Error()
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			stderr := strings.TrimSpace(string(exitErr.Stderr))
			_ = glg.Warnf("description comparison adapter stderr: %s", stderr)
			reason += ": " + stderr
		}
		return false, 0, reason, err
	}
	var response descriptionComparisonResponse
	if err := json.Unmarshal(out, &response); err != nil {
		return false, 0, "invalid LLM adapter response", err
	}
	_ = glg.Infof("description comparison result: instance=%s, url=%s, model=%s, max_tokens=%d, tokens_used=%d, elapsed=%.3fs, finish=%s, score=%.3f", response.UsedInstance, response.UsedURL, response.UsedModel, response.MaxTokens, response.TokensUsed, response.ElapsedSeconds, response.FinishReason, response.Score)
	if response.Score < 0 || response.Score > 1 {
		return false, response.Score, response.Explanation, fmt.Errorf("LLM score %.3f outside [0,1]", response.Score)
	}
	return response.Score > threshold, response.Score, response.Explanation, nil
}

func appendReleaseYear(file *media.File, year string) {
	if file == nil || strings.TrimSpace(year) == "" {
		return
	}
	suffix := " (" + strings.TrimSpace(year) + ")"
	if strings.TrimSpace(file.Subtitle) != "" {
		file.Subtitle = strings.TrimSpace(file.Subtitle) + suffix
		return
	}
	file.Name = strings.TrimSpace(file.Name) + suffix
}

func duplicateNameMatch(candidate, existing, extension string) bool {
	candidateExt := filepath.Ext(candidate)
	existingExt := filepath.Ext(existing)
	if !strings.EqualFold(candidateExt, extension) || !strings.EqualFold(existingExt, extension) {
		return false
	}
	// Strip configured framing prefixes and module suffixes before comparing, so
	// "Terra X - Mars" and "Mars" count as the same work (see
	// Shared.DuplicateStripPatterns).
	patterns := config.Instance().Shared.DuplicateStripPatterns
	return media.DuplicateKeyFor(candidate, patterns) == media.DuplicateKeyFor(existing, patterns)
}

func findExactDuplicatePath(duplicates []media.File, outputName string) string {
	for _, duplicate := range duplicates {
		if strings.EqualFold(filepath.Base(duplicate.Path), outputName) {
			return duplicate.Path
		}
	}
	return ""
}

func preferExactQualityDuplicate(duplicates []media.File, file media.File, extension string) {
	qualitySuffix := media.QualitySuffixFor(file)
	if qualitySuffix == "" {
		return
	}
	targetName := file.OutName() + " (" + qualitySuffix + ")" + extension
	existingPath := findExactDuplicatePath(duplicates, targetName)
	if existingPath == "" {
		return
	}
	for idx := range duplicates {
		if duplicates[idx].Path == existingPath {
			duplicates[0], duplicates[idx] = duplicates[idx], duplicates[0]
			return
		}
	}
}

func traverseMemCache(file *media.File, libCache *cache.Library) []media.File {
	matches := make([]media.File, 0)
	for _, path := range libCache.Data {
		if duplicateNameMatch(file.OutName()+config.Instance().Local.Ext, filepath.Base(path), config.Instance().Local.Ext) {
			_ = glg.Infof("found duplicate: %s", path)
			duplicate := &media.File{Path: path}
			matches = append(matches, *duplicate)
		}
		if state.FileWalker.Position%1000 == 0 {
			_ = glg.Logf("current dir: %s, position: %d/%d",
				filepath.Dir(path), state.FileWalker.Position, state.FileWalker.LibSize)
		}
		state.FileWalker.Position++
	}
	return matches
}

func traverseDir(file *media.File, path string, fillCache bool) ([]media.File, error) {
	matches := make([]media.File, 0)
	err := godirwalk.Walk(path, &godirwalk.Options{
		Unsorted: true,
		Callback: func(path string, de *godirwalk.Dirent) error {
			if de.IsDir() && strings.HasPrefix(de.Name(), ".") {
				return errors.New("directory ignored")
			}
			if !de.IsDir() && duplicateNameMatch(file.OutName()+config.Instance().Local.Ext, de.Name(), config.Instance().Local.Ext) {
				duplicate := &media.File{Path: path}
				_ = glg.Infof("found duplicate: %s", path)
				matches = append(matches, *duplicate)
			}
			if !de.IsDir() && strings.HasSuffix(de.Name(), config.Instance().Local.Ext) {
				if state.FileWalker.Position%1000 == 0 {
					_ = glg.Logf("current dir: %s, position: %d/%d",
						filepath.Dir(path), state.FileWalker.Position, state.FileWalker.LibSize)
				}
				state.FileWalker.Position++
				if fillCache {
					libCache := &cache.Instance().Library
					libCache.Data = append(libCache.Data, path)
				}
			}
			return nil
		},
		ErrorCallback: func(path string, err error) godirwalk.ErrorAction {
			if err != nil && err.Error() != "directory ignored" {
				_ = glg.Warnf("could not read %s, skipping: %s", path, err)
			}
			return godirwalk.SkipNode
		},
	})
	if err != nil {
		_ = glg.Errorf("error traversing directory %s: %s", path, err)
		return nil, err
	}
	return matches, nil
}

// findDuplicateYear runs the normalized-name duplicate scan for file and
// returns the release year of the first found duplicate (from its .txt/.log via
// ExtractYearFromFile, or from a " (YYYY)" suffix in its filename), plus the
// full duplicate match list. The year is "" when no duplicate exists or no year
// can be determined; the matches let the caller skip a second duplicate scan.
func findDuplicateYear(file *media.File, dataStore *db.DataStore) (string, []media.File) {
	duplicates, err := checkForDuplicates(file)
	if err != nil {
		_ = glg.Warnf("year collision scan failed for %s: %s", file.Path, err)
		return "", nil
	}
	if len(duplicates) == 0 {
		_ = glg.Infof("year-aware dupes: no normalized-name duplicate for %s", file.OutName()+config.Instance().Local.Ext)
		return "", duplicates
	}
	dupe := duplicates[0]
	_ = glg.Infof("year-aware dupes: normalized-name duplicate: candidate=%s, existing=%s", file.OutName()+config.Instance().Local.Ext, dupe.Path)
	// A year suffix in the filename is the cheapest, most reliable source.
	if y := media.YearFromSuffix(filepath.Base(dupe.Path)); y != "" {
		_ = glg.Infof("year-aware dupes: existing duplicate %s -> year %s from filename suffix", dupe.Path, y)
		return y, duplicates
	}
	if err := dupe.Update(); err != nil {
		_ = glg.Warnf("couldn't parse duplicate log file for year: %s (existing=%s)", err, dupe.Path)
	}
	year := dupe.ExtractYearFromFile()
	if year == "" {
		_ = glg.Infof("year-aware dupes: existing duplicate %s has unknown year", dupe.Path)
	} else {
		_ = glg.Infof("year-aware dupes: existing duplicate %s -> year %s from metadata", dupe.Path, year)
	}
	return year, duplicates
}
