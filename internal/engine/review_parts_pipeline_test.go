package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPipelineReviewsBudgetPackedParts(t *testing.T) {
	t.Parallel()
	paths := make([]string, 6)
	bin, repo, home, prepared := pipelineFixtureWithChanges(t, func(root string) map[string]any {
		return map[string]any{"version": 2, "budget_unit": "rounds", "name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture has no docs"}}
	}, func(repo string) {
		for i := range paths {
			paths[i] = fmt.Sprintf("pkg%02d/file.txt", i)
			writeFixtureFile(t, repo, paths[i], proseOf(40*1024))
		}
	})
	started := startPipelineWithTitle(t, bin, repo, home, prepared, "start", "feat: review packed parts")
	if started["outcome"] != "ok" {
		t.Fatalf("pipeline refused: %v", started)
	}
	settled := waitPipeline(t, bin, repo, home)
	review := runOf(t, settled)["review"].(map[string]any)
	if review["status"] != "clean-review" {
		t.Fatalf("pipeline review status = %v, review = %v", review["status"], review)
	}
	parts, ok := review["parts"].([]any)
	if !ok || len(parts) < 2 || len(parts) > maxReviewParts {
		t.Fatalf("pipeline review parts = %v", review["parts"])
	}
	coverage := review["result"].(map[string]any)["coverage"].([]any)
	covered := map[string]bool{}
	for _, path := range coverage {
		covered[path.(string)] = true
	}
	for _, path := range paths {
		if !covered[path] {
			t.Errorf("pipeline review did not cover %s", path)
		}
	}
	invocations, err := os.ReadFile(filepath.Join(filepath.Dir(home), "review-invocations"))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.Fields(string(invocations))); got != len(parts) {
		t.Fatalf("review calls = %d, parts = %d", got, len(parts))
	}
}
