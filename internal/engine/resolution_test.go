package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

func resolutionPipeline(t *testing.T, mode string) (string, string, string, map[string]any) {
	t.Helper()
	bin, repo, home, v := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "no documentation", "push": "local fixture", "pr": "local fixture", "ci": "local fixture"}}
	})
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "review-mode"), []byte("findings"), 0600); err != nil {
		t.Fatal(err)
	}
	if mode != "auto" {
		v = mutate(t, bin, repo, home, v, "apply", "mode-"+mode, map[string]any{"mode": mode, "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"})
	}
	return bin, repo, home, v
}

func capturedReviewInput(t *testing.T, root string) map[string]json.RawMessage {
	t.Helper()
	var input map[string]json.RawMessage
	b, err := os.ReadFile(filepath.Join(root, "review-input.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &input); err != nil {
		t.Fatal(err)
	}
	return input
}

func TestResolutionEvidenceMustSupportThePriorFinding(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "finding.go"), []byte("broken behavior\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "finding.go")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "prior finding")
	priorHead := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "fix.go"), []byte("return correctedValue\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "fix.go")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	submitted, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	x := &Execution{Source: submitted, Rules: InputIdentity{Candidate: submitted.Head}, ReviewBase: priorHead}
	prior := Finding{ID: "prior", File: "finding.go", Start: 1, End: 1, Head: priorHead}
	if !resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "fix.go", Start: 1, End: 1}) {
		t.Fatal("evidence from the changed fix file was rejected")
	}
	if resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "finding.go", Start: 1, End: 1}) {
		t.Fatal("unchanged code was accepted as fix evidence")
	}
	if resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "missing.go", Start: 1, End: 1}) || resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "fix.go", Start: 2, End: 2}) {
		t.Fatal("missing code evidence was accepted")
	}
}

