package engine

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

// A carried finding closes only if some answer is resolved, none reports it again, and none says open,
// except an open from a round that could not read its file when a round that read it answered.
// The inspect ledger, the PR text and the host result must all show that.
func TestCarriedAnswersTruthTable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	if err := os.WriteFile(dir+"/a.go", []byte("1\n2\n3\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "a.go")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-qm", "c")
	source, err := repository.Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	finding := Finding{ID: "carried", Priority: "P1", Action: "Fix it", Explanation: "Broken", File: "a.go", Start: 3, End: 3}
	prior := []PriorFinding{{Finding: finding, State: "open"}}
	const budget = "not covered by reviewer within budget"
	kind := "fixed"
	// Open and not-a-problem answers go through the reviewer's parser; "fixed" would need a diff as evidence.
	answered := func(v *Verdict, item string) {
		x := &Execution{PriorFindings: prior, Source: source, Rules: InputIdentity{Candidate: source.Head}, ReviewBase: source.Head}
		if err := validateResolutions(map[string]json.RawMessage{"resolutions": json.RawMessage("[" + item + "]")}, v, x); err != nil || len(v.Resolutions) != 1 {
			t.Fatal(err, v.Diagnostics)
		}
	}
	verdict := func(answer string, uncovered ...string) *Verdict {
		v := &Verdict{Verdict: "clean", Findings: []Finding{}}
		switch answer {
		case "open":
			answered(v, `{"finding":"carried","check":"open","reason":"still broken"}`)
		case "resolved":
			if kind == "not-a-problem" {
				answered(v, `{"finding":"carried","check":"resolved","kind":"not-a-problem","reason":"never wrong","file":"a.go","start":3,"end":3}`)
			} else {
				v.Resolutions = []ResolutionCheck{{Finding: finding.ID, Check: "confirmed", Kind: "fixed", Reason: "fixed", File: "a.go", Start: 3, End: 3}}
			}
		case "reported":
			v.Verdict, v.Findings = "findings", []Finding{finding}
		}
		for _, path := range uncovered {
			v.Uncovered = append(v.Uncovered, UncoveredPath{Path: path, Reason: budget})
		}
		return v
	}
	status := func(v *Verdict) string {
		switch {
		case len(v.Uncovered) > 0:
			return "partial-review"
		case len(v.Findings) > 0:
			return "outstanding-findings"
		}
		return "clean-review"
	}
	pipelineRun := func() *Run {
		return &Run{Status: "running", Findings: []Finding{finding}, Configs: []Snapshot{{Settings: Settings{Limit: 4}}},
			Pipeline: &Pipeline{Status: "running", Stages: []StageResult{{Name: "review", Status: "running"}}}}
	}
	step := func(r *Run, id string, result *Verdict) {
		r.Pipeline.Active = &Step{ID: id, Stage: "review", Kind: "review"}
		r.Review = &Execution{ID: id, PriorFindings: prior}
		if err := completeStep(r, stepOutcome{Step: id, reviewOutcome: reviewOutcome{Status: status(result), Result: result}}); err != nil {
			t.Fatal(err)
		}
	}
	host := func(earlier *Verdict, followed []string, result *Verdict) *HostResult {
		r := &Run{Status: "running", Submitted: source, Host: &Host{Name: "h", ID: "1"}, Findings: []Finding{finding},
			HostHistory: []PriorFinding{{Finding: finding, State: "open"}}, Configs: []Snapshot{{Settings: Settings{Limit: 1}}}, ReviewUsed: 1,
			Review: &Execution{ID: "host", PriorFindings: prior}}
		if earlier != nil {
			r.FollowupAnswers, r.FollowupPaths, r.FollowupFindings = answersOf(earlier), followed, earlier.Findings
		}
		finishReview(r, reviewOutcome{Status: status(result), Result: result, Snapshot: "unchanged"})
		return hostResult(r, true)
	}
	answers := []string{"open", "resolved", "silent", "reported"}
	cells, wrong := 0, map[string]int{}
	for _, kind = range []string{"fixed", "not-a-problem"} {
		for _, first := range answers {
			for _, second := range answers {
				for _, follow := range answers {
					for _, firstRead := range []bool{true, false} {
						for _, followRead := range []bool{true, false} {
							cells++
							followed, unread := []string{"b.go"}, []string(nil)
							if !firstRead {
								followed = []string{"a.go"}
							}
							if !followRead {
								unread = []string{"a.go"}
							}
							read := firstRead && (first == "open" || first == "resolved" || second == "open" || second == "resolved") || followRead && (follow == "open" || follow == "resolved")
							open, resolved := false, false
							for _, a := range []struct {
								answer string
								read   bool
							}{{first, firstRead}, {second, firstRead}, {follow, followRead}} {
								open = open || a.answer == "reported" || a.answer == "open" && (a.read || !read)
								resolved = resolved || a.answer == "resolved"
							}
							// A review that left a file unread is not recorded, so nothing closes.
							want := resolved && !open && followRead
							passes := func() *Verdict {
								outcome := func(answer string) reviewOutcome {
									v := verdict(answer, followed...)
									return reviewOutcome{Status: status(v), Result: v}
								}
								merged := mergeReviewPassResults([]reviewOutcome{outcome(first), outcome(second)}, []string{"a.go", "b.go"}, prior).Result
								merged.Uncovered = verdict("silent", followed...).Uncovered
								return merged
							}
							shard := func() *Verdict {
								done := settleShardReview([]reviewOutcome{{Status: "partial-review", Result: passes()}}, prior)
								return mergeFollowupResult(done.Result, verdict(follow, unread...), followed, prior)
							}
							check := func(path string, output string, closed bool) {
								if closed != want {
									wrong[path+" "+output]++
									wrong["cell "+kind+path+" "+first+second+follow+map[bool]string{true: "r"}[firstRead]+map[bool]string{true: "R"}[followRead]] = 1
								}
							}
							record := func(path string, r *Run) {
								actionable, informational := Outstanding(r)
								check(path, "inspect", !slices.ContainsFunc(append(actionable, informational...), func(f Finding) bool { return f.ID == finding.ID }))
								check(path, "ledger", ResolvedKinds(r)[finding.ID] != "")
								// The next review's admission files this one among the earlier reviews.
								r.Pipeline.addReview(r.Review)
								body := pullRequestBody(r.Pipeline, "head", r.Findings)
								_, resolvedPart, _ := strings.Cut(body, "## Resolved findings")
								check(path, "pr-text", strings.Contains(resolvedPart, finding.ID))
							}
							hostCheck := func(path string, result *HostResult) {
								listed := slices.ContainsFunc(result.Findings, func(f Finding) bool { return f.ID == finding.ID })
								dismissed := slices.ContainsFunc(result.Dismissed, func(f Finding) bool { return f.ID == finding.ID })
								check(path, "host", !listed || dismissed)
							}
							// Shard path: one merged result is recorded once.
							r := pipelineRun()
							step(r, "one", shard())
							record("shard", r)
							hostCheck("shard", host(nil, nil, shard()))
							// Pipeline and host paths: the follow-up is a second review round.
							r = pipelineRun()
							step(r, "one", passes())
							r.ReviewUsed = 4
							step(r, "two", verdict(follow, unread...))
							record("pipeline", r)
							hostCheck("host", host(passes(), followed, verdict(follow, unread...)))
						}
					}
				}
			}
		}
	}
	bad := 0
	totals := []string{}
	for key, n := range wrong {
		if strings.HasPrefix(key, "cell ") {
			bad++
		} else {
			totals = append(totals, key+"="+strconv.Itoa(n))
		}
	}
	slices.Sort(totals)
	if bad > 0 {
		t.Errorf("%d cells, %d wrong path cells; wrong outputs: %v", cells, bad, totals)
	}
}
func TestAnIgnoredOpenItemOutweighsAnotherPass(t *testing.T) {
	prior := []PriorFinding{{Finding: Finding{ID: "carried", File: "a.go", Start: 3, End: 3}}}
	passes := []reviewOutcome{
		{Status: "clean-review", Result: &Verdict{Answers: []ResolutionCheck{{Finding: "carried", Check: "rejected"}}}},
		{Status: "clean-review", Result: &Verdict{Resolutions: []ResolutionCheck{{Finding: "carried", Check: "confirmed", Kind: "fixed"}}}},
	}
	if got := mergeReviewPassResults(passes, nil, prior).Result.Resolutions; got[0].Check != "rejected" {
		t.Fatalf("an open answer was lost: %+v", got)
	}
}
