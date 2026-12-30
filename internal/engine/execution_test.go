package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

func TestCoverageRangesMustCoverChangedHunks(t *testing.T) {
	x := &Execution{
		Paths: []string{"sample.txt"},
		Diff:  "diff --git a/sample.txt b/sample.txt\n--- a/sample.txt\n+++ b/sample.txt\n@@ -1,1 +1,5 @@\n-old\n+one\n+two\n+three\n+four\n+five\n",
		Rules: InputIdentity{Candidate: "0123456789abcdef"},
	}
	verdictFor := func(execution *Execution, coverage []string) agentAnswer {
		data, err := json.Marshal(map[string]any{"head": execution.Rules.Candidate, "verdict": "clean", "coverage": coverage, "findings": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		return agentAnswer{Text: string(data), Provider: "fixture", Model: "model"}
	}
	verdict := func(coverage []string) agentAnswer { return verdictFor(x, coverage) }

	got, err := verdictFrom(verdict([]string{"sample.txt:1-2", "sample.txt:3-5"}), x)
	if err != nil || got.Verdict != "clean" || len(got.Coverage) != 1 || got.Coverage[0] != "sample.txt" {
		t.Fatalf("adjacent ranges should cover the changed hunk: verdict=%+v err=%v", got, err)
	}
	got, err = verdictFrom(verdict([]string{"sample.txt:1-2"}), x)
	if err != nil || got.Verdict != "partial" || len(got.Uncovered) != 1 || got.Uncovered[0].Path != "sample.txt" {
		t.Fatalf("incomplete ranges should leave the path uncovered: verdict=%+v err=%v", got, err)
	}
	for _, coverage := range [][]string{{"other.txt:1-5"}, {"sample.txt:5-1"}, {"sample.txt:bad"}} {
		_, err := verdictFrom(verdict(coverage), x)
		if err == nil || !strings.Contains(err.Error(), coverage[0]) {
			t.Errorf("invalid entry should name %q, got %v", coverage[0], err)
		}
	}
	for _, coverage := range [][]string{
		{"sample.txt", "sample.txt"},
		{"sample.txt", "sample.txt:1-5"},
		{"sample.txt:1-5", "sample.txt:1-5"},
	} {
		_, err := verdictFrom(verdict(coverage), x)
		if err == nil || (!strings.Contains(err.Error(), coverage[0]) && !strings.Contains(err.Error(), coverage[len(coverage)-1])) {
			t.Errorf("duplicate entry should be rejected and name an entry, coverage=%v err=%v", coverage, err)
		}
	}

	disjoint := *x
	disjoint.Uncovered = nil
	disjoint.Diff = "diff --git a/sample.txt b/sample.txt\n--- a/sample.txt\n+++ b/sample.txt\n@@ -1 +1 @@\n-old\n+one\n@@ -10 +10 @@\n-old\n+ten\n"
	got, err = verdictFrom(verdictFor(&disjoint, []string{"sample.txt:1-1", "sample.txt:10-10"}), &disjoint)
	if err != nil || got.Verdict != "clean" {
		t.Fatalf("disjoint ranges should cover separate changed hunks: verdict=%+v err=%v", got, err)
	}

	deleted := *x
	deleted.Uncovered = nil
	deleted.Diff = "diff --git a/sample.txt b/sample.txt\n--- a/sample.txt\n+++ b/sample.txt\n@@ -3 +2,0 @@\n-old\n"
	got, err = verdictFrom(verdictFor(&deleted, []string{"sample.txt:2-2"}), &deleted)
	if err != nil || got.Verdict != "clean" {
		t.Fatalf("the adjacent line should cover a deleted hunk: verdict=%+v err=%v", got, err)
	}

	malformed := *x
	malformed.Uncovered = nil
	malformed.Diff = "diff --git a/sample.txt b/sample.txt\n--- a/sample.txt\n+++ b/sample.txt\n@@ -1 +1 @@\n-old\n+++ b/other\n@@ -10 +10 @@\n-old\n+ten\n"
	got, err = verdictFrom(verdictFor(&malformed, []string{"sample.txt:1-1"}), &malformed)
	if err != nil || got.Verdict != "partial" || len(got.Uncovered) != 1 || got.Uncovered[0].Path != "sample.txt" {
		t.Fatalf("coverage of only the first hunk should stay partial after an added line resembling a diff header: verdict=%+v err=%v", got, err)
	}

	colonPath := Execution{Paths: []string{"file:20"}, Diff: strings.ReplaceAll(x.Diff, "sample.txt", "file:20"), Rules: x.Rules}
	plain, err := json.Marshal(map[string]any{"head": colonPath.Rules.Candidate, "verdict": "clean", "coverage": []string{"file:20"}, "findings": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	got, err = verdictFrom(agentAnswer{Text: string(plain), Provider: "fixture", Model: "model"}, &colonPath)
	if err != nil || got.Verdict != "clean" || len(got.Coverage) != 1 || got.Coverage[0] != "file:20" {
		t.Fatalf("plain path containing a range-like suffix should match first: verdict=%+v err=%v", got, err)
	}
}

func TestReviewRequiresExplicitIntent(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	v = mutate(t, bin, repo, home, v, "review", "review-missing", nil)
	if v["outcome"] != "refused" || v["error"] == "unsupported operation: review" {
		t.Fatalf("review must validate prerequisites, got %v", v)
	}
}
func prepareFixture(t *testing.T) (string, string, string, map[string]any) {
	t.Helper()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	installFake(t, home, "")
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 4, "rules": []string{"unslop", "no-comments"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	v = mutate(t, bin, repo, home, v, "apply", "fixture-model", settings)
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": "none", "action_id": "prepare", "intent": "Review sample change", "target": target}
	b, _ := json.Marshal(q)
	v = axi(t, bin, repo, home, string(b))
	if v["outcome"] != "ok" {
		t.Fatal(v)
	}
	v = mutate(t, bin, repo, home, v, "resolve-rules", "rules", nil)
	return bin, repo, home, v
}
func installFake(t *testing.T, home, mode string) string {
	t.Helper()
	allowFixtureWrites(t, home)
	providerPath := filepath.Join(home, "providers.json")
	if _, err := os.Stat(providerPath); os.IsNotExist(err) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "model"}, {"id": "gpt-5.6-luna"}, {"id": "gpt-6-luna"}}}) // Best-effort test response.
		}))
		t.Cleanup(server.Close)
		providerConfig := TrustedProviderConfig{Providers: map[string]ProviderConfig{"fixture": {BaseURL: server.URL, APIKeyEnv: "GREENHOUSE_TEST_PROVIDER_KEY", API: "openai-completions"}, "openai": {BaseURL: server.URL, APIKeyEnv: "GREENHOUSE_TEST_PROVIDER_KEY", API: "openai-completions"}}}
		providerBytes, _ := json.Marshal(providerConfig)
		if err := writeConfigBytes(providerPath, providerBytes, 0600); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(filepath.Dir(home), "fake-pi")
	script := `#!/usr/bin/python3
import sys,json,os,time
if '--list-models' in sys.argv:
 print('provider model context')
 print('fixture model 128K')
 print('openai gpt-5.6-luna 128K')
 print('openai gpt-6-luna 128K')
 sys.exit(0)
root=os.path.dirname(__file__)
with open(root+'/invocations','a') as f: f.write('invoked\n')
raw=sys.stdin.read()
nl=chr(10)
header,evidence=raw.split(nl+nl+'Diff:'+nl,1)
b=json.loads(header)
b['Diff'],evidence=evidence.split(nl+'Files:'+nl,1)
file_text=evidence.split(nl+'Submodules:'+nl,1)[0]
sections=file_text.split('--- ')[1:]
b['Files']=[{'Path':section.split(' ---'+nl,1)[0],'Lines':section.split(' ---'+nl,1)[1]} for section in sections]
with open(root+'/captured.json','w') as f: json.dump({'args':sys.argv[1:],'input':b,'raw':raw,'env':[k for k in os.environ if k.startswith(('PI_','POSSE_','HERDR_'))]},f)
MODE
v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'model-id','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}]}
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
`
	script = strings.Replace(script, "MODE", mode, 1)
	if e := os.WriteFile(p, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	b, _ := json.Marshal(ReviewerConfig{Executable: p, Model: "fixture/model"})
	if e := writeConfigBytes(filepath.Join(home, "reviewer.json"), b, 0600); e != nil {
		t.Fatal(e)
	}
	return filepath.Join(filepath.Dir(home), "invocations")
}
func waitReview(t *testing.T, bin, repo, home string) map[string]any {
	return waitInspect(t, bin, repo, home, testWaitDeadline(t), 10*time.Millisecond, func(run map[string]any) bool {
		return run["status"] != "running" && run["status"] != "cancelling"
	}, "review did not settle")
}

