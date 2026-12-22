package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const diagnosticRetention = 30 * 24 * time.Hour

type diagnosticRetentionRecord struct {
	SettledAt  string   `json:"settled_at"`
	Executions []string `json:"executions,omitempty"`
}

type retentionIndex map[string]diagnosticRetentionRecord

func rememberDiagnosticRetention(s *Store) {
	if s.Retention == nil {
		s.Retention = retentionIndex{}
	}
	for id, run := range s.Runs {
		at := diagnosticsSettledAt(run)
		record, exists := s.Retention[id]
		if at.IsZero() {
			if exists {
				if settled, err := time.Parse(time.RFC3339Nano, record.SettledAt); err == nil {
					recordDiagnosticRetention(s, id, run, settled)
				}
			}
			continue
		}
		if exists && diagnosticRetentionMatchesRun(run, record) {
			continue
		}
		if !exists && diagnosticsExpired(run, time.Now()) {
			continue
		}
		recordDiagnosticRetention(s, id, run, at)
	}
}

func recordDiagnosticRetention(s *Store, id string, run *Run, at time.Time) {
	ids := currentDiagnosticExecutions(run)
	if previous, ok := s.Retention[id]; ok {
		for _, execution := range previous.Executions {
			ids = append(ids, execution)
		}
	}
	slices.Sort(ids)
	s.Retention[id] = diagnosticRetentionRecord{SettledAt: at.UTC().Format(time.RFC3339Nano), Executions: slices.Compact(ids)}
}

func replaceDiagnosticRetention(s *Store, id string, run *Run, at time.Time) {
	s.Retention[id] = diagnosticRetentionRecord{SettledAt: at.UTC().Format(time.RFC3339Nano), Executions: currentDiagnosticExecutions(run)}
}

func currentDiagnosticExecutions(run *Run) []string {
	var ids []string
	for execution := range runExecutionIDs(run) {
		if execution != "" {
			ids = append(ids, execution)
		}
	}
	slices.Sort(ids)
	return ids
}

func diagnosticsSettledAt(r *Run) time.Time {
	if r == nil || r.Recovery != nil || r.Status == "running" || r.Status == "cancelling" || r.Status == "writing" || r.Status == "recovery-required" || r.Status == "unknown-outcome" || r.Status == "paused" || r.Status == "needs-decision" {
		return time.Time{}
	}
	if r.SettledAt != "" {
		at, _ := time.Parse(time.RFC3339Nano, r.SettledAt)
		return at
	}
	if r.Pipeline != nil {
		if r.Pipeline.Active != nil || r.Pipeline.Status == "running" || r.Pipeline.Status == "recovery-required" || r.Pipeline.Status == "unknown-outcome" {
			return time.Time{}
		}
		for i := len(r.Pipeline.Stages) - 1; i >= 0; i-- {
			if r.Pipeline.Stages[i].FinishedAt != "" {
				at, _ := time.Parse(time.RFC3339Nano, r.Pipeline.Stages[i].FinishedAt)
				return at
			}
		}
		return time.Time{}
	}
	if r.Review == nil || r.Review.Status == "running" || r.Review.Status == "paused" || r.Review.Status == "unknown-outcome" || r.Review.StartedAt.IsZero() || r.Review.Usage.WallMS <= 0 {
		return time.Time{}
	}
	return r.Review.StartedAt.Add(time.Duration(r.Review.Usage.WallMS) * time.Millisecond)
}

func diagnosticsExpired(r *Run, now time.Time) bool {
	settled := diagnosticsSettledAt(r)
	return !settled.IsZero() && !now.Before(settled.Add(diagnosticRetention))
}

func diagnosticRetentionSettledAtMatchesRun(r *Run, record diagnosticRetentionRecord) bool {
	settled := diagnosticsSettledAt(r)
	return !settled.IsZero() && settled.UTC().Format(time.RFC3339Nano) == record.SettledAt
}

func diagnosticRetentionMatchesRun(r *Run, record diagnosticRetentionRecord) bool {
	if !diagnosticRetentionSettledAtMatchesRun(r, record) {
		return false
	}
	recorded := make(map[string]bool, len(record.Executions))
	for _, id := range record.Executions {
		recorded[id] = true
	}
	for id := range runExecutionIDs(r) {
		if id == "" {
			continue
		}
		if !recorded[id] {
			return false
		}
		delete(recorded, id)
	}
	return len(recorded) == 0
}

