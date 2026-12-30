package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

const overflowingPiEvents = `for i in range(500):
 print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'toolUse','usage':{'input':1},'errorMessage':'x'*12000}}))
`

func overflowedReview(t *testing.T, mode string) map[string]any {
	t.Helper()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "sample.txt", "review me\n")
	commitReviewFixture(t, repo, "small change")
	return hostReviewWithContext(t, bin, repo, home, target, overflowingPiEvents+mode, "200K")["host_result"].(map[string]any)
}

func TestReviewAcceptsTerminalVerdictAfterCaptureOverflow(t *testing.T) {
	t.Parallel()
	result := overflowedReview(t, cleanFakeReview)
	if result["status"] != "clean-review" || result["verdict"] != "clean" {
		t.Fatalf("complete terminal verdict after more than 4 MiB of events must be accepted: %v", result)
	}
	if usage := result["usage"].(map[string]any); usage["incomplete"] != true {
		t.Fatalf("usage from overflowed output must be marked incomplete: result=%v", result)
	}
}

func TestReviewFromRejectsInvalidVerdictAfterCaptureOverflow(t *testing.T) {
	candidate := strings.Repeat("a", 40)
	answer := func(text string) string {
		message, _ := json.Marshal(map[string]any{"role": "assistant", "stopReason": "stop", "content": []any{map[string]string{"type": "text", "text": text}}})
		event, _ := json.Marshal(map[string]any{"type": "message_end", "message": json.RawMessage(message)})
		settled, _ := json.Marshal(map[string]any{"type": "agent_settled", "aborted": false})
		return string(event) + "\n" + string(settled) + "\n"
	}
	valid := `{"head":"` + candidate + `","verdict":"clean","coverage":["sample.txt"],"findings":[]}`
	for name, test := range map[string]struct {
		stdout string
		exit   int
	}{
		"missing":    {`{"type":"agent_settled","aborted":false}` + "\n", 0},
		"malformed":  {answer(`{"head":`), 0},
		"wrong-head": {answer(`{"head":"` + strings.Repeat("0", 40) + `","verdict":"clean","coverage":["sample.txt"],"findings":[]}`), 0},
		"oversized":  {answer(`{"head":"` + candidate + `","verdict":"clean","coverage":["sample.txt"],"findings":[],"note":"` + strings.Repeat("x", runner.StdoutLimit+1) + `"}`), 0},
		"failed":     {answer(valid), 1},
	} {
		t.Run(name, func(t *testing.T) {
			out := runner.NewBuffer(runner.StdoutLimit)
			_, _ = out.Write(bytes.Repeat([]byte("x"), runner.StdoutLimit))
			_, _ = out.Write([]byte("\n" + test.stdout))
			result := reviewFrom(&Execution{Config: ReviewerConfig{Backend: BackendPi}, Paths: []string{"sample.txt"}, Rules: InputIdentity{Candidate: candidate}}, test.exit, out, runner.NewBuffer(runner.StderrLimit), nil, nil)
			if result.Status != "inconclusive" || result.Answer.Reason != "output_limit" {
				t.Fatalf("invalid overflow result must stay inconclusive: status=%s reason=%s", result.Status, result.Answer.Reason)
			}
			if len(result.Answer.Diagnostic) == 0 || len(result.Answer.Diagnostic) > 4096 {
				t.Fatalf("diagnostic must be present and bounded: %d bytes", len(result.Answer.Diagnostic))
			}
		})
	}
}
