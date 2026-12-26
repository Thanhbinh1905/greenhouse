package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDaemonRemovesRunFoldersNothingNeeds(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, localPlan)
	root := filepath.Join(home, "candidates")
	leftover := func(name string) string {
		path := filepath.Join(root, name)
		git(t, repo, "worktree", "add", "-b", "greenhouse/"+name, path, "HEAD")
		return path
	}
	old, dirty := leftover("old"), leftover("dirty")
	if err := os.WriteFile(filepath.Join(dirty, "uncommitted.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gone := func(path string) {
		t.Helper()
		for deadline := testWaitDeadline(t); !removed(path); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("work folder remains: %s", path)
			}
		}
	}
	ready := func(action string) string {
		t.Helper()
		v = mutate(t, bin, repo, home, v, "pipeline", action, nil)
		if v["outcome"] != "ok" {
			t.Fatal(v)
		}
		v = waitPipeline(t, bin, repo, home)
		if status := runOf(t, v)["status"]; status != "locally-ready" {
			t.Fatal(v)
		}
		return runOf(t, v)["pipeline"].(map[string]any)["worktree"].(string)
	}
	finished := ready("start")
	gone(finished)
	gone(old)
	if removed(dirty) {
		t.Fatal("removed a folder holding uncommitted work")
	}
	v = axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	settings := runOf(t, v)["configs"].([]any)
	changed := settings[len(settings)-1].(map[string]any)["settings"].(map[string]any)
	changed["rules"] = []string{"no-comments"}
	v = mutate(t, bin, repo, home, v, "apply", "change-rules", changed)
	gone(ready("again"))
}
