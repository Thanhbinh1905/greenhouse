package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

var fakeHost = map[string]any{"name": "fake-host", "id": "task-7", "metadata": map[string]string{"worker": "author-1"}}

func hostCall(t *testing.T, bin, repo, home string, v map[string]any, op, action string, extra map[string]any) map[string]any {
	fields := map[string]any{"reason": "fake host", "host": fakeHost}
	for key, value := range extra {
		fields[key] = value
	}
	return tokenRequest(t, bin, repo, home, v, 2, op, action, fields)
}

func hostSettle(t *testing.T, bin, repo, home string) map[string]any {
	t.Helper()
	waitReview(t, bin, repo, home)
	b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
	return axi(t, bin, repo, home, string(b))
}

func hostSettleWithFindings(t *testing.T, bin, repo, home string) map[string]any {
	t.Helper()
	deadline := testWaitDeadline(t)
	for time.Now().Before(deadline) {
		v := hostSettle(t, bin, repo, home)
		result, _ := v["host_result"].(map[string]any)
		findings, _ := result["findings"].([]any)
		if len(findings) > 0 {
			return v
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("host review did not settle with findings")
	return nil
}

func hostPrepare(t *testing.T, bin, repo, home string, v map[string]any, target, suffix string) map[string]any {
	t.Helper()
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 1, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, step := range []struct {
		op    string
		extra map[string]any
	}{{"apply", map[string]any{"settings": settings}}, {"resolve-rules", nil}, {"prepare", map[string]any{"intent": "Review sample change", "target": target}}} {
		v = hostCall(t, bin, repo, home, v, step.op, step.op+suffix, step.extra)
		if v["outcome"] != "ok" {
			t.Fatalf("host %s: %v", step.op, v)
		}
	}
	return v
}

func TestStandaloneFreshInputReplacesSettledHostRunBeforeReview(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	installFake(t, home, `print(json.dumps({'type':'agent_settled','aborted':False}))`)
	attached := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	if attached["outcome"] != "ok" {
		t.Fatal(attached)
	}
	prepared := hostPrepare(t, bin, repo, home, attached, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), "-replaceable")
	if runOf(t, prepared)["review_used"] != float64(0) {
		t.Fatal("test unexpectedly started review")
	}
	emptyHome := filepath.Join(filepath.Dir(home), "empty-home")
	if err := os.Mkdir(emptyHome, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "axi", "new")
	cmd.Dir = repo
	cmd.Env = []string{"GREENHOUSE_HOME=" + home, "HOME=" + emptyHome, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GREENHOUSE_TEST_PROVIDER_KEY=fixture-secret", "PATH=/usr/bin:/bin"}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("new: %v: %s", err, output)
	}
	var next map[string]any
	if err := json.Unmarshal(output, &next); err != nil {
		t.Fatalf("decode new: %v: %s", err, output)
	}
	if next["outcome"] != "ok" || next["run_id"] == prepared["run_id"] || runOf(t, next)["host"] != nil {
		t.Fatalf("standalone new did not replace settled host-owned input: %v", next)
	}
}

func TestEmbeddedHostLocalValidationUsesTrustedPipeline(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, localPlan)
	target := runOf(t, v)["target"]
	v = hostCall(t, bin, repo, home, v, "new", "host-takeover", nil)
	settings := map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, step := range []struct {
		op    string
		extra map[string]any
	}{{"apply", map[string]any{"settings": settings}}, {"resolve-rules", nil}} {
		v = hostCall(t, bin, repo, home, v, step.op, "host-"+step.op, step.extra)
		if v["outcome"] != "ok" {
			t.Fatalf("host %s: %v", step.op, v)
		}
	}
	if !has(stringsOf(v["actions"]), "validate") {
		t.Fatalf("host validation action is not advertised: %v", v["actions"])
	}
	r := runOf(t, v)
	request := map[string]any{"version": 2, "op": "validate", "run_id": v["run_id"], "expected": v["token"], "input_id": v["input_id"], "gate_id": v["gate_id"], "action_id": "host-local-validation", "reason": "validate exact candidate", "host": fakeHost, "intent": "Change the sample", "target": "HEAD~1", "candidate": r["candidate"]}
	wrongCandidate := map[string]any{}
	for key, value := range request {
		wrongCandidate[key] = value
	}
	wrongCandidate["candidate"] = strings.Repeat("0", 40)
	wrongCandidate["action_id"] = "host-wrong-candidate"
	b, _ := json.Marshal(wrongCandidate)
	if refused := axi(t, bin, repo, home, string(b)); refused["outcome"] != "refused" {
		t.Fatalf("validation accepted a different candidate SHA: %v", refused)
	}
	b, _ = json.Marshal(request)
	started := axi(t, bin, repo, home, string(b))
	if started["outcome"] != "ok" {
		t.Fatalf("host local validation: %v", started)
	}
	ready := waitPipeline(t, bin, repo, home)
	run := runOf(t, ready)
	validation, _ := ready["local_validation"].(map[string]any)
	if run["status"] != "locally-ready" || run["candidate"] != request["candidate"] || run["pipeline"].(map[string]any)["outcome"] != "clean-pass" || validation["ready"] != true || validation["candidate"] != request["candidate"] || validation["source_head"] != r["submitted"].(map[string]any)["head"] || validation["source_branch"] != r["submitted"].(map[string]any)["branch"] || validation["source_matches"] != true || validation["candidate_ref"] == "" || validation["target"] != target {
		t.Fatalf("validation did not qualify the exact committed candidate: %v", run)
	}
	if got := strings.Join(stringsOf(ready["actions"]), ","); strings.Contains(got, "pipeline") || strings.Contains(got, "handback") {
		t.Fatalf("host local validation exposed host-owned actions: %s", got)
	}
	stopDaemonAndWait(t, home)
	store, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	storedRun := store.Runs[ready["run_id"].(string)]
	if _, err := controllerGit(repo, "merge", "--ff-only", validation["candidate_ref"].(string)); err != nil {
		t.Fatal(err)
	}
	storedRun.Pipeline.Handback = "handed-back"
	if err := persist(home, store); err != nil {
		t.Fatal(err)
	}
	handed := axi(t, bin, repo, home, `{"version":2,"op":"inspect","host":{"name":"fake-host","id":"task-7"}}`)
	hostResult := handed["host_result"].(map[string]any)
	if hostResult["current"] != true || !has(stringsOf(handed["actions"]), "accept-head") {
		t.Fatalf("handed-back host run lost its current state or normal actions: %v", handed)
	}
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "candidate moved after validation")
	moved := axi(t, bin, repo, home, `{"version":2,"op":"inspect","host":{"name":"fake-host","id":"task-7"}}`)
	validation = moved["local_validation"].(map[string]any)
	if validation["ready"] != true || validation["candidate"] != request["candidate"] || validation["source_matches"] != false {
		t.Fatalf("candidate evidence was misattributed after source moved: %v", validation)
	}
	request["candidate"] = strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	request["run_id"], request["expected"], request["input_id"], request["gate_id"] = moved["run_id"], moved["token"], moved["input_id"], moved["gate_id"]
	request["action_id"] = "host-new-candidate"
	b, _ = json.Marshal(request)
	if refused := axi(t, bin, repo, home, string(b)); refused["outcome"] != "refused" {
		t.Fatalf("new commit inherited old candidate readiness: %v", refused)
	}
}