func cleanupDiagnostics(home string, s *Store, now time.Time) ([]string, error) {
	if s == nil {
		return nil, nil
	}
	runs := make(map[string]*Run, len(s.Runs))
	for id, run := range s.Runs {
		runs[id] = run
	}
	historyDir := filepath.Join(home, "history", "runs")
	var entries []os.DirEntry
	var err error
	if safeDirectory(historyDir) {
		entries, err = os.ReadDir(historyDir)
	}
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		path := filepath.Join(home, "history", "runs", entry.Name())
		info, infoErr := os.Lstat(path)
		if infoErr != nil || !info.Mode().IsRegular() || entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			continue
		}
		var run Run
		if json.Unmarshal(data, &run) == nil && run.ID != "" && entry.Name() == Digest(run.ID)+".json" {
			if _, exists := runs[run.ID]; !exists {
				runs[run.ID] = &run
			}
		}
	}
	var errs []error
	var finished []string
	for id, record := range s.Retention {
		if _, exists := runs[id]; exists {
			continue
		}
		settled, parseErr := time.Parse(time.RFC3339Nano, record.SettledAt)
		if parseErr != nil || now.Before(settled.Add(diagnosticRetention)) {
			continue
		}
		runs[id] = &Run{ID: id, Status: "complete", SettledAt: record.SettledAt}
	}
	for id, run := range runs {
		if id == "" || id == "." || id == ".." || filepath.Base(id) != id || strings.ContainsAny(id, `/\\`) {
			continue
		}
		initialErrors := len(errs)
		pending := false
		record, recorded := s.Retention[id]
		if recorded {
			if _, active := s.Runs[id]; active && !diagnosticRetentionSettledAtMatchesRun(run, record) {
				continue
			}
			settled, parseErr := time.Parse(time.RFC3339Nano, record.SettledAt)
			if parseErr != nil || now.Before(settled.Add(diagnosticRetention)) {
				continue
			}
		} else if !diagnosticsExpired(run, now) {
			continue
		}
		cleaned := func() bool {
			stateCommitMu.Lock()
			defer stateCommitMu.Unlock()
			matches, stateErr := cleanupStateMatches(home, s, id)
			if stateErr != nil {
				errs = append(errs, stateErr)
				return false
			}
			if !matches {
				return false
			}
			transcriptLock.Lock()
			if err := removeKnownFile(filepath.Join(home, "transcripts", id+".log")); err != nil {
				errs = append(errs, err)
			}
			transcriptLock.Unlock()
			logLock.Lock()
			for _, step := range []string{"review", "repair", "sync", "test", "docs", "lint", "push", "pr", "ci"} {
				if err := removeKnownFile(filepath.Join(home, "logs", id, step+".log")); err != nil {
					errs = append(errs, err)
				}
			}
			logLock.Unlock()
			ids := runExecutionIDs(run)
			for _, execution := range record.Executions {
				ids[execution] = true
			}
			for execution := range ids {
				if execution == "" || strings.ContainsAny(execution, `/\\*?[]`) {
					continue
				}
				executorDir := filepath.Join(home, "executors")
				if !safeDirectory(executorDir) {
					if _, err := os.Lstat(executorDir); !os.IsNotExist(err) {
						pending = true
					}
					continue
				}
				pattern := filepath.Join(executorDir, execution+".*.json")
				records, _ := filepath.Glob(pattern)
				for _, recordPath := range records {
					base := strings.TrimSuffix(recordPath, ".json")
					if !regularFile(recordPath) || !executorRecordName(executorDir, execution, recordPath) {
						continue
					}
					var record struct {
						Reaped bool `json:"reaped"`
					}
					recordData, readErr := os.ReadFile(recordPath)
					if readErr != nil || json.Unmarshal(recordData, &record) != nil || !record.Reaped {
						pending = true
						continue
					}
					lease := base + ".lease"
					if regularFile(lease) && executorLeaseHeld(lease) {
						pending = true
						continue
					}
					clean := true
					for _, suffix := range []string{".out", ".err"} {
						if err := removeKnownFile(base + suffix); err != nil {
							errs = append(errs, err)
							clean = false
						}
					}
					if clean {
						if err := removeKnownFile(lease); err != nil {
							errs = append(errs, err)
							clean = false
						}
					}
					if clean {
						if err := removeKnownFile(recordPath); err != nil {
							errs = append(errs, err)
						}
					}
				}
			}
			return true
		}()
		if !cleaned {
			continue
		}
		if recorded && !pending && len(errs) == initialErrors {
			finished = append(finished, id)
		}
	}
	return finished, errors.Join(errs...)
}