func TestStandaloneReviewRecordsAndReopensFindingResolution(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("fixed behavior\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	submitted, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	finding := Finding{ID: "standalone-finding", Priority: "P1", File: "sample.txt", Action: "Fix the behavior", Head: submitted.Head}
	r := &Run{Candidate: submitted.Head, Submitted: submitted, Findings: []Finding{finding}}
	prior := PriorFinding{Finding: finding, State: "open"}
	recordStandaloneReview(r, &Execution{ID: "missing", Rules: InputIdentity{Candidate: submitted.Head}, PriorFindings: []PriorFinding{prior}, Result: &Verdict{Verdict: "clean", Head: submitted.Head}})
	if len(carriedFindings(r)) != 1 || r.Resolutions[0].Kind != "not-answered" {
		t.Fatalf("missing standalone answer did not stay open: %+v", r.Resolutions)
	}
	recordStandaloneReview(r, &Execution{ID: "fixed", Rules: InputIdentity{Candidate: submitted.Head}, PriorFindings: []PriorFinding{prior}, Result: &Verdict{Verdict: "clean", Head: submitted.Head, Resolutions: []ResolutionCheck{{Finding: finding.ID, Check: "confirmed", Kind: "fixed", Reason: "The candidate fixes the behavior", File: "sample.txt", Start: 1, End: 1}}}})
	if len(carriedFindings(r)) != 0 || ResolvedKinds(r)[finding.ID] != "fixed" {
		t.Fatalf("standalone fixed resolution was not visible: %+v", r.Resolutions)
	}
	recordStandaloneReview(r, &Execution{ID: "reopened", Rules: InputIdentity{Candidate: submitted.Head}, PriorFindings: []PriorFinding{prior}, Result: &Verdict{Verdict: "findings", Head: submitted.Head, Findings: []Finding{finding}}})
	if len(carriedFindings(r)) != 1 || r.Resolutions[1].Reopened != "reopened" {
		t.Fatalf("later report did not reopen the standalone finding: %+v", r.Resolutions)
	}
}

func TestDismissedFindingReportedAgainIsOpen(t *testing.T) {
	finding := Finding{ID: "dismissed-finding", Priority: "P1", File: "sample.txt", Start: 1, End: 1}
	r := &Run{Resolutions: []Resolution{{Finding: finding.ID, Kind: "dispute-upheld"}}}
	recordStandaloneReview(r, &Execution{ID: "again", Result: &Verdict{Verdict: "findings", Findings: []Finding{finding}}})
	if kind := ResolvedKinds(r)[finding.ID]; kind != "" {
		t.Fatalf("reported finding still shows as %q", kind)
	}
}

func TestPendingResponsesSurviveCandidateAdvanceUntilRereview(t *testing.T) {
	t.Parallel()
	repair := Repair{ID: "repair-1", Stage: "review", Head: "candidate-before-sync", Responses: []ResolutionResponse{{Finding: "finding-1", Response: "fixed"}}}
	run := &Run{Candidate: "candidate-after-sync", Pipeline: &Pipeline{Repairs: []Repair{repair}}}
	got, responses := pendingResponses(run)
	if got == nil || got.ID != repair.ID || len(responses) != 1 {
		t.Fatalf("responses were dropped after candidate advance: repair=%v responses=%v", got, responses)
	}
	run.Pipeline.Reviews = []Execution{{Responses: repair.Responses, PriorFindings: []PriorFinding{{Finding: Finding{ID: "finding-1"}}}, Result: &Verdict{Resolutions: []ResolutionCheck{{Finding: "finding-1", Check: "confirmed", Reason: "verified"}}}}}
	if got, _ := pendingResponses(run); got != nil {
		t.Fatalf("already checked responses remained pending: %v", got)
	}
}

func TestMissingRepairAnswerStaysOpenWithoutLooping(t *testing.T) {
	finding := Finding{ID: "finding", Priority: "P1", Action: "fix"}
	response := ResolutionResponse{Finding: finding.ID, Response: "fixed", Reason: "fixed it"}
	repair := Repair{ID: "repair", Stage: "review", Responses: []ResolutionResponse{response}}
	run := &Run{Findings: []Finding{finding}, Pipeline: &Pipeline{Repairs: []Repair{repair}, Reviews: []Execution{{PriorFindings: []PriorFinding{{Finding: finding}}, Responses: []ResolutionResponse{response}, Result: &Verdict{}}}}}
	if pending, _ := pendingResponses(run); pending != nil {
		t.Fatalf("reviewer input was retried after the review settled: %+v", pending)
	}
	review := &Execution{ID: "review", PriorFindings: []PriorFinding{{Finding: finding}}, Responses: []ResolutionResponse{response}, Result: &Verdict{}}
	recordReview(run, review)
	if pending, _ := pendingResponses(run); pending != nil {
		t.Fatalf("missing answer caused a review loop: %+v", pending)
	}
	if actionable, _ := Outstanding(run); len(actionable) != 1 || actionable[0].ID != finding.ID || run.Pipeline.Resolutions[len(run.Pipeline.Resolutions)-1].Kind != "not-answered" {
		t.Fatalf("missing answer passed or closed the finding: open=%+v resolutions=%+v", actionable, run.Pipeline.Resolutions)
	}
}

func TestResponsesCheckedRequiresTheSameRepairAnswer(t *testing.T) {
	repair := Repair{StartedAt: time.Unix(20, 0), Responses: []ResolutionResponse{{Finding: "finding", Response: "fixed", Reason: "fixed it"}}}
	for _, reviewResponse := range []ResolutionResponse{
		{Finding: "finding", Response: "disputed", Reason: "different answer"},
		{Finding: "finding", Response: "fixed", Reason: "another repair answered this"},
		{Finding: "other", Response: "fixed", Reason: "different finding"},
	} {
		p := &Pipeline{Repairs: []Repair{repair}, Reviews: []Execution{{PriorFindings: []PriorFinding{{Finding: Finding{ID: "finding"}}}, Responses: []ResolutionResponse{reviewResponse}, Result: &Verdict{}}}}
		if responsesChecked(p, &p.Repairs[0]) {
			t.Fatalf("unrelated review response consumed repair response: %+v", reviewResponse)
		}
	}
	older := &Pipeline{Reviews: []Execution{{StartedAt: time.Unix(19, 0), Responses: repair.Responses, Result: &Verdict{}}}}
	if responsesChecked(older, &repair) {
		t.Fatal("review before the repair consumed its response")
	}
	p := &Pipeline{Reviews: []Execution{{StartedAt: time.Unix(19, 0), Responses: repair.Responses, Result: &Verdict{}}, {StartedAt: time.Unix(21, 0), Responses: repair.Responses, Result: &Verdict{}}}}
	if !responsesChecked(p, &repair) {
		t.Fatal("the exact repair response was not recognized")
	}
}

func TestFixedResponseIsCheckedByTheNextIndependentReview(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := resolutionPipeline(t, "auto")
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "fix-then-review"), []byte("clean"), 0600); err != nil {
		t.Fatal(err)
	}
	if started := mutate(t, bin, repo, home, v, "pipeline", "start", nil); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	p := run["pipeline"].(map[string]any)
	if run["status"] != "locally-ready" || p["outcome"] != "repaired-pass" {
		t.Fatalf("fixed and confirmed finding must reach a repaired pass: %v", p)
	}
	repair := p["repairs"].([]any)[0].(map[string]any)
	responses := repair["responses"].([]any)
	finding := run["findings"].([]any)[0].(map[string]any)
	if len(responses) != 1 || responses[0].(map[string]any)["finding"] != finding["id"] || responses[0].(map[string]any)["response"] != "fixed" {
		t.Fatalf("repair responses = %v", repair["responses"])
	}
	input := capturedReviewInput(t, root)
	if !strings.Contains(string(input["Responses"]), `"response":"fixed"`) || !strings.Contains(string(input["Contract"]), "resolutions") {
		t.Fatalf("rereview did not receive the responses: %s / %s", input["Responses"], input["Contract"])
	}
	checks := run["review"].(map[string]any)["result"].(map[string]any)["resolutions"].([]any)
	if len(checks) != 1 || checks[0].(map[string]any)["check"] != "confirmed" {
		t.Fatalf("review checks = %v", checks)
	}
	resolutions := p["resolutions"].([]any)
	if len(resolutions) != 1 || resolutions[0].(map[string]any)["kind"] != "fixed" {
		t.Fatalf("resolutions = %v", resolutions)
	}
	screen := terminalOutput(t, bin, repo, home, "q\n")
	for _, want := range []string{"Response fixed", "Review check confirmed", "Resolved (fixed)"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("terminal lacks %q:\n%s", want, screen)
		}
	}
}