func TestEmbeddedHostLocalValidationInvalidatesAfterRepairCommit(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, func(root string) map[string]any {
		p := repairPlan(root)
		p["not_applicable"] = map[string]string{"docs": "no documentation", "push": "local fixture", "pr": "local fixture", "ci": "local fixture"}
		return p
	})
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "require-test"), []byte("repaired\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target, submitted := runOf(t, v)["target"], runOf(t, v)["candidate"]
	v = hostCall(t, bin, repo, home, v, "new", "host-repair-takeover", nil)
	settings := map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, step := range []struct {
		op    string
		extra map[string]any
	}{{"apply", map[string]any{"settings": settings}}, {"resolve-rules", nil}} {
		v = hostCall(t, bin, repo, home, v, step.op, "repair-"+step.op, step.extra)
		if v["outcome"] != "ok" {
			t.Fatalf("host %s: %v", step.op, v)
		}
	}
	r := runOf(t, v)
	request := map[string]any{"version": 2, "op": "validate", "run_id": v["run_id"], "expected": v["token"], "input_id": v["input_id"], "gate_id": v["gate_id"], "action_id": "host-repair-validation", "reason": "validate exact candidate", "host": fakeHost, "intent": "Change the sample", "target": target, "candidate": r["candidate"]}
	b, _ := json.Marshal(request)
	if started := axi(t, bin, repo, home, string(b)); started["outcome"] != "ok" {
		t.Fatalf("host local validation: %v", started)
	}
	ready := waitPipeline(t, bin, repo, home)
	r = runOf(t, ready)
	validation := ready["local_validation"].(map[string]any)
	if r["status"] != "locally-ready" || validation["ready"] != true || r["candidate"] == submitted || validation["candidate"] != r["candidate"] {
		t.Fatalf("repair candidate did not receive fresh readiness: %v", r["pipeline"])
	}
	for _, stage := range []string{"review", "test", "lint"} {
		if result := stageOf(t, ready, stage); result["status"] != "passed" || result["candidate"] != r["candidate"] {
			t.Fatalf("%s inherited stale evidence across repair: %v", stage, result)
		}
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 2 || got["lint"] != 1 {
		t.Fatalf("pipeline did not rerun tests on the repaired SHA: %v", got)
	}
	if validation["source_matches"] != true || strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")) != submitted {
		t.Fatalf("host source branch moved before adoption: %v", validation)
	}
	git(t, repo, "merge-base", "--is-ancestor", submitted.(string), validation["candidate"].(string))
	git(t, repo, "merge", "--ff-only", validation["candidate_ref"].(string))
	if head := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")); head != validation["candidate"] {
		t.Fatalf("host fast-forward adopted a different SHA: %s != %v", head, validation["candidate"])
	}
}

func TestEmbeddedHostLocalValidationBlocksLintFailure(t *testing.T) {
	t.Parallel()
	plan := func(root string) map[string]any {
		p := localPlan(root)
		p["lint"] = [][]string{{"/bin/false"}}
		return p
	}
	bin, repo, home, v := pipelineFixture(t, plan)
	target := runOf(t, v)["target"]
	v = hostCall(t, bin, repo, home, v, "new", "host-lint-takeover", nil)
	settings := map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, step := range []struct {
		op    string
		extra map[string]any
	}{{"apply", map[string]any{"settings": settings}}, {"resolve-rules", nil}} {
		v = hostCall(t, bin, repo, home, v, step.op, "lint-"+step.op, step.extra)
		if v["outcome"] != "ok" {
			t.Fatalf("host %s: %v", step.op, v)
		}
	}
	r := runOf(t, v)
	request := map[string]any{"version": 2, "op": "validate", "run_id": v["run_id"], "expected": v["token"], "input_id": v["input_id"], "gate_id": v["gate_id"], "action_id": "host-lint-validation", "reason": "validate exact candidate", "host": fakeHost, "intent": "Change the sample", "target": target, "candidate": r["candidate"]}
	b, _ := json.Marshal(request)
	if started := axi(t, bin, repo, home, string(b)); started["outcome"] != "ok" {
		t.Fatalf("host local validation: %v", started)
	}
	failed := waitPipeline(t, bin, repo, home)
	r = runOf(t, failed)
	validation, _ := failed["local_validation"].(map[string]any)
	if r["status"] == "locally-ready" || validation["ready"] != false || stageOf(t, failed, "review")["status"] != "passed" || stageOf(t, failed, "test")["status"] != "passed" || stageOf(t, failed, "docs")["status"] != "not-applicable" || stageOf(t, failed, "lint")["status"] != "failed" {
		t.Fatalf("lint failure did not block readiness after earlier stages: %v", r["pipeline"])
	}
}

