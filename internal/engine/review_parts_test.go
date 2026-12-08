package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBudgetedPartsCoverLargeReviewThroughHost(t *testing.T) {
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	for i := 0; i < 6; i++ {
		path := fmt.Sprintf("pkg%02d/file.txt", i)
		writeFixtureFile(t, repo, path, proseOf(40*1024))
	}
	commitReviewFixture(t, repo, "add six large files")
	installFake(t, home, cleanFakeReview)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-parts")
	v = hostCall(t, bin, repo, home, v, "review", "review-parts", map[string]any{"grant": "round-parts"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	result := hostSettle(t, bin, repo, home)["host_result"].(map[string]any)
	if result["status"] != "clean-review" || result["verdict"] != "clean" {
		t.Fatalf("result = %v", result)
	}
	parts, ok := result["parts"].([]any)
	if !ok || len(parts) < 2 || len(parts) > maxReviewParts {
		t.Fatalf("parts = %v", result["parts"])
	}
	covered := map[string]bool{}
	for _, value := range parts {
		part := value.(map[string]any)
		if part["status"] != "clean-review" {
			t.Fatalf("part status = %v", part)
		}
		for _, path := range part["paths"].([]any) {
			covered[path.(string)] = true
		}
	}
	if len(covered) != 6 {
		t.Fatalf("covered paths = %v", covered)
	}
	sizes, err := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(sizes)) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("invalid prompt size %q: %v", line, err)
		}
		if promptTokens(make([]byte, n)) > 64_000 {
			t.Fatalf("part prompt is %d bytes, above 64,000 token cap", n)
		}
	}
	var captured struct {
		Input struct{ ChangeMap []ChangeMapEntry }
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &captured); err != nil {
		t.Fatal(err)
	}
	if len(captured.Input.ChangeMap) != 6 {
		t.Fatalf("ChangeMap entries = %d", len(captured.Input.ChangeMap))
	}
}

func TestBudgetedPartsStopAtTwelveAndMarkRemainderUncovered(t *testing.T) {
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	for i := 0; i < 13; i++ {
		writeFixtureFile(t, repo, fmt.Sprintf("pkg%02d/file.txt", i), proseOf(15*1024))
	}
	commitReviewFixture(t, repo, "add thirteen bounded files")
	installFake(t, home, cleanFakeReview)
	declareContextWindow(t, home, "40K")
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-parts-cap")
	v = hostCall(t, bin, repo, home, v, "review", "review-parts-cap", map[string]any{"grant": "round-parts-cap"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	result := hostSettle(t, bin, repo, home)["host_result"].(map[string]any)
	parts, _ := result["parts"].([]any)
	if len(parts) != maxReviewParts || result["status"] != "partial-review" || result["verdict"] != "partial" {
		t.Fatalf("parts/status/verdict = %d/%v/%v", len(parts), result["status"], result["verdict"])
	}
	uncovered, _ := result["uncovered"].([]any)
	if len(uncovered) != 1 || uncovered[0].(map[string]any)["reason"] != "part_budget" {
		t.Fatalf("uncovered = %v", uncovered)
	}
}