func TestDisputeIsNeverCountedAsAFix(t *testing.T) {
	t.Parallel()
	for _, check := range []string{"confirmed", "rejected", "rejected-then-unreviewed"} {
		t.Run(check, func(t *testing.T) {
			bin, repo, home, v := resolutionPipeline(t, "auto")
			root := filepath.Dir(home)
			if err := os.WriteFile(filepath.Join(root, "fix-response"), []byte("disputed"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "review-check"), []byte(strings.TrimSuffix(check, "-then-unreviewed")), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "fix-then-review"), []byte("clean"), 0600); err != nil {
				t.Fatal(err)
			}
			if check == "rejected" {
				if err := os.WriteFile(filepath.Join(root, "fix-then-review"), []byte("findings"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "fix-then-response"), []byte("missing"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if check == "rejected-then-unreviewed" {
				for name, content := range map[string]string{"fix-then-review": "findings", "fix-then-response": "fixed", "fix-remove": filepath.Join(root, "native-bin", "pi")} {
					if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if started := mutate(t, bin, repo, home, v, "pipeline", "start", nil); started["outcome"] != "ok" {
				t.Fatal(started)
			}
			done := waitPipeline(t, bin, repo, home)
			run := runOf(t, done)
			p := run["pipeline"].(map[string]any)
			repair := p["repairs"].([]any)[0].(map[string]any)
			if repair["status"] != "responded-no-change" || repair["head"] != "" || repair["responses"].([]any)[0].(map[string]any)["response"] != "disputed" {
				t.Fatalf("a dispute without edits must not commit: %v", repair)
			}
			if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] < 2 {
				t.Fatalf("the dispute was not independently rereviewed: %v", got)
			}
			if !strings.Contains(string(capturedReviewInput(t, root)["Responses"]), `"response":"disputed"`) {
				t.Fatal("rereview did not receive the dispute")
			}
			if p["outcome"] == "repaired-pass" {
				t.Fatalf("a dispute was counted as a fix: %v", p)
			}
			resolutions, _ := p["resolutions"].([]any)
			for _, r := range resolutions {
				if r.(map[string]any)["kind"] == "fixed" {
					t.Fatalf("a dispute was recorded as fixed: %v", r)
				}
			}
			if check == "confirmed" {
				if run["status"] != "locally-ready" || p["outcome"] != "clean-pass" || p["resolutions"].([]any)[0].(map[string]any)["kind"] != "dispute-upheld" {
					t.Fatalf("an upheld dispute must withdraw the finding: %v", p)
				}
				screen := terminalOutput(t, bin, repo, home, "q\n")
				if !strings.Contains(screen, "Response disputed") || !strings.Contains(screen, "Resolved (not a real problem)") {
					t.Fatalf("terminal must show the dispute:\n%s", screen)
				}
				return
			}
			if run["candidate"] != strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")) {
				t.Fatalf("rejected dispute changed the candidate")
			}
			if len(run["findings"].([]any)) == 0 || run["status"] == "locally-ready" {
				t.Fatalf("a rejected dispute must leave the finding outstanding: %v", run)
			}
			screen := terminalOutput(t, bin, repo, home, "q\n")
			if check == "rejected-then-unreviewed" {
				if len(p["repairs"].([]any)) != 2 || !strings.Contains(screen, "Response fixed") || !strings.Contains(screen, "Review check pending") || strings.Contains(screen, "Review check rejected") {
					t.Fatalf("terminal must not show the check of an earlier answer:\n%s", screen)
				}
				return
			}
			if len(p["repairs"].([]any)) < 2 || strings.Contains(screen, "Response disputed") {
				t.Fatalf("terminal must not show the answer of an earlier repair:\n%s", screen)
			}
		})
	}
}

func TestOnlyTheReviewerSettlesAnAuthorDispute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ check, review, kind, status string }{
		{"confirmed", "clean", "dispute-upheld", "locally-ready"},
		{"rejected", "findings", "rejected", "needs-decision"},
	} {
		t.Run(tc.check, func(t *testing.T) {
			bin, repo, home, v := resolutionPipeline(t, "ask")
			root := filepath.Dir(home)
			if started := mutate(t, bin, repo, home, v, "pipeline", "start", nil); started["outcome"] != "ok" {
				t.Fatal(started)
			}
			parked := waitPipeline(t, bin, repo, home)
			for name, content := range map[string]string{"review-check": tc.check, "review-mode": tc.review} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if unknown := decide(t, bin, repo, home, parked, "unknown", "dispute", map[string]any{"selected": []string{"unknown"}}); unknown["outcome"] != "refused" {
				t.Fatalf("a dispute of an unknown finding was accepted: %v", unknown)
			}
			if disputed := decide(t, bin, repo, home, parked, "dispute", "dispute", map[string]any{"reason": "the guard already prevents this"}); disputed["outcome"] != "ok" {
				t.Fatal(disputed)
			}
			run := runOf(t, waitPipeline(t, bin, repo, home))
			resolutions := run["pipeline"].(map[string]any)["resolutions"].([]any)
			if run["status"] != tc.status || resolutions[0].(map[string]any)["kind"] != tc.kind {
				t.Fatalf("status %v, resolutions %v", run["status"], resolutions)
			}
			if !strings.Contains(string(capturedReviewInput(t, root)["Responses"]), "the guard already prevents this") {
				t.Fatal("the reviewer did not receive the author's evidence")
			}
			if _, err := os.Stat(filepath.Join(root, "fix-invocations")); !os.IsNotExist(err) {
				t.Fatal("a dispute dispatched the fixer")
			}
		})
	}
}

