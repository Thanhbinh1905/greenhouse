package engine

import (
	"strings"
	"testing"
)

// A carried finding closes only if some answer is resolved and none is open or reports it again.
func TestCarriedAnswersTruthTable(t *testing.T) {
	finding := Finding{ID: "carried", Priority: "P1", File: "a.go", Start: 3, End: 3}
	prior := []PriorFinding{{Finding: finding, State: "open"}}
	verdict := func(answer string) *Verdict {
		v := &Verdict{Verdict: "clean", Coverage: []string{"a.go"}, Findings: []Finding{}}
		switch answer {
		case "open":
			v.Resolutions = []ResolutionCheck{{Finding: finding.ID, Check: "rejected", Reason: "still broken"}}
		case "resolved":
			v.Resolutions = []ResolutionCheck{{Finding: finding.ID, Check: "confirmed", Kind: "fixed", Reason: "fixed", File: "a.go", Start: 3, End: 3}}
		case "reported":
			v.Verdict, v.Findings = "findings", []Finding{finding}
		}
		return v
	}
	outcome := func(answer string) reviewOutcome {
		return reviewOutcome{Status: "clean-review", Result: verdict(answer)}
	}
	paths := map[string]func(first, second, follow string) *Verdict{
		"shard": func(first, second, follow string) *Verdict {
			shard := mergeReviewPassResults([]reviewOutcome{outcome(first), outcome(second)}, []string{"a.go"}, prior)
			done := settleShardReview([]reviewOutcome{shard}, prior)
			return mergeFollowupResult(done.Result, verdict(follow), []string{"b.go"}, prior)
		},
		// Pipeline and host reviews merge budget follow-up rounds the same way.
		"pipeline and host": func(first, second, follow string) *Verdict {
			earlier := mergeReviewPassResults([]reviewOutcome{outcome(first), outcome(second)}, []string{"a.go"}, prior).Result
			round := verdict(follow)
			carryRoundAnswers(answersOf(earlier), round, []string{"b.go"}, prior)
			round.Findings = append(earlier.Findings, round.Findings...)
			rejectReportedResolutions(round, prior)
			return round
		},
	}
	answers := []string{"open", "resolved", "silent"}
	for name, merge := range paths {
		for _, first := range answers {
			for _, second := range answers {
				for _, follow := range append(answers, "reported") {
					cell := strings.Join([]string{first, second, follow}, " / ")
					closed := false
					for _, check := range merge(first, second, follow).Resolutions {
						closed = closed || check.Check == "confirmed"
					}
					want := strings.Contains(cell, "resolved") && !strings.Contains(cell, "open") && follow != "reported"
					if closed != want {
						t.Errorf("%s: %s closed=%t, want %t", name, cell, closed, want)
					}
				}
			}
		}
	}
}

func TestAnIgnoredOpenItemOutweighsAnotherPass(t *testing.T) {
	prior := []PriorFinding{{Finding: Finding{ID: "carried", File: "a.go", Start: 3, End: 3}}}
	passes := []reviewOutcome{
		{Status: "clean-review", Result: &Verdict{StatedOpen: []string{"carried"}}},
		{Status: "clean-review", Result: &Verdict{Resolutions: []ResolutionCheck{{Finding: "carried", Check: "confirmed", Kind: "fixed"}}}},
	}
	if got := mergeReviewPassResults(passes, nil, prior).Result.Resolutions; got[0].Check != "rejected" {
		t.Fatalf("an open answer was lost: %+v", got)
	}
}
