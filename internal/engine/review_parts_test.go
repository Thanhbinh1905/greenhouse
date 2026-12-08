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

func TestLargeDeletionDiffWithEmptyFilesDoesNotRefuse(t *testing.T) {
	bin, repo, home := fixture(t)
	var paths []string
	for i := 0; i < 5; i++ {
		path := fmt.Sprintf("deleted/bulk-%02d.log", i)
		writeFixtureFile(t, repo, path, strings.Repeat("deleted line 0123456789 abcdefghijklmnop\n", 6500))
		paths = append(paths, path)
	}
	for i := 0; i < 20; i++ {
		path := fmt.Sprintf("docs/evidence/empty-%02d.log", i)
		writeFixtureFile(t, repo, path, "")
		paths = append(paths, path)
	}
	const t228Path = "docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-needless-comments/events.jsonl"
	t228Content, err := os.ReadFile(filepath.Join("testdata", "review_parts", "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(t228Content) != 50_888 {
		t.Fatalf("t228 source fixture is %d bytes, want 50,888", len(t228Content))
	}
	writeFixtureFile(t, repo, t228Path, string(t228Content))
	paths = append(paths, t228Path)
	target := commitReviewFixture(t, repo, "add files for large deletion")
	for _, path := range paths {
		if err := os.Remove(filepath.Join(repo, path)); err != nil {
			t.Fatal(err)
		}
	}
	writeFixtureFile(t, repo, "small.txt", "small change\n")
	paths = append(paths, "small.txt")
	commitReviewFixture(t, repo, "delete files including empty files")
	diff := git(t, repo, reviewDiffArgs(target, "HEAD")...)
	if len(diff) <= 1024*1024 {
		t.Fatalf("fixture diff is %d bytes, want over 1 MiB", len(diff))
	}
	changeMap := buildChangeMap(diff)
	if len(changeMap) != len(paths) {
		t.Fatalf("ChangeMap has %d paths, want all %d changed paths", len(changeMap), len(paths))
	}
	bounded, _, err := boundedReviewDiff(repo, target, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), paths, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if _, err := omitDiffHunks(repo, target, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), bounded, path, "[uncovered: hunks omitted; see Uncovered]"); err != nil {
			t.Fatalf("could not isolate omitted path %s: %v", path, err)
		}
	}
	installFake(t, home, cleanFakeReview)
	v := prepareReviewAdmission(t, bin, repo, home, target)
	v = mutate(t, bin, repo, home, v, "review", "large-empty-file-deletion", nil)
	if v["outcome"] != "ok" {
		t.Fatalf("large deletion review refused: code=%v error=%v", v["error_code"], v["error"])
	}
	settled := runOf(t, waitReview(t, bin, repo, home))
	review := settled["review"].(map[string]any)
	if review["status"] != "partial-review" && review["status"] != "clean-review" {
		t.Fatalf("review status = %v", review["status"])
	}
	result, _ := review["result"].(map[string]any)
	accounted := map[string]bool{}
	for _, path := range result["coverage"].([]any) {
		accounted[path.(string)] = true
	}
	for _, item := range result["uncovered"].([]any) {
		entry := item.(map[string]any)
		if entry["reason"] == "" {
			t.Fatalf("untyped uncovered path: %v", entry)
		}
		accounted[entry["path"].(string)] = true
	}
	for _, path := range paths {
		if !accounted[path] {
			t.Fatalf("changed path %s is neither reviewed nor uncovered: %v", path, result)
		}
	}
}

func TestBuildChangeMapIncludesHeaderOnlyDeletedFile(t *testing.T) {
	diff := "diff --git a/empty.txt b/empty.txt\nindex e69de29..0000000\n--- a/empty.txt\n+++ /dev/null\n"
	entries := buildChangeMap(diff)
	if len(entries) != 1 || entries[0].Path != "empty.txt" || len(entries[0].Hunks) != 0 || entries[0].Deletions != 0 {
		t.Fatalf("header-only deletion ChangeMap = %+v", entries)
	}
}
