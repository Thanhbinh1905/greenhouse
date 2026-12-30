package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestDaemonStartupAutomaticallyCleansExpiredDiagnostics(t *testing.T) {
	t.Parallel()
	bin, repo, home, prepared := prepareFixture(t)
	admitted := mutate(t, bin, repo, home, prepared, "review", "retention-review", nil)
	if admitted["outcome"] != "ok" {
		t.Fatal(admitted)
	}
	settled := waitReview(t, bin, repo, home)
	id := settled["run_id"].(string)
	stopDaemonAndWait(t, home)
	statePath := filepath.Join(home, "state.json")
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var store Store
	if err := json.Unmarshal(data, &store); err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	store.Runs[id].SettledAt = old
	data, err = json.Marshal(&store)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(home, "transcripts", id+".log"), filepath.Join(home, "logs", id, "review.log")} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("expired diagnostic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`); got["outcome"] != "ok" {
		t.Fatal(got)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, transcriptErr := os.Lstat(filepath.Join(home, "transcripts", id+".log"))
		_, logErr := os.Lstat(filepath.Join(home, "logs", id, "review.log"))
		data, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var current Store
		if err := json.Unmarshal(data, &current); err != nil {
			t.Fatal(err)
		}
		if os.IsNotExist(transcriptErr) && os.IsNotExist(logErr) && current.Retention[id].SettledAt == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, path := range []string{filepath.Join(home, "transcripts", id+".log"), filepath.Join(home, "logs", id, "review.log")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("startup retained expired artifact %s: %v", path, err)
		}
	}
	stopDaemonAndWait(t, home)
}

