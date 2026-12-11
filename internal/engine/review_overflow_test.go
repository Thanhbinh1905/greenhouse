package engine

import (
	"strings"
	"testing"
)

const overflowingPiEvents = `for i in range(5000):
 print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'toolUse','usage':{'input':1},'errorMessage':'x'*1024}}))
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
		t.Fatalf("usage from overflowed output must be marked incomplete: %v", usage)
	}
}

func TestReviewOverflowWithoutValidVerdictStaysInconclusive(t *testing.T) {
	t.Parallel()
	answer := func(text string) string {
		return `print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':` + text + `}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
`
	}
	for name, mode := range map[string]string{
		"missing":    "print(json.dumps({'type':'agent_settled','aborted':False}))\nsys.exit(0)",
		"malformed":  answer(`'{"head":'`) + "sys.exit(0)",
		"wrong-head": answer(`json.dumps({'head':'0'*40,'verdict':'clean','coverage':b['Paths'],'findings':[]})`) + "sys.exit(0)",
		"oversized":  answer(`json.dumps({'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[],'note':'x'*(3*1024*1024)})`) + "sys.exit(0)",
		"failed":     answer(`json.dumps({'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[]})`) + "sys.exit(1)",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result := overflowedReview(t, mode)
			diagnostic, _ := result["diagnostic"].(string)
			if result["status"] != "inconclusive" || result["reason"] != "output_limit" {
				t.Fatalf("overflow without a valid verdict must stay inconclusive: status=%v reason=%v", result["status"], result["reason"])
			}
			if diagnostic == "" || len(diagnostic) > 4096 {
				t.Fatalf("diagnostic must be present and bounded: %d bytes", len(diagnostic))
			}
		})
	}
}
