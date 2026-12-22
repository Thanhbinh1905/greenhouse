package engine

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type stoppedRun struct {
	t               *testing.T
	bin, repo, home string
	root            string
	v               map[string]any
}

func (s *stoppedRun) flag(name, value string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.root, name), []byte(value), 0600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *stoppedRun) inspect() map[string]any {
	return axi(s.t, s.bin, s.repo, s.home, `{"version":2,"op":"inspect"}`)
}

func (s *stoppedRun) commit(dir, file string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, file), []byte("written by a person\n"), 0600); err != nil {
		s.t.Fatal(err)
	}
	git(s.t, dir, "add", file)
	git(s.t, dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", file)
}

func (s *stoppedRun) advanceTarget(file string) string {
	s.t.Helper()
	tree := filepath.Join(s.root, "upstream")
	if _, err := os.Stat(tree); os.IsNotExist(err) {
		git(s.t, s.repo, "worktree", "add", "-q", "-b", "upstream", tree, "HEAD^")
	}
	s.commit(tree, file)
	return strings.TrimSpace(git(s.t, tree, "rev-parse", "HEAD"))
}

func (s *stoppedRun) shell(line string) map[string]any {
	s.t.Helper()
	tools := filepath.Join(s.root, "tools")
	if err := os.MkdirAll(tools, 0700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(s.bin, filepath.Join(tools, "greenhouse")); err != nil && !os.IsExist(err) {
		s.t.Fatal(err)
	}
	c := exec.Command("sh", "-c", line)
	c.Dir = s.repo
	c.Env = append(os.Environ(), "GREENHOUSE_HOME="+s.home, "HOME="+s.root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GREENHOUSE_TEST_PROVIDER_KEY=fixture-secret", "PATH="+tools+":"+filepath.Join(s.root, "native-bin")+":"+os.Getenv("PATH"), "PI_CODING_AGENT_DIR="+filepath.Join(s.root, "native-agent"), "GORACE=atexit_sleep_ms=0")
	c.Env = append(c.Env, forgeEnv(s.t)...)
	b, err := c.CombinedOutput()
	if err != nil {
		s.t.Fatalf("%s: %v: %s", line, err, b)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		s.t.Fatalf("%s: %v: %s", line, err, b)
	}
	return v
}

func stoppedPlan(root string) map[string]any {
	plan := repairPlan(root)
	plan["not_applicable"] = map[string]string{"push": "local", "pr": "local", "ci": "local"}
	plan["docs"] = [][]string{gateArgv(root, "docs")}
	return plan
}

func stoppedPipeline(t *testing.T, mode string, limit int, plan func(string) map[string]any, flags map[string]string) *stoppedRun {
	t.Helper()
	bin, repo, home, v := pipelineFixture(t, plan)
	s := &stoppedRun{t: t, bin: bin, repo: repo, home: home, root: filepath.Dir(home)}
	v = mutate(t, bin, repo, home, v, "apply", "mode", map[string]any{"mode": mode, "preset": "full", "limit": limit, "rules": []string{"unslop"}})
	for name, value := range flags {
		s.flag(name, value)
	}
	file := "upstream.txt"
	if flags["conflict"] != "" {
		file = "sample.txt"
	}
	v = tokenRequest(t, bin, repo, home, v, 2, "prepare", "retarget", map[string]any{"intent": "Change the sample", "target": s.advanceTarget(file)})
	if v = mutate(t, bin, repo, home, v, "pipeline", "start", nil); v["outcome"] != "ok" {
		t.Fatal(v["error"])
	}
	return s
}

func (s *stoppedRun) settle() *stoppedRun {
	s.t.Helper()
	s.v = waitInspect(s.t, s.bin, s.repo, s.home, testWaitDeadline(s.t), 20*time.Millisecond, func(run map[string]any) bool {
		return run["status"] != "running" && run["status"] != "cancelling" && run["status"] != "writing"
	}, "run did not settle")
	return s
}

func (s *stoppedRun) waitCommand(name string) {
	s.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); countLines(s.t, filepath.Join(s.root, "commands.log"))[name] == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("%s did not start", name)
		}
	}
}