func reviewSettledWithFindings(run map[string]any) bool {
	status := run["status"]
	findings, ok := run["findings"].([]any)
	return ok && len(findings) > 0 && status != "running" && status != "cancelling"
}

func TestPipelineAcceptedHeadsRequireMatchingReviewInputs(t *testing.T) {
	const candidate, inputs, config = "candidate", "review-inputs", "config"
	if got := pipelineAcceptedHeads([]Acceptance{{Candidate: candidate, Inputs: "other-inputs", Config: config}}, candidate, inputs, config); len(got) != 0 {
		t.Fatalf("stale acceptance included: %v", got)
	}
	acceptances := []Acceptance{
		{Candidate: candidate, Inputs: inputs, Config: config},
		{Candidate: "other-candidate", Inputs: inputs, Config: config},
		{Candidate: candidate, Inputs: inputs, Config: "other-config"},
	}
	if got := pipelineAcceptedHeads(acceptances, candidate, inputs, config); len(got) != 1 || got[0] != candidate {
		t.Fatalf("accepted heads = %v, want only matching review", got)
	}
}

func TestPipelineReviewClosesAcceptedFindingWithoutAnAnswer(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("accepted code\nother line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "accepted head")
	accepted := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	finding := Finding{ID: "kept", Priority: "P1", Action: "Fix it", File: "sample.txt", Start: 1, End: 1, Head: accepted}
	changed := Finding{ID: "changed", Priority: "P1", Action: "Fix it", File: "sample.txt", Start: 2, End: 2, Head: accepted}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("accepted code\nedited line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "edit")
	r := &Run{Findings: []Finding{finding, changed}, Pipeline: &Pipeline{}}
	x := &Execution{Source: repository.Identity{Worktree: repo}, Rules: InputIdentity{Candidate: strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))}, AcceptedHeads: []string{accepted}, PriorFindings: []PriorFinding{{Finding: finding}, {Finding: changed}}, Result: &Verdict{Verdict: "clean"}}
	recordReview(r, x)
	blocking, _ := Outstanding(r)
	if len(blocking) != 1 || blocking[0].ID != "changed" || len(x.Result.Dismissed) != 1 {
		t.Fatalf("only the finding on changed lines may stay open: %+v dismissed %+v", blocking, x.Result.Dismissed)
	}
}

