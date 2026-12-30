package engine

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Thanhbinh1905/greenhouse/internal/daemonutil"
)

func runOf(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	r, ok := v["run"].(map[string]any)
	if !ok {
		t.Fatalf("no run: %v", v)
	}
	return r
}
func mutate(t *testing.T, bin, repo, home string, v map[string]any, op, action string, s any) map[string]any {
	fields := map[string]any{"reason": "test adjustment"}
	if s != nil {
		fields["settings"] = s
	}
	return tokenRequest(t, bin, repo, home, v, 1, op, action, fields)
}
func TestLifecycleSettingsAndIdentity(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	initial := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if runOf(t, initial)["status"] != "unconfigured" {
		t.Fatal(initial)
	}
	alias := filepath.Join(filepath.Dir(repo), "alias")
	if e := os.Symlink(repo, alias); e != nil {
		t.Fatal(e)
	}
	aliased := axi(t, bin, alias, home, `{"version":1,"op":"attach"}`)
	if aliased["run_id"] != initial["run_id"] {
		t.Fatal("alias split")
	}
	wt := filepath.Join(filepath.Dir(repo), "linked")
	git(t, repo, "worktree", "add", "-b", "linked", wt)
	linked := axi(t, bin, wt, home, `{"version":1,"op":"attach"}`)
	if linked["run_id"] == initial["run_id"] {
		t.Fatal("worktrees conflated")
	}
	s := map[string]any{"mode": "ask", "preset": "full", "limit": 7, "rules": []string{"unslop"}}
	applied := mutate(t, bin, repo, home, initial, "apply", "apply-1", s)
	if applied["outcome"] != "ok" {
		t.Fatal(applied)
	}
	again := mutate(t, bin, repo, home, initial, "apply", "apply-1", s)
	if !reflect.DeepEqual(applied, again) {
		t.Fatal("replay result changed")
	}
	reused := mutate(t, bin, repo, home, initial, "apply", "apply-1", initial["defaults"])
	if reused["outcome"] != "refused" {
		t.Fatal("action reused")
	}
	stale := mutate(t, bin, repo, home, initial, "apply", "apply-2", s)
	if stale["outcome"] != "refused" {
		t.Fatal("stale allowed")
	}
	reattach := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if !reflect.DeepEqual(runOf(t, reattach), runOf(t, applied)) {
		t.Fatal("attach changed run")
	}
	configs := runOf(t, reattach)["configs"].([]any)
	if len(configs) != 2 || configs[0].(map[string]any)["settings"].(map[string]any)["mode"] != "auto" {
		t.Fatal("immutable config changed")
	}
	fresh := mutate(t, bin, repo, home, reattach, "new", "new-1", nil)
	if fresh["run_id"] == initial["run_id"] {
		t.Fatal("new reused")
	}
	if runOf(t, fresh)["configs"].([]any)[0].(map[string]any)["settings"].(map[string]any)["mode"] != "auto" {
		t.Fatal("apply changed defaults")
	}
	saved := mutate(t, bin, repo, home, fresh, "save", "save-1", s)
	newSaved := mutate(t, bin, repo, home, saved, "new", "new-2", nil)
	if runOf(t, newSaved)["configs"].([]any)[0].(map[string]any)["settings"].(map[string]any)["mode"] != "ask" {
		t.Fatal("save not inherited")
	}
	if err := os.WriteFile(filepath.Join(repo, "dirty"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	before := git(t, repo, "status", "--porcelain=v1")
	refs := git(t, repo, "show-ref")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "unpublished")
	movedRefs := git(t, repo, "show-ref")
	moved := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if moved["run_id"] != newSaved["run_id"] {
		t.Fatal("movement implicitly replaced")
	}
	if mutate(t, bin, repo, home, moved, "apply", "moved", s)["outcome"] != "refused" {
		t.Fatal("source movement allowed")
	}
	for _, op := range []string{"review", "approve", "repair", "recover", "cancel", "push"} {
		if axi(t, bin, repo, home, fmt.Sprintf(`{"version":1,"op":%q}`, op))["outcome"] != "refused" {
			t.Fatal(op)
		}
	}
	if got := git(t, repo, "status", "--porcelain=v1"); got != before {
		t.Fatal("dirty changed")
	}
	if git(t, repo, "show-ref") == refs {
		t.Fatal("fixture failed to move head")
	}
	if git(t, repo, "show-ref") != movedRefs {
		t.Fatal("product changed refs")
	}
	content, err := os.ReadFile(filepath.Join(repo, "dirty"))
	if err != nil || string(content) != "preserve" {
		t.Fatal("dirty content changed")
	}
	b, _ := os.ReadFile(filepath.Join(home, "state.json"))
	var store Store
	if e := json.Unmarshal(b, &store); e != nil {
		t.Fatal(e)
	}
	if len(store.Runs) != 2 {
		t.Fatal("hot state retains superseded runs")
	}
	historical := axi(t, bin, repo, home, fmt.Sprintf(`{"version":1,"op":"inspect","run_id":%q}`, initial["run_id"]))
	if historical["outcome"] != "ok" || runOf(t, historical)["submitted"].(map[string]any)["head"] != runOf(t, initial)["candidate"] {
		t.Fatal("old evidence lost")
	}
}

func stopDaemon(t *testing.T, home string) {
	t.Helper()
	if err := daemonutil.StopDaemon(home); err != nil {
		t.Fatal(err)
	}
}
func TestRestartSettlesOrphanedCancellation(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	attached := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	stopDaemon(t, home)
	b, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s Store
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	r := s.Runs[attached["run_id"].(string)]
	r.Status = "cancelling"
	if err := persist(home, &s); err != nil {
		t.Fatal(err)
	}
	recovered := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if runOf(t, recovered)["status"] != "cancelled" {
		t.Fatalf("orphaned cancellation did not settle: %v", runOf(t, recovered))
	}
	if secondCancel := mutate(t, bin, repo, home, recovered, "cancel", "cancel-after-settlement", nil); secondCancel["outcome"] != "refused" {
		t.Fatalf("cancel after settlement did not return a clear refusal: %v", secondCancel)
	}
	if next := mutate(t, bin, repo, home, recovered, "new", "new-after-cancel", nil); next["outcome"] != "ok" {
		t.Fatalf("new run refused after cancellation: %v", next)
	}
}

func TestRestartSettlesCancelledCIAndPreservesUncertainForgeWrites(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"ci", "push", "pr"} {
		t.Run(stage, func(t *testing.T) {
			bin, repo, home := fixture(t)
			attached := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
			stopDaemon(t, home)
			b, err := os.ReadFile(filepath.Join(home, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			var s Store
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			r := s.Runs[attached["run_id"].(string)]
			r.Status = "cancelling"
			r.Pipeline = &Pipeline{Status: "running", Active: &Step{ID: stage, Stage: stage, Kind: "delivery"}, Stages: []StageResult{{Name: stage, Status: "running"}}}
			if err := persist(home, &s); err != nil {
				t.Fatal(err)
			}
			recovered := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
			want := "cancelled"
			if stage == "push" || stage == "pr" {
				want = "recovery-required"
			}
			if got := runOf(t, recovered)["status"]; got != want {
				t.Fatalf("cancelled %s step recovered as %q, want %q", stage, got, want)
			}
			if stage == "ci" {
				if stageOf(t, recovered, "ci")["status"] != "cancelled" {
					t.Fatalf("cancelled CI step did not settle at restart: %v", runOf(t, recovered))
				}
				if mutate(t, bin, repo, home, recovered, "new", "new-after-ci-cancel", nil)["outcome"] != "ok" {
					t.Fatal("new run refused after cancelled CI settled")
				}
			}
		})
	}
}

func TestRestartAndUnknownWriter(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	c, e := net.Dial("unix", filepath.Join(home, "socket"))
	if e != nil {
		t.Fatal(e)
	}
	_ = c.Close() // Best-effort test cleanup.
	duplicate := exec.Command(bin, "daemon")
	duplicate.Env = append(os.Environ(), "GREENHOUSE_HOME="+home)
	if b, e := duplicate.CombinedOutput(); e == nil || !strings.Contains(string(b), "already owns") {
		t.Fatalf("singleton: %s %v", b, e)
	}
	if got := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`); !reflect.DeepEqual(got, v) {
		t.Fatal("second daemon changed listener/state")
	}
	stopDaemon(t, home)
	if got := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`); !reflect.DeepEqual(got, v) {
		t.Fatal("restart changed parked evidence")
	}
	stopDaemon(t, home)
	b, _ := os.ReadFile(filepath.Join(home, "state.json"))
	var s Store
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	r := s.Runs[v["run_id"].(string)]
	r.Status = "writing"
	r.ReviewUsed = 2
	r.RepairUsed = 1
	if e = persist(home, &s); e != nil {
		t.Fatal(e)
	}
	recovered := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	rr := runOf(t, recovered)
	if rr["status"] != "recovery-required" || rr["review_used"] != float64(2) || rr["repair_used"] != float64(1) {
		t.Fatal(recovered)
	}
	for _, action := range recovered["actions"].([]any) {
		if action == "new" || action == "apply" {
			t.Fatal("unsafe action advertised")
		}
	}
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "moved while parked")
	recovered = axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if mutate(t, bin, repo, home, recovered, "new", "unsafe", nil)["outcome"] != "refused" {
		t.Fatal("unknown writer replaced")
	}
	if mutate(t, bin, repo, home, recovered, "apply", "unsafe-apply", map[string]any{"mode": "auto", "preset": "full", "limit": 9})["outcome"] != "refused" {
		t.Fatal("unknown outcome mutated")
	}
}