func TestCleanupDiagnosticsRemovesOnlyExpiredSettledRunArtifacts(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	old := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	recent := now.Add(-29 * 24 * time.Hour).Format(time.RFC3339Nano)
	s := &Store{home: home, Runs: map[string]*Run{
		"old":    {ID: "old", Status: "clean-review", SettledAt: old, Review: &Execution{ID: "execution-old", Status: "clean-review", StartedAt: now.Add(-32 * 24 * time.Hour)}, Attempts: []Attempt{{Execution: "active-execution"}}},
		"recent": {ID: "recent", Status: "clean-review", SettledAt: recent, Review: &Execution{ID: "execution-recent", Status: "clean-review", StartedAt: now.Add(-29 * 24 * time.Hour)}},
		"active": {ID: "active", Status: "running", Review: &Execution{ID: "execution-active", Status: "running", StartedAt: now.Add(-40 * 24 * time.Hour)}},
	}}
	for _, run := range []string{"old", "recent", "active"} {
		for _, path := range []string{
			filepath.Join("logs", run, "review.log"),
			filepath.Join("transcripts", run+".log"),
			filepath.Join("executors", "execution-"+run+".0.json"),
			filepath.Join("executors", "execution-"+run+".0.out"),
			filepath.Join("executors", "execution-"+run+".0.err"),
			filepath.Join("executors", "execution-"+run+".0.lease"),
		} {
			full := filepath.Join(home, path)
			if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
				t.Fatal(err)
			}
			content := []byte("diagnostic")
			if filepath.Ext(full) == ".json" {
				content = []byte(`{"reaped":true}`)
			}
			if err := os.WriteFile(full, content, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	unknown := filepath.Join(home, "logs", "old", "unknown.bin")
	if err := os.WriteFile(unknown, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "transcripts", "old-link.log")
	if err := os.Symlink(filepath.Join(home, "logs", "old", "unknown.bin"), link); err != nil {
		t.Fatal(err)
	}
	activeLease := filepath.Join(home, "executors", "active-execution.0.lease")
	if err := os.WriteFile(filepath.Join(home, "executors", "active-execution.0.json"), []byte(`{"reaped":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeLease, nil, 0600); err != nil {
		t.Fatal(err)
	}
	lease, err := os.OpenFile(activeLease, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Flock(int(lease.Fd()), syscall.LOCK_UN); _ = lease.Close() })
	s.Retention = retentionIndex{"old": {SettledAt: old, Executions: []string{"execution-old", "active-execution"}}, "recent": {SettledAt: recent, Executions: []string{"execution-recent"}}}
	if _, err := cleanupDiagnostics(home, s, now); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"logs/old/review.log", "transcripts/old.log", "executors/execution-old.0.json", "executors/execution-old.0.out", "executors/execution-old.0.err", "executors/execution-old.0.lease"} {
		if _, err := os.Lstat(filepath.Join(home, path)); !os.IsNotExist(err) {
			t.Errorf("expired artifact %s remains: %v", path, err)
		}
	}
	for _, path := range []string{"logs/recent/review.log", "transcripts/recent.log", "logs/active/review.log", "transcripts/active.log", "logs/old/unknown.bin", "transcripts/old-link.log", "executors/active-execution.0.json", "executors/active-execution.0.lease"} {
		if _, err := os.Lstat(filepath.Join(home, path)); err != nil {
			t.Errorf("preserved artifact %s missing: %v", path, err)
		}
	}
	if _, err := cleanupDiagnostics(home, s, now); err != nil {
		t.Fatalf("repeated cleanup: %v", err)
	}
}

func TestDiagnosticRetentionIndexSurvivesRestartAndRunPruning(t *testing.T) {
	home := t.TempDir()
	store, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	settled := time.Now().UTC().Add(-29 * 24 * time.Hour).Format(time.RFC3339Nano)
	store.Runs["retained-run"] = &Run{ID: "retained-run", Input: "input", Token: "token", Candidate: "head", Status: "complete", Configs: []Snapshot{{ID: "config"}}, SettledAt: settled, Pipeline: &Pipeline{Status: "complete", Stages: []StageResult{{Name: "review", Status: "passed", FinishedAt: settled}}}}
	if err := persist(home, store); err != nil {
		t.Fatal(err)
	}
	restarted, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	record, ok := restarted.Retention["retained-run"]
	if !ok || record.SettledAt != settled {
		t.Fatalf("retention evidence did not survive restart: %+v", record)
	}
	delete(restarted.Runs, "retained-run")
	if _, err := cleanupDiagnostics(home, restarted, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupDiagnosticsDropsRetentionRecordAfterArtifactsAreGone(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	settled := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	s := &Store{Runs: map[string]*Run{}, Retention: retentionIndex{"expired": {SettledAt: settled, Executions: []string{"execution"}}}}
	transcript := filepath.Join(home, "transcripts", "expired.log")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("expired"), 0600); err != nil {
		t.Fatal(err)
	}
	executor := filepath.Join(home, "executors", "execution.0.json")
	if err := os.MkdirAll(filepath.Dir(executor), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executor, []byte(`{"reaped":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	finished, err := cleanupDiagnostics(home, s, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 0 {
		t.Fatal("cleanup completed an ID with an unreaped executor")
	}
	if _, ok := s.Retention["expired"]; !ok {
		t.Fatal("retention record dropped while an executor was not reaped")
	}
	if err := os.WriteFile(executor, []byte(`{"reaped":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	finished, err = cleanupDiagnostics(home, s, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != "expired" {
		t.Fatalf("finished IDs = %v, want expired", finished)
	}
	if _, ok := s.Retention["expired"]; !ok {
		t.Fatal("cleanup changed the snapshot retention index")
	}
	missingExecutorHome := t.TempDir()
	missingExecutor := &Store{Runs: map[string]*Run{}, Retention: retentionIndex{"missing-executor": {SettledAt: settled, Executions: []string{"missing"}}}}
	finished, err = cleanupDiagnostics(missingExecutorHome, missingExecutor, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != "missing-executor" {
		t.Fatalf("finished IDs = %v, want missing-executor", finished)
	}
	activeHome := t.TempDir()
	activeTranscript := filepath.Join(activeHome, "transcripts", "resuming.log")
	if err := os.MkdirAll(filepath.Dir(activeTranscript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeTranscript, []byte("new execution"), 0600); err != nil {
		t.Fatal(err)
	}
	active := &Store{Runs: map[string]*Run{"resuming": {ID: "resuming", Status: "running", Attempts: []Attempt{{Execution: "new-execution"}}}}, Retention: retentionIndex{"resuming": {SettledAt: settled, Executions: []string{"old-execution"}}}}
	finished, err = cleanupDiagnostics(activeHome, active, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 0 || active.Runs["resuming"] == nil {
		t.Fatalf("cleanup did not preserve active run: finished=%v", finished)
	}
	if _, err := os.Stat(activeTranscript); err != nil {
		t.Fatalf("cleanup removed new execution transcript: %v", err)
	}
}

func TestPersistDropsExpiredRetentionAfterRunArchive(t *testing.T) {
	home := t.TempDir()
	store, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	settled := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	id := "expired-run"
	store.Runs[id] = &Run{ID: id, Input: "input", Token: "token", Candidate: "head", Status: "complete", SettledAt: settled, Configs: []Snapshot{{ID: "config"}}}
	store.Retention = retentionIndex{id: {SettledAt: settled}}
	transcript := filepath.Join(home, "transcripts", id+".log")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("expired"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := persist(home, store); err != nil {
		t.Fatal(err)
	}
	finished, err := cleanupDiagnostics(home, store, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != id {
		t.Fatalf("finished IDs = %v, want %s", finished, id)
	}
	if _, err := os.Lstat(transcript); !os.IsNotExist(err) {
		t.Fatalf("diagnostic cleanup did not finish: %v", err)
	}
	restarted, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted.Retention[id]; !ok {
		t.Fatal("retention evidence was lost between file removal and state save")
	}
	finished, err = cleanupDiagnostics(home, restarted, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != id {
		t.Fatalf("second-start finished IDs = %v, want %s", finished, id)
	}
	delete(restarted.Retention, id)
	if err := persist(home, restarted); err != nil {
		t.Fatal(err)
	}
	restarted, err = load(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restarted.Retention[id]; ok {
		t.Fatal("expired retention record remains after cleanup save")
	}
	if run, err := historicalRun(restarted, id); err != nil || run == nil {
		t.Fatalf("run inspect evidence was lost: %v", err)
	}
}

func TestDiagnosticsCleanupResultKeepsActiveAndChangedRuns(t *testing.T) {
	old := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	current := &Store{Runs: map[string]*Run{"run": {ID: "run", Status: "running", Attempts: []Attempt{{Execution: "new"}}}}, Retention: retentionIndex{"run": {SettledAt: old, Executions: []string{"old"}}}}
	started := current.Retention["run"]
	result := diagnosticsCleanupResult{records: retentionIndex{"run": started}, finished: []string{"run"}}
	if applyDiagnosticsCleanup(current, result) {
		t.Fatal("cleanup removed an active run's retention record")
	}
	current.Runs["run"] = &Run{ID: "run", Status: "complete", SettledAt: old, Attempts: []Attempt{{Execution: "new"}}}
	if !applyDiagnosticsCleanup(current, result) {
		t.Fatal("cleanup did not refresh a same-time run's execution record")
	}
	if !diagnosticRetentionMatchesRun(current.Runs["run"], current.Retention["run"]) || len(current.Retention["run"].Executions) != 1 || current.Retention["run"].Executions[0] != "new" {
		t.Fatalf("refreshed execution record = %+v", current.Retention["run"])
	}
	current.Runs["run"] = &Run{ID: "run", Status: "complete", SettledAt: time.Now().UTC().Format(time.RFC3339Nano), Attempts: []Attempt{{Execution: "new"}}}
	if applyDiagnosticsCleanup(current, result) {
		t.Fatal("cleanup removed a changed run's retention record")
	}
	if current.Retention["run"].Executions[0] != "new" {
		t.Fatal("cleanup changed the newer execution record")
	}
	current.Runs["run"] = &Run{ID: "run", Status: "complete", SettledAt: old}
	current.Retention["run"] = diagnosticRetentionRecord{SettledAt: old, Executions: []string{"old", "removed"}}
	started = current.Retention["run"]
	result = diagnosticsCleanupResult{records: retentionIndex{"run": started}, finished: []string{"run"}}
	if !applyDiagnosticsCleanup(current, result) {
		t.Fatal("cleanup did not refresh a shrunk run's execution record")
	}
	if !diagnosticRetentionMatchesRun(current.Runs["run"], current.Retention["run"]) || len(current.Retention["run"].Executions) != 0 {
		t.Fatalf("shrunk execution record = %+v", current.Retention["run"])
	}
	result = diagnosticsCleanupResult{records: retentionIndex{"run": current.Retention["run"]}, finished: []string{"run"}}
	if !applyDiagnosticsCleanup(current, result) {
		t.Fatal("later cleanup did not remove the refreshed retention record")
	}
	if _, ok := current.Retention["run"]; ok {
		t.Fatal("retention record remains after matching cleanup")
	}
}

func TestCleanupDiagnosticsRevalidatesCommittedRunBeforeDeleting(t *testing.T) {
	home := t.TempDir()
	base, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	settled := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	staleRun := &Run{ID: "run", Input: "input", Token: "token", Candidate: "head", Status: "complete", SettledAt: settled, Configs: []Snapshot{{ID: "config", Settings: base.Defaults}}, Attempts: []Attempt{{Execution: "old-execution"}}}
	snapshot := &Store{Runs: map[string]*Run{"run": staleRun}, Retention: retentionIndex{"run": {SettledAt: settled, Executions: []string{"old-execution"}}}}
	currentRun := *staleRun
	currentRun.Status = "running"
	currentRun.Attempts = []Attempt{{Execution: "new-execution"}}
	current, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	current.Retention = retentionIndex{"run": snapshot.Retention["run"]}
	current.Runs["run"] = &currentRun
	transcript := filepath.Join(home, "transcripts", "run.log")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("new execution"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := persist(home, current); err != nil {
		t.Fatal(err)
	}
	finished, err := cleanupDiagnostics(home, snapshot, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 0 {
		t.Fatalf("cleanup finished changed run: %v", finished)
	}
	if _, err := os.Stat(transcript); err != nil {
		t.Fatalf("cleanup removed the new execution transcript: %v", err)
	}
}

func TestChangedRunRefreshesRetentionExecutionsBeforeCleanup(t *testing.T) {
	home := t.TempDir()
	settled := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	run := &Run{ID: "run", Status: "running", SettledAt: settled, Attempts: []Attempt{{Execution: "new-execution"}}}
	store := &Store{Runs: map[string]*Run{"run": run}, Retention: retentionIndex{"run": {SettledAt: settled, Executions: []string{"old-execution"}}}}
	result := diagnosticsCleanupResult{records: retentionIndex{"run": store.Retention["run"]}, finished: []string{"run"}}
	if applyDiagnosticsCleanup(store, result) {
		t.Fatal("cleanup removed the record for a changed active run")
	}
	rememberDiagnosticRetention(store)
	record := store.Retention["run"]
	if len(record.Executions) != 2 || record.Executions[0] != "new-execution" || record.Executions[1] != "old-execution" {
		t.Fatalf("refreshed execution record = %+v", record)
	}
	run.Status = "complete"
	finished, err := cleanupDiagnostics(home, store, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != "run" {
		t.Fatalf("cleanup did not finish the refreshed record: %v", finished)
	}
	if !applyDiagnosticsCleanup(store, diagnosticsCleanupResult{records: retentionIndex{"run": store.Retention["run"]}, finished: finished}) {
		t.Fatal("cleanup did not refresh the retained execution set")
	}
	if len(store.Retention["run"].Executions) != 1 || store.Retention["run"].Executions[0] != "new-execution" {
		t.Fatalf("retained execution set = %+v", store.Retention["run"])
	}
	finished, err = cleanupDiagnostics(home, store, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != "run" {
		t.Fatalf("second cleanup did not finish: %v", finished)
	}
	if !applyDiagnosticsCleanup(store, diagnosticsCleanupResult{records: retentionIndex{"run": store.Retention["run"]}, finished: finished}) {
		t.Fatal("second cleanup did not remove the refreshed record")
	}
	if _, ok := store.Retention["run"]; ok {
		t.Fatal("retention record remains after second cleanup")
	}
}

func TestCleanupDiagnosticsSurvivesHistoryPruning(t *testing.T) {
	home := t.TempDir()
	now := time.Now().UTC()
	settled := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	s := &Store{Runs: map[string]*Run{}, Retention: retentionIndex{"pruned-run": {SettledAt: settled, Executions: []string{"pruned-execution"}}}}
	for _, path := range []string{"transcripts/pruned-run.log", "logs/pruned-run/review.log"} {
		full := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("expired"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cleanupDiagnostics(home, s, now); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"transcripts/pruned-run.log", "logs/pruned-run/review.log"} {
		if _, err := os.Lstat(filepath.Join(home, path)); !os.IsNotExist(err) {
			t.Errorf("pruned run artifact %s remains: %v", path, err)
		}
	}
}

func TestCleanupDiagnosticsPreservesAmbiguousAndRecoveryDependentArtifacts(t *testing.T) {
	now := time.Now().UTC()
	ambiguous := &Run{Status: "clean-review", Review: &Execution{Status: "clean-review"}}
	if diagnosticsExpired(ambiguous, now) {
		t.Fatal("legacy review without settlement evidence must be retained")
	}
	legacy := &Run{Status: "clean-review", Review: &Execution{Status: "clean-review", StartedAt: now.Add(-31 * 24 * time.Hour), Usage: TokenUsage{WallMS: 1000}}}
	if !diagnosticsExpired(legacy, now) {
		t.Fatal("old settled legacy review should be eligible from its recorded wall duration")
	}
	if diagnosticsExpired(&Run{Status: "recovery-required", Review: &Execution{Status: "clean-review", StartedAt: now.Add(-90 * 24 * time.Hour)}}, now) {
		t.Fatal("recovery-dependent review must be retained")
	}
}