func TestFindingBytesMatchAcceptedHead(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("accepted code\nother line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "accepted head")
	accepted := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("accepted code\nchanged line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "target merge")
	candidate := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if !findingBytesMatchAcceptedHead(repo, candidate, accepted, "sample.txt", 1, 1) {
		t.Fatal("byte-identical finding code did not match the accepted head")
	}
	if findingBytesMatchAcceptedHead(repo, candidate, accepted, "sample.txt", 2, 2) {
		t.Fatal("changed finding code matched the accepted head")
	}
	diff := git(t, repo, "diff", "--unified=1", accepted, candidate, "--", "sample.txt")
	x := &Execution{FindingIdentity: "code-v1", Source: repository.Identity{Worktree: repo}, Rules: InputIdentity{Candidate: candidate}, Paths: []string{"sample.txt"}, Diff: diff, Config: ReviewerConfig{Backend: "pi", Model: "fixture/model"}, AcceptedHeads: []string{accepted}}
	finding := Finding{Priority: "P1", Origin: "correctness", File: "sample.txt", Start: 1, End: 1, Explanation: "Existing issue", Action: "Fix it", Head: candidate}
	answer, err := json.Marshal(Verdict{Head: candidate, Verdict: "findings", Coverage: x.Paths, Findings: []Finding{finding}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := verdictFrom(agentAnswer{Text: string(answer), Provider: "fixture", Model: "model"}, x)
	if err != nil || result.Verdict != "clean" || len(result.Findings) != 0 || len(result.Dismissed) != 1 {
		t.Fatalf("finding on accepted unchanged code was not suppressed: %+v %v", result, err)
	}
	finding.TargetIntroduced = true
	answer, err = json.Marshal(Verdict{Head: candidate, Verdict: "findings", Coverage: x.Paths, Findings: []Finding{finding}})
	if err != nil {
		t.Fatal(err)
	}
	result, err = verdictFrom(agentAnswer{Text: string(answer), Provider: "fixture", Model: "model"}, x)
	if err != nil || result.Verdict != "findings" || len(result.Findings) != 1 {
		t.Fatalf("target-introduced finding was suppressed: %+v %v", result, err)
	}
}

func TestReviewSettledWithFindings(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]map[string]any{
		"running without findings": {"status": "running"},
		"settled without findings": {"status": "clean-review", "findings": []any{}},
		"settled with findings":    {"status": "outstanding-findings", "findings": []any{map[string]any{"id": "finding-id"}}},
	} {
		t.Run(name, func(t *testing.T) {
			want := name == "settled with findings"
			if got := reviewSettledWithFindings(run); got != want {
				t.Fatalf("reviewSettledWithFindings(%v) = %t, want %t", run, got, want)
			}
		})
	}
}

func waitReviewWithFindings(t *testing.T, bin, repo, home string) map[string]any {
	return waitInspect(t, bin, repo, home, testWaitDeadline(t), 10*time.Millisecond, reviewSettledWithFindings, "review did not settle with findings")
}

func waitReviewWithFindingsForID(t *testing.T, bin, repo, home, reviewID string) map[string]any {
	return waitInspect(t, bin, repo, home, testWaitDeadline(t), 10*time.Millisecond, func(run map[string]any) bool {
		review, _ := run["review"].(map[string]any)
		return review["id"] == reviewID && reviewSettledWithFindings(run)
	}, "requested review did not settle with findings")
}

func TestReviewMissingCoverageBecomesPartial(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, answer, wantVerdict, wantStatus, wantReason string
	}{
		{"clean", `v={"head":b["Head"],"verdict":"clean","coverage":b["Paths"][:-1],"findings":[]}`, "partial", "partial-review", ""},
		{"findings", `v={"head":b["Head"],"verdict":"findings","coverage":b["Paths"][:-1],"findings":[{"id":"model-id","priority":"P2","origin":"correctness","file":"alpha.txt","start":1,"end":1,"explanation":"Changed line is incorrect","action":"Correct the line","rule":"","head":b["Head"]}]}`, "partial", "partial-review", ""},
		{"findings-no-budget", `v={"head":b["Head"],"verdict":"findings","coverage":b["Paths"][:-1],"findings":[{"id":"model-id","priority":"P2","origin":"correctness","file":"alpha.txt","start":1,"end":1,"explanation":"Changed line is incorrect","action":"Correct the line","rule":"","head":b["Head"]}]}`, "partial", "partial-review", ""},
		{"malformed", `v={"head":b["Head"],"verdict":"unexpected","coverage":b["Paths"][:-1],"findings":[]}`, "", "inconclusive", "invalid_output"},
		{"follow-up", `count=open(root+"/invocations").read().count("invoked"); coverage=b["Paths"] if count > 1 else b["Paths"][:-1]; findings=[] if count > 1 else [{"id":"model-id","priority":"P2","origin":"correctness","file":"alpha.txt","start":1,"end":1,"explanation":"Changed line is incorrect","action":"Correct the line","rule":"","head":b["Head"]}]; v={"head":b["Head"],"verdict":"findings" if findings else "clean","coverage":coverage,"findings":findings}`, "findings", "outstanding-findings", ""},
		{"independent-passes", `count=open(root+"/invocations").read().count("invoked"); coverage=b["Paths"] if count > 1 else b["Paths"][:-1]; findings=[{"id":"model-id","priority":"P2","origin":"policy","file":"sample.txt","start":1,"end":1,"explanation":"Changed prose is redundant","action":"Remove repetition","rule":"unslop/plain-prose","head":b["Head"]}]; v={"head":b["Head"],"verdict":"findings","coverage":coverage,"findings":findings}`, "findings", "outstanding-findings", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			bin, repo, home := fixture(t)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			for path, content := range map[string]string{"alpha.txt": "first file\n", "sample.txt": "review me\n"} {
				if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			git(t, repo, "add", "alpha.txt", "sample.txt")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
			v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
			installFake(t, home, "")
			if test.name == "independent-passes" {
				writePrivateJSON(t, filepath.Join(home, "backends.json"), map[string]any{"review_passes": 2})
			}
			scriptPath := filepath.Join(filepath.Dir(home), "fake-pi")
			script, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			defaultAnswer := "v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'model-id','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}]}"
			if !strings.Contains(string(script), defaultAnswer) {
				t.Fatal("fake reviewer answer template not found")
			}
			if err := os.WriteFile(scriptPath, []byte(strings.Replace(string(script), defaultAnswer, test.answer, 1)), 0700); err != nil {
				t.Fatal(err)
			}
			settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 4, "rules": []string{"unslop", "no-comments"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
			if test.name == "findings-no-budget" {
				settings["limit"] = 1
			}
			v = mutate(t, bin, repo, home, v, "apply", "fixture-model", settings)
			q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": "none", "action_id": "prepare", "intent": "Review files", "target": target}
			b, _ := json.Marshal(q)
			v = axi(t, bin, repo, home, string(b))
			v = mutate(t, bin, repo, home, v, "resolve-rules", "rules", nil)
			mutate(t, bin, repo, home, v, "review", "review", nil)
			done := waitReview(t, bin, repo, home)
			run := runOf(t, done)
			if run["status"] != test.wantStatus {
				t.Fatalf("unexpected review status: %v", done)
			}
			review := run["review"].(map[string]any)
			if test.wantReason != "" {
				if review["reason"] != test.wantReason {
					t.Fatalf("reason = %v, want %s", review["reason"], test.wantReason)
				}
				return
			}
			result := review["result"].(map[string]any)
			if result["verdict"] != test.wantVerdict {
				t.Fatalf("verdict = %v, want %s", result["verdict"], test.wantVerdict)
			}
			if test.name == "follow-up" || test.name == "independent-passes" {
				if got := len(strings.Split(strings.TrimSpace(string(mustRead(t, filepath.Join(filepath.Dir(home), "invocations")))), "\n")); got != 2 {
					t.Fatalf("review invocation count = %d, want two passes", got)
				}
				uncovered, _ := result["uncovered"].([]any)
				if len(result["coverage"].([]any)) != 2 || len(uncovered) != 0 || len(result["findings"].([]any)) != 1 {
					t.Fatalf("passes did not merge coverage and deduplicate findings: %v", result)
				}
				return
			}
			if strings.HasPrefix(test.name, "findings") && len(result["findings"].([]any)) == 0 {
				t.Fatal("findings verdict lost its findings")
			}
			uncovered := result["uncovered"].([]any)
			if len(uncovered) != 1 || uncovered[0].(map[string]any)["path"] != "sample.txt" || uncovered[0].(map[string]any)["reason"] != "review_budget" {
				t.Fatalf("unexpected uncovered paths: %v", uncovered)
			}
		})
	}
}

func TestExecutableReviewPersistenceAndReplay(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := prepareFixture(t)
	invocations := installFake(t, home, "")
	if err := os.WriteFile(filepath.Join(repo, "dirty"), []byte("preserved"), 0600); err != nil {
		t.Fatal(err)
	}
	before := git(t, repo, "status", "--porcelain")
	refs := git(t, repo, "show-ref")
	var a, b map[string]any
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); a = mutate(t, bin, repo, home, v, "review", "review-1", nil) }()
	go func() { defer wg.Done(); b = mutate(t, bin, repo, home, v, "review", "review-1", nil) }()
	wg.Wait()
	if a["outcome"] != "ok" || b["outcome"] != "ok" {
		t.Fatal(a, b)
	}
	done := waitReview(t, bin, repo, home)
	if runOf(t, done)["status"] != "outstanding-findings" || runOf(t, done)["review_used"] != float64(1) {
		t.Fatal(done)
	}
	review := runOf(t, done)["review"].(map[string]any)
	if len(review["result"].(map[string]any)["findings"].([]any)) != 1 {
		t.Fatal(review)
	}
	captured, _ := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
	if !strings.Contains(string(captured), "--no-context-files") || !strings.Contains(string(captured), "read,grep,find,ls") || !strings.Contains(string(captured), "plain-prose") || strings.Contains(string(captured), "POSSE_") {
		t.Fatal(string(captured))
	}
	var capturedInput struct {
		Input map[string]json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(captured, &capturedInput); err != nil {
		t.Fatal(err)
	}
	var delivered AgentInput
	if err := json.Unmarshal(capturedInput.Input["Criteria"], &delivered); err != nil {
		t.Fatal(err)
	}
	rules := review["rules"].(map[string]any)
	encoded, _ := json.Marshal(rules)
	var identity InputIdentity
	if err := json.Unmarshal(encoded, &identity); err != nil {
		t.Fatal(err)
	}
	var retained AgentInput
	if err := json.Unmarshal(identity.Content, &retained); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(delivered, retained) || identity.Digest != runner.BytesDigest(identity.Content) {
		t.Fatal("emitted criteria differ from retained input identity")
	}
	if mutate(t, bin, repo, home, done, "review", "review-2", nil)["outcome"] != "refused" {
		t.Fatal("one-pass dispatched twice")
	}
	s := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 8, "rules": []string{"unslop", "no-comments"}}
	changed := mutate(t, bin, repo, home, done, "apply", "cap", s)
	if runOf(t, changed)["review_used"] != float64(1) {
		t.Fatal("usage reset")
	}
	stopDaemon(t, home)
	restarted := axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	if runOf(t, restarted)["review"].(map[string]any)["input_digest"] != review["input_digest"] {
		t.Fatal("evidence lost")
	}
	count, _ := os.ReadFile(invocations)
	if string(count) != "invoked\n" {
		t.Fatal(string(count))
	}
	if git(t, repo, "status", "--porcelain") != before || git(t, repo, "show-ref") != refs {
		t.Fatal("source changed")
	}
}
func TestReviewCancellationAndMalformedOutput(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"time.sleep(30)", "print('malformed');sys.exit(0)"} {
		t.Run(mode, func(t *testing.T) {
			bin, repo, home, v := prepareFixture(t)
			installFake(t, home, mode)
			v = mutate(t, bin, repo, home, v, "review", "start", nil)
			if mode == "time.sleep(30)" {
				v = mutate(t, bin, repo, home, v, "cancel", "cancel", nil)
				if v["outcome"] != "ok" {
					t.Fatal(v)
				}
			}
			v = waitReview(t, bin, repo, home)
			want := "inconclusive"
			if mode == "time.sleep(30)" {
				want = "cancelled"
			}
			if runOf(t, v)["status"] != want || runOf(t, v)["review_used"] != float64(1) {
				t.Fatal(v)
			}
		})
	}
}
func TestReviewerContractDefinesPrioritiesAndActionability(t *testing.T) {
	t.Parallel()
	for priority, definition := range map[string]string{
		"P0": "data loss, a security compromise, or a crash on a common path",
		"P1": "wrong behavior under normal use",
		"P2": "an edge case or degraded behavior with a workaround",
		"P3": "style or maintainability",
	} {
		if !strings.Contains(reviewContract, priority+" means "+definition) {
			t.Errorf("review contract does not define %s by effect", priority)
		}
	}
	if !strings.Contains(reviewContract, "Only P0 and P1 findings with valid actions block progression") || !strings.Contains(reviewContract, "P2 and P3 findings do not block") {
		t.Fatal("review contract does not define actionable and informational findings")
	}
}

