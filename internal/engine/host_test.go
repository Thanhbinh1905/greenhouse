package engine

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHostFailedReviewDiagnostics(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, mode, reason, message string }{
		{"crash", "import sys; sys.stderr.write('backend crashed: token=fake-private-value\\n'); sys.exit(1)", "crash", "backend crashed"},
		{"zero-exit-model", `print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'error','errorMessage':'404 model not found apiKey=fake-private-value','content':[]}})); sys.exit(0)`, "model_mismatch", "404 model not found"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin, repo, home := fixture(t)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "sample.txt")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
			installFake(t, home, c.mode)
			b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
			v := axi(t, bin, repo, home, string(b))
			v = hostPrepare(t, bin, repo, home, v, target, "-diagnostic")
			v = hostCall(t, bin, repo, home, v, "review", "failed-review", map[string]any{"grant": "failed-round"})
			if v["outcome"] != "ok" {
				t.Fatalf("review refused: %v", v)
			}
			v = hostSettle(t, bin, repo, home)
			result := v["host_result"].(map[string]any)
			diagnostic, _ := result["diagnostic"].(string)
			if result["reason"] != c.reason || !strings.Contains(diagnostic, c.message) {
				t.Fatalf("host cannot diagnose backend failure: %v", result)
			}
			if strings.Contains(diagnostic, "fake-private-value") {
				t.Fatalf("credential leaked: %v", result)
			}
			usage, _ := result["usage"].(map[string]any)
			breakdown, _ := result["usage_breakdown"].([]any)
			if usage["cost_source"] != "unknown" || usage["model_calls"] != float64(1) || usage["wall_ms"] == nil || len(breakdown) != 1 {
				t.Fatalf("failed review omitted usage metadata: %v", result)
			}
			part := breakdown[0].(map[string]any)
			partUsage := part["usage"].(map[string]any)
			delete(partUsage, "wall_ms")
			totalUsage := make(map[string]any, len(usage))
			for key, value := range usage {
				totalUsage[key] = value
			}
			delete(totalUsage, "wall_ms")
			if part["stage"] != "review" || !reflect.DeepEqual(partUsage, totalUsage) {
				t.Fatalf("usage breakdown does not match review total: total=%v breakdown=%v", usage, part)
			}
			review := runOf(t, v)["review"].(map[string]any)
			if review["usage"] == nil || review["usage_breakdown"] == nil {
				t.Fatalf("failed review omitted run usage metadata: %v", review)
			}
		})
	}
}

func TestHostResultIncludesRejectedFindings(t *testing.T) {
	rejected := FindingRejection{Finding: Finding{File: "sample.txt", Start: 20, End: 21}, Reason: "finding range outside changed hunks"}
	r := &Run{Host: &Host{Name: "host", ID: "1"}, Review: &Execution{ID: "review-1", Result: &Verdict{Verdict: "clean", RejectedFindings: []FindingRejection{rejected}}}}
	got := hostResult(r, true)
	if len(got.RejectedFindings) != 1 || got.RejectedFindings[0].Reason != rejected.Reason || got.RejectedFindings[0].Finding.File != rejected.Finding.File || got.RejectedFindings[0].Finding.Start != rejected.Finding.Start || got.RejectedFindings[0].Finding.End != rejected.Finding.End {
		t.Fatalf("host result omitted rejected finding: %+v", got)
	}
	encoded, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(encoded), `"rejected_findings":[{"finding":`) {
		t.Fatalf("host JSON omitted rejected findings: %s (%v)", encoded, err)
	}
}

func TestHostModelFallback(t *testing.T) {
	t.Parallel()
	for _, configured := range []string{"", "explicit-model"} {
		r := &Run{Host: &Host{Name: "host", ID: "1"}, Review: &Execution{Config: ReviewerConfig{Model: configured}, Result: &Verdict{ReportedModel: "reported-model"}}}
		want := configured
		if want == "" {
			want = "reported-model"
		}
		if got := hostResult(r, true).Model; got != want {
			t.Fatalf("model = %q, want %q", got, want)
		}
	}
}