func TestInvalidResolutionResponsesRefuseTheRepair(t *testing.T) {
	t.Parallel()
	for name, response := range map[string]string{"missing": "missing", "deferred-without-authority": "deferred"} {
		t.Run(name, func(t *testing.T) {
			bin, repo, home, v := resolutionPipeline(t, "auto")
			root := filepath.Dir(home)
			if err := os.WriteFile(filepath.Join(root, "fix-response"), []byte(response), 0600); err != nil {
				t.Fatal(err)
			}
			if started := mutate(t, bin, repo, home, v, "pipeline", "start", nil); started["outcome"] != "ok" {
				t.Fatal(started)
			}
			done := waitPipeline(t, bin, repo, home)
			repair := runOf(t, done)["pipeline"].(map[string]any)["repairs"].([]any)[0].(map[string]any)
			if repair["status"] != "fixer-failed" || repair["head"] != "" || !strings.Contains(repair["log"].(string), "resolution response") {
				t.Fatalf("invalid responses must refuse the repair: %v", repair)
			}
		})
	}
}

func TestDeferralCitesAnsweredDecision(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := resolutionPipeline(t, "ask")
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "fix-response"), []byte("deferred"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix-then-review"), []byte("clean"), 0600); err != nil {
		t.Fatal(err)
	}
	if started := mutate(t, bin, repo, home, v, "pipeline", "start", nil); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	v = waitPipeline(t, bin, repo, home)
	gate, _ := v["gate_id"].(string)
	if v = decide(t, bin, repo, home, v, "repair-ask", "repair", nil); v["outcome"] != "ok" {
		t.Fatal(v)
	}
	done := waitPipeline(t, bin, repo, home)
	p := runOf(t, done)["pipeline"].(map[string]any)
	response := p["repairs"].([]any)[0].(map[string]any)["responses"].([]any)[0].(map[string]any)
	if response["response"] != "deferred" || response["authority"] != gate {
		t.Fatalf("deferral must cite the answered decision: %v", response)
	}
	if p["outcome"] != "accepted-risk" || p["resolutions"].([]any)[0].(map[string]any)["kind"] != "deferred" {
		t.Fatalf("a confirmed deferral is accepted risk, not a fix: %v", p)
	}
	screen := terminalOutput(t, bin, repo, home, "q\n")
	if !strings.Contains(screen, "Response deferred") || !strings.Contains(screen, "authority "+Short(gate)) {
		t.Fatalf("terminal must show the deferral and its authority:\n%s", screen)
	}
}