func TestEmbeddedHostOwnsDelivery(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	remote := filepath.Join(filepath.Dir(repo), "remote.git")
	git(t, filepath.Dir(repo), "init", "--bare", remote)
	git(t, repo, "remote", "add", "origin", remote)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
	v := axi(t, bin, repo, home, string(b))
	attachedRun := runOf(t, v)
	attachedStartedAt := attachedRun["started_at"]
	if _, err := time.Parse(time.RFC3339, attachedStartedAt.(string)); err != nil {
		t.Fatalf("attached run started_at is invalid: %v", attachedRun)
	}
	if _, err := time.Parse(time.RFC3339Nano, attachedRun["stage_started_at"].(string)); err != nil {
		t.Fatalf("attached stage_started_at is invalid: %v", attachedRun)
	}
	invocations := installFake(t, home, "")
	writeFixerConfig(t, home, FixerConfig{Executable: filepath.Join(filepath.Dir(home), "fake-pi"), Model: "fixture/model", Name: "Fixer", Email: "fixer@example.invalid", Checks: [][]string{{"/bin/true"}}})
	host, _ := runOf(t, v)["host"].(map[string]any)
	if v["outcome"] != "ok" || host["name"] != "fake-host" || host["id"] != "task-7" {
		t.Fatalf("attach must record host identity: %v", v)
	}

	observer := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if observer["run_id"] != v["run_id"] || strings.Join(stringsOf(observer["actions"]), ",") != "attach,inspect" || !strings.Contains(strings.Join(stringsOf(observer["blocked"]), "\n"), "owned by host fake-host task-7") {
		t.Fatalf("a standalone client may only observe a host run: %v", observer)
	}
	if refused := mutate(t, bin, repo, home, observer, "apply", "standalone-apply", map[string]any{"mode": "ask", "preset": "full", "limit": 9, "rules": []string{}}); refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "owned by host") {
		t.Fatalf("standalone mutation of a host run: %v", refused)
	}

	v = hostPrepare(t, bin, repo, home, v, target, "-1")
	if missing := hostCall(t, bin, repo, home, v, "review", "review-no-grant", nil); missing["outcome"] != "refused" || !strings.Contains(missing["error"].(string), "grant") {
		t.Fatalf("host review needs a host grant: %v", missing)
	}
	first := hostCall(t, bin, repo, home, v, "review", "review-1", map[string]any{"grant": "round-1"})
	if running, _ := first["host_result"].(map[string]any); first["outcome"] != "ok" || running["status"] != "running" || running["current"] != true {
		t.Fatalf("a running review of the unchanged head is current: %v", first)
	}
	activeRun := runOf(t, first)
	activeStageStartedAt, ok := activeRun["stage_started_at"].(string)
	if !ok {
		t.Fatalf("running host stage_started_at is missing: %v", activeRun)
	}
	if _, err := time.Parse(time.RFC3339Nano, activeStageStartedAt); err != nil || activeRun["stage"] == attachedRun["stage"] || activeStageStartedAt == attachedRun["stage_started_at"] {
		t.Fatalf("review stage timestamp did not advance: %v", activeRun)
	}
	inspectedActive := axi(t, bin, repo, home, fmt.Sprintf(`{"version":2,"op":"inspect","run_id":%q,"host":{"name":"fake-host","id":"task-7","metadata":{"worker":"author-1"}}}`, first["run_id"]))
	if runOf(t, inspectedActive)["started_at"] != attachedStartedAt || runOf(t, inspectedActive)["stage_started_at"] != activeStageStartedAt {
		t.Fatalf("inspect by run_id changed active timestamps: attach=%v inspect=%v", first, inspectedActive)
	}
	if replay := hostCall(t, bin, repo, home, v, "review", "review-1", map[string]any{"grant": "round-1"}); replay["token"] != first["token"] {
		t.Fatalf("replay must return the receipt: %v", replay)
	}
	v = hostSettleWithFindings(t, bin, repo, home)
	head := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	result, _ := v["host_result"].(map[string]any)
	findings, _ := result["findings"].([]any)
	if refused := hostCall(t, bin, repo, home, v, "validate", "review-only-validation", map[string]any{"candidate": result["head"], "target": result["target"], "intent": "Review sample change"}); refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "trusted local-only pipeline plan") {
		t.Fatalf("review-only grant authorized the pipeline: %v", refused)
	}
	if result["grant"] != "round-1" || result["head"] != head || result["target"] != target || result["review_base"] != target || result["verdict"] != "findings" || result["current"] != true || len(findings) != 1 || findings[0].(map[string]any)["head"] != head {
		t.Fatalf("host result must carry exact-head findings and verdict: %v", v)
	}
	run := runOf(t, v)
	if _, err := time.Parse(time.RFC3339, run["started_at"].(string)); err != nil {
		t.Fatalf("run started_at is not RFC 3339: %v", run["started_at"])
	}
	finishedStageStartedAt := run["stage_started_at"].(string)
	if _, err := time.Parse(time.RFC3339Nano, finishedStageStartedAt); err != nil || finishedStageStartedAt != activeStageStartedAt || run["stage"] != activeRun["stage"] {
		t.Fatalf("unchanged review stage timestamp changed after completion: %v", run)
	}
	inspected := axi(t, bin, repo, home, fmt.Sprintf(`{"version":2,"op":"inspect","run_id":%q,"host":{"name":"fake-host","id":"task-7","metadata":{"worker":"author-1"}}}`, v["run_id"]))
	inspectedRun := runOf(t, inspected)
	if inspected["outcome"] != "ok" || inspectedRun["started_at"] != attachedStartedAt || inspectedRun["stage_started_at"] != finishedStageStartedAt {
		t.Fatalf("inspect by run_id changed host timestamps: attach=%v inspect=%v", v, inspected)
	}
	term := startTerminal(t, bin, repo, home)
	term.waitFor(t, "Host: fake-host task-7 | grant round-1 | findings | current true")
	if _, err := io.WriteString(term.stdin, "v\n"); err != nil {
		t.Fatal(err)
	}
	term.waitFor(t, "refused run is owned by host fake-host task-7")
	if again := hostCall(t, bin, repo, home, v, "review", "review-1-again", map[string]any{"grant": "round-1"}); again["outcome"] != "refused" || !strings.Contains(again["error"].(string), "grant already used") {
		t.Fatalf("one grant must buy one review: %v", again)
	}

	for _, op := range []string{"repair", "resolve-conflict", "pipeline", "handback", "decide", "rerun-from-start", "save"} {
		refused := hostCall(t, bin, repo, home, v, op, "host-"+op, map[string]any{"selected": FindingIDs(nil), "choice": "accept-head"})
		if refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "the host owns") {
			t.Fatalf("host mode must delegate %s: %v", op, refused)
		}
		if has(stringsOf(v["actions"]), op) {
			t.Fatalf("host run offers %s: %v", op, v["actions"])
		}
	}

	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("reviewed and fixed by the host author\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "-c", "user.name=Author", "-c", "user.email=author@example.invalid", "commit", "-am", "author repair")
	moved := hostSettle(t, bin, repo, home)
	if moved["host_result"].(map[string]any)["current"] != false {
		t.Fatalf("a verdict for a moved head must not be current: %v", moved)
	}
	next := hostCall(t, bin, repo, home, moved, "new", "host-new", nil)
	successor := runOf(t, next)
	if next["outcome"] != "ok" || successor["predecessor"] != v["run_id"] || successor["review_used"] != float64(1) || successor["host"].(map[string]any)["id"] != "task-7" {
		t.Fatalf("a host successor must keep the lineage and usage: %v", next)
	}
	next = hostPrepare(t, bin, repo, home, next, target, "-2")
	if reused := hostCall(t, bin, repo, home, next, "review", "review-2-reused", map[string]any{"grant": "round-1"}); reused["outcome"] != "refused" || !strings.Contains(reused["error"].(string), "grant already used") {
		t.Fatalf("a successor must not reuse a spent grant: %v", reused)
	}
	if second := hostCall(t, bin, repo, home, next, "review", "review-2", map[string]any{"grant": "round-2"}); second["outcome"] != "ok" {
		t.Fatalf("the host cap, not the Greenhouse limit of 1, decides the second review: %v", second)
	}
	final := hostSettle(t, bin, repo, home)
	newHead := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if r := final["host_result"].(map[string]any); r["grant"] != "round-2" || r["head"] != newHead || r["current"] != true || runOf(t, final)["review_used"] != float64(2) || final["decision"] != nil {
		t.Fatalf("second round: %v", final)
	}
	for _, blocked := range stringsOf(final["blocked"]) {
		if strings.Contains(blocked, "budget exhausted") || strings.Contains(blocked, "selected repair unavailable") {
			t.Fatalf("Greenhouse made a cap decision for the host: %v", final["blocked"])
		}
	}

	term.waitFor(t, "grant round-2")
	if _, err := io.WriteString(term.stdin, "q\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-term.done; err != nil {
		t.Fatalf("terminal detach: %v", err)
	}
	calls, _ := os.ReadFile(invocations)
	if n := strings.Count(string(calls), "invoked"); n != 2 {
		t.Fatalf("expected exactly two reviewer invocations and no fixer, got %d", n)
	}
	if refs := git(t, repo, "for-each-ref", "refs/greenhouse"); refs != "" {
		t.Fatalf("host mode created candidate refs: %s", refs)
	}
	if published := git(t, remote, "for-each-ref"); published != "" {
		t.Fatalf("host mode published: %s", published)
	}
	if worktrees := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(worktrees, "worktree ") != 1 {
		t.Fatalf("host mode created a private worktree: %s", worktrees)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "greenhouse-leases")); !os.IsNotExist(err) {
		t.Fatalf("host mode took candidate custody: %v", err)
	}
}

