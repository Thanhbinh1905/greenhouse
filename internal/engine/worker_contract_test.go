package engine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/forge"
)

func workerCommand(t *testing.T, bin, repo, home string, args ...string) map[string]any {
	t.Helper()
	c := exec.Command(bin, append([]string{"axi"}, args...)...)
	c.Dir = repo
	c.Env = append(os.Environ(), "GREENHOUSE_HOME="+home, "HOME="+filepath.Dir(home), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GREENHOUSE_TEST_PROVIDER_KEY=fixture-secret", "PATH="+filepath.Join(filepath.Dir(home), "native-bin")+":"+os.Getenv("PATH"), "PI_CODING_AGENT_DIR="+filepath.Join(filepath.Dir(home), "native-agent"), "GORACE=atexit_sleep_ms=0")
	c.Env = append(c.Env, forgeEnv(t)...)
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("axi %v: %v: %s", args, err, b)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("axi %v: %v: %s", args, err, b)
	}
	if v["outcome"] != "ok" {
		t.Fatalf("axi %v refused: %s", args, b)
	}
	return v
}

func TestWorkerLogsProtocol(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := prepareFixture(t)
	v := axi(t, bin, repo, home, `{"version":2,"op":"logs","step":"review","full":true}`)
	if v["outcome"] != "ok" || v["logs"] == nil {
		t.Fatalf("logs must return a readable empty stream before dispatch: %v", v)
	}
}

func TestWorkerSubcommands(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture has no docs"}}
	})
	state := workerCommand(t, bin, repo, home, "inspect")
	if state["run_id"] == nil {
		t.Fatal(state)
	}
	state = workerCommand(t, bin, repo, home, "pipeline", "--intent", "Change the sample", "--wait", "30s")
	if runOf(t, state)["status"] != "needs-decision" {
		t.Fatalf("bounded pipeline must stop at missing delivery configuration: %v", state)
	}
	logs := workerCommand(t, bin, repo, home, "logs", "--step", "test", "--full")["logs"].(map[string]any)
	if logs["content"] == "" {
		t.Fatal("test output is missing")
	}
}

func TestWorkerLogFollowAndRedaction(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any {
		writeExecutable(t, filepath.Join(root, "stream-gate"), "#!/usr/bin/python3\nimport sys,time\nprint('first line',flush=True)\ntime.sleep(1)\nprint('token=abcdefgh1234567890',flush=True)\n")
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{{filepath.Join(root, "stream-gate")}}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture has no docs"}}
	})
	state := workerCommand(t, bin, repo, home, "pipeline", "--wait", "1ms")
	if state["wait"] != "elapsed" || runOf(t, state)["status"] != "running" {
		t.Fatalf("bounded wait lost running state: %v", state)
	}
	var content string
	offset := 0
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); {
		v := workerCommand(t, bin, repo, home, "logs", "--step", "test", "--offset", fmt.Sprint(offset), "--follow", "--wait", "2s")
		log := v["logs"].(map[string]any)
		content += log["content"].(string)
		offset = int(log["next"].(float64))
		if strings.Contains(content, "elapsed_ms=") {
			break
		}
	}
	if !strings.Contains(content, "first line") || !strings.Contains(content, "[REDACTED]") || strings.Contains(content, "abcdefgh1234567890") {
		t.Fatalf("incremental redacted output: %s", content)
	}
	workerCommand(t, bin, repo, home, "transcript")
	waitPipeline(t, bin, repo, home)
}