func onePassStopped(t *testing.T, repair string) *stoppedRun {
	t.Helper()
	bin, repo, home, v := repairFixture(t)
	s := &stoppedRun{t: t, bin: bin, repo: repo, home: home, root: filepath.Dir(home), v: v}
	if err := os.Remove(filepath.Join(repo, "dirty")); err != nil {
		t.Fatal(err)
	}
	if repair == "" {
		return s
	}
	if repair == "failed" {
		writeExecutable(t, filepath.Join(s.root, "fake-fixer"), "#!/bin/sh\nexit 1\n")
	}
	if got := repairRequest(t, bin, repo, home, v, "repair", "repair", selectedID(t, v)); got["outcome"] != "ok" {
		t.Fatal(got["error"])
	}
	return s.settle()
}

func TestStoppedRunNamesTheCommandThatContinues(t *testing.T) {
	t.Parallel()
	pipeline := func(mode string, limit int, flags map[string]string) func(*testing.T) *stoppedRun {
		return func(t *testing.T) *stoppedRun {
			return stoppedPipeline(t, mode, limit, stoppedPlan, flags).settle()
		}
	}
	human := func(setup func(*testing.T) *stoppedRun) func(*testing.T) *stoppedRun {
		return func(t *testing.T) *stoppedRun {
			s := setup(t)
			s.commit(runOf(t, s.v)["pipeline"].(map[string]any)["worktree"].(string), "human.txt")
			return s
		}
	}
	docs := pipeline("auto", 6, map[string]string{"review-mode": "docs-missing"})
	docsFixed := pipeline("auto", 6, map[string]string{"review-mode": "findings", "fix-content": "APPEND", "fix-then-review": "docs-missing"})
	ready := pipeline("auto", 6, nil)
	readyFixed := pipeline("auto", 6, map[string]string{"review-mode": "findings", "fix-content": "APPEND", "fix-then-review": "clean"})
	decision := pipeline("ask", 6, map[string]string{"review-mode": "findings"})
	decisionFixed := pipeline("auto", 3, map[string]string{"review-mode": "findings", "fix-content": "APPEND"})
	conflict := pipeline("auto", 6, map[string]string{"conflict": "yes"})
	recovery := func(t *testing.T) *stoppedRun {
		s := stoppedPipeline(t, "auto", 6, stoppedPlan, map[string]string{"kill-test": "1"})
		s.v = waitInspect(t, s.bin, s.repo, s.home, testWaitDeadline(t), 50*time.Millisecond, func(run map[string]any) bool {
			rec, _ := run["recovery"].(map[string]any)
			return rec != nil && has(stringsOf(rec["options"]), "new-run")
		}, "the killed command kept its lease")
		return s
	}
	cancelled := func(t *testing.T) *stoppedRun {
		s := stoppedPipeline(t, "auto", 6, stoppedPlan, map[string]string{"block-test": "1"})
		s.waitCommand("test")
		s.shell("greenhouse axi cancel")
		s.settle()
		if err := os.Remove(filepath.Join(s.root, "block-test")); err != nil {
			t.Fatal(err)
		}
		return s
	}
	parked := func(t *testing.T) *stoppedRun {
		s := stoppedPipeline(t, "auto", 6, stoppedPlan, map[string]string{"block-test": "1"})
		s.waitCommand("test")
		var pid int
		b, err := os.ReadFile(filepath.Join(s.home, "pid"))
		if err != nil || json.Unmarshal(b, &pid) != nil {
			t.Fatalf("daemon pid: %v %s", err, b)
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		waitDaemonExit(t, s.home)
		if err := os.Remove(filepath.Join(s.root, "block-test")); err != nil {
			t.Fatal(err)
		}
		s.v = waitInspect(t, s.bin, s.repo, s.home, testWaitDeadline(t), 50*time.Millisecond, func(run map[string]any) bool { return run["status"] == "parked" }, "restart did not adopt the test stage")
		return s
	}
	push := func(t *testing.T) *stoppedRun {
		return stoppedPipeline(t, "auto", 6, func(root string) map[string]any {
			plan := repairPlan(root)
			plan["remote"], plan["github_owner"], plan["github_repo"], plan["pull_base"], plan["required_checks"] = filepath.Join(root, "absent.git"), "acme", "garden", "main", []string{"ci"}
			return plan
		}, nil).settle()
	}
	paused := func(t *testing.T) *stoppedRun {
		bin, repo, home, root, v := pipelineWith(t, "codex", "gpt-5.6-luna", "pi", "fixture/model")
		setModes(t, root, "codex", "quota", "success")
		s := &stoppedRun{t: t, bin: bin, repo: repo, home: home, root: root}
		v = tokenRequest(t, bin, repo, home, v, 2, "prepare", "retarget", map[string]any{"intent": "Change the sample", "target": s.advanceTarget("upstream.txt")})
		mutate(t, bin, repo, home, v, "pipeline", "start", nil)
		return s.settle()
	}
	handedBack := func(t *testing.T) *stoppedRun {
		s := ready(t)
		s.v = s.shell("greenhouse axi handback")
		return s
	}
	onePass := func(repair string) func(*testing.T) *stoppedRun {
		return func(t *testing.T) *stoppedRun { return onePassStopped(t, repair) }
	}
	inconclusive := func(t *testing.T) *stoppedRun {
		bin, repo, home, v := prepareFixture(t)
		writeExecutable(t, filepath.Join(filepath.Dir(home), "fake-pi"), "#!/bin/sh\nexit 1\n")
		mutate(t, bin, repo, home, v, "review", "review", nil)
		return (&stoppedRun{t: t, bin: bin, repo: repo, home: home, root: filepath.Dir(home)}).settle()
	}
	discarded := func(t *testing.T) *stoppedRun {
		s := decisionFixed(t)
		s.v = decide(t, s.bin, s.repo, s.home, s.v, "discard", "discard", nil)
		return s
	}
	unverifiable := func(t *testing.T) *stoppedRun {
		s := docsFixed(t)
		stopDaemonAndWait(t, s.home)
		store, err := load(s.home)
		if err != nil {
			t.Fatal(err)
		}
		store.Runs[s.v["run_id"].(string)].Review.Unverifiable = "reviewer prompt changed"
		if err := persist(s.home, store); err != nil {
			t.Fatal(err)
		}
		return s
	}

	const nothing, commit, target, both = "nothing", "new commit", "target moved", "new commit and target moved"
	for _, row := range []struct {
		state string
		setup func(*testing.T) *stoppedRun
		want  map[string]string
	}{
		{"stage stopped", docs, map[string]string{nothing: "rerun", commit: "new", target: "new"}},
		{"stage stopped, fixer commit", docsFixed, map[string]string{commit: "rerun-from-start", target: "rerun-from-start", both: "rerun-from-start"}},
		{"stage stopped, human commit", human(docs), map[string]string{nothing: "rerun-from-start", commit: "rerun-from-start"}},
		{"delivery retries exhausted", push, map[string]string{nothing: "pipeline"}},
		{"cancelled", cancelled, map[string]string{nothing: "pipeline", commit: "new"}},
		{"parked", parked, map[string]string{nothing: "pipeline"}},
		{"open decision", decision, map[string]string{nothing: "decide repair", commit: "new", target: "new"}},
		{"open decision, fixer commit", decisionFixed, map[string]string{nothing: "decide final-fix", commit: "decide rethink", target: "decide rethink"}},
		{"sync conflict", conflict, map[string]string{nothing: "resolve-conflict", commit: "new", target: "new"}},
		{"paused", paused, map[string]string{nothing: "resume", commit: "new", target: "new"}},
		{"paused, human commit", human(paused), map[string]string{commit: "rerun-from-start", target: "rerun-from-start"}},
		{"recovery-required", recovery, map[string]string{nothing: "recover", commit: "recover --run RUN --choice new-run", target: "recover --run RUN --choice new-run", both: "recover --run RUN --choice new-run"}},
		{"ready, candidate differs", ready, map[string]string{nothing: "handback", commit: "new", target: "new"}},
		{"ready, fixer commit", readyFixed, map[string]string{nothing: "handback", commit: "rerun-from-start", target: "rerun-from-start"}},
		{"ready, nothing to hand back", handedBack, map[string]string{nothing: "", commit: "new", target: "new"}},
		{"one-pass repair failed", onePass("failed"), map[string]string{nothing: "rerun", commit: "rerun-from-start", target: "rerun-from-start"}},
		{"one-pass repair awaiting handback", onePass("fixed"), map[string]string{nothing: "handback", commit: "rerun-from-start", target: "rerun-from-start"}},
		{"one-pass findings", onePass(""), map[string]string{nothing: "repair", commit: "new", target: "new"}},
		{"one-pass inconclusive", inconclusive, map[string]string{nothing: "rerun", commit: "new", target: "new"}},
		{"discarded", discarded, map[string]string{nothing: "new", commit: "new"}},
		{"unverifiable", unverifiable, map[string]string{nothing: "pipeline", commit: "pipeline"}},
	} {
		for act, want := range row.want {
			t.Run(row.state+"/"+act, func(t *testing.T) {
				t.Parallel()
				s := row.setup(t)
				old := runOf(t, s.v)
				ref, held := "", ""
				if p, ok := old["pipeline"].(map[string]any); ok && p["ref"] != nil {
					ref = p["ref"].(string)
				} else if x, ok := old["repair"].(map[string]any); ok {
					ref = x["ref"].(string)
				}
				if ref != "" {
					held = git(t, s.repo, "for-each-ref", "--format=%(objectname)", ref)
				}
				stopped := s.shell("greenhouse axi inspect")
				switch act {
				case commit:
					s.commit(s.repo, "author.txt")
					stopped = s.shell("greenhouse axi inspect")
				case target, both:
					if act == both {
						s.commit(s.repo, "author.txt")
					}
					moved := s.advanceTarget("later.txt")
					stopped = s.shell("greenhouse axi pipeline --intent " + shellQuote(old["intent"].(string)) + " --target " + moved)
					if stopped["outcome"] != "refused" || !strings.Contains(stopped["error"].(string), stopped["next"].(string)) {
						t.Fatalf("a moved target must be refused with the next command: %v next %v", stopped["error"], stopped["next"])
					}
					if strings.HasPrefix(want, "rerun-from-start") || strings.HasPrefix(want, "recover") {
						if !strings.Contains(stopped["next"].(string), "--target '"+moved+"'") {
							t.Fatalf("next command drops the new target: %v", stopped["next"])
						}
					}
				}
				next, _ := stopped["next"].(string)
				if row.state == "unverifiable" {
					if named := s.shell("greenhouse axi inspect --run " + old["id"].(string)); named["next"] != next {
						t.Fatalf("inspect --run names %v, inspect names %q", named["next"], next)
					}
				}
				if want == "" {
					if next != "" {
						t.Fatalf("a finished run names %q", next)
					}
					return
				}
				if !strings.HasPrefix(strings.ReplaceAll(next, old["id"].(string), "RUN"), "greenhouse axi "+want+" ") || row.state != "unverifiable" && !strings.Contains(next, old["id"].(string)) {
					t.Fatalf("next = %q, want %q", next, want)
				}
				for _, reason := range stringsOf(stopped["blocked"]) {
					if !strings.Contains(reason, "; next: `greenhouse axi ") {
						t.Fatalf("blocked line names no command: %q", reason)
					}
				}
				if op := strings.Fields(next)[2]; act == commit && row.state != "unverifiable" && !has(stringsOf(stopped["actions"]), op) {
					t.Fatalf("actions %v lack %s, which next names", stopped["actions"], op)
				}
				offersNew := has(stringsOf(stopped["actions"]), "new")
				if want != "new" && act == commit && offersNew {
					t.Fatalf("inspect offers new, which is refused: %v", stopped["actions"])
				}
				head := git(t, s.repo, "rev-parse", "HEAD")
				got := s.shell(strings.ReplaceAll(next, "<target branch>", "upstream"))
				if got["outcome"] != "ok" {
					t.Fatalf("%s refused: %v", next, got["error"])
				}
				if want == "handback" {
					if git(t, s.repo, "rev-parse", "HEAD") != held {
						t.Fatal("handback did not deliver the candidate")
					}
					return
				}
				if git(t, s.repo, "rev-parse", "HEAD") != head {
					t.Fatalf("%s moved the author's branch", next)
				}
				if ref != "" && !strings.HasPrefix(want, "decide repair") && !strings.HasPrefix(want, "decide final-fix") && act != nothing && git(t, s.repo, "for-each-ref", "--format=%(objectname)", ref) != held {
					t.Fatalf("%s lost candidate commits at %s", next, ref)
				}
				if act == nothing && want != "new" && row.state != "unverifiable" && want != "rerun-from-start" {
					return
				}
				if got["run_id"] == old["id"] || runOf(t, got)["submitted"].(map[string]any)["head"] != strings.TrimSpace(head) {
					t.Fatalf("%s gave no fresh run on the author's head: %v", next, runOf(t, got)["submitted"])
				}
				if note, _ := got["explanation"].(string); want == "rerun-from-start" && row.state != "one-pass repair failed" && (!strings.Contains(note, ref) || !strings.Contains(note, "unpublished commit")) {
					t.Fatalf("answer does not name the work left behind: %q", note)
				}
				if after := s.inspect(); !strings.HasPrefix(after["next"].(string), "greenhouse axi ") {
					t.Fatalf("fresh run names no next command: %v", after["next"])
				}
			})
		}
	}
}

func TestStoppedHostRunNamesTheCommandThatContinues(t *testing.T) {
	t.Parallel()
	bin, repo, home, _ := pipelineFixture(t, stoppedPlan)
	s := &stoppedRun{t: t, bin: bin, repo: repo, home: home, root: filepath.Dir(home)}
	for name, value := range map[string]string{"review-mode": "findings", "fix-content": "APPEND", "fix-then-review": "docs-missing"} {
		s.flag(name, value)
	}
	inspect := `printf '%s' '{"version":2,"op":"inspect","host":{"name":"fake-host","id":"task-7"}}' | greenhouse axi`
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostCall(t, bin, repo, home, v, "new", "host-takeover", nil)
	if v["outcome"] != "ok" || v["next"] != nil {
		t.Fatalf("an unstarted host run: error %v, next %v", v["error"], v["next"])
	}
	v = hostCall(t, bin, repo, home, v, "apply", "host-apply", map[string]any{"settings": map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}})
	v = hostCall(t, bin, repo, home, v, "resolve-rules", "host-rules", nil)
	v = hostCall(t, bin, repo, home, v, "validate", "host-validate", map[string]any{"candidate": strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), "target": s.advanceTarget("upstream.txt"), "intent": "Change the sample"})
	if v["outcome"] != "ok" {
		t.Fatal(v["error"])
	}
	stopped := runOf(t, s.settle().v)
	fixed := strings.TrimSpace(git(t, repo, "rev-parse", stopped["pipeline"].(map[string]any)["ref"].(string)))
	s.commit(repo, "author.txt")

	merge, _ := s.shell(inspect)["next"].(string)
	if !strings.HasPrefix(merge, "git -C '"+repo+"' merge ") {
		t.Fatalf("next = %q, want the merge that publishes the fixer's commits", merge)
	}
	c := exec.Command("sh", "-c", merge)
	c.Dir = t.TempDir()
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e.invalid", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e.invalid")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", merge, err, b)
	}
	git(t, repo, "merge-base", "--is-ancestor", fixed, "HEAD")

	next, _ := s.shell(inspect)["next"].(string)
	run := runOf(t, s.shell(next))
	if run["host"] == nil || run["id"] == stopped["id"] || run["submitted"].(map[string]any)["head"] != strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")) {
		t.Fatalf("%s gave no fresh host run on the merged head: host %v, submitted %v", next, run["host"], run["submitted"])
	}
}