func TestHostOwnershipBoundaries(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	standalone := axi(t, bin, repo, home, `{"version":2,"op":"attach"}`)
	b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
	if taken := axi(t, bin, repo, home, string(b)); taken["outcome"] != "refused" || !strings.Contains(taken["error"].(string), "standalone run owns") || runOf(t, taken)["host"] != nil {
		t.Fatalf("a host must not silently adopt a standalone run: %v", taken)
	}
	replaced := hostCall(t, bin, repo, home, standalone, "new", "host-takes-over", nil)
	if replaced["outcome"] != "ok" || runOf(t, replaced)["host"] == nil || runOf(t, replaced)["review_used"] != float64(0) {
		t.Fatalf("an explicit host new must replace the standalone run: %v", replaced)
	}
	other := map[string]any{"version": 2, "op": "attach", "host": map[string]any{"name": "other-host", "id": "task-9"}}
	b, _ = json.Marshal(other)
	if observed := axi(t, bin, repo, home, string(b)); observed["outcome"] != "ok" || runOf(t, observed)["host"].(map[string]any)["id"] != "task-7" || strings.Join(stringsOf(observed["actions"]), ",") != "attach,inspect" {
		t.Fatalf("a second host may only observe the settled run before new: %v", observed)
	}
	if invalid := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"","id":"x"}}`); invalid["outcome"] != "refused" {
		t.Fatalf("an empty host name must refuse: %v", invalid)
	}
}

func TestHostReviewRecoveryPreservesGrantAcrossChoices(t *testing.T) {
	for _, choice := range []string{"adopt", "discard", "new-run"} {
		t.Run(choice, func(t *testing.T) {
			t.Parallel()
			bin, repo, home, v := prepareFixture(t)
			root := filepath.Dir(home)
			fake := filepath.Join(root, "fake-pi")
			writeExecutable(t, fake, `#!/usr/bin/python3
import json,os,sys,time
if '--list-models' in sys.argv:
 print('fixture model')
 sys.exit(0)
root=os.path.dirname(__file__)
with open(root+'/runner-pid','w') as f: f.write(str(os.getppid()))
with open(root+'/reviewer-pid.tmp','w') as f: f.write(str(os.getpid()))
os.rename(root+'/reviewer-pid.tmp',root+'/reviewer-pid')
while not os.path.exists(root+'/release-review'):
 time.sleep(0.01)
