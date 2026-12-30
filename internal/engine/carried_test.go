package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

func TestHostAnswerAloneDoesNotCloseAFinding(t *testing.T) {
	_, repo, _ := fixture(t)
	submitted, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	finding := Finding{ID: "answered", Priority: "P1", File: "sample.txt", Start: 1, End: 1}
	r := &Run{
		Host:        &Host{Name: "host", ID: "1"},
		Submitted:   submitted,
		Configs:     []Snapshot{{Settings: Settings{Limit: 1}}},
		HostHistory: []PriorFinding{{Finding: finding, State: "open"}},
		Review: &Execution{ID: "review", Status: "running", PriorFindings: []PriorFinding{{Finding: finding, State: "fixed"}},
			Responses: []ResolutionResponse{{Finding: finding.ID, Response: "fixed"}}},
	}
	finishReview(r, reviewOutcome{Status: "clean-review", Result: &Verdict{Verdict: "clean", Coverage: []string{"sample.txt"}}})
	if r.HostHistory[0].State != "not-answered" || r.Status != "outstanding-findings" {
		t.Fatalf("an answer the reviewer never checked closed the finding: state=%q status=%q", r.HostHistory[0].State, r.Status)
	}
}

func TestClosedHostFindingIsNotCarriedIntoTheNextReview(t *testing.T) {
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	installFake(t, home, "")
	v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), target, "-closed")
	stopDaemon(t, home)
	t.Setenv("GREENHOUSE_HOME", home)
	s, err := load(home)
	if err != nil {
		t.Fatal(err)
	}
	finding := Finding{ID: "closed", Priority: "P1", File: "sample.txt", Start: 1, End: 1}
	r := s.Runs[v["run_id"].(string)]
	r.HostHistory = []PriorFinding{{Finding: finding, State: "fixed"}}
	r.HostCarried = []CarriedFinding{{Finding: finding, Kept: true}}
	if err := persist(home, s); err != nil {
		t.Fatal(err)
	}
	v = hostCall(t, bin, repo, home, v, "review", "closed-review", map[string]any{"grant": "closed-review"})
	if v["outcome"] != "ok" {
		t.Fatalf("review: %v", v)
	}
	hostSettle(t, bin, repo, home)
	captured, err := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Input struct{ PriorFindings []PriorFinding } `json:"input"`
	}
	if err := json.Unmarshal(captured, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Input.PriorFindings) != 0 {
		t.Fatalf("a closed finding was carried as open again: %+v", sent.Input.PriorFindings)
	}
}

func TestDeletedFileClosesAFindingBelowItsFirstLines(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "gone.go"), []byte("one\ntwo\nthree\nbroken\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "gone.go")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "prior")
	priorHead := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "rm", "-q", "gone.go")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "delete")
	submitted, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	x := &Execution{Source: submitted, Rules: InputIdentity{Candidate: submitted.Head}, ReviewBase: priorHead}
	prior := Finding{ID: "prior", File: "gone.go", Start: 4, End: 4, Head: priorHead}
	if !resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "gone.go", Start: 4, End: 4}) {
		t.Fatal("the deleted file's prior lines were rejected as evidence")
	}
}

func TestSilentPassesDoNotOverrideAnEarlierConfirmation(t *testing.T) {
	prior := []PriorFinding{{Finding: Finding{ID: "prior", File: "sample.go"}}}
	silent := reviewOutcome{Status: "clean-review", Result: &Verdict{Verdict: "clean"}}
	follow := mergeReviewPassResults([]reviewOutcome{silent, silent}, nil, prior)
	first := &Verdict{Resolutions: []ResolutionCheck{{Finding: "prior", Check: "confirmed", Kind: "fixed"}}}
	got := mergeFollowupResult(first, follow.Result, []string{"late.go"}, prior).Resolutions
	if len(got) != 1 || got[0].Check != "confirmed" {
		t.Fatalf("silent passes reopened a confirmed fix: %+v", got)
	}
	unanswered := mergeFollowupResult(&Verdict{}, &Verdict{}, []string{"late.go"}, prior)
	confirmed := mergeFollowupResult(unanswered, first, []string{"later.go"}, prior).Resolutions
	if len(confirmed) != 1 || confirmed[0].Check != "confirmed" {
		t.Fatalf("an earlier silence counted as a second answer: %+v", confirmed)
	}
}