func TestOnePassRepairShowsResponses(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := repairFixture(t)
	if started := repairRequest(t, bin, repo, home, v, "repair", "repair", selectedID(t, v)); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	v = waitRepair(t, bin, repo, home)
	repair := runOf(t, v)["repair"].(map[string]any)
	responses, _ := repair["responses"].([]any)
	if repair["status"] != "fixed-not-independently-rereviewed" || len(responses) != 1 || responses[0].(map[string]any)["response"] != "fixed" {
		t.Fatalf("one-pass repair responses = %v", repair)
	}
	screen := terminalOutput(t, bin, repo, home, "q\n")
	if !strings.Contains(screen, "Response fixed") || !strings.Contains(screen, "Not independently checked") {
		t.Fatalf("terminal must show one-pass responses as unchecked:\n%s", screen)
	}
}

func TestFixerInputConfinesEditsToSelectedFindings(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := repairFixture(t)
	if started := repairRequest(t, bin, repo, home, v, "repair", "repair", selectedID(t, v)); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	waitRepair(t, bin, repo, home)
	var captured struct {
		Input struct {
			Respond string
		} `json:"input"`
	}
	if err := json.Unmarshal(mustRead(t, filepath.Join(filepath.Dir(home), "fix-input.json")), &captured); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(captured.Input.Respond, "Unselected findings are out of scope") {
		t.Fatalf("the fixer is not told to leave unselected findings alone: %q", captured.Input.Respond)
	}
}

func TestFixedResponseWithoutEditRefusesTheRepair(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := repairFixture(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "fake-fixer"), []byte("#!/usr/bin/python3\n"+respondFixed), 0700); err != nil {
		t.Fatal(err)
	}
	if started := repairRequest(t, bin, repo, home, v, "repair", "repair", selectedID(t, v)); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	repair := runOf(t, waitRepair(t, bin, repo, home))["repair"].(map[string]any)
	if repair["status"] != "fixer-failed" || repair["head"] != "" || !strings.Contains(repair["log"].(string), "without editing sample.txt") {
		t.Fatalf("a fixed response without an edit must refuse the repair: %v", repair)
	}
}

func TestRepairSurvivesAnUnknownFindingID(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := repairFixture(t)
	fixer := `#!/usr/bin/python3
import json
with open('sample.txt','w') as f: f.write('repaired\n')
answer={'responses':[{'finding':'ffffffff-mistyped','response':'fixed','reason':'repaired the line'}]}
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps(answer)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
`
	if err := os.WriteFile(filepath.Join(filepath.Dir(home), "fake-fixer"), []byte(fixer), 0700); err != nil {
		t.Fatal(err)
	}
	if started := repairRequest(t, bin, repo, home, v, "repair", "repair", selectedID(t, v)); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	repair := runOf(t, waitRepair(t, bin, repo, home))["repair"].(map[string]any)
	if repair["status"] != "fixed-not-independently-rereviewed" || repair["head"] == "" || repair["responses"] != nil || !strings.Contains(repair["log"].(string), `"ffffffff-mistyped"`) {
		t.Fatalf("an unknown finding id must not discard the repair: %v", repair)
	}
}