b=json.JSONDecoder().raw_decode(sys.stdin.read())[0]
v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'recovery','priority':'P2','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Fixture finding','action':'Inspect the fixture','rule':'','head':b['Head']}]}
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
`)
			v = hostCall(t, bin, repo, home, v, "new", "host-new-recovery-"+choice, nil)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD~1"))
			v = hostPrepare(t, bin, repo, home, v, target, "-recovery-"+choice)
			started := hostCall(t, bin, repo, home, v, "review", "host-review-recovery-"+choice, map[string]any{"grant": "round-1"})
			if started["outcome"] != "ok" {
				t.Fatal(started)
			}
			deadline := time.Now().Add(10 * time.Second)
			pidPath := filepath.Join(root, "reviewer-pid")
			for time.Now().Before(deadline) {
				if _, err := os.Stat(pidPath); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			pidBytes, err := os.ReadFile(pidPath)
			if err != nil {
				t.Fatalf("reviewer did not start: %v", err)
			}
			var reviewerPID int
			if _, err = fmt.Sscan(string(pidBytes), &reviewerPID); err != nil || reviewerPID <= 0 {
				t.Fatalf("invalid reviewer pid %q: %v", pidBytes, err)
			}
			runnerBytes, err := os.ReadFile(filepath.Join(root, "runner-pid"))
			if err != nil {
				t.Fatal(err)
			}
			var runnerPID int
			if _, err = fmt.Sscan(string(runnerBytes), &runnerPID); err != nil || runnerPID <= 0 {
				t.Fatalf("invalid executor runner pid %q: %v", runnerBytes, err)
			}
			pidBytes, err = os.ReadFile(filepath.Join(home, "pid"))
			if err != nil {
				t.Fatal(err)
			}
			var daemonPID int
			if err = json.Unmarshal(pidBytes, &daemonPID); err != nil || daemonPID <= 0 {
				t.Fatalf("invalid daemon pid %q: %v", pidBytes, err)
			}
			signalExpectedDaemon(t, daemonPID, home, syscall.SIGKILL)
			waitDaemonExit(t, home)
			if choice == "adopt" {
				if err = os.WriteFile(filepath.Join(root, "release-review"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				var adopted map[string]any
				for time.Now().Before(deadline.Add(15 * time.Second)) {
					adopted = axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
					run := runOf(t, adopted)
					if run != nil {
						if recoveries, _ := run["recoveries"].([]any); len(recoveries) > 0 {
							break
						}
					}
					time.Sleep(20 * time.Millisecond)
				}
				run := runOf(t, adopted)
				if run == nil {
					t.Fatalf("review recovery did not settle: %v", adopted)
				}
				recoveries, ok := run["recoveries"].([]any)
				if !ok || len(recoveries) != 1 || recoveries[0].(map[string]any)["answer"].(map[string]any)["choice"] != "adopt" {
					t.Fatalf("complete review was not adopted during recovery reconciliation: %v", adopted)
				}
				assertHostGrant(t, adopted, "round-1", 1)
				return
			}
			kill := "import os,signal,sys; " + runnerKillChild("sys.argv[1]", "len(args)>2 and args[1]=='_run-child' and os.path.basename(args[0])=='greenhouse'")
			if out, err := exec.Command("python3", "-c", kill, strconv.Itoa(runnerPID)).CombinedOutput(); err != nil {
				t.Fatalf("kill executor runner: %v: %s", err, out)
			}
			mustSignalExpectedProcess(t, reviewerPID, syscall.SIGKILL, func(argv []string, _ []byte, _ string) bool {
				return len(argv) > 1 && argv[1] == fake
			})
			var recovered map[string]any
			for time.Now().Before(deadline.Add(15 * time.Second)) {
				recovered = axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
				if r := runOf(t, recovered); r != nil && r["status"] == "recovery-required" {
					if rec, ok := r["recovery"].(map[string]any); ok && len(rec["options"].([]any)) > 1 {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
			}
			if r := runOf(t, recovered); r["status"] != "recovery-required" || len(r["recovery"].(map[string]any)["options"].([]any)) < 2 {
				t.Fatalf("interrupted host review did not require recovery: %v", recovered)
			}
			choiceResult := hostCall(t, bin, repo, home, recovered, "recover", "host-review-recover-"+choice, map[string]any{"choice": choice})
			if choiceResult["outcome"] != "ok" {
				t.Fatal(choiceResult)
			}
			if choice == "discard" {
				assertHostGrant(t, choiceResult, "round-1", 2)
				return
			}
			next := runOf(t, choiceResult)
			if next["host_grants"].([]any)[0] != "round-1" || next["review_used"] != float64(1) || next["host"].(map[string]any)["id"] != "task-7" {
				t.Fatalf("new-run did not retain the spent host grant and usage: %v", choiceResult)
			}
			v = hostPrepare(t, bin, repo, home, choiceResult, next["target"].(string), "-next")
			if reused := hostCall(t, bin, repo, home, v, "review", "reuse-recovered-grant", map[string]any{"grant": "round-1"}); reused["outcome"] != "refused" || !strings.Contains(reused["error"].(string), "grant already used") {
				t.Fatalf("new-run reused the recovered grant: %v", reused)
			}
			if err = os.WriteFile(filepath.Join(root, "release-review"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			nextReview := hostCall(t, bin, repo, home, v, "review", "new-grant-after-recovery", map[string]any{"grant": "round-2"})
			if nextReview["outcome"] != "ok" {
				t.Fatal(nextReview)
			}
			assertHostGrant(t, hostSettle(t, bin, repo, home), "round-2", 2, "round-1", "round-2")
		})
	}
}

func assertHostGrant(t *testing.T, v map[string]any, grant string, reviews int, expectedGrants ...string) {
	t.Helper()
	if len(expectedGrants) == 0 {
		expectedGrants = []string{grant}
	}
	result := v["host_result"].(map[string]any)
	run := runOf(t, v)
	grants := run["host_grants"].([]any)
	if result["grant"] != grant || run["review_used"] != float64(reviews) || len(grants) != len(expectedGrants) {
		t.Fatalf("host grant or usage changed: result=%v run=%v", result, run)
	}
	for i, want := range expectedGrants {
		if grants[i] != want {
			t.Fatalf("host grant history = %v, want %v", grants, expectedGrants)
		}
	}
}

func TestHostReviewResumesUnderItsGrant(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := prepareFixture(t)
	root := installAgentCLIs(t, home)
	setModes(t, root, "codex", "unavailable", "success")
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD~1"))
	v = hostCall(t, bin, repo, home, v, "new", "host-new", nil)
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 4, "rules": []string{"unslop"}, "reviewer_backend": "codex", "reviewer_model": "gpt-5.6-luna", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, step := range []struct {
		op    string
		extra map[string]any
	}{{"apply", map[string]any{"settings": settings}}, {"prepare", map[string]any{"intent": "Review sample change", "target": target}}, {"resolve-rules", nil}, {"review", map[string]any{"grant": "round-1"}}} {
		if v = hostCall(t, bin, repo, home, v, step.op, "host-"+step.op, step.extra); v["outcome"] != "ok" {
			t.Fatalf("host %s: %v", step.op, v)
		}
	}
	paused := hostSettle(t, bin, repo, home)
	if r := paused["host_result"].(map[string]any); r["status"] != "paused" || r["grant"] != "round-1" || r["verdict"] != nil {
		t.Fatalf("a backend pause keeps the grant without a verdict: %v", paused)
	}
	if resumed := hostCall(t, bin, repo, home, paused, "resume", "host-resume", nil); resumed["outcome"] != "ok" {
		t.Fatalf("host resume: %v", resumed)
	}
	done := hostSettle(t, bin, repo, home)
	if r := done["host_result"].(map[string]any); r["grant"] != "round-1" || r["verdict"] != "clean" || runOf(t, done)["review_used"] != float64(1) {
		t.Fatalf("the resumed review must answer the same grant once: %v", done)
	}
	if calls := agentCalls(t, root, "codex"); len(calls) != 2 {
		t.Fatalf("expected the paused and resumed calls, got %d", len(calls))
	}
}

func TestHostSuccessorDropsFindingsOutsideCurrentTargetDiff(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "-b", "candidate")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("introduced defect\nsecond line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	installFake(t, home, `original_dumps=json.dumps