func TestDismissalOverruledByAnotherPassLeavesTheFindingOpen(t *testing.T) {
	finding := Finding{ID: "disputed", Priority: "P1", Action: "Fix it", File: "sample.go", Start: 1, End: 1}
	r := &Run{Findings: []Finding{finding}, Pipeline: &Pipeline{}}
	x := &Execution{PriorFindings: []PriorFinding{{Finding: finding}}, Result: &Verdict{
		Dismissed:        []Finding{finding},
		DismissalReasons: map[string]string{finding.ID: "one pass says it was never wrong"},
		Resolutions:      []ResolutionCheck{{Finding: finding.ID, Check: "rejected", Reason: "review passes disagreed about the resolution"}},
	}}
	recordReview(r, x)
	if blocking, _ := Outstanding(r); len(blocking) != 1 {
		t.Fatalf("a finding one pass kept open disappeared: %+v", r.Findings)
	}
}

func TestPullRequestBodyMarksADismissedFinding(t *testing.T) {
	finding := Finding{ID: "never-wrong", Priority: "P1", Explanation: "Looks broken"}
	r := &Run{Findings: []Finding{finding}, Pipeline: &Pipeline{Intent: "change"}}
	x := &Execution{PriorFindings: []PriorFinding{{Finding: finding}}, Result: &Verdict{Dismissed: []Finding{finding}, DismissalReasons: map[string]string{finding.ID: "the input is validated earlier"}}}
	recordReview(r, x)
	body := pullRequestBody(r.Pipeline, "head", []Finding{finding})
	if !strings.Contains(body, "- No open findings.") || !strings.Contains(body, "- never-wrong: dismissed: the input is validated earlier") {
		t.Fatalf("dismissed finding is listed wrongly:\n%s", body)
	}
}

func TestClaudeReviewSavedBeforeTheSchemaChangeStillVerifies(t *testing.T) {
	x := &Execution{Config: ReviewerConfig{Backend: BackendClaude, Model: "model", Executable: "claude", Native: true}, Responses: []ResolutionResponse{{Finding: "a"}}, ReviewBudget: "30m0s"}
	args, err := agentArgs(x.Config, "reviewer", earlierVerdictSchema(false), reviewerPrompt)
	if err != nil {
		t.Fatal(err)
	}
	x.Args = args
	if !strings.Contains(strings.Join(args, " "), `["confirmed","rejected"]`) || !reviewArgsMatch(x) {
		t.Fatalf("a saved review became unverifiable: %v", args)
	}
}

func TestAShardThatOwnsACarriedFindingIsReviewedAgain(t *testing.T) {
	t.Setenv("GREENHOUSE_HOME", t.TempDir())
	clean := ShardResult{Status: "clean-review", Result: &Verdict{Verdict: "clean"}}
	prior := &ShardReview{Planner: "planned", Shards: []ReviewShard{
		{Name: "Alpha", Paths: []string{"a.go"}, ShardResult: clean},
		{Name: "Beta", Paths: []string{"b.go"}, ShardResult: clean},
	}}
	x := &Execution{Paths: []string{"a.go", "b.go"}, PriorFindings: []PriorFinding{{Finding: Finding{ID: "open", File: "a.go"}}}}
	source := &shardSource{prior: prior, changed: map[string]bool{"b.go": true}, run: Run{Configs: []Snapshot{{}}}}
	done := reviewShards(context.Background(), x, source, nil)
	if done.Shards.Shards[0].Status == "clean-review" {
		t.Fatal("Alpha's stored result was reused, so no reviewer received its carried finding")
	}
}