func TestOverlappingFindingDoesNotRejectConfirmedResolution(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("broken\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-am", "finding")
	priorHead := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("fixed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-am", "fix")
	submitted, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	prior := Finding{ID: "prior", Priority: "P1", File: "sample.txt", Start: 1, End: 1, Head: priorHead}
	x := &Execution{Source: submitted, Rules: InputIdentity{Candidate: submitted.Head}, ReviewBase: base, PriorFindings: []PriorFinding{{Finding: prior}}}
	for _, test := range []struct {
		name, id, priority, want string
		repeats                  []string
	}{
		{name: "weaker overlap", id: "new-p2", priority: "P2", want: "confirmed"},
		{name: "stronger overlap", id: "new-p0", priority: "P0", want: "confirmed"},
		{name: "named repeat", id: "new-p3", priority: "P3", want: "rejected", repeats: []string{prior.ID}},
		{name: "same finding", id: prior.ID, priority: "P3", want: "rejected"},
	} {
		t.Run(test.name, func(t *testing.T) {
			v := &Verdict{Findings: []Finding{{ID: test.id, Repeats: test.repeats, Priority: test.priority, File: "sample.txt", Start: 1, End: 1}}, Resolutions: []ResolutionCheck{{Finding: prior.ID, Check: "confirmed", Kind: "fixed", Reason: "fixed the behavior", File: "sample.txt", Start: 1, End: 1}}}
			fields := map[string]json.RawMessage{"resolutions": json.RawMessage(`[{"finding":"prior","check":"confirmed","kind":"fixed","reason":"fixed the behavior","file":"sample.txt","start":1,"end":1}]`)}
			if err := validateResolutions(fields, v, x); err != nil || len(v.Resolutions) != 1 || v.Resolutions[0].Check != test.want {
				t.Fatalf("overlap resolution = %v %+v, want %s", err, v.Resolutions, test.want)
			}
		})
	}
}

func TestFixedResolutionEvidenceIncludesRestoreDeletionAndDeletedFile(t *testing.T) {
	for _, test := range []struct {
		name, base, prior, candidate string
		priorStart                   int
		remove                       bool
	}{
		{name: "restore original", base: "original\n", prior: "broken\n", candidate: "original\n"},
		{name: "delete line", base: "keep\nremove\nend\n", prior: "keep\nremove\nend\n", candidate: "keep\nend\n", priorStart: 2},
		{name: "delete final line", base: "keep\nend\nremove\n", prior: "keep\nend\nremove\n", candidate: "keep\nend\n", priorStart: 3},
		{name: "delete file", prior: "broken\n", remove: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, repo, _ := fixture(t)
			initial := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			if test.base != "" {
				if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte(test.base), 0600); err != nil {
					t.Fatal(err)
				}
				git(t, repo, "add", "sample.txt")
				git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
			}
			base := initial
			if test.base != "" {
				base = strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			}
			if test.prior != "" && test.prior != test.base {
				if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte(test.prior), 0600); err != nil {
					t.Fatal(err)
				}
				git(t, repo, "add", "sample.txt")
				git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "finding")
			}
			priorHead := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			if test.remove {
				git(t, repo, "rm", "sample.txt")
				git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "delete file")
			} else if test.candidate != test.prior {
				if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte(test.candidate), 0600); err != nil {
					t.Fatal(err)
				}
				git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-am", "fix")
			}
			submitted, err := repository.Resolve(repo)
			if err != nil {
				t.Fatal(err)
			}
			priorStart := test.priorStart
			if priorStart == 0 {
				priorStart = 1
			}
			prior := Finding{ID: "prior", Priority: "P1", File: "sample.txt", Start: priorStart, End: priorStart, Head: priorHead}
			x := &Execution{Source: submitted, Rules: InputIdentity{Candidate: submitted.Head}, ReviewBase: base}
			if !resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "sample.txt", Start: priorStart, End: priorStart}) {
				t.Fatal("a fix that restores or removes the prior code was rejected")
			}
		})
	}
}