func TestHostReviewMetadataSurvivesPersistence(t *testing.T) {
	t.Parallel()
	r := &Run{Host: &Host{Name: "host", ID: "1"}, Review: &Execution{ID: "review-1"}}
	want := TokenUsage{InputTokens: 100, OutputTokens: 20, CachedInputTokens: 80, Tokens: 120, CostUSD: 0.5, CostSource: "unknown", ModelCalls: 1}
	retainReviewMetadata(r.Review, reviewOutcome{Status: "inconclusive", Answer: agentAnswer{Reason: "model_mismatch", Diagnostic: "model not found", Model: "reported-model", Usage: want}})
	recordAttempt(r, Attempt{Execution: "review-1", Kind: "review", Tokens: want.Tokens, CostUSD: want.CostUSD})
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var restored Run
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	result := hostResult(&restored, true)
	if result.Reason != "model_mismatch" || result.Diagnostic != "model not found" || result.Model != "reported-model" || result.Usage != want || restored.Attempts[0].Tokens != 120 || restored.Attempts[0].Usage != want {
		t.Fatalf("metadata lost: %+v attempts %+v", result, restored.Attempts)
	}
}

func TestHostCodexDefaultModelUsage(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	installFake(t, home, "")
	installAgentCLIs(t, home)
	b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
	v := axi(t, bin, repo, home, string(b))
	v = hostPrepare(t, bin, repo, home, v, target, "-default-model")
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 1, "rules": []string{"unslop"}, "reviewer_backend": "codex", "reviewer_model": "", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	v = hostCall(t, bin, repo, home, v, "apply", "default-model", map[string]any{"settings": settings})
	v = hostCall(t, bin, repo, home, v, "resolve-rules", "codex-rules", nil)
	v = hostCall(t, bin, repo, home, v, "review", "codex-review", map[string]any{"grant": "codex-round"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	v = hostSettle(t, bin, repo, home)
	result := v["host_result"].(map[string]any)
	usage, _ := result["usage"].(map[string]any)
	if result["status"] != "clean-review" || result["model"] != "gpt-5.6-luna" || usage["input_tokens"] != float64(13395) || usage["output_tokens"] != float64(15) || usage["cached_input_tokens"] != float64(0) || usage["tokens"] != float64(13410) {
		t.Fatalf("host metadata: %v", result)
	}
	attempts := runOf(t, v)["attempts"].([]any)
	if attempts[len(attempts)-1].(map[string]any)["tokens"] != usage["tokens"] {
		t.Fatalf("attempt total differs: %v", attempts)
	}
}

func TestHostRecoveredStructuredError(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	installFake(t, home, `print(json.dumps({'type':'message_end','message':{'role':'assistant','stopReason':'error','errorMessage':'404 model not found','content':[]}}))`)
	b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
	v := axi(t, bin, repo, home, string(b))
	v = hostPrepare(t, bin, repo, home, v, target, "-recovered-error")
	v = hostCall(t, bin, repo, home, v, "review", "recovered-review", map[string]any{"grant": "recovered-round"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	result := hostSettle(t, bin, repo, home)["host_result"].(map[string]any)
	if result["verdict"] != "findings" || len(result["findings"].([]any)) != 1 || result["reason"] != nil || result["diagnostic"] != nil {
		t.Fatalf("recovered final findings discarded: %v", result)
	}
}

func TestHostRecoveredCodexError(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	installFake(t, home, "")
	root := installAgentCLIs(t, home)
	path := filepath.Join(root, "fake-codex")
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, path, strings.Replace(string(script), "text=verdict()", "print(json.dumps({'type':'error','message':'stream disconnected before completion; reconnecting 1/5'}))\ntext=verdict()", 1))
	b, _ := json.Marshal(map[string]any{"version": 2, "op": "attach", "host": fakeHost})
	v := axi(t, bin, repo, home, string(b))
	v = hostPrepare(t, bin, repo, home, v, target, "-codex-recovery")
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 1, "rules": []string{"unslop"}, "reviewer_backend": "codex", "reviewer_model": "", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	v = hostCall(t, bin, repo, home, v, "apply", "codex-recovery", map[string]any{"settings": settings})
	v = hostCall(t, bin, repo, home, v, "resolve-rules", "codex-recovery-rules", nil)
	v = hostCall(t, bin, repo, home, v, "review", "codex-recovery-review", map[string]any{"grant": "codex-recovery-round"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	result := hostSettle(t, bin, repo, home)["host_result"].(map[string]any)
	if result["status"] != "clean-review" || result["verdict"] != "clean" || result["model"] != "gpt-5.6-luna" || result["reason"] != nil || result["diagnostic"] != nil {
		t.Fatalf("recovered clean verdict discarded: %v", result)
	}
}

func TestCrossHostReplacementSafety(t *testing.T) {
	owner := &Host{Name: "posse", ID: "task-a"}
	requester := &Host{Name: "posse", ID: "task-b"}
	for _, c := range []struct {
		name      string
		configure func(*Run)
	}{
		{"running", func(r *Run) { r.Status = "running" }},
		{"cancelling", func(r *Run) { r.Status = "cancelling" }},
		{"writing", func(r *Run) { r.Status = "writing" }},
		{"recovery-required", func(r *Run) { r.Status = "recovery-required" }},
		{"unknown-outcome", func(r *Run) { r.Status = "unknown-outcome" }},
		{"recovery", func(r *Run) { r.Recovery = &Recovery{} }},
		{"scheduled-resume", func(r *Run) { r.Status = "paused"; r.Pause = &BackendPause{AutoResumeAt: "2026-11-17T12:00:00Z"} }},
		{"running-review", func(r *Run) { r.Review = &Execution{Status: "running"} }},
		{"unknown-review", func(r *Run) { r.Review = &Execution{Status: "unknown-outcome"} }},
		{"repair-custody", func(r *Run) { r.Repair = &Repair{Handback: "awaiting-handback", Writer: "stopped"} }},
		{"unknown-writer", func(r *Run) { r.Repair = &Repair{Handback: "released", Writer: "unknown"} }},
		{"pipeline-custody", func(r *Run) {
			r.Candidate = "candidate"
			r.Pipeline = &Pipeline{Worktree: "private", Handback: "awaiting-handback"}
		}},
		{"pipeline-executor", func(r *Run) { r.Pipeline = &Pipeline{Active: &Step{ID: "executor"}} }},
		{"pipeline-writer", func(r *Run) { r.Pipeline = &Pipeline{Repairs: []Repair{{Writer: "unknown"}}} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &Run{Host: owner, Status: "outstanding-findings"}
			c.configure(r)
			before := Digest(r)
			for _, op := range []string{"attach", "new"} {
				want := "run is owned by host posse task-a; this client may only attach and inspect"
				if op == "attach" && (r.Status == "recovery-required" || r.Status == "unknown-outcome" || r.Recovery != nil) {
					want = "run cannot progress; use recover and resolve its recovery options before starting or attaching to another run"
				}
				if got := hostRefusal(r, Request{Op: op, Host: requester}); got != want {
					t.Fatalf("%s refusal = %q, want %q", op, got, want)
				}
			}
			if Digest(r) != before {
				t.Fatal("refusal changed the old run")
			}
		})
	}
	for _, status := range []string{"unconfigured", "outstanding-findings", "clean-review", "inconclusive", "cancelled", "paused", "stale"} {
		r := &Run{Host: owner, Status: status}
		for _, op := range []string{"attach", "new"} {
			if got := hostRefusal(r, Request{Op: op, Host: requester}); got != "" {
				t.Errorf("settled %s %s refused: %s", status, op, got)
			}
		}
		for _, q := range []Request{{Op: "new"}, {Op: "new", Client: "axi"}, {Op: "review", Host: requester}, {Op: "new", Host: &Host{Name: "", ID: "invalid"}}} {
			if got := hostRefusal(r, q); got == "" {
				t.Errorf("settled %s admitted unauthorized request: %+v", status, q)
			}
		}
	}
	if got := hostRefusal(&Run{Host: owner, Status: "outstanding-findings"}, Request{Op: "new", Client: "axi-new"}); got != "" {
		t.Errorf("standalone new refused settled host-owned run: %s", got)
	}
	for _, status := range []string{"unconfigured", "needs-decision"} {
		r := &Run{Host: owner, Status: status}
		if got := hostRefusal(r, Request{Op: "new", Client: "axi-new"}); got != "" {
			t.Errorf("standalone new refused settled host-owned %s run: %s", status, got)
		}
	}
	for _, configure := range []func(*Run){
		func(r *Run) { r.ReviewUsed = 1 },
		func(r *Run) { r.Review = &Execution{Status: "clean-review"} },
		func(r *Run) { r.Pipeline = &Pipeline{Worktree: "private"}; r.Candidate = "candidate" },
	} {
		r := &Run{Host: owner, Status: "outstanding-findings"}
		configure(r)
		if got := hostRefusal(r, Request{Op: "new", Client: "axi-new"}); got == "" {
			t.Errorf("standalone new replaced host run with review or custody: %+v", r)
		}
	}
}

func TestHostPartialReviewReportsFinalUncoveredPaths(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		limit   int
		reviews int
	}{{"follow-up", 2, 2}, {"budget-exhausted", 1, 1}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home := fixture(t)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			for _, path := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt", "f.txt"} {
				writeFixtureFile(t, repo, path, "review me\n")
			}
			commitReviewFixture(t, repo, "six paths")
			installFake(t, home, strings.Replace(cleanFakeReview, "'coverage':b['Paths']", "'coverage':b['Paths'][1:]", 1))
			v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
			settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": c.limit, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
			for _, step := range []struct {
				op    string
				extra map[string]any
			}{{"apply", map[string]any{"settings": settings}}, {"resolve-rules", nil}, {"prepare", map[string]any{"intent": "Review sample change", "target": target}}, {"review", map[string]any{"grant": "partial-round"}}} {
				if v = hostCall(t, bin, repo, home, v, step.op, step.op+"-partial", step.extra); v["outcome"] != "ok" {
					t.Fatalf("host %s: %v", step.op, v)
				}
			}
			settled := hostSettle(t, bin, repo, home)
			if got := countLines(t, filepath.Join(filepath.Dir(home), "invocations"))["invoked"]; got != c.reviews {
				t.Fatalf("review passes = %d, want %d", got, c.reviews)
			}
			result := settled["host_result"].(map[string]any)
			stored := runOf(t, settled)["review"].(map[string]any)["result"].(map[string]any)
			want := []any{map[string]any{"path": "a.txt", "reason": "review_budget"}}
			if result["status"] != "partial-review" || result["verdict"] != "partial" || !reflect.DeepEqual(result["uncovered"], want) || !reflect.DeepEqual(stored["uncovered"], want) || len(stored["coverage"].([]any)) != 5 {
				t.Fatalf("host_result = %v; stored result = %v; want partial with final miss %v", result, stored, want)
			}
			if result["uncovered_source"] != "result" {
				t.Fatalf("uncovered_source = %v, want result", result["uncovered_source"])
			}
			if has(stringsOf(settled["actions"]), "accept-head") {
				t.Fatalf("partial review offers accept-head: %v", settled["actions"])
			}
		})
	}
}

func TestHostFollowupPassReportsEarlierPassesOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, second, status, reason string
		calls                        int
	}{
		{"paused", "if n==2: print(json.dumps({'type':'message_end','message':{'role':'assistant','stopReason':'error','errorMessage':'503: service unavailable'}}));sys.exit(0)", "outstanding-findings", "", 3},
		{"cancelled", "time.sleep(30)", "clean-review", "", 3},
		{"inconclusive", "sys.exit(1)", "partial-review", "crash", 3},
		{"not-admitted", "", "partial-review", "", 1},
		{"quota", "print(json.dumps({'type':'message_end','message':{'role':'assistant','stopReason':'error','errorMessage':'429: quota exhausted'}}));sys.exit(0)", "partial-review", "quota", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home := fixture(t)
			root := filepath.Dir(home)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			writeFixtureFile(t, repo, "a.txt", "review me\n")
			writeFixtureFile(t, repo, "b.txt", "review me\n")
			commitReviewFixture(t, repo, "two paths")
			installFake(t, home, `n=open(root+'/invocations').read().count('invoked')
if n==1:
 while not os.path.exists(root+'/release'): time.sleep(0.01)
elif b['Paths']==['b.txt']:
 `+cmp.Or(c.second, "pass")+`
v={'head':b['Head'],'verdict':'findings','coverage':['a.txt'],'findings':[{'id':'x','priority':'P2','origin':'correctness','file':'a.txt','start':1,'end':1,'explanation':'Wrong line','action':'Fix it','rule':'','head':b['Head']}]} if n==1 else {'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[]}
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
sys.exit(0)`)
			v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
			settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 3, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
			for _, step := range []struct {
				op    string
				extra map[string]any
			}{{"apply", map[string]any{"settings": settings}}, {"resolve-rules", nil}, {"prepare", map[string]any{"intent": "Review sample change", "target": target}}, {"review", map[string]any{"grant": "round-1"}}} {
				if v = hostCall(t, bin, repo, home, v, step.op, step.op, step.extra); v["outcome"] != "ok" {
					t.Fatalf("host %s: %v", step.op, v)
				}
			}
			calls := func() int { return countLines(t, filepath.Join(root, "invocations"))["invoked"] }
			waitInspect(t, bin, repo, home, testWaitDeadline(t), 10*time.Millisecond, func(map[string]any) bool { return calls() == 1 }, "first pass did not start")
			if c.name == "not-admitted" {
				pi := filepath.Join(root, "native-bin", "pi")
				if err := os.Rename(pi, pi+".gone"); err != nil {
					t.Fatal(err)
				}
			}
			writeFixtureFile(t, root, "release", "")
			if c.name == "cancelled" {
				v = waitInspect(t, bin, repo, home, testWaitDeadline(t), 10*time.Millisecond, func(run map[string]any) bool { return run["followup_paths"] != nil && calls() == 2 }, "follow-up pass did not start")
				if v = hostCall(t, bin, repo, home, v, "cancel", "cancel", nil); v["outcome"] != "ok" {
					t.Fatalf("cancel: %v", v)
				}
				v = hostSettle(t, bin, repo, home)
				if v = hostCall(t, bin, repo, home, v, "review", "review-again", map[string]any{"grant": "round-2"}); v["outcome"] != "ok" {
					t.Fatalf("second review: %v", v)
				}
			}
			settled := hostSettle(t, bin, repo, home)
			if c.name == "paused" {
				if v = hostCall(t, bin, repo, home, settled, "resume", "resume", nil); v["outcome"] != "ok" {
					t.Fatalf("resume: %v", v)
				}
				settled = hostSettle(t, bin, repo, home)
			}
			result := settled["host_result"].(map[string]any)
			stored := runOf(t, settled)["review"].(map[string]any)["result"].(map[string]any)
			coverage, findings, uncovered := []string{"a.txt"}, 1, 1
			if c.name == "cancelled" {
				coverage, findings, uncovered = []string{"a.txt", "b.txt"}, 0, 0
			}
			if c.name == "paused" {
				coverage, uncovered = []string{"a.txt", "b.txt"}, 0
			}
			paths, _ := result["uncovered"].([]any)
			reason, _ := result["reason"].(string)
			_, failed := result["failure"]
			if result["status"] != c.status || reason != c.reason || failed != (c.name == "quota") || !slices.Equal(stringsOf(stored["coverage"]), coverage) || len(result["findings"].([]any)) != findings || len(paths) != uncovered || calls() != c.calls {
				t.Fatalf("reviewer calls = %d, want %d; host_result = %v; stored result = %v", calls(), c.calls, result, stored)
			}
		})
	}
}