func TestPipelineFollowUpKeepsAnEarlierOpenAnswer(t *testing.T) {
	finding := Finding{ID: "carried", Priority: "P1", Action: "Fix it", File: "a.go", Start: 1, End: 1}
	r := &Run{Status: "running", Findings: []Finding{finding}, Configs: []Snapshot{{Settings: Settings{Limit: 4}}},
		Pipeline: &Pipeline{Status: "running", Stages: []StageResult{{Name: "review", Status: "running"}}}}
	round := func(id string, result *Verdict) {
		t.Helper()
		r.Pipeline.Active = &Step{ID: id, Stage: "review", Kind: "review"}
		r.Review = &Execution{ID: id, PriorFindings: []PriorFinding{{Finding: finding, State: "open"}}}
		if err := completeStep(r, stepOutcome{Step: id, reviewOutcome: reviewOutcome{Status: "clean-review", Result: result}}); err != nil {
			t.Fatal(err)
		}
	}
	round("first", &Verdict{Uncovered: []UncoveredPath{{Path: "b.go", Reason: "not covered by reviewer within budget"}}, Resolutions: []ResolutionCheck{{Finding: finding.ID, Check: "rejected", Reason: "still broken"}}})
	round("second", &Verdict{Coverage: []string{"b.go"}, Resolutions: []ResolutionCheck{{Finding: finding.ID, Check: "confirmed", Kind: "fixed", Reason: "looks fixed"}}})
	if blocking, _ := Outstanding(r); len(blocking) != 1 {
		t.Fatalf("the follow-up closed a finding the first round left open: %+v", r.Pipeline.Resolutions)
	}
}

func TestHostFollowUpKeepsAnEarlierOpenAnswer(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	write := func(message, sample string) {
		t.Helper()
		for name, content := range map[string]string{"sample.txt": sample, "other.txt": message + "\n"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		git(t, repo, "add", "sample.txt", "other.txt")
		git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", message)
	}
	write("candidate", "broken\n")
	installFake(t, home, "")
	scriptPath := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	defaultAnswer := "v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'model-id','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}]}"
	answer := `prior=b.get('PriorFindings',[])
v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[]}
if not prior:
 v['findings']=[{'id':'ignored','priority':'P1','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Broken value','action':'Fix it','rule':'','head':b['Head']}]
elif len(b['Paths'])>1:
 v['verdict']='clean'; v['coverage']=['sample.txt']
 v['resolutions']=[{'finding':prior[0]['id'],'check':'open','reason':'still broken'}]
else:
 v['verdict']='clean'
 v['resolutions']=[{'finding':prior[0]['id'],'check':'resolved','kind':'fixed','reason':'looks fixed','file':'sample.txt','start':1,'end':1}]`
	if !strings.Contains(string(script), defaultAnswer) {
		t.Fatal("fake reviewer answer template not found")
	}
	if err := os.WriteFile(scriptPath, []byte(strings.Replace(string(script), defaultAnswer, answer, 1)), 0700); err != nil {
		t.Fatal(err)
	}
	v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), target, "-first")
	hostCall(t, bin, repo, home, v, "review", "first-review", map[string]any{"grant": "first"})
	v = hostSettleWithFindings(t, bin, repo, home)
	write("touch both", "changed\n")
	v = hostCall(t, bin, repo, home, v, "new", "second-successor", nil)
	v = hostPrepare(t, bin, repo, home, v, target, "-second")
	v = hostCall(t, bin, repo, home, v, "apply", "two-rounds", map[string]any{"settings": map[string]any{"mode": "auto", "preset": "one-pass", "limit": 4, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}})
	v = hostCall(t, bin, repo, home, v, "resolve-rules", "two-rounds-rules", nil)
	v = hostCall(t, bin, repo, home, v, "prepare", "two-rounds-prepare", map[string]any{"intent": "Review sample change", "target": target})
	v = hostCall(t, bin, repo, home, v, "review", "second-review", map[string]any{"grant": "second"})
	if v["outcome"] != "ok" {
		t.Fatalf("rereview: %v", v)
	}
	v = hostSettle(t, bin, repo, home)
	result := v["host_result"].(map[string]any)
	findings, _ := result["findings"].([]any)
	if len(findings) != 1 || result["status"] != "outstanding-findings" {
		t.Fatalf("the follow-up closed a finding the first round left open: %v", result)
	}
}

