package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func declareContextWindow(t *testing.T, home, window string) {
	t.Helper()
	path := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	declared := strings.Replace(string(script), "fixture model 128K", "fixture model "+window, 1)
	if declared == string(script) {
		t.Fatal("fake pi catalog does not declare the fixture model")
	}
	if err := os.WriteFile(path, []byte(declared), 0700); err != nil {
		t.Fatal(err)
	}
}

func hostReviewWithContext(t *testing.T, bin, repo, home, target, mode, window string) map[string]any {
	t.Helper()
	installFake(t, home, mode)
	declareContextWindow(t, home, window)
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-context")
	v = hostCall(t, bin, repo, home, v, "review", "review-context", map[string]any{"grant": "round-context"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	return hostSettle(t, bin, repo, home)
}

func proseOf(size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "Line %d of the long design note explains one more detail.\n", i)
	}
	return b.String()
}

func TestReviewPromptThatFitsTheContextWindow(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "notes.txt", proseOf(20*1024))
	writeFixtureFile(t, repo, "sample.txt", "review me\n")
	commitReviewFixture(t, repo, "add notes")

	result := hostReviewWithContext(t, bin, repo, home, target, cleanFakeReview, "40K")["host_result"].(map[string]any)
	if usage := result["usage"].(map[string]any); usage["model_calls"] != float64(1) {
		t.Fatalf("a fitting review must use exactly one model call: %v", usage)
	}
	if result["parts"] != nil {
		t.Fatalf("a fitting review must stay on the single-pass path: %v", result["parts"])
	}
	if result["status"] != "clean-review" || result["verdict"] != "clean" || result["uncovered"] != nil {
		t.Fatalf("a prompt within the context window must be reviewed in full: %v", result)
	}
	c := readCapturedReview(t, home)
	if strings.Join(c.Input.Paths, ",") != "notes.txt,sample.txt" {
		t.Fatalf("every path must be reviewed: %v", c.Input.Paths)
	}
}

func TestReviewPromptOverTheContextWindowIsPackedIntoParts(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "notes.txt", proseOf(90*1024))
	writeFixtureFile(t, repo, "sample.txt", "review me\n")
	commitReviewFixture(t, repo, "add long notes")

	v := hostReviewWithContext(t, bin, repo, home, target, cleanFakeReview, "40K")
	result := v["host_result"].(map[string]any)
	if result["status"] != "clean-review" || result["verdict"] != "clean" || result["uncovered"] != nil {
		t.Fatalf("every packed part must fit and be reviewed: host=%v result=%v log=%v", result, runOf(t, v)["review"].(map[string]any)["result"], runOf(t, v)["review"].(map[string]any)["log"])
	}
	parts, ok := result["parts"].([]any)
	if !ok || len(parts) < 2 || len(parts) > maxReviewParts {
		t.Fatalf("long notes.txt must be covered in several parts: %v", result["parts"])
	}
	nextLine := 1
	for _, rawPart := range parts {
		part := rawPart.(map[string]any)
		changedHunks := part["changed_hunks"].(map[string]any)
		for _, rawRange := range changedHunks["notes.txt"].([]any) {
			lineRange := rawRange.([]any)
			if int(lineRange[0].(float64)) != nextLine {
				t.Fatalf("notes.txt coverage has a gap or overlap at line %d: %v", nextLine, parts)
			}
			nextLine = int(lineRange[1].(float64)) + 1
		}
	}
	if nextLine != strings.Count(proseOf(90*1024), "\n")+1 {
		t.Fatalf("notes.txt coverage ends at line %d", nextLine-1)
	}
	coverage := runOf(t, v)["review"].(map[string]any)["result"].(map[string]any)["coverage"].([]any)
	if len(coverage) != 2 || coverage[0] != "notes.txt" || coverage[1] != "sample.txt" {
		t.Fatalf("review coverage = %v", coverage)
	}
}

func TestReviewPromptThatCannotFitIsRefused(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "sample.txt", "review me\n")
	commitReviewFixture(t, repo, "small change")
	installFake(t, home, cleanFakeReview)
	declareContextWindow(t, home, "2K")
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-context")
	v = hostCall(t, bin, repo, home, v, "review", "review-context", map[string]any{"grant": "round-context"})
	if v["outcome"] != "refused" || v["error_code"] != "prompt_exceeds_context" || v["retryable"] != false {
		t.Fatalf("a prompt that cannot fit even without files must be refused with a typed code: %v", v)
	}
	if !strings.Contains(fmt.Sprint(v["error"]), "tokens > 1000") {
		t.Fatalf("refusal must name the measured and allowed sizes: %v", v["error"])
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(home), "invocations")); !os.IsNotExist(err) {
		t.Fatalf("the model was called for a prompt that cannot fit: %v", err)
	}
}

const contextOverflowFake = `print(json.dumps({'type':'compaction_start','reason':'overflow'}))
sys.exit(255)`

func TestReviewBackendContextOverflowIsTyped(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "sample.txt", "review me\n")
	commitReviewFixture(t, repo, "small change")

	result := hostReviewWithContext(t, bin, repo, home, target, contextOverflowFake, "200K")["host_result"].(map[string]any)
	if result["status"] != "inconclusive" || result["reason"] != "context_overflow" {
		t.Fatalf("a backend context overflow must be typed, not a crash: %v", result)
	}
	if !strings.Contains(fmt.Sprint(result["diagnostic"]), "context") {
		t.Fatalf("the diagnostic must explain the overflow: %v", result["diagnostic"])
	}
}
