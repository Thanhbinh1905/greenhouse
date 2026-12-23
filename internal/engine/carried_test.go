package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
	p := &Pipeline{Intent: "change", Reviews: []Execution{{
		PriorFindings: []PriorFinding{{Finding: finding}},
		Result:        &Verdict{Dismissed: []Finding{finding}, DismissalReasons: map[string]string{finding.ID: "the input is validated earlier"}},
	}}}
	body := pullRequestBody(p, "head", []Finding{finding})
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