def add_second_finding(value, *args, **kwargs):
 if isinstance(value, dict) and value.get('verdict')=='findings':
  if os.path.exists(root+'/clean-review'):
   value['verdict'], value['findings'] = 'clean', []
  else:
   value['findings'].append(dict(value['findings'][0], start=2, end=2, explanation='Defect two'))
 return original_dumps(value, *args, **kwargs)
json.dumps=add_second_finding`)
	v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), base, "-old-target")
	hostCall(t, bin, repo, home, v, "review", "old-target-review", map[string]any{"grant": "old-target"})
	v = hostSettleWithFindings(t, bin, repo, home)
	if len(v["host_result"].(map[string]any)["findings"].([]any)) != 2 {
		t.Fatalf("first review did not raise both findings: %v", v["host_result"])
	}
	git(t, repo, "checkout", "main")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("introduced defect\nsecond line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "target introduces reviewed lines")
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "candidate")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--no-edit", "main")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("introduced defect\ncandidate changed line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "change second candidate line")
	v = hostSettle(t, bin, repo, home)
	v = hostCall(t, bin, repo, home, v, "new", "merged-target-successor", nil)
	externalDiff := filepath.Join(filepath.Dir(home), "external-diff")
	if err := os.WriteFile(externalDiff, []byte(`#!/bin/sh
printf '%s\n' 'diff --git a/sample.txt b/sample.txt' '--- a/sample.txt' '+++ b/sample.txt' '@@ -0,0 +1 @@' '+external diff output'
`), 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "diff.external", externalDiff)
	v = hostPrepare(t, bin, repo, home, v, target, "-new-target")
	run := runOf(t, v)
	findings, ok := run["host_findings"].([]any)
	if !ok || len(findings) != 1 || findings[0].(map[string]any)["start"] != float64(2) {
		t.Fatalf("only the finding in the real current diff should remain: %v", run["host_findings"])
	}
	carried, ok := run["host_carried_findings"].([]any)
	if !ok || len(carried) != 2 {
		t.Fatalf("inspect must explain every carried finding: %v", run["host_carried_findings"])
	}
	if carried[0].(map[string]any)["kept"] != false || !strings.Contains(carried[0].(map[string]any)["reason"].(string), "outside changed hunks") || carried[1].(map[string]any)["kept"] != true {
		t.Fatalf("classification must use the prepared diff, not external diff output: %v", carried)
	}
	v = hostCall(t, bin, repo, home, v, "prepare", "-repeat-prepare", map[string]any{"intent": "Review sample change", "target": target})
	if v["outcome"] != "ok" {
		t.Fatalf("repeat prepare: %v", v)
	}
	run = runOf(t, v)
	carried, ok = run["host_carried_findings"].([]any)
	if !ok || len(carried) != 2 || carried[0].(map[string]any)["kept"] != false {
		t.Fatalf("repeated prepare must retain every carried disposition: %v", run["host_carried_findings"])
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "clean-review"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	hostCall(t, bin, repo, home, v, "review", "clean-successor-review", map[string]any{"grant": "clean-successor"})
	v = hostSettle(t, bin, repo, home)
	result := v["host_result"].(map[string]any)
	findings, _ = result["findings"].([]any)
	if result["status"] != "outstanding-findings" || len(findings) != 2 {
		t.Fatalf("a clean review without resolution answers must keep carried findings open: %v", result)
	}
	if status := runOf(t, v)["status"]; status != "outstanding-findings" {
		t.Fatalf("run status must agree with the host result: %v", status)
	}
	if carried, ok = result["carried_findings"].([]any); !ok || len(carried) != 2 {
		t.Fatalf("host result must retain the prior disposition record: %v", result)
	}
	v = hostCall(t, bin, repo, home, v, "new", "after-clean-review", nil)
	if findings, _ = runOf(t, v)["host_findings"].([]any); len(findings) != 2 {
		t.Fatalf("the next successor must retain unresolved findings: %v", findings)
	}
}

func TestHostAcceptedHeadTargetMergeReview(t *testing.T) {
	for _, tc := range []struct {
		name, targetLine string
		introduced       bool
	}{
		{name: "unchanged finding remains open without a resolution", targetLine: "third baseline"},
		{name: "target-introduced finding remains blocking", targetLine: "target change", introduced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin, repo, home := fixture(t)
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("stable line\nsecond baseline\nthird baseline\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "sample.txt")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base file")
			t1 := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			git(t, repo, "checkout", "-b", "candidate")
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("trust = os.Getenv(\"APP_MODE\")\nsecond baseline\nthird baseline\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "sample.txt")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
			installFake(t, home, "")
			fake := filepath.Join(filepath.Dir(home), "fake-pi")
			script, err := os.ReadFile(fake)
			if err != nil {
				t.Fatal(err)
			}
			defaultAnswer := "v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'model-id','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}]}"
			answer := `prior=b.get('PriorFindings',[])
line=1
introduced=False
if prior and 'target change' in raw:
 line=3
 introduced=True