func TestPartialHostReviewStillListsOpenFindings(t *testing.T) {
	finding := Finding{ID: "open", Priority: "P1", File: "a.go", Start: 1, End: 1}
	r := &Run{Host: &Host{Name: "host", ID: "1"}, HostHistory: []PriorFinding{{Finding: finding, State: "not-answered"}},
		Review: &Execution{Status: "partial-review", Result: &Verdict{Verdict: "partial"}}}
	got := hostResult(r, true)
	if len(got.Findings) != 1 || got.Status != "partial-review" {
		t.Fatalf("status=%q findings=%+v", got.Status, got.Findings)
	}
}

func TestAFindingOneShardReportsStaysOpen(t *testing.T) {
	finding := Finding{ID: "carried", Priority: "P1", File: "a.go", Start: 3, End: 3}
	part := func(result *Verdict) reviewOutcome { return reviewOutcome{Status: "clean-review", Result: result} }
	got := settleShardReview([]reviewOutcome{
		part(&Verdict{Resolutions: []ResolutionCheck{{Finding: finding.ID, Check: "confirmed", Kind: "fixed", File: "b.go", Start: 7, End: 7}}}),
		part(&Verdict{Findings: []Finding{{ID: "again", Repeats: []string{finding.ID}, Priority: "P1", File: "b.go", Start: 7, End: 7}}}),
	}, []PriorFinding{{Finding: finding, State: "open"}})
	if check := got.Result.Resolutions[0]; check.Check != "rejected" {
		t.Fatalf("a finding reported at the cited lines was closed: %+v", check)
	}
}

func TestAConflictMayNameAClosedFinding(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	commit := func(message, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		git(t, repo, "add", "sample.txt")
		git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", message)
	}
	commit("candidate", "broken\n")
	installFake(t, home, "")
	scriptPath := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	defaultAnswer := "v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'model-id','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}]}"
	answer := `prior=b.get('PriorFindings',[])
closed=b.get('ClosedFindings',[])
v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[]}
finding={'id':'ignored','priority':'P1','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Broken value','action':'Fix it','rule':'','head':b['Head']}
if closed and not prior:
 assert '"resolutions":[' not in b['Contract']
if closed:
 v['findings']=[dict(finding,explanation='Revert the fix',action='Undo it',conflicts=[closed[0]['id']])]
elif prior:
 v['verdict']='clean'
 v['resolutions']=[{'finding':prior[0]['id'],'check':'resolved','kind':'fixed','reason':'fixed','file':'sample.txt','start':1,'end':1}]
else:
 v['findings']=[finding]`
	if !strings.Contains(string(script), defaultAnswer) {
		t.Fatal("fake reviewer answer template not found")
	}
	if err := os.WriteFile(scriptPath, []byte(strings.Replace(string(script), defaultAnswer, answer, 1)), 0700); err != nil {
		t.Fatal(err)
	}
	v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), target, "-first")
	hostCall(t, bin, repo, home, v, "review", "first-review", map[string]any{"grant": "first"})
	v = hostSettleWithFindings(t, bin, repo, home)
	for _, round := range []struct{ name, content string }{{"second", "fixed\n"}, {"third", "fixed again\n"}} {
		commit(round.name, round.content)
		v = hostCall(t, bin, repo, home, v, "new", round.name+"-successor", nil)
		settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
		v = hostCall(t, bin, repo, home, v, "apply", round.name+"-apply", map[string]any{"settings": settings})
		v = hostCall(t, bin, repo, home, v, "resolve-rules", round.name+"-rules", nil)
		v = hostCall(t, bin, repo, home, v, "prepare", round.name+"-prepare", map[string]any{"intent": "Review sample change", "target": target})
		hostCall(t, bin, repo, home, v, "review", round.name+"-review", map[string]any{"grant": round.name})
		v = hostSettle(t, bin, repo, home)
	}
	result := v["host_result"].(map[string]any)
	conflicts, _ := result["conflicts"].([]any)
	findings, _ := result["findings"].([]any)
	if len(conflicts) != 1 || len(findings) != 0 {
		t.Fatalf("a conflict with a closed finding became an outstanding finding: %v", result)
	}
}