func TestWorkerDeliveryContract(t *testing.T) {
	t.Parallel()
	var bare, head string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]string{{"name": "fixture-ci", "status": "completed", "conclusion": "success", "head_sha": head}}})
		case strings.HasSuffix(r.URL.Path, "/pulls/12"):
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "head": map[string]string{"sha": head}})
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`)) // Best-effort HTTP test response.
		case r.Method == http.MethodPost:
			var request struct{ Head string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode request: %v", err)
				return
			}
			b, err := exec.Command("git", "--git-dir", bare, "rev-parse", "refs/heads/"+strings.TrimPrefix(request.Head, "acme:")).Output()
			if err != nil {
				t.Error(err)
				return
			}
			head = strings.TrimSpace(string(b))
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "html_url": "https://example.invalid/pull/12", "head": map[string]string{"sha": head}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	setForgeAPI(t, server.URL)
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any {
		bare = filepath.Join(root, "remote.git")
		if err := exec.Command("git", "init", "--bare", bare).Run(); err != nil {
			t.Fatal(err)
		}
		return map[string]any{"name": "Test", "email": "test@example.invalid", "remote": bare, "github_owner": "acme", "github_repo": "garden", "pull_base": "main", "required_checks": []string{"fixture-ci"}, "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture has no docs"}}
	})
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "review-mode"), []byte("findings"), 0600); err != nil {
		t.Fatal(err)
	}
	state := workerCommand(t, bin, repo, home, "inspect")
	mutate(t, bin, repo, home, state, "apply", "ask", map[string]any{"mode": "ask", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"})
	state = workerCommand(t, bin, repo, home, "pipeline", "--wait", "30s")
	decision, ok := state["decision"].(map[string]any)
	if !ok || decision["kind"] == nil || decision["options"] == nil || state["token"] == nil {
		t.Fatalf("open gate missing: %v", state)
	}
	finding := runOf(t, state)["findings"].([]any)[0].(map[string]any)
	for _, field := range []string{"id", "priority", "file", "start", "end", "explanation", "action"} {
		if finding[field] == nil {
			t.Fatalf("missing finding %s: %v", field, finding)
		}
	}
	eventState := workerCommand(t, bin, repo, home, "watch", "--stream", state["stream"].(string), "--after", "0")
	if eventState["events"] == nil {
		t.Fatal("decision events missing")
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "fix-then-review"), []byte("clean"), 0600); err != nil {
		t.Fatal(err)
	}
	state = workerCommand(t, bin, repo, home, "decide", "repair", "--reason", "Fix the sample")
	for deadline := time.Now().Add(30 * time.Second); runOf(t, state)["status"] == "running" && time.Now().Before(deadline); {
		state = workerCommand(t, bin, repo, home, "watch", "--stream", state["stream"].(string), "--after", fmt.Sprint(state["sequence"]), "--wait", "5s")
	}
	assertDeliveryReady(t, state)
	delivery, ok := state["delivery"].(map[string]any)
	if !ok || delivery["current"] != true || delivery["pushed_head"] != head || delivery["pr_number"] != float64(12) {
		t.Fatalf("delivery evidence missing: %v", state)
	}
	handed := mutate(t, bin, repo, home, state, "handback", "handback", nil)
	if handed["outcome"] != "ok" {
		t.Fatalf("handback failed: %v", handed)
	}
	state = workerCommand(t, bin, repo, home, "inspect")
	if state["delivery"].(map[string]any)["current"] != true || len(state["blocked"].([]any)) != 0 {
		t.Fatalf("clean handback must remain current and unblocked: %v", state)
	}
	if err := os.WriteFile(filepath.Join(repo, "uncommitted"), []byte("local change"), 0600); err != nil {
		t.Fatal(err)
	}
	if workerCommand(t, bin, repo, home, "inspect")["delivery"].(map[string]any)["current"] != false {
		t.Fatal("uncommitted source changes must invalidate delivery evidence")
	}
	if err := os.Remove(filepath.Join(repo, "uncommitted")); err != nil {
		t.Fatal(err)
	}
	state = workerCommand(t, bin, repo, home, "inspect")
	if state["delivery"].(map[string]any)["current"] != true {
		t.Fatal("clean handed-back source must restore current delivery evidence")
	}
	checks := delivery["checks"].([]any)
	if len(checks) != 1 || checks[0].(map[string]any)["conclusion"] != "success" {
		t.Fatalf("required checks missing: %v", delivery)
	}
	for _, step := range []string{"review", "test", "lint", "push", "pr", "ci"} {
		if workerCommand(t, bin, repo, home, "logs", "--step", step, "--full")["logs"].(map[string]any)["content"] == "" {
			t.Fatalf("missing %s output", step)
		}
	}

	stopDaemonAndWait(t, home)
	persisted, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	run := persisted.Runs[state["run_id"].(string)]
	ci := run.Pipeline.stage("ci")
	original := ci.Checks
	failed := "failure"
	for _, evidence := range []struct {
		name     string
		required []string
		checks   []forge.CheckState
	}{
		{"absent", []string{"fixture-ci"}, nil},
		{"incomplete", []string{"fixture-ci", "missing-ci"}, original},
		{"duplicate", []string{"fixture-ci"}, append(append([]forge.CheckState{}, original...), original...)},
		{"wrong-name", []string{"fixture-ci"}, []forge.CheckState{{Name: "other", Status: "completed", Conclusion: original[0].Conclusion, Head: head}}},
		{"pending", []string{"fixture-ci"}, []forge.CheckState{{Name: "fixture-ci", Status: "in_progress", Head: head}}},
		{"failed", []string{"fixture-ci"}, []forge.CheckState{{Name: "fixture-ci", Status: "completed", Conclusion: &failed, Head: head}}},
		{"missing-conclusion", []string{"fixture-ci"}, []forge.CheckState{{Name: "fixture-ci", Status: "completed", Head: head}}},
		{"stale", []string{"fixture-ci"}, []forge.CheckState{{Name: "fixture-ci", Status: "completed", Conclusion: original[0].Conclusion, Head: "stale"}}},
	} {
		run.Pipeline.Plan.RequiredChecks, ci.Checks = evidence.required, evidence.checks
		if err := persist(home, persisted); err != nil {
			t.Fatal(err)
		}
		inspected := workerCommand(t, bin, repo, home, "inspect")
		if inspected["delivery"].(map[string]any)["current"] != false {
			t.Fatalf("delivery.current accepted %s required-check evidence", evidence.name)
		}
		stopDaemonAndWait(t, home)
	}
	run.Pipeline.Plan.RequiredChecks = []string{"fixture-ci"}
	ci.Checks = original
	if err := persist(home, persisted); err != nil {
		t.Fatal(err)
	}
	if workerCommand(t, bin, repo, home, "inspect")["delivery"].(map[string]any)["current"] != true {
		t.Fatal("complete required-check evidence must remain current after restart")
	}
	stopDaemonAndWait(t, home)
	pr := run.Pipeline.stage("pr")
	originalNumber, originalURL := pr.Number, pr.URL
	for _, identity := range []struct {
		name   string
		number int
		url    string
	}{
		{"missing-number", 0, originalURL},
		{"negative-number", -1, originalURL},
		{"missing-url", originalNumber, ""},
		{"blank-url", originalNumber, " "},
		{"malformed-url", originalNumber, ":invalid"},
		{"relative-url", originalNumber, "/pull/12"},
	} {
		pr.Number, pr.URL = identity.number, identity.url
		if err := persist(home, persisted); err != nil {
			t.Fatal(err)
		}
		if workerCommand(t, bin, repo, home, "inspect")["delivery"].(map[string]any)["current"] != false {
			t.Fatalf("delivery.current accepted %s PR identity", identity.name)
		}
		stopDaemonAndWait(t, home)
	}
	pr.Number, pr.URL = originalNumber, originalURL
	if err := persist(home, persisted); err != nil {
		t.Fatal(err)
	}
	if workerCommand(t, bin, repo, home, "inspect")["delivery"].(map[string]any)["current"] != true {
		t.Fatal("complete PR identity must remain current after restart")
	}
	sourceBranch := run.Submitted.Branch
	git(t, repo, "checkout", "-q", "-b", "changed-source-branch")
	if workerCommand(t, bin, repo, home, "inspect")["delivery"].(map[string]any)["current"] != false {
		t.Fatal("source branch movement must invalidate delivery evidence")
	}
	git(t, repo, "checkout", "-q", strings.TrimPrefix(sourceBranch, "refs/heads/"))
	if workerCommand(t, bin, repo, home, "inspect")["delivery"].(map[string]any)["current"] != true {
		t.Fatal("returning to the handed-back source branch must restore current delivery evidence")
	}
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "advance source")
	moved := workerCommand(t, bin, repo, home, "inspect")
	if moved["delivery"].(map[string]any)["current"] != false {
		t.Fatal("source movement must invalidate delivery evidence")
	}
	if !strings.Contains(fmt.Sprint(moved["actions"]), "new") {
		t.Fatalf("new run must remain available after handback and later source movement: %v", moved["actions"])
	}
	if next := mutate(t, bin, repo, home, moved, "new", "new-after-handback", nil); next["outcome"] != "ok" {
		t.Fatalf("new run after handback failed: %v", next)
	}
}

func TestWorkerStartsUnpreparedFullRunAndCancels(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture has no docs"}}
	})
	initial := workerCommand(t, bin, repo, home, "inspect")
	target := runOf(t, initial)["target"].(string)
	stopDaemonAndWait(t, home)
	b, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var store Store
	if err := json.Unmarshal(b, &store); err != nil {
		t.Fatal(err)
	}
	for _, run := range store.Runs {
		store.Defaults = run.Configs[len(run.Configs)-1].Settings
		store.Defaults.Preset = "one-pass"
	}
	store.Runs = map[string]*Run{}
	store.Slots = map[string]string{}
	store.Receipts = map[string]Receipt{}
	if err := persist(home, &store); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "sleep-test"), []byte("5"), 0600); err != nil {
		t.Fatal(err)
	}
	state := workerCommand(t, bin, repo, home, "pipeline", "--intent", "Change the sample", "--target", target, "--wait", "1ms")
	if state["wait"] != "elapsed" || runOf(t, state)["intent"] != "Change the sample" {
		t.Fatalf("fresh full run: %v", state)
	}
	for deadline := time.Now().Add(30 * time.Second); runOf(t, state)["stage"] != "test" && time.Now().Before(deadline); {
		state = workerCommand(t, bin, repo, home, "watch", "--stream", state["stream"].(string), "--after", fmt.Sprint(state["sequence"]), "--wait", "5s")
	}
	workerCommand(t, bin, repo, home, "cancel")
	waitPipeline(t, bin, repo, home)
}

func TestWorkerStepEventsAndLogBounds(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture has no docs"}}
	})
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "require-test"), []byte("different\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cursor := workerCommand(t, bin, repo, home, "watch")
	workerCommand(t, bin, repo, home, "pipeline", "--wait", "30s")
	events := workerCommand(t, bin, repo, home, "watch", "--stream", cursor["stream"].(string), "--after", fmt.Sprint(cursor["sequence"]))["events"].([]any)
	started, finished, failed, park := false, false, false, false
	for _, value := range events {
		event := value.(map[string]any)
		switch event["kind"] {
		case "step-started":
			started = true
			if event["command"] == nil {
				t.Fatal(event)
			}
		case "step-finished":
			finished = true
			if event["exit_code"] != float64(0) || event["elapsed_ms"] == nil {
				t.Fatal(event)
			}
		case "step-failed":
			failed = true
			if event["exit_code"] != float64(1) || event["elapsed_ms"] == nil {
				t.Fatal(event)
			}
		case "park", "decision":
			park = true
		}
	}
	if !started || !finished || !failed || !park {
		t.Fatalf("missing lifecycle events: %v", events)
	}
	for _, request := range []string{
		`{"version":2,"op":"logs","step":"bogus"}`,
		`{"version":2,"op":"logs","step":"test","offset":-1}`,
		`{"version":2,"op":"logs","step":"test","offset":99999999}`,
		`{"version":2,"op":"logs","step":"test","follow":true,"wait_ms":60001}`,
	} {
		if v := axi(t, bin, repo, home, request); v["outcome"] != "refused" {
			t.Fatalf("invalid logs accepted: %v", v)
		}
	}
	transcript := workerCommand(t, bin, repo, home, "transcript")["transcript"].(map[string]any)
	if len(transcript["steps"].([]any)) == 0 {
		t.Fatal("terminal stage logs missing")
	}
}

func TestWorkerPipelineWaitsForCancellationCleanup(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, localPlan)
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "sleep-test"), []byte("30"), 0600); err != nil {
		t.Fatal(err)
	}
	waited := make(chan map[string]any, 1)
	go func() { waited <- workerCommand(t, bin, repo, home, "pipeline", "--wait", "30s") }()
	state := workerCommand(t, bin, repo, home, "watch")
	for deadline := time.Now().Add(30 * time.Second); runOf(t, state)["stage"] != "test" && time.Now().Before(deadline); {
		state = workerCommand(t, bin, repo, home, "watch", "--stream", state["stream"].(string), "--after", fmt.Sprint(state["sequence"]), "--wait", "5s")
	}
	if runOf(t, state)["stage"] != "test" {
		t.Fatal("pipeline did not start the test executor")
	}
	workerCommand(t, bin, repo, home, "cancel")
	settled := <-waited
	if settled["wait"] != "settled" || runOf(t, settled)["status"] != "cancelled" {
		t.Fatalf("pipeline wait returned before cancellation cleanup: wait=%v status=%v", settled["wait"], runOf(t, settled)["status"])
	}
}

func TestWorkerPrepareRejectsOversizedIntentWithReason(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	before := axi(t, bin, repo, home, `{"version":2,"op":"attach"}`)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	request, _ := json.Marshal(map[string]any{"version": 2, "op": "prepare", "run_id": before["run_id"], "input_id": before["input_id"], "gate_id": before["gate_id"], "expected": before["token"], "action_id": "oversized-intent", "intent": strings.Repeat("x", 8193), "target": target})
	got := axi(t, bin, repo, home, string(request))
	if got["outcome"] != "refused" || got["error_code"] != "intent_too_long" || got["retryable"] != false || !strings.Contains(fmt.Sprint(got["error"]), "8192-byte limit") {
		t.Fatalf("oversized intent refusal missing reason, limit, or stable code: %v", got)
	}
}

func TestWorkerPipelineRejectsInvalidIntent(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	before := axi(t, bin, repo, home, `{"version":2,"op":"attach"}`)
	for i, intent := range []string{" \t\n", strings.Repeat("x", 8193), "invalid\x00intent"} {
		request, _ := json.Marshal(map[string]any{"version": 2, "op": "pipeline", "run_id": before["run_id"], "input_id": before["input_id"], "gate_id": before["gate_id"], "expected": before["token"], "action_id": fmt.Sprint("invalid-intent-", i), "intent": intent})
		got := axi(t, bin, repo, home, string(request))
		if got["outcome"] != "refused" || !strings.Contains(fmt.Sprint(got["error"]), "intent") {
			t.Fatalf("invalid intent was not rejected by validation: outcome=%v error=%v", got["outcome"], got["error"])
		}
		after := workerCommand(t, bin, repo, home, "inspect")
		if after["token"] != before["token"] || runOf(t, after)["intent"] != runOf(t, before)["intent"] {
			t.Fatal("invalid intent mutated the run")
		}
	}
}

func TestWorkerPipelineRedactsSnapshotOutput(t *testing.T) {
	t.Parallel()
	const secret = "abcdefgh1234567890"
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any {
		plan := localPlan(root)
		command := filepath.Join(root, "secret-gate")
		writeExecutable(t, command, "#!/usr/bin/python3\nprint('token="+secret+"')\n")
		plan["test"] = [][]string{{command}}
		return plan
	})
	state := workerCommand(t, bin, repo, home, "pipeline", "--wait", "30s")
	encoded, _ := json.Marshal(state)
	durable, err := os.ReadFile(filepath.Join(home, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), secret) || strings.Contains(string(durable), secret) {
		t.Fatal("raw command secret leaked into AXI snapshot or durable state")
	}
	output := stageOf(t, state, "test")["commands"].([]any)[0].(map[string]any)["output"].(string)
	if !strings.Contains(output, "[REDACTED]") {
		t.Fatalf("missing redaction: %s", output)
	}
}

func TestWorkerPipelineRejectsConflictingTarget(t *testing.T) {
	t.Parallel()
	bin, repo, home, before := pipelineFixture(t, localPlan)
	request, _ := json.Marshal(map[string]any{"version": 2, "op": "pipeline", "run_id": before["run_id"], "input_id": before["input_id"], "gate_id": before["gate_id"], "expected": before["token"], "action_id": "conflicting-target", "intent": runOf(t, before)["intent"], "target": "HEAD"})
	got := axi(t, bin, repo, home, string(request))
	if got["outcome"] != "refused" || !strings.Contains(fmt.Sprint(got["error"]), "target") {
		t.Fatalf("conflicting target was ignored: outcome=%v error=%v", got["outcome"], got["error"])
	}
	after := workerCommand(t, bin, repo, home, "inspect")
	if after["token"] != before["token"] || runOf(t, after)["target"] != runOf(t, before)["target"] {
		t.Fatal("conflicting target mutated the prepared run")
	}
	git(t, repo, "branch", "same-target", runOf(t, before)["target"].(string))
	state := workerCommand(t, bin, repo, home, "pipeline", "--intent", runOf(t, before)["intent"].(string), "--target", "same-target", "--wait", "30s")
	if runOf(t, state)["target"] != runOf(t, before)["target"] {
		t.Fatal("equivalent target changed the prepared target")
	}
}