func TestHostResultUncoveredProvenance(t *testing.T) {
	t.Parallel()
	admission := []UncoveredPath{{Path: "a.txt", Reason: "not covered by reviewer within budget"}}
	final := []UncoveredPath{{Path: "a.txt", Reason: "review_budget"}}
	for _, c := range []struct {
		name   string
		review *Execution
		want   []UncoveredPath
		source string
	}{
		{"admission without result", &Execution{Status: "inconclusive", Uncovered: admission}, admission, "admission"},
		{"final result supersedes admission", &Execution{Status: "partial-review", Uncovered: admission, Result: &Verdict{Verdict: "partial", Uncovered: final}}, final, "result"},
		{"complete result drops stale admission", &Execution{Status: "clean-review", Uncovered: admission, Result: &Verdict{Verdict: "clean"}}, nil, "result"},
		{"partial result without paths", &Execution{Status: "partial-review", Result: &Verdict{Verdict: "partial"}}, nil, "result"},
		{"no result and no misses", &Execution{Status: "inconclusive"}, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &Run{Host: &Host{Name: "host", ID: "1"}, Candidate: "head", Intent: "intent", Target: "target", Review: c.review}
			v := &Response{}
			hostView(v, r, true, true)
			if !reflect.DeepEqual(v.HostResult.Uncovered, c.want) || v.HostResult.UncoveredSource != c.source {
				t.Fatalf("uncovered = %v from %q, want %v from %q", v.HostResult.Uncovered, v.HostResult.UncoveredSource, c.want, c.source)
			}
			if c.review.Status != "clean-review" && slices.Contains(v.Actions, "accept-head") {
				t.Fatalf("%s offers accept-head: %v", c.review.Status, v.Actions)
			}
		})
	}
}
