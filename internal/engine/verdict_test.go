package engine

import (
	"encoding/json"
	"strings"
	"testing"
)

func verdictEvents(t *testing.T, text string) []byte {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"type": "message_end", "message": map[string]any{"role": "assistant", "provider": "fixture", "model": "model", "stopReason": "stop", "content": []any{map[string]any{"type": "text", "text": text}}}})
	return append(b, []byte("\n{\"type\":\"agent_settled\",\"aborted\":false}\n")...)
}
func TestVerdictRejectsDuplicateAndCaseFoldedFields(t *testing.T) {
	t.Parallel()
	x := &Execution{Rules: InputIdentity{Candidate: "head"}, Paths: []string{"f"}}
	for _, text := range []string{
		`{"head":"head","verdict":"findings","verdict":"clean","coverage":["f"],"findings":[]}`,
		`{"Head":"head","verdict":"clean","coverage":["f"],"findings":[]}`,
	} {
		if _, err := parseReview(verdictEvents(t, text), x); err == nil {
			t.Fatalf("accepted ambiguous verdict: %s", text)
		}
	}
}
func TestVerdictAcceptsCapturedLargeReviewWithTruncatedHead(t *testing.T) {
	t.Parallel()
	const answer = `{"head":"4d9a9ef2b6343d0d6169c5ae485cb82339ac3da","verdict":"clean","coverage":["README.md","cmd/stackwatch/main.go","cmd/stackwatch/main_test.go","db/migrations/00009_source_states.sql","db/migrations/00010_kev_entries.sql","db/migrations/00011_event_emissions.sql","db/query/ingest.sql","db/sqlc/ingest.sql.go","db/sqlc/models.go","go.mod","internal/config/config.go","internal/config/config_test.go","internal/cveorg/client.go","internal/cveorg/client_test.go","internal/ghreleases/client.go","internal/ghreleases/client_test.go","internal/ingest/decision.go","internal/ingest/decision_test.go","internal/ingest/extract.go","internal/ingest/extract_test.go","internal/ingest/fetch_test.go","internal/ingest/html.go","internal/ingest/html_test.go","internal/ingest/http.go","internal/ingest/ingest.go","internal/ingest/service.go","internal/ingest/service_test.go","internal/ingest/sources.go","internal/ingest/sources_test.go","internal/ingest/store.go","internal/ingest/validation.go","internal/ingest/validation_test.go","internal/ingest/version.go","internal/ingest/version_test.go","internal/kev/client.go","internal/kev/client_test.go","internal/nvd/client.go","internal/nvd/client_test.go","internal/osv/client.go","internal/osv/client_test.go","internal/pypi/client.go","internal/pypi/client_test.go"],"findings":[]}`
	var verdict Verdict
	if err := json.Unmarshal([]byte(answer), &verdict); err != nil {
		t.Fatal(err)
	}
	x := &Execution{
		Rules:  InputIdentity{Candidate: "4d9a9ef2b6343d0d6169c5ae485cb82339ac3da8"},
		Paths:  verdict.Coverage,
		Config: ReviewerConfig{Backend: BackendPi, Model: "fixture/model"},
	}
	result, err := parseReview(verdictEvents(t, answer), x)
	if err != nil || result.Head != x.Rules.Candidate || result.Verdict != "clean" {
		t.Fatalf("captured prefix head was not bound to the candidate: result=%+v err=%v", result, err)
	}
	x.Rules.Candidate = "5d9a9ef2b6343d0d6169c5ae485cb82339ac3da8"
	if _, err := parseReview(verdictEvents(t, answer), x); err == nil || err.Error() != "invalid verdict identity or coverage" {
		t.Fatalf("different candidate head error = %v, want identity rejection", err)
	}
}

func TestCapturedPolicyFindingWithUnqualifiedRuleIsQualified(t *testing.T) {
	t.Parallel()
	const head = "a8f9368e027d87ebdbd6deba31edb05e7c30ceaa"
	const answer = `{"head":"a8f9368e027d87ebdbd6deba31edb05e7c30ceaa","verdict":"findings","coverage":["internal/sheetsync/webhook.go"],"findings":[{"id":"ignored, computed by controller","priority":"P2","origin":"policy","file":"internal/sheetsync/webhook.go","start":44,"end":45,"explanation":"This changed comment merely restates the immediately following function behavior: the handler runs intake when the argument is non-nil. It does not document a non-obvious invariant or external quirk.","action":"Remove the redundant comment, or replace it with documentation of a non-obvious contract if one is required.","rule":"necessary-comments","head":"a8f9368e027d87ebdbd6deba31edb05e7c30ceaa"}]}`
	rules, err := json.Marshal(AgentInput{Criteria: []InputCriterion{{Pack: "no-comments", Rule: "necessary-comments"}}})
	if err != nil {
		t.Fatal(err)
	}
	x := &Execution{
		Rules:  InputIdentity{Candidate: head, Content: rules},
		Paths:  []string{"internal/sheetsync/webhook.go"},
		Diff:   "diff --git a/internal/sheetsync/webhook.go b/internal/sheetsync/webhook.go\n--- a/internal/sheetsync/webhook.go\n+++ b/internal/sheetsync/webhook.go\n@@ -1,0 +44,2 @@\n+// NewOnEditHandler runs intake after each recorded edit when intake is not nil.\n+if intake != nil {\n",
		Config: ReviewerConfig{Backend: BackendPi, Model: "fixture/model"},
	}
	result, err := parseReview(verdictEvents(t, answer), x)
	if err != nil || result.Verdict != "findings" || len(result.Findings) != 1 || result.Findings[0].Rule != "no-comments/necessary-comments" {
		t.Fatalf("captured bare rule was not qualified: result=%+v err=%v", result, err)
	}

	ambiguousRules, err := json.Marshal(AgentInput{Criteria: []InputCriterion{
		{Pack: "no-comments", Rule: "necessary-comments"},
		{Pack: "other-pack", Rule: "necessary-comments"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	x.Rules.Content = ambiguousRules
	result, err = parseReview(verdictEvents(t, answer), x)
	if err != nil || result.Verdict != "clean" || len(result.Findings) != 0 || len(result.RejectedFindings) != 1 || result.RejectedFindings[0].Reason != "invalid non-blocking finding" {
		t.Fatalf("ambiguous non-blocking rule was not rejected with a reason: result=%+v err=%v", result, err)
	}

	blocking := strings.Replace(answer, `"priority":"P2"`, `"priority":"P1"`, 1)
	if _, err := parseReview(verdictEvents(t, blocking), x); err == nil || err.Error() != "invalid finding" {
		t.Fatalf("invalid blocking finding error = %v, want strict rejection", err)
	}
}

func TestVerdictAcceptsPiSystemMessageWithStringContent(t *testing.T) {
	t.Parallel()
	x := &Execution{Rules: InputIdentity{Candidate: "head"}, Paths: []string{"f"}}
	system := "{\"type\":\"message_start\",\"message\":{\"role\":\"system\",\"content\":\"\"}}\n{\"type\":\"message_end\",\"message\":{\"role\":\"system\",\"content\":\"\"}}\n"
	events := append([]byte(system), verdictEvents(t, `{"head":"head","verdict":"clean","coverage":["f"],"findings":[]}`)...)
	if v, err := parseReview(events, x); err != nil || v.Verdict != "clean" {
		t.Fatalf("Pi 1.5.0 system message must not invalidate the review: %v %v", v, err)
	}
}