f={'id':'ignored','priority':'P1','origin':'correctness','file':'sample.txt','start':line,'end':line,'explanation':'Environment value is unsafe','action':'Remove unsafe trust','rule':'','head':b['Head']}
if introduced:
 f['target_introduced']=True
v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[f]}`
			if !strings.Contains(string(script), defaultAnswer) {
				t.Fatal("fake reviewer answer template not found")
			}
			if err := os.WriteFile(fake, []byte(strings.Replace(string(script), defaultAnswer, answer, 1)), 0700); err != nil {
				t.Fatal(err)
			}
			v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), t1, "-accepted-head")
			v = hostCall(t, bin, repo, home, v, "review", "accepted-head-review", map[string]any{"grant": "accepted-head-review"})
			if v["outcome"] != "ok" {
				t.Fatalf("first review: %v", v)
			}
			v = hostSettleWithFindings(t, bin, repo, home)
			first := v["host_result"].(map[string]any)["findings"].([]any)[0].(map[string]any)
			if !strings.Contains(strings.Join(stringsOf(v["actions"]), ","), "accept-head") {
				t.Fatalf("host has no acceptance action for the settled review: %v", v["actions"])
			}
			accepted := hostCall(t, bin, repo, home, v, "accept-head", "accept-head", map[string]any{"reason": "Accept reviewed candidate head"})
			if accepted["outcome"] != "ok" {
				t.Fatalf("host acceptance: %v", accepted)
			}
			acceptedHead := runOf(t, accepted)["candidate"]
			acceptedRecords, _ := runOf(t, accepted)["host_acceptances"].([]any)
			if len(acceptedRecords) != 1 || acceptedRecords[0].(map[string]any)["candidate"] != acceptedHead {
				t.Fatalf("host did not record the accepted head: %v", runOf(t, accepted))
			}
			git(t, repo, "checkout", "main")
			if tc.introduced {
				if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("stable line\nsecond baseline\n"+tc.targetLine+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				git(t, repo, "add", "sample.txt")
				git(t, repo, "-c", "user.name=Target", "-c", "user.email=target@example.invalid", "commit", "-m", "advance target F")
			} else {
				if err := os.WriteFile(filepath.Join(repo, "target-only.txt"), []byte("target advances another file\n"), 0600); err != nil {
					t.Fatal(err)
				}
				git(t, repo, "add", "target-only.txt")
				git(t, repo, "-c", "user.name=Target", "-c", "user.email=target@example.invalid", "commit", "-m", "advance target G")
			}
			t2 := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			git(t, repo, "checkout", "candidate")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--no-edit", "main")
			v = hostCall(t, bin, repo, home, accepted, "new", "target-merge-successor", nil)
			v = hostPrepare(t, bin, repo, home, v, t2, "-target-merge")
			v = hostCall(t, bin, repo, home, v, "review", "target-merge-review", map[string]any{"grant": "target-merge-review"})
			if v["outcome"] != "ok" {
				t.Fatalf("target-merge review: %v", v)
			}
			v = hostSettle(t, bin, repo, home)
			result := v["host_result"].(map[string]any)
			findings, _ := result["findings"].([]any)
			if !tc.introduced {
				dismissed, _ := result["dismissed_findings"].([]any)
				reasons, _ := result["dismissal_reasons"].(map[string]any)
				if result["status"] != "outstanding-findings" || len(findings) != 1 || len(dismissed) != 1 || dismissed[0].(map[string]any)["id"] != first["id"] || reasons[first["id"].(string)] != "out of scope: byte-identical finding code since accepted head" || result["accepted_heads"].([]any)[0].(map[string]any)["candidate"] != acceptedHead {
					t.Fatalf("accepted code still needs an explicit resolution: %v", result)
				}
			} else {
				introducedFinding := false
				for _, item := range findings {
					finding := item.(map[string]any)
					introducedFinding = introducedFinding || finding["priority"] == "P1" && finding["start"] == float64(3)
				}
				if result["status"] != "outstanding-findings" || !introducedFinding {
					t.Fatalf("target-introduced finding should block: %v", result)
				}
			}
		})
	}
}

func TestHostReviewMovedTarget(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "-b", "candidate")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	git(t, repo, "checkout", "main")
	if err := os.WriteFile(filepath.Join(repo, "target-only.txt"), []byte("target advance\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "target-only.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "advance target")
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "candidate")
	installFake(t, home, "")
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, "main", "-moved")
	run := runOf(t, v)
	if diff, _ := run["selected_diff"].(string); !strings.Contains(diff, "+review me") || strings.Contains(diff, "target-only.txt") {
		t.Fatalf("prepare included reverse target changes: %s", diff)
	}
	if run["target"] != target || run["review_base"] != base {
		t.Fatalf("prepare must retain target and report merge-base: target=%v review_base=%v", run["target"], run["review_base"])
	}
	v = hostCall(t, bin, repo, home, v, "review", "review-moved", map[string]any{"grant": "round-moved"})
	if v["outcome"] != "ok" {
		t.Fatal(v)
	}
	v = hostSettle(t, bin, repo, home)
	run = runOf(t, v)
	review := run["review"].(map[string]any)
	if diff := review["diff"].(string); strings.Contains(diff, "target-only.txt") || diff != run["selected_diff"] {
		t.Fatalf("review included reverse target changes: %s", diff)
	}
	if paths := stringsOf(review["paths"]); strings.Join(paths, ",") != "sample.txt" {
		t.Fatalf("review paths include target changes: %v", paths)
	}
	captured, err := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
	if err != nil {
		t.Fatal(err)
	}
	var input struct {
		Input struct {
			Target string
			Files  []struct{ Path string }
		}
	}
	if err := json.Unmarshal(captured, &input); err != nil {
		t.Fatal(err)
	}
	if input.Input.Target != target || len(input.Input.Files) != 1 || input.Input.Files[0].Path != "sample.txt" {
		t.Fatalf("review bundle changed Target or included target files: %s", captured)
	}
	result := v["host_result"].(map[string]any)
	if result["target"] != target || result["review_base"] != base || result["verdict"] != "findings" {
		t.Fatalf("host result must report target and effective review base: %v", result)
	}
}

func TestHostReusesSettledWorktree(t *testing.T) {
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	installFake(t, home, `deadline=time.time()+15
while not os.path.exists(root+'/release-review') and time.time()<deadline:
 time.sleep(0.01)`)
	otherHost := map[string]any{"name": "fake-host", "id": "task-8"}
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-first-host")
	v = hostCall(t, bin, repo, home, v, "review", "first-host-review", map[string]any{"grant": "round-1"})
	if v["outcome"] != "ok" {
		t.Fatalf("first host review: %v", v)
	}
	active := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-8"}}`)
	wantRefusal := "run is owned by host fake-host task-7; this client may only attach and inspect"
	if active["outcome"] != "refused" || active["error"] != wantRefusal {
		t.Fatalf("second host attached during active review: outcome=%v error=%v", active["outcome"], active["error"])
	}
	if refused := hostCall(t, bin, repo, home, active, "new", "active-second-host-new", map[string]any{"host": otherHost}); refused["outcome"] != "refused" || refused["error"] != wantRefusal {
		t.Fatalf("second host replaced active review: outcome=%v error=%v", refused["outcome"], refused["error"])
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "release-review"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	v = hostSettle(t, bin, repo, home)
	oldRun, _ := json.Marshal(runOf(t, v))
	if v["host_result"].(map[string]any)["status"] != "outstanding-findings" {
		t.Fatalf("first host review did not settle with findings: %v", v)
	}
	standaloneRequest, _ := json.Marshal(map[string]any{"version": 2, "op": "new", "run_id": v["run_id"], "expected": v["token"], "input_id": v["input_id"], "gate_id": v["gate_id"], "action_id": "standalone-new-after-host-review"})
	if refused := axi(t, bin, repo, home, string(standaloneRequest)); refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "owned by host") {
		t.Fatalf("standalone new replaced a reviewed host-owned run: %v", refused)
	}
	attached := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-8"}}`)
	if attached["outcome"] != "ok" || attached["run_id"] != v["run_id"] || strings.Join(stringsOf(attached["actions"]), ",") != "attach,inspect" {
		t.Fatalf("second host attach: outcome=%v error=%v actions=%v", attached["outcome"], attached["error"], attached["actions"])
	}
	if refused := hostCall(t, bin, repo, home, attached, "review", "other-host-direct-review", map[string]any{"host": otherHost, "grant": "round-2"}); refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "owned by host") {
		t.Fatalf("second host may not review the old run: %v", refused)
	}
	next := hostCall(t, bin, repo, home, attached, "new", "second-host-new", map[string]any{"host": otherHost})
	r := runOf(t, next)
	if next["outcome"] != "ok" || next["run_id"] == v["run_id"] || r["host"].(map[string]any)["id"] != "task-8" {
		t.Fatalf("second host must own a fresh run: %v", next)
	}
	for _, key := range []string{"predecessor", "inherited", "findings", "host_findings", "host_grants", "host_responses"} {
		if r[key] != nil {
			t.Fatalf("second host inherited %s: %v", key, r[key])
		}
	}
	if r["review_used"] != float64(0) || r["repair_used"] != float64(0) {
		t.Fatalf("second host inherited usage: %v", r)
	}
	request, _ := json.Marshal(map[string]any{"version": 2, "op": "inspect", "run_id": v["run_id"]})
	inspected := axi(t, bin, repo, home, string(request))
	preserved, _ := json.Marshal(runOf(t, inspected))
	if string(oldRun) != string(preserved) {
		t.Fatalf("old run changed after takeover:\nbefore %s\nafter %s", oldRun, preserved)
	}
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 1, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, step := range []struct {
		op    string
		extra map[string]any
	}{{"apply", map[string]any{"settings": settings}}, {"prepare", map[string]any{"intent": "Review reused worktree", "target": target}}, {"resolve-rules", nil}, {"review", map[string]any{"grant": "round-1"}}} {
		extra := map[string]any{"host": otherHost}
		for k, value := range step.extra {
			extra[k] = value
		}
		next = hostCall(t, bin, repo, home, next, step.op, "second-host-"+step.op, extra)
		if next["outcome"] != "ok" {
			t.Fatalf("second host %s: %v", step.op, next)
		}
	}
	waitReview(t, bin, repo, home)
	final := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-8"}}`)
	result := final["host_result"].(map[string]any)
	if result["status"] != "outstanding-findings" || result["host"].(map[string]any)["id"] != "task-8" || result["grant"] != "round-1" || runOf(t, final)["review_used"] != float64(1) {
		t.Fatalf("second host review did not settle independently: %v", final)
	}
}