func cleanupStateMatches(home string, snapshot *Store, id string) (bool, error) {
	if _, err := os.Lstat(filepath.Join(home, "state.json")); os.IsNotExist(err) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	current, err := load(home)
	if err != nil {
		return false, err
	}
	startedRecord, startedRecorded := snapshot.Retention[id]
	currentRecord, currentRecorded := current.Retention[id]
	if startedRecorded != currentRecorded || startedRecorded && (startedRecord.SettledAt != currentRecord.SettledAt || !slices.Equal(startedRecord.Executions, currentRecord.Executions)) {
		return false, nil
	}
	startedRun, startedPresent := snapshot.Runs[id]
	currentRun, currentPresent := current.Runs[id]
	if startedPresent != currentPresent {
		return false, nil
	}
	if startedPresent && (!diagnosticsSettledAt(startedRun).Equal(diagnosticsSettledAt(currentRun)) || !slices.Equal(currentDiagnosticExecutions(startedRun), currentDiagnosticExecutions(currentRun))) {
		return false, nil
	}
	return true, nil
}

func runExecutionIDs(r *Run) map[string]bool {
	ids := map[string]bool{}
	for _, attempt := range r.Attempts {
		ids[attempt.Execution] = true
	}
	for _, repair := range r.PriorRepairs {
		ids[repair.ID] = true
	}
	for _, recovery := range r.Recoveries {
		ids[recovery.Execution] = true
	}
	if r.Review != nil {
		ids[r.Review.ID] = true
		addShardExecutions(ids, r.Review.Shards)
		for id := range r.Review.InputDigests {
			ids[id] = true
		}
	}
	addShardExecutions(ids, r.PriorShards)
	if r.Repair != nil {
		ids[r.Repair.ID] = true
	}
	if r.Pipeline != nil {
		for _, stage := range r.Pipeline.Stages {
			for _, id := range stage.Executions {
				ids[id] = true
			}
		}
		for _, x := range r.Pipeline.Reviews {
			ids[x.ID] = true
			addShardExecutions(ids, x.Shards)
			for id := range x.InputDigests {
				ids[id] = true
			}
		}
		for _, x := range r.Pipeline.Repairs {
			ids[x.ID] = true
		}
	}
	return ids
}

func addShardExecutions(ids map[string]bool, shards *ShardReview) {
	if shards == nil {
		return
	}
	if shards.Boundary != nil {
		for _, id := range shards.Boundary.Executions {
			ids[id] = true
		}
	}
	for _, shard := range shards.Shards {
		for _, id := range shard.Executions {
			ids[id] = true
		}
	}
}

func removeKnownFile(path string) (retErr error) {
	if !safeDirectory(filepath.Dir(path)) {
		return nil
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if filepath.Ext(path) == ".lease" {
		f, openErr := os.OpenFile(path, os.O_RDWR, 0600)
		if openErr != nil {
			return openErr
		}
		defer func() { retErr = errors.Join(retErr, f.Close()) }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return errors.New("executor lease is held")
		}
		defer func() { retErr = errors.Join(retErr, syscall.Flock(int(f.Fd()), syscall.LOCK_UN)) }()
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func safeDirectory(path string) bool {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	for current := absolute; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		parent := filepath.Dir(current)
		if parent == current {
			return true
		}
	}
}

func executorRecordName(dir, execution, path string) bool {
	name := strings.TrimSuffix(filepath.Base(path), ".json")
	prefix := execution + "."
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	index := strings.TrimPrefix(name, prefix)
	if index == "" {
		return false
	}
	for _, r := range index {
		if r < '0' || r > '9' {
			return false
		}
	}
	return filepath.Dir(path) == dir
}

func regularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func executorLeaseHeld(path string) bool {
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return true
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return true
	}
	unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	closeErr := f.Close()
	return errors.Join(unlockErr, closeErr) != nil
}