func TestNextCommandReleasesTheRunThatHoldsTheBranch(t *testing.T) {
	t.Parallel()
	s := stoppedPipeline(t, "auto", 6, stoppedPlan, map[string]string{"review-mode": "findings", "fix-content": "APPEND", "fix-then-review": "docs-missing"}).settle()
	holder := runOf(t, s.v)
	other := *s
	other.repo = filepath.Join(s.root, "second")
	git(t, s.repo, "worktree", "add", "-q", "--force", other.repo, strings.TrimSpace(git(t, s.repo, "branch", "--show-current")))
	other.shell("greenhouse axi pipeline --intent 'Change the sample' --target " + holder["target"].(string))
	other.commit(other.repo, "author.txt")

	next, _ := other.shell("greenhouse axi inspect")["next"].(string)
	if want := "cd '" + s.repo + "' && greenhouse axi rerun-from-start --run " + holder["id"].(string); next != want {
		t.Fatalf("next = %q, want %q", next, want)
	}
	if got := other.shell(next); got["outcome"] != "ok" {
		t.Fatalf("%s refused: %v", next, got["error"])
	}
	if next, _ = other.shell("greenhouse axi inspect")["next"].(string); strings.HasPrefix(next, "cd ") {
		t.Fatalf("the released branch still names the old holder: %q", next)
	}
}
