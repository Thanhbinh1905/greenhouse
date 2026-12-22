package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

const answerFromFake = `
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
sys.exit(0)`

func TestReviewKeepsACompleteAnswer(t *testing.T) {
	t.Parallel()
	const finding = `{'id':'x','priority':'P2','origin':'correctness','file':'%s','start':1,'end':1,'explanation':'Defect in %s','action':'Fix it','rule':'','head':head}`
	on := func(path string) string { return strings.ReplaceAll(finding, "%s", path) }
	for _, tc := range []struct {
		name, head, findings, status string
		kept                         int
	}{
		{"one wrong character", `h[:24]+('0' if h[24]!='0' else '1')+h[25:]`, "", "clean-review", 0},
		{"lost characters", `h[:36]+h[39:]`, on("sample.txt"), "outstanding-findings", 1},
		{"deleted file", `h`, on("sample.txt") + "," + on("gone.txt"), "outstanding-findings", 2},
		{"emptied file", `h`, on("sample.txt") + "," + on("empty.txt"), "outstanding-findings", 2},
		{"another commit", `'TARGET'`, "", "inconclusive", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home := fixture(t)
			writeFixtureFile(t, repo, "gone.txt", "old line\n")
			writeFixtureFile(t, repo, "empty.txt", "old text\n")
			target := commitReviewFixture(t, repo, "base")
			writeFixtureFile(t, repo, "sample.txt", "review me\n")
			writeFixtureFile(t, repo, "empty.txt", "")
			if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
				t.Fatal(err)
			}
			commitReviewFixture(t, repo, "candidate")
			verdict := "clean"
			if tc.kept > 0 {
				verdict = "findings"
			}
			mode := "h=b['Head']\nhead=" + strings.ReplaceAll(tc.head, "TARGET", target) + "\nv={'head':head,'verdict':'" + verdict + "','coverage':b['Paths'],'findings':[" + tc.findings + "]}" + answerFromFake
			result := hostReviewWithContext(t, bin, repo, home, target, mode, "200K")["host_result"].(map[string]any)
			if findings, _ := result["findings"].([]any); result["status"] != tc.status || len(findings) != tc.kept {
				t.Fatalf("status=%v reason=%v diagnostic=%v findings=%v; want %s with %d findings", result["status"], result["reason"], result["diagnostic"], findings, tc.status, tc.kept)
			}
		})
	}
}

func TestRestartAcceptsOnlyTheAnswerForItsCandidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, candidate, head, input string
		adopted                      bool
		status                       string
	}{
		{"mistyped in run 78c8a988", "810806d8035dcc1329c041e9c02424238bbab2f1", "810806d8035dcc1329c041e9e02424238bbab2f1", "input", true, "clean-review"},
		{"mistyped in run 5187f0f4", "96118938f2a98f51b1122d6f70ba1849f712764f", "96118938f2a98f51b1122d6f70ba1849f712f", "input", true, "clean-review"},
		{"names another candidate", "96118938f2a98f51b1122d6f70ba1849f712764f", "810806d8035dcc1329c041e9c02424238bbab2f1", "input", true, "inconclusive"},
		{"came from another input", "96118938f2a98f51b1122d6f70ba1849f712764f", "96118938f2a98f51b1122d6f70ba1849f712764f", "other-input", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &Run{
				Status:    "recovery-required",
				Candidate: tc.candidate,
				Configs:   []Snapshot{{Settings: Settings{ExecutorTimeout: "7m"}}},
				Review:    &Execution{ID: "review", InputDigest: "input", Paths: []string{"f"}, Rules: InputIdentity{Candidate: tc.candidate}, Config: ReviewerConfig{Backend: BackendPi}},
				Pipeline:  &Pipeline{Stages: []StageResult{{Name: "review"}}},
				Recovery:  &Recovery{Kind: "review", Stage: "review", Execution: "review"},
			}
			adopted := adoptRecorded(r, []runner.ObservedExecutor{{
				ExecutorEvidence: runner.ExecutorEvidence{ID: "review.0", State: "exited"},
				Record:           runner.ExecutorRecord{InputDigest: tc.input, Reaped: true},
				Stdout:           verdictEvents(t, `{"head":"`+tc.head+`","verdict":"clean","coverage":["f"],"findings":[]}`),
			}})
			if adopted != tc.adopted || r.Review.Status != tc.status {
				t.Fatalf("adopted=%t status=%q diagnostic=%q; want %t %q", adopted, r.Review.Status, r.Review.Diagnostic, tc.adopted, tc.status)
			}
			if result := r.Review.Result; result != nil && result.Head != tc.candidate {
				t.Fatalf("verdict bound to %s, want %s", result.Head, tc.candidate)
			}
		})
	}
}