func TestHostQuotaSettlesInconclusiveWithFailure(t *testing.T) {
	t.Parallel()
	fixtures, err := filepath.Abs(filepath.Join("..", "..", "testdata", "backends", "pi"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, kind string
		reset      time.Duration
	}{
		{"usage-limit-responses", "quota_exhausted", 77246 * time.Second},
		{"usage-limit-reset-malformed", "quota_exhausted", 0},
		{"rate-limit-responses", "rate_limited", 0},
		{"quota", "quota_exhausted", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home := fixture(t)
			base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("candidate\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "sample.txt")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
			installFake(t, home, fmt.Sprintf("sys.stdout.write(open(%q).read()); sys.exit(0)", filepath.Join(fixtures, c.name+".stdout")))
			v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), base, "")
			start := time.Now().Truncate(time.Second)
			hostCall(t, bin, repo, home, v, "review", "quota-review", map[string]any{"grant": "round-1"})
			v = hostSettle(t, bin, repo, home)
			end := time.Now()
			result := v["host_result"].(map[string]any)
			failure, _ := result["failure"].(map[string]any)
			if result["status"] != "inconclusive" || result["verdict"] != nil || result["reason"] != "quota" || failure["kind"] != c.kind || runOf(t, v)["pause"] != nil {
				t.Fatalf("hosted quota must settle inconclusive with a typed failure: %v", result)
			}
			if c.reset == 0 {
				if len(failure) != 1 {
					t.Fatalf("failure without a valid reset must carry only its kind: %v", failure)
				}
				return
			}
			at, err := time.Parse(time.RFC3339, fmt.Sprint(failure["reset_at"]))
			if err != nil || len(failure) != 2 || at.Before(start.Add(c.reset)) || at.After(end.Add(c.reset)) {
				t.Fatalf("reset_at must be the absolute provider reset: %v", failure)
			}
		})
	}
}