func TestDeletedFileEvidenceFallsBackToReviewBaseWhenFindingHeadIsUnavailable(t *testing.T) {
	_, repo, _ := fixture(t)
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("broken behavior\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "rm", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "delete file")
	submitted, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	prior := Finding{ID: "prior", Priority: "P1", File: "sample.txt", Start: 1, End: 1, Head: "unavailable-head"}
	x := &Execution{Source: submitted, Rules: InputIdentity{Candidate: submitted.Head}, ReviewBase: base}
	if !resolutionEvidenceExists(x, prior, ResolutionCheck{Finding: prior.ID, Kind: "fixed", File: "sample.txt", Start: 1, End: 1}) {
		t.Fatal("deleted-file evidence did not fall back to the review base")
	}
}

func TestInvalidResolutionItemsDoNotDiscardOtherAnswers(t *testing.T) {
	prior := Finding{ID: "prior", Priority: "P1", File: "sample.txt", Start: 1, End: 1}
	x := &Execution{PriorFindings: []PriorFinding{{Finding: prior}}, Responses: []ResolutionResponse{{Finding: prior.ID, Response: "fixed"}}}
	fields := map[string]json.RawMessage{"resolutions": json.RawMessage(`[{"finding":"prior","check":"rejected","reason":"still open"},{"finding":"unknown","check":"confirmed","kind":"fixed","reason":"x","file":"sample.txt","start":1,"end":1}]`)}
	v := &Verdict{}
	if err := validateResolutions(fields, v, x); err != nil || len(v.Resolutions) != 1 || v.Resolutions[0].Check != "rejected" || len(v.Diagnostics) != 1 {
		t.Fatalf("bad item discarded a valid answer: err=%v resolutions=%+v diagnostics=%v", err, v.Resolutions, v.Diagnostics)
	}
	for _, raw := range []string{
		`[{"finding":"prior","check":"confirmed","reason":"missing kind","file":"sample.txt","start":1,"end":1}]`,
		`[{"finding":"prior","check":"confirmed","kind":"not-a-problem","reason":"mismatch","file":"sample.txt","start":1,"end":1}]`,
		`[{"finding":"prior","check":"rejected","reason":"  "}]`,
		`[{"finding":"prior","check":"rejected","reason":"first"},{"finding":"prior","check":"confirmed","kind":"fixed","reason":"second","file":"sample.txt","start":1,"end":1}]`,
		`[{"finding":"prior","check":"rejected","reason":"first"},{"finding":"prior","check":"confirmed","reason":"missing kind","file":"sample.txt","start":1,"end":1}]`,
	} {
		v = &Verdict{}
		if err := validateResolutions(map[string]json.RawMessage{"resolutions": json.RawMessage(raw)}, v, x); err != nil || len(v.Resolutions) != 0 || len(v.Diagnostics) == 0 {
			t.Fatalf("invalid answer was not isolated: raw=%s err=%v resolutions=%+v diagnostics=%v", raw, err, v.Resolutions, v.Diagnostics)
		}
	}
}

func TestVerdictKeepsValidResolutionBesideMalformedItem(t *testing.T) {
	prior := Finding{ID: "prior", Priority: "P1", File: "sample.txt", Start: 1, End: 1}
	x := &Execution{Rules: InputIdentity{Candidate: "candidate"}, Paths: []string{"sample.txt"}, PriorFindings: []PriorFinding{{Finding: prior}}, Config: ReviewerConfig{Model: "fixture/model"}}
	answer := agentAnswer{Provider: "fixture", Model: "model", Text: `{"head":"candidate","verdict":"clean","coverage":["sample.txt"],"findings":[],"resolutions":[{"finding":"unknown","check":"rejected","reason":"still open","extra":true},{"finding":"prior","check":"rejected","reason":"still open"}]}`}
	result, err := verdictFrom(answer, x)
	if err != nil || result == nil || len(result.Resolutions) != 1 || result.Resolutions[0].Check != "rejected" || len(result.Diagnostics) != 1 {
		t.Fatalf("malformed resolution invalidated the verdict: result=%+v err=%v", result, err)
	}
}

func TestLegacyEmptyResolutionKindStillMeansFixed(t *testing.T) {
	finding := Finding{ID: "old", Priority: "P1", Action: "Fix it"}
	run := &Run{Findings: []Finding{finding}, Resolutions: []Resolution{{Finding: finding.ID}}}
	if actionable, _ := Outstanding(run); len(actionable) != 0 || ResolvedKinds(run)[finding.ID] != "fixed" {
		t.Fatalf("legacy resolution reopened: outstanding=%v kinds=%v", actionable, ResolvedKinds(run))
	}
}

const respondFixed = `
import json as _json, sys as _sys
try:
    b
except NameError:
    b=_json.load(_sys.stdin)
print(_json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':_json.dumps({'responses':[{'finding':f['id'],'response':'fixed','reason':'edited the selected lines'} for f in b['Selected']]})}]}}))
print(_json.dumps({'type':'agent_settled','aborted':False}))
`