func TestReviewDeliversNumberedCandidateFiles(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	commit := func(msg string) string {
		git(t, repo, "add", "-A")
		git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", msg)
		return strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	}
	if err := os.WriteFile(filepath.Join(repo, "old.txt"), []byte("gone\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "keep.go"), []byte("package sample\nconst config = `old`\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target := commit("base")
	_ = os.Remove(filepath.Join(repo, "old.txt")) // Best-effort test cleanup.
	if err := os.WriteFile(filepath.Join(repo, "keep.go"), []byte("package sample\nconst config = `{"+`"key": "value"`+`}`+"`\n"), 0600); err != nil {
		t.Fatal(err)
	}
	commit("candidate")
	v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	installFake(t, home, `v={"head":b["Head"],"verdict":"clean","coverage":b["Paths"],"findings":[]}
print(json.dumps({"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"model","stopReason":"stop","content":[{"type":"text","text":json.dumps(v)}]}}))
print(json.dumps({"type":"agent_settled","aborted":False}))
sys.exit(0)
`)
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": "none", "action_id": "prepare", "intent": "Review files", "target": target}
	b, _ := json.Marshal(q)
	v = mutate(t, bin, repo, home, axi(t, bin, repo, home, string(b)), "resolve-rules", "rules", nil)
	mutate(t, bin, repo, home, v, "review", "review", nil)
	waitReview(t, bin, repo, home)
	captured, _ := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
	var c struct {
		Input map[string]json.RawMessage `json:"input"`
		Raw   string                     `json:"raw"`
	}
	if err := json.Unmarshal(captured, &c); err != nil {
		t.Fatal(err)
	}
	var contract string
	if err := json.Unmarshal(c.Input["Contract"], &contract); err != nil {
		t.Fatal(err)
	}
	want := "--- keep.go ---\n1: package sample\n2: const config = `{" + `"key": "value"` + `}` + "`\n"
	if !strings.Contains(c.Raw, want) || !strings.Contains(contract, "[omitted]") || !strings.Contains(contract, "Submodules") {
		t.Fatalf("reviewer input omitted source or contract details: raw=%s contract=%s", c.Raw, contract)
	}
	for _, definition := range []string{"P0 means data loss", "P1 means wrong behavior", "P2 means an edge case", "P3 means style or maintainability", "Only P0 and P1 findings with valid actions block progression", "P2 and P3 findings do not block"} {
		if !strings.Contains(contract, definition) {
			t.Errorf("pi reviewer contract lacks %q", definition)
		}
	}
	if strings.Contains(c.Raw, `\"key\"`) {
		t.Fatalf("reviewer input escaped source quotes: %s", c.Raw)
	}
}

func TestReviewFailureMetadata(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, backend, stdout, stderr, reason string
		code                                  int
	}{
		{name: "crash", backend: "codex", stderr: "panic: token=fake-value", reason: "crash", code: 1},
		{name: "auth", backend: "codex", stdout: `{"type":"turn.failed","error":{"message":"401 Unauthorized secret=fake-value"}}`, reason: "auth", code: 1},
		{name: "quota", backend: "codex", stdout: `{"type":"turn.failed","error":{"message":"quota exhausted api_key=fake-value"}}`, reason: "quota", code: 1},
		{name: "model", backend: "codex", stdout: `{"type":"turn.failed","error":{"message":"model not found password=fake-value"}}`, reason: "model_mismatch", code: 1},
		{name: "missing", backend: "codex", stderr: "executable file not found", reason: "missing_binary", code: 127},
		{name: "invalid", backend: "codex", stderr: "unrecognized reply token=fake-value", reason: "invalid_output", code: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := &Execution{Config: ReviewerConfig{Backend: c.backend}}
			done := reviewFrom(x, c.code, outputBuffer([]byte(c.stdout), 65536), outputBuffer([]byte(c.stderr), 65536), nil, nil)
			if done.Answer.Reason != c.reason || done.Answer.Diagnostic == "" || strings.Contains(done.Answer.Diagnostic, "fake-value") {
				t.Fatalf("bad metadata: %+v", done.Answer)
			}
		})
	}
}

