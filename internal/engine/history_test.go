package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

func TestLargeLegacyHistoryDoesNotEnterHotState(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := prepareFixture(t)
	stopDaemon(t, home)
	data, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s Store
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	source := s.Runs[v["run_id"].(string)]
	for i := 0; i < 40; i++ {
		r := *source
		r.ID = fmt.Sprintf("history-%03d", i)
		r.SelectedDiff = strings.Repeat("x", 1024*1024)
		s.Runs[r.ID] = &r
		s.Receipts[r.ID] = Receipt{Digest: r.ID, Result: Response{Run: &r}}
	}
	data, err = json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 35*1024*1024 {
		t.Fatalf("fixture too small: %d", len(data))
	}
	if err := os.WriteFile(filepath.Join(home, "state.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(filepath.Dir(home), "release-history-review")
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0600); err != nil {
			t.Error(err)
		}
	})
	installFake(t, home, "while not os.path.exists("+strconv.Quote(release)+"): time.sleep(0.02)")
	v = axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	if admitted := mutate(t, bin, repo, home, v, "review", "large-history-review", nil); admitted["outcome"] != "ok" {
		t.Fatal(admitted)
	}
	for i := 0; i < 3; i++ {
		start := time.Now()
		got := axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
		if got["outcome"] != "ok" || runOf(t, got)["status"] != "running" {
			t.Fatal(got)
		}
		elapsed := time.Since(start)
		t.Logf("inspect during executor: %s", elapsed)
		if elapsed > 2*time.Second {
			t.Fatalf("inspect took %s", elapsed)
		}
	}
	hot, err := os.Stat(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("legacy bytes: %d; hot bytes: %d", len(data), hot.Size())
	if hot.Size() > 2*1024*1024 {
		t.Fatalf("hot state still contains settled history: %d bytes", hot.Size())
	}
	old := axi(t, bin, repo, home, `{"version":1,"op":"inspect","run_id":"history-039"}`)
	if old["outcome"] != "ok" || runOf(t, old)["selected_diff"] != strings.Repeat("x", 1024*1024) {
		t.Fatal("historical inspect lost retained payload")
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitReview(t, bin, repo, home)
	stopDaemon(t, home)
	restarted := axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	if restarted["run_id"] != source.ID {
		t.Fatal("slot changed during migration")
	}
}

func TestHistorySaveCostIsBounded(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	const limit = 128
	s.historyLimit = limit
	var plateauBytes int
	for i := 0; i < limit*3; i++ {
		id := fmt.Sprintf("run-%04d", i)
		s.Runs[id] = &Run{ID: id, Status: "cancelled", SelectedDiff: strings.Repeat("x", 1024)}
		s.Receipts[id] = Receipt{Digest: id, Result: Response{Run: s.Runs[id]}}
		writes, bytes := 0, 0
		if err := persistWithWriter(home, s, func(path string, data []byte) error {
			writes++
			bytes += len(data)
			return runner.WriteFileDurably(path, data)
		}); err != nil {
			t.Fatal(err)
		}
		if writes != 3 || bytes > 64*1024 {
			t.Fatalf("save %d cost: %d writes, %d bytes", i, writes, bytes)
		}
		if i == limit-1 {
			plateauBytes = bytes
		}
		if i >= limit && bytes != plateauBytes {
			t.Fatalf("save bytes grew after retention filled: first=%d later=%d", plateauBytes, bytes)
		}
		if i == 0 || i == limit-1 || i == limit*3-1 {
			t.Logf("after %d runs: %d writes, %d bytes", i+1, writes, bytes)
		}
		if len(s.Runs) != 0 || len(s.Receipts) != 0 {
			t.Fatal("history retained in hot maps")
		}
	}
	for _, kind := range []string{"runs", "receipts"} {
		files, err := os.ReadDir(filepath.Join(home, "history", kind))
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != limit {
			t.Fatalf("%s retained %d records", kind, len(files))
		}
	}
	before, err := os.Stat(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.Runs["oversized"] = &Run{ID: "oversized", Status: "cancelled", SelectedDiff: strings.Repeat("y", historyBytes+1)}
	if err := persist(home, s); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() > before.Size() {
		t.Fatal("save bytes grow with history")
	}
	old, err := historicalRun(s, "run-0000")
	if err != nil || old != nil {
		t.Fatalf("expired history not pruned: %v", err)
	}
	for _, kind := range []string{"runs", "receipts"} {
		files, err := os.ReadDir(filepath.Join(home, "history", kind))
		if err != nil {
			t.Fatal(err)
		}
		var size int64
		for _, file := range files {
			info, err := file.Info()
			if err != nil {
				t.Fatal(err)
			}
			size += info.Size()
		}
		if size > historyBytes {
			t.Fatalf("%s exceeds byte retention: %d", kind, size)
		}
	}
}

func TestMigrationPreservesActiveCustodyAndTrust(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	makeRun := func(id, status string) *Run {
		return &Run{ID: id, Input: "input", Token: "token", Candidate: "head", Status: status, Configs: []Snapshot{{ID: "config", Settings: s.Defaults}}}
	}
	s.Runs["slot"] = makeRun("slot", "unconfigured")
	s.Slots["owner"] = "slot"
	s.Runs["active"] = makeRun("active", "running")
	s.Runs["custody"] = makeRun("custody", "needs-decision")
	s.Runs["custody"].Pipeline = &Pipeline{Worktree: "private-candidate", Status: "needs-decision"}
	s.Trust["repo"] = Trust{Repository: "repo", Digest: "trusted", Actor: "user"}
	s.Runs["settled"] = makeRun("settled", "cancelled")
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "state.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	migrated, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := persist(home, migrated); err != nil {
		t.Fatal(err)
	}
	reloaded, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Slots["owner"] != "slot" || reloaded.Runs["slot"] == nil || reloaded.Runs["active"].Recovery == nil || reloaded.Runs["custody"].Pipeline.Worktree != "private-candidate" || reloaded.Trust["repo"].Digest != "trusted" {
		t.Fatal("migration lost slot, active recovery, custody or trust")
	}
	old, err := historicalRun(reloaded, "settled")
	if err != nil || old == nil {
		t.Fatalf("settled run lost: %v", err)
	}
}

func TestExpiredRemovedDecisionArchivesWithoutDroppingCandidateWork(t *testing.T) {
	home := t.TempDir()
	repositoryPath := t.TempDir()
	git(t, repositoryPath, "init", "-b", "main")
	git(t, repositoryPath, "config", "user.name", "Test")
	git(t, repositoryPath, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(repositoryPath, "tracked"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repositoryPath, "add", "tracked")
	git(t, repositoryPath, "commit", "-m", "source")
	identity, err := repository.Resolve(repositoryPath)
	if err != nil {
		t.Fatal(err)
	}
	identity.Worktree = filepath.Join(repositoryPath, "removed")
	candidateTree := git(t, repositoryPath, "rev-parse", "HEAD^{tree}")
	candidateHead := git(t, repositoryPath, "commit-tree", strings.TrimSpace(candidateTree), "-p", identity.Head, "-m", "unpublished candidate")
	candidateHead = strings.TrimSpace(candidateHead)
	git(t, repositoryPath, "update-ref", "refs/heads/greenhouse", candidateHead)
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	s.Runs["decision"] = &Run{ID: "decision", Input: "input", Token: "token", StartedAt: old, Submitted: identity, Candidate: identity.Head, Status: "needs-decision", Configs: []Snapshot{{ID: "config", Settings: s.Defaults}}, Attempts: []Attempt{{Execution: "decision-execution"}}, Pipeline: &Pipeline{Status: "needs-decision"}}
	s.Slots[Digest([]string{identity.Repository, identity.Worktree})] = "decision"
	s.Runs["owned"] = &Run{ID: "owned", Input: "input", Token: "token", StartedAt: old, Submitted: identity, Candidate: candidateHead, Status: "needs-decision", Configs: []Snapshot{{ID: "config", Settings: s.Defaults}}, Pipeline: &Pipeline{Status: "needs-decision", Ref: "refs/heads/greenhouse", Worktree: filepath.Join(repositoryPath, "candidate")}}
	s.Slots["owned-slot"] = "owned"
	releaseRemovedWorktrees(s)
	if _, held := s.Slots[Digest([]string{identity.Repository, identity.Worktree})]; held {
		t.Fatal("expired decision retained its removed worktree slot")
	}
	if s.Slots["owned-slot"] != "owned" || !ownedWork(s.Runs["owned"]).Owned {
		t.Fatal("candidate-only work was not protected")
	}
	if err := persist(home, s); err != nil {
		t.Fatal(err)
	}
	restarted, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	inspected := handleRequest(restarted, Request{Version: 1, Op: "inspect", Path: repositoryPath, RunID: "decision"})
	if inspected.Outcome != "ok" || inspected.RunID != "decision" {
		t.Fatalf("inspect --run did not answer after archive: %+v", inspected)
	}
	record, ok := restarted.Retention["decision"]
	if !ok || record.SettledAt != old || len(record.Executions) != 1 || record.Executions[0] != "decision-execution" {
		t.Fatalf("archived decision retention record = %+v", record)
	}
	if err := os.Remove(historyPath(home, "runs", "decision")); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(home, "transcripts", "decision.log")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("expired decision diagnostic"), 0600); err != nil {
		t.Fatal(err)
	}
	finished, err := cleanupDiagnostics(home, restarted, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(finished) != 1 || finished[0] != "decision" {
		t.Fatalf("pruned decision cleanup IDs = %v", finished)
	}
	if _, err := os.Lstat(transcript); !os.IsNotExist(err) {
		t.Fatalf("pruned decision transcript remains: %v", err)
	}
	if !applyDiagnosticsCleanup(restarted, diagnosticsCleanupResult{records: retentionIndex{"decision": record}, finished: finished}) {
		t.Fatal("pruned decision retention record was not applied")
	}
	if _, ok := restarted.Retention["decision"]; ok {
		t.Fatal("pruned decision retention record remains")
	}
	if restarted.Runs["owned"] == nil || restarted.Runs["owned"].Pipeline == nil {
		t.Fatal("candidate-only work was archived or altered")
	}
}

func TestUncommittedReceiptIsNotReplayed(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	receipt := Receipt{Digest: "request", Result: Response{Outcome: "ok"}}
	if err := archive(home, "receipts", "action", receipt); err != nil {
		t.Fatal(err)
	}
	if _, found, err := historicalReceipt(s, "action"); err != nil || found {
		t.Fatalf("uncommitted receipt visible: %v", err)
	}
	s.Receipts["action"] = receipt
	if err := persist(home, s); err != nil {
		t.Fatal(err)
	}
	reloaded, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	if got, found, err := historicalReceipt(reloaded, "action"); err != nil || !found || got.Digest != receipt.Digest {
		t.Fatalf("committed receipt missing: %v", err)
	}
}

func TestOrdinarySaveDoesNotReadRunArchives(t *testing.T) {
	home := t.TempDir()
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const archiveCount = 500
	var marker string
	historyDir := filepath.Join(home, "history", "runs")
	if err := os.MkdirAll(historyDir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < archiveCount; i++ {
		id := fmt.Sprintf("archive-%03d", i)
		path := historyPath(home, "runs", id)
		if err := os.WriteFile(path, []byte(strings.Repeat(" ", 128*1024)+`{}`), 0600); err != nil {
			t.Fatal(err)
		}
		if i == archiveCount/2 {
			marker = path
		}
	}
	oldAccess := time.Unix(1, 0)
	if err := os.Chtimes(marker, oldAccess, now); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	s.Runs["expired-held"] = &Run{ID: "expired-held", Input: "input", Token: "token", Candidate: "head", Status: "complete", SettledAt: old, Configs: []Snapshot{{ID: "config"}}}
	s.Slots["held-slot"] = "expired-held"
	stateWrites := 0
	started := time.Now()
	if err := persistWithWriter(home, s, func(path string, data []byte) error {
		if filepath.Base(path) == "state.json" {
			stateWrites++
		}
		return runner.WriteFileDurably(path, data)
	}); err != nil {
		t.Fatal(err)
	}
	saveDuration := time.Since(started)
	t.Logf("ordinary save with %d run archives: %s", archiveCount, saveDuration)
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if info.Sys().(*syscall.Stat_t).Atim.Sec != oldAccess.Unix() {
		t.Fatal("ordinary save read an archived run")
	}
	if stateWrites != 1 || len(s.Retention) != 0 {
		t.Fatalf("ordinary save wrote state %d times and retained %d expired records", stateWrites, len(s.Retention))
	}
}

func TestFailedStateCommitPreservesCommittedHistory(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < historyLimit; i++ {
		id := fmt.Sprintf("committed-%03d", i)
		r := &Run{ID: id, Input: "input", Token: "token", Candidate: "head", Status: "cancelled", Configs: []Snapshot{{ID: "config", Settings: s.Defaults}}}
		s.Runs[id] = r
		s.Receipts[id] = Receipt{Digest: id, Result: Response{Run: r}}
	}
	if err := persist(home, s); err != nil {
		t.Fatal(err)
	}
	oldest := "committed-000"
	for _, kind := range []string{"runs", "receipts"} {
		if err := os.Chtimes(historyPath(home, kind, oldest), time.Unix(1, 0), time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	s.Runs["new"] = &Run{ID: "new", Status: "cancelled"}
	s.Receipts["new"] = Receipt{Digest: "new"}
	if err := os.Chmod(home, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(home, 0700); err != nil {
			t.Error(err)
		}
	})
	if err := persist(home, s); err == nil {
		t.Fatal("state commit unexpectedly succeeded")
	}
	after, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed save changed committed state")
	}
	restored, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := historicalReceipt(restored, oldest); err != nil || !found {
		t.Fatalf("failed commit pruned a committed receipt: %v", err)
	}
	if r, err := historicalRun(restored, oldest); err != nil || r == nil {
		t.Fatalf("failed commit pruned a committed run: %v", err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	restored.Runs["new"] = &Run{ID: "new", Status: "cancelled"}
	restored.Receipts["new"] = Receipt{Digest: "new"}
	if err := persistWithWriter(home, restored, func(path string, data []byte) error {
		if filepath.Base(path) == "state.json" {
			for _, kind := range []string{"runs", "receipts"} {
				if _, err := os.Stat(historyPath(home, kind, oldest)); err != nil {
					t.Fatalf("pruned %s before durable state commit: %v", kind, err)
				}
			}
		}
		return runner.WriteFileDurably(path, data)
	}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"runs", "receipts"} {
		if _, err := os.Stat(historyPath(home, kind, oldest)); !os.IsNotExist(err) {
			t.Fatalf("%s not collected after durable commit: %v", kind, err)
		}
	}
}

func TestFailedStateCommitDoesNotExposeRunArchive(t *testing.T) {
	t.Parallel()
	bin, repo, home, initial := prepareFixture(t)
	stopDaemon(t, home)
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	orphan := *s.Runs[initial["run_id"].(string)]
	orphan.ID = "uncommitted-run"
	orphan.Status = "cancelled"
	s.Runs[orphan.ID] = &orphan
	failure := fmt.Errorf("injected state write failure")
	if err := persistWithWriter(home, s, func(path string, data []byte) error {
		if filepath.Base(path) == "state.json" {
			return failure
		}
		return runner.WriteFileDurably(path, data)
	}); err != failure {
		t.Fatalf("expected state write failure, got %v", err)
	}
	if _, err := os.Stat(historyPath(home, "runs", orphan.ID)); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"inspect", "transcript"} {
		got := axi(t, bin, repo, home, fmt.Sprintf(`{"version":1,"op":%q,"run_id":%q}`, op, orphan.ID))
		if got["outcome"] != "refused" || !strings.Contains(fmt.Sprint(got["error"]), "unknown run") {
			t.Fatalf("%s exposed uncommitted run after restart: outcome=%v error=%v", op, got["outcome"], got["error"])
		}
	}
	stopDaemon(t, home)
	s, err = load(home)
	if err != nil {
		t.Fatal(err)
	}
	s.Runs[orphan.ID] = &orphan
	if err := persist(home, s); err != nil {
		t.Fatal(err)
	}
	got := axi(t, bin, repo, home, fmt.Sprintf(`{"version":1,"op":"inspect","run_id":%q}`, orphan.ID))
	if got["outcome"] != "ok" || got["run_id"] != orphan.ID {
		t.Fatalf("committed archive unavailable: %v", got)
	}
}
