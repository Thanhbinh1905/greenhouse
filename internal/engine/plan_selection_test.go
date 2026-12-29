package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func localOnlyFixturePlan(root, remote string) map[string]any {
	plan := map[string]any{"version": 2, "budget_unit": "rounds", "name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "repair_limit": 1, "not_applicable": map[string]string{"lint": "fixture", "docs": "fixture", "push": "local only", "pr": "local only", "ci": "local only"}}
	if remote != "" {
		plan["remote"] = remote
	}
	return plan
}

func TestPerUserLocalOnlyPlanMatchesNonGitHubRemote(t *testing.T) {
	t.Parallel()
	bin, repo, home, prepared := pipelineFixtureWithChanges(t, func(root string) map[string]any {
		pipelines := filepath.Join(root, "state", "pipelines")
		if err := os.MkdirAll(pipelines, 0700); err != nil {
			t.Fatal(err)
		}
		writePrivateJSON(t, filepath.Join(pipelines, "shed.json"), localOnlyFixturePlan(root, "https://gitlab.example.com/acme/shed.git"))
		return localOnlyFixturePlan(root, "https://gitlab.example.com/acme/garden.git")
	}, func(repo string) {
		git(t, repo, "remote", "add", "origin", "git@gitlab.example.com:acme/shed.git")
	})
	if started := startPipelineWithTitle(t, bin, repo, home, prepared, "start", ""); started["outcome"] != "ok" {
		t.Fatal(started)
	}
	done := waitPipeline(t, bin, repo, home)
	if status := runOf(t, done)["status"]; status != "locally-ready" {
		t.Fatalf("status = %v, want locally-ready", status)
	}
	if push := stageOf(t, done, "push")["status"]; push != "not-applicable" {
		t.Fatalf("push = %v, want not-applicable", push)
	}
	if dirty := git(t, repo, "status", "--porcelain"); dirty != "" {
		t.Fatalf("repository gained files: %s", dirty)
	}
}

func TestMissingPlanRefusalNamesStepThatUnblocks(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, func(root string) map[string]any { return localOnlyFixturePlan(root, "") })
	s := &stoppedRun{t: t, bin: bin, repo: repo, home: home, root: filepath.Dir(home)}
	writePrivateJSON(t, filepath.Join(home, "pipeline.json"), localOnlyFixturePlan(s.root, "https://gitlab.example.com/acme/garden.git"))
	git(t, repo, "remote", "add", "origin", "git@gitlab.example.com:acme/shed.git")
	mutate(t, bin, repo, home, s.shell("greenhouse axi new"), "apply", "settings", map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model"})
	start := "greenhouse axi pipeline --intent 'Change the sample' --target HEAD~1"
	refused := s.shell(start)
	next, _ := refused["next"].(string)
	t.Logf("error: %v\nnext: %s", refused["error"], next)
	open, end := strings.Index(next, "'<"), strings.Index(next, ">'")
	if refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "no pipeline for remote gitlab.example.com/acme/shed") || !strings.Contains(next, "clone URL of gitlab.example.com/acme/shed") || open < 0 || end < open {
		t.Fatalf("refusal does not name adding a plan as the next step: %q", next)
	}

	plan := filepath.Join(s.root, "shed.json")
	writePrivateJSON(t, plan, localOnlyFixturePlan(s.root, "git@gitlab.example.com:acme/shed.git"))
	command := strings.Replace(next[:open]+plan+next[end+2:], "<name>", "shed", 1)
	if out, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", command, err, out)
	}
	if v := s.shell(start); v["outcome"] != "ok" {
		t.Fatalf("the named step did not unblock the run: %v", v["error"])
	}
	if status := runOf(t, s.settle().v)["status"]; status != "locally-ready" {
		t.Fatalf("status = %v, want locally-ready", status)
	}

	extra := filepath.Join(home, "pipelines", "shed-copy.json")
	writePrivateJSON(t, extra, localOnlyFixturePlan(s.root, "git@gitlab.example.com:acme/shed.git"))
	start = "greenhouse axi new >/dev/null && " + start
	refused = s.shell(start)
	next, _ = refused["next"].(string)
	t.Logf("error: %v\nnext: %s", refused["error"], next)
	if refused["outcome"] != "refused" || !strings.Contains(next, shellQuote(extra)) || !strings.Contains(next, shellQuote(filepath.Join(home, "pipelines", "shed.json"))) {
		t.Fatalf("refusal does not say how to remove the ambiguity: %q", next)
	}
	command = strings.ReplaceAll(next, "'<extra plan>", "'"+extra)
	if out, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", command, err, out)
	}
	if v := s.shell(start); v["outcome"] != "ok" {
		t.Fatalf("the named step did not remove the ambiguity: %v", v["error"])
	}
	s.settle()
}