func TestFailedCodexReviewKeepsReportedModel(t *testing.T) {
	t.Parallel()
	_, stderr, _ := recorded(t, "codex", "success")
	done := reviewFrom(&Execution{Config: ReviewerConfig{Backend: "codex"}}, 1, outputBuffer(nil, 65536), outputBuffer(stderr, 65536), nil, nil)
	if done.Answer.Model != "gpt-5.6-luna" {
		t.Fatalf("reported model lost: %+v", done.Answer)
	}
}

func TestNewDiagnosticsPreserveStoppedReviewBehavior(t *testing.T) {
	t.Parallel()
	x := &Execution{Config: ReviewerConfig{Backend: "codex"}}
	for _, c := range []struct {
		stderr string
		err    error
		reason string
	}{{stderr: "401 Unauthorized", reason: "auth"}, {err: os.ErrNotExist, reason: "missing_binary"}} {
		done := reviewFrom(x, 1, outputBuffer(nil, 65536), outputBuffer([]byte(c.stderr), 65536), c.err, nil)
		if done.Status != "inconclusive" || done.Failure != nil || done.Answer.Reason != c.reason {
			t.Fatalf("diagnostics changed stop behavior: %+v", done)
		}
	}
}

func TestMissingReviewerBeforeLaunchIsDiagnosable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GREENHOUSE_HOME", t.TempDir())
	done := executeReview(context.Background(), &Execution{Config: ReviewerConfig{Backend: "pi", Model: "fixture/model"}}, nil)
	if done.Status != "unconfigured" || done.Answer.Reason != "missing_binary" || done.Answer.Diagnostic == "" {
		t.Fatalf("missing binary masked: %+v", done)
	}
}