func TestAConflictCannotSettleAnUnansweredFinding(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	commit := func(message string) {
		t.Helper()
		for name, content := range map[string]string{"sample.txt": "broken\n", "other.txt": message + "\n"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		git(t, repo, "add", "sample.txt", "other.txt")
		git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", message)
	}
	commit("candidate")
	installFake(t, home, "")
	scriptPath := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	defaultAnswer := "v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'model-id','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}]}"
	answer := `prior=b.get('PriorFindings',[])
v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[]}
finding={'id':'ignored','priority':'P1','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Broken value','action':'Fix it','rule':'','head':b['Head']}
if not prior:
 v['findings']=[finding]
elif prior[0]['state']=='not-answered':
 v['findings']=[dict(finding,explanation='Keep the value',action='Keep it',conflicts=[prior[0]['id']])]
else:
 v['verdict']='clean'`
	if !strings.Contains(string(script), defaultAnswer) {
		t.Fatal("fake reviewer answer template not found")
	}
	if err := os.WriteFile(scriptPath, []byte(strings.Replace(string(script), defaultAnswer, answer, 1)), 0700); err != nil {
		t.Fatal(err)
	}
	v := hostPrepare(t, bin, repo, home, axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`), target, "-first")
	hostCall(t, bin, repo, home, v, "review", "first-review", map[string]any{"grant": "first"})
	v = hostSettleWithFindings(t, bin, repo, home)
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for _, name := range []string{"second", "third"} {
		commit(name)
		v = hostCall(t, bin, repo, home, v, "new", name+"-successor", nil)
		v = hostCall(t, bin, repo, home, v, "apply", name+"-apply", map[string]any{"settings": settings})
		v = hostCall(t, bin, repo, home, v, "resolve-rules", name+"-rules", nil)
		v = hostCall(t, bin, repo, home, v, "prepare", name+"-prepare", map[string]any{"intent": "Review sample change", "target": target})
		hostCall(t, bin, repo, home, v, "review", name+"-review", map[string]any{"grant": name})
		v = hostSettle(t, bin, repo, home)
	}
	result := v["host_result"].(map[string]any)
	conflicts, _ := result["conflicts"].([]any)
	findings, _ := result["findings"].([]any)
	if len(conflicts) != 0 || len(findings) == 0 {
		t.Fatalf("a conflict settled a finding nobody answered: %v", result)
	}
}

func TestAReusedShardBringsNoAnswerOrDismissal(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := preparedShardFixture(t, "clean")
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD~1"))
	root := filepath.Dir(home)
	// Beta reports a finding, then calls it not a problem; later the boundary pass reports it again.
	report := `findings=[]
finding={'id':'x','priority':'P1','origin':'correctness','file':'beta/b1.txt','start':1,'end':1,'explanation':'Beta breaks','action':'Fix beta','rule':'','head':b['Head']}
step=open(root+'/step').read()
if shard.get('Name')=='Beta' and step=='report': findings=[finding]
if shard.get('Boundary') and step=='again': findings=[finding]
extra={}
if b.get('PriorFindings') and step=='dismiss':
 extra={'resolutions':[{'finding':b['PriorFindings'][0]['id'],'check':'resolved','kind':'not-a-problem','reason':'never wrong','file':'beta/b1.txt','start':1,'end':1}]}
answer(dict({'head':b['Head'],'verdict':'findings' if findings else 'clean','coverage':b['Paths'],'findings':findings},**extra))
`
	i := strings.Index(shardFakeReviewer, "findings=[]\n")
	if i < 0 {
		t.Fatal("fake reviewer answer template not found")
	}
	if err := os.WriteFile(filepath.Join(root, "fake-pi"), []byte(shardFakeReviewer[:i]+report), 0700); err != nil {
		t.Fatal(err)
	}
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 8, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	for round, step := range []string{"report", "dismiss", "again"} {
		if err := os.WriteFile(filepath.Join(root, "step"), []byte(step), 0600); err != nil {
			t.Fatal(err)
		}
		if round > 0 {
			if err := os.WriteFile(filepath.Join(repo, "alpha/a1.txt"), []byte(step+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-am", step)
		}
		v = hostCall(t, bin, repo, home, v, "new", step+"-new", nil)
		v = hostCall(t, bin, repo, home, v, "apply", step+"-apply", map[string]any{"settings": settings})
		v = hostCall(t, bin, repo, home, v, "resolve-rules", step+"-rules", nil)
		v = hostCall(t, bin, repo, home, v, "prepare", step+"-prepare", map[string]any{"intent": "Add three features: alpha, beta and gamma", "target": target})
		v = hostCall(t, bin, repo, home, v, "review", step+"-review", map[string]any{"grant": step})
		if v["outcome"] != "ok" {
			t.Fatalf("%s: %v", step, v)
		}
		v = hostSettle(t, bin, repo, home)
	}
	findings, _ := runOf(t, v)["findings"].([]any)
	result := v["host_result"].(map[string]any)
	if len(findings) != 1 || result["dismissed_findings"] != nil || result["resolutions"] != nil {
		t.Fatalf("an old dismissal or answer of a reused shard reached this review: findings=%v dismissed=%v resolutions=%v", findings, result["dismissed_findings"], result["resolutions"])
	}
}

func TestFixedEvidenceUsesTheReviewBaseOnlyWithoutAFindingHead(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	commit := func(message string, files map[string]string) string {
		t.Helper()
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		git(t, dir, "add", "-A")
		git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-qm", message)
		return strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
	}
	lines := func(second string) string { return "one\n" + second + "\nthree\nfour\nfive\nsix\nseven\n" }
	base := commit("base", map[string]string{"a.go": lines("safe"), "gone.go": "old\n"})
	git(t, dir, "checkout", "-qb", "work")
	reported := commit("defect", map[string]string{"a.go": lines("defect")})
	unrelated := commit("unrelated", map[string]string{"b.go": "b\n"})
	finding := Finding{ID: "f", Head: reported, File: "a.go", Start: 2, End: 2}
	closes := func(name string, head, candidate, reviewBase string, finding Finding, want bool) {
		t.Helper()
		finding.Head = head
		x := &Execution{Source: repository.Identity{Worktree: dir}, Rules: InputIdentity{Candidate: candidate}, ReviewBase: reviewBase}
		if got := resolutionEvidenceExists(x, finding, ResolutionCheck{Kind: "fixed", File: finding.File, Start: finding.Start, End: finding.End}); got != want {
			t.Errorf("%s: accepted=%t, want %t", name, got, want)
		}
	}
	closes("lines unchanged since the finding", reported, unrelated, base, finding, false)
	again := finding
	again.FirstHead = reported
	closes("lines unchanged since the first of two reports", unrelated, unrelated, base, again, false)
	fixed := commit("fix", map[string]string{"a.go": lines("fixed")})
	closes("lines changed since the finding", reported, fixed, base, finding, true)
	closes("finding head unknown", strings.Repeat("0", 40), unrelated, base, finding, true)
	closes("finding has no head", "", unrelated, base, finding, true)

	git(t, dir, "checkout", "-q", "main")
	upstream := commit("upstream", map[string]string{"c.go": "c\n"})
	git(t, dir, "checkout", "-qb", "rebased")
	commit("rebased fix", map[string]string{"a.go": lines("fixed")})
	rebased := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
	closes("fix after the finding head was rebased away", reported, rebased, upstream, finding, true)

	git(t, dir, "checkout", "-q", "main")
	mainFix := commit("fix on main", map[string]string{"a.go": lines("fixed upstream")})
	git(t, dir, "checkout", "-q", "work")
	git(t, dir, "reset", "-q", "--hard", unrelated)
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "merge", "-q", "-X", "theirs", "-m", "merge main", mainFix)
	merged := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD"))
	closes("fix merged from main", reported, merged, mainFix, finding, true)

	if err := os.Remove(filepath.Join(dir, "a.go")); err != nil {
		t.Fatal(err)
	}
	removed := commit("delete", map[string]string{})
	closes("file deleted", reported, removed, mainFix, finding, true)
}

// A finding nobody settled must stay in the run, whatever a dismissal elsewhere says.
func TestAnUnsettledFindingStaysInTheRun(t *testing.T) {
	finding := Finding{ID: "carried", Priority: "P1", Action: "Fix it", File: "a.go", Start: 1, End: 1}
	prior := []PriorFinding{{Finding: finding, State: "open"}}
	dropped := finding
	dropped.Confirmation = &Confirmation{Status: "dropped"}
	for name, result := range map[string]*Verdict{
		"a confirmation pass could not reproduce a carried finding": {Dismissed: []Finding{dropped}},
		"one shard dismissed what another reports":                  {Findings: []Finding{finding}, Dismissed: []Finding{dropped}},
	} {
		r := &Run{Findings: []Finding{finding}, Pipeline: &Pipeline{}}
		recordReview(r, &Execution{PriorFindings: prior, Result: result})
		if blocking, _ := Outstanding(r); len(blocking) != 1 {
			t.Errorf("pipeline, %s: finding left the run", name)
		}
	}
	_, repo, _ := fixture(t)
	source, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		status string
		result *Verdict
	}{
		"partial review dismisses it":  {"partial-review", &Verdict{Verdict: "partial", Dismissed: []Finding{finding}, DismissalReasons: map[string]string{finding.ID: "never wrong"}}},
		"settled review says nothing":  {"clean-review", &Verdict{Verdict: "clean"}},
		"confirmation could not do it": {"clean-review", &Verdict{Verdict: "clean", Dismissed: []Finding{dropped}}},
	} {
		r := &Run{Status: "running", Submitted: source, Host: &Host{Name: "h", ID: "1"}, Inherited: &Inheritance{}, Findings: []Finding{finding},
			HostHistory: slices.Clone(prior), Configs: []Snapshot{{Settings: Settings{Limit: 1}}}, ReviewUsed: 1, Review: &Execution{ID: "host", PriorFindings: prior}}
		finishReview(r, reviewOutcome{Status: test.status, Result: test.result, Snapshot: "unchanged"})
		if _, listed := findingByID(r.Findings, finding.ID); !listed {
			t.Errorf("host, %s: finding left run.findings", name)
		}
		if result := hostResult(r, true); len(result.Findings) != 1 || len(result.Dismissed) != 0 {
			t.Errorf("host, %s: findings=%v dismissed=%v", name, result.Findings, result.Dismissed)
		}
	}
}

func TestAFixedFindingReportedAgainByMistakeCanStillClose(t *testing.T) {
	t.Parallel()
	bin, repo, home, root, v := authorityFixture(t, "auto", 8, repairPlan)
	// Review 1 reports line 1 and the repair fixes it. Review 2 wrongly reports it again,
	// the next repair adds a line, and review 3 confirms the fix on line 1.
	rounds := `with open(root+'/review-invocations','a') as f: f.write('review\n')
with open(root+'/heads','a') as f: f.write(b['Head']+'\n')
n=len(set(open(root+'/heads').read().split()))
open(root+'/review-mode','w').write('findings' if n<3 else 'clean')
open(root+'/review-check','w').write('rejected' if n==2 else 'confirmed')
open(root+'/fix-content','w').write('review fixed\n' if n==1 else 'review fixed\nmore\n')
`
	script := strings.Replace(fullReviewer, "with open(root+'/review-invocations','a') as f: f.write('review\\n')\n", rounds, 1)
	script = strings.Replace(script, "if resolution['kind']=='fixed':", "if False:", 1)
	if !strings.Contains(script, rounds) || !strings.Contains(script, "if False:") {
		t.Fatal("fake reviewer template changed")
	}
	writeExecutable(t, filepath.Join(root, "fake-pi"), script)
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	if run["status"] != "locally-ready" {
		t.Fatalf("status=%v resolutions=%v", run["status"], run["pipeline"].(map[string]any)["resolutions"])
	}
}