func TestReviewRoundPreservesReportedModelOnInconclusiveReply(t *testing.T) {
	t.Parallel()
	_, codexStderr, _ := recorded(t, "codex", "success")
	for _, c := range []struct{ name, backend, stdout, stderr, model string }{
		{"incomplete codex", "codex", "", string(codexStderr), "gpt-5.6-luna"},
		{"malformed codex", "codex", "not JSON", string(codexStderr), "gpt-5.6-luna"},
		{"claude error", "claude", "{\"type\":\"system\",\"subtype\":\"init\",\"model\":\"claude-haiku-5-5\"}\n{\"type\":\"result\",\"is_error\":true,\"result\":\"request rejected\"}", "", "claude-haiku-5-5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := &Execution{Config: ReviewerConfig{Backend: c.backend}}
			done := reviewFrom(x, 0, outputBuffer([]byte(c.stdout), 65536), outputBuffer([]byte(c.stderr), 65536), nil, nil)
			retainReviewMetadata(x, done)
			r := &Run{Host: &Host{Name: "host", ID: "1"}, Review: x}
			if got := hostResult(r, true).Model; got != c.model {
				t.Fatalf("host_result.model=%q; want reported session model %q on inconclusive reply", got, c.model)
			}
			if done.Status != "inconclusive" || done.Failure != nil {
				t.Fatalf("unexpected outcome: %+v", done)
			}
		})
	}
}

func TestReviewRoundClassifiesStructuredZeroExitModelFailure(t *testing.T) {
	t.Parallel()
	stdout := []byte(`{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"reported-model","stopReason":"error","errorMessage":"404 model not found","content":[]}}`)
	x := &Execution{Config: ReviewerConfig{Backend: "pi"}}
	done := reviewFrom(x, 0, outputBuffer(stdout, 65536), outputBuffer(nil, 65536), nil, nil)
	retainReviewMetadata(x, done)
	result := hostResult(&Run{Host: &Host{Name: "host", ID: "1"}, Review: x}, true)
	if result.Reason != "model_mismatch" {
		t.Fatalf("reason=%q diagnostic=%q; want model_mismatch", result.Reason, result.Diagnostic)
	}
	if done.Status != "inconclusive" || done.Failure != nil {
		t.Fatalf("diagnostics changed pause/refund behavior: %+v", done)
	}
	failure := classifyBackend("pi", 0, stdout, nil, time.Now())
	if failure == nil || !failure.diagnosticOnly {
		t.Fatalf("new classification must be diagnostic only: %+v", failure)
	}
	if got := classifyBackend("pi", 0, []byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"stop"}}`), []byte("404 model not found"), time.Now()); got != nil {
		t.Fatalf("successful zero-exit stderr noise classified: %+v", got)
	}
}

func TestTargetIntroducedFindingOutsideReviewDiffBlocks(t *testing.T) {
	_, repo, _ := fixture(t)
	commit := func(msg string) string {
		git(t, repo, "add", "-A")
		git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", msg)
		return strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	}
	lines := func(first, last string) []byte {
		var b strings.Builder
		for i := 1; i <= 30; i++ {
			switch i {
			case 1:
				b.WriteString(first + "\n")
			case 30:
				b.WriteString(last + "\n")
			default:
				b.WriteString("line\n")
			}
		}
		return []byte(b.String())
	}
	write := func(first, last string) {
		if err := os.WriteFile(filepath.Join(repo, "sample.txt"), lines(first, last), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("base", "base")
	commit("base file")
	git(t, repo, "checkout", "-b", "candidate")
	write("candidate change", "base")
	accepted := commit("accepted head")
	git(t, repo, "checkout", "main")
	write("base", "target defect")
	target := commit("target introduces a defect")
	git(t, repo, "checkout", "candidate")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--no-edit", "main")
	candidate := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	diff := git(t, repo, "diff", target, candidate, "--", "sample.txt")
	x := &Execution{FindingIdentity: "code-v1", Source: repository.Identity{Worktree: repo}, Rules: InputIdentity{Candidate: candidate}, Paths: []string{"sample.txt"}, Diff: diff, Config: ReviewerConfig{Backend: "pi", Model: "fixture/model"}, AcceptedHeads: []string{accepted}}
	verdict := func(introduced bool, line int) *Verdict {
		finding := Finding{Priority: "P1", Origin: "correctness", File: "sample.txt", Start: line, End: line, Explanation: "Defect", Action: "Fix it", Head: candidate, TargetIntroduced: introduced}
		answer, err := json.Marshal(Verdict{Head: candidate, Verdict: "findings", Coverage: x.Paths, Findings: []Finding{finding}})
		if err != nil {
			t.Fatal(err)
		}
		result, err := verdictFrom(agentAnswer{Text: string(answer), Provider: "fixture", Model: "model"}, x)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := verdict(true, 30); got.Verdict != "findings" || len(got.Findings) != 1 {
		t.Fatalf("target-introduced finding outside the review diff must block: %+v", got)
	}
	if got := verdict(false, 30); len(got.Findings) != 0 {
		t.Fatalf("a finding outside the review diff without target_introduced must be dropped: %+v", got)
	}
	if got := verdict(true, 15); len(got.Findings) != 0 {
		t.Fatalf("target_introduced must not widen scope to unchanged lines: %+v", got)
	}
}
