package engine

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestShardedReviewRereadsEveryShardUnderNewRules(t *testing.T) {
	t.Parallel()
	settings := func(preset string, rules ...string) map[string]any {
		return map[string]any{"mode": "auto", "preset": preset, "limit": 6, "rules": rules, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	}
	shardReads := func(t *testing.T, home string) []string {
		t.Helper()
		calls := strings.Split(strings.TrimSpace(string(mustRead(t, filepath.Join(filepath.Dir(home), "shard-calls")))), "\n")
		calls = slices.DeleteFunc(calls, func(call string) bool { return !strings.HasPrefix(call, "shard:") })
		slices.Sort(calls)
		return calls
	}
	once := []string{"shard:Alpha alpha/a1.txt,alpha/a2.txt", "shard:Beta beta/b1.txt,beta/b2.txt", "shard:Gamma gamma/g1.txt"}
	twice := []string{once[0], once[0], once[1], once[1], once[2], once[2]}

	for _, c := range []struct {
		name  string
		rules []string
		want  []string
	}{
		{"host-same-rules", []string{"unslop"}, once},
		{"host-new-rules", []string{"unslop", "no-comments"}, twice},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home, v := preparedShardFixture(t, "clean")
			run := runOf(t, v)
			for i, rules := range [][]string{{"unslop"}, c.rules} {
				name := []string{"first-", "second-"}[i]
				for _, step := range []struct {
					op    string
					extra map[string]any
				}{
					{"new", nil},
					{"apply", map[string]any{"settings": settings("one-pass", rules...)}},
					{"resolve-rules", nil},
					{"prepare", map[string]any{"intent": run["intent"], "target": run["target"]}},
					{"review", map[string]any{"grant": name + "review"}},
				} {
					if v = hostCall(t, bin, repo, home, v, step.op, name+step.op, step.extra); v["outcome"] != "ok" {
						t.Fatalf("%s%s: %v", name, step.op, v)
					}
				}
				v = hostSettle(t, bin, repo, home)
				if status := runOf(t, v)["status"]; status != "clean-review" {
					t.Fatalf("%sreview = %v, want clean-review", name, status)
				}
			}
			if got := shardReads(t, home); !slices.Equal(got, c.want) {
				t.Fatalf("shard reads = %q, want %q", got, c.want)
			}
		})
	}

	t.Run("pipeline-new-rules", func(t *testing.T) {
		t.Parallel()
		bin, repo, home, v := preparedShardFixture(t, "clean")
		prepared := runOf(t, v)
		root := filepath.Dir(home)
		writeExecutable(t, filepath.Join(root, "gate"), gateCommand)
		writePrivateJSON(t, filepath.Join(home, "pipeline.json"), localPlan(root))
		writeExecutable(t, filepath.Join(root, "fake-pi"), strings.Replace(shardFakeReviewer, "'findings':findings}", "'findings':findings,'documentation':{'status':'not-needed','reason':'none'}}", 1))
		for i, rules := range [][]string{{"unslop"}, {"unslop", "no-comments"}} {
			name := []string{"first-", "second-"}[i]
			if v = mutate(t, bin, repo, home, v, "apply", name+"apply", settings("full", rules...)); v["outcome"] != "ok" {
				t.Fatal(v)
			}
			if v = mutate(t, bin, repo, home, v, "resolve-rules", name+"rules", nil); v["outcome"] != "ok" {
				t.Fatal(v)
			}
			if i == 0 {
				if v = tokenRequest(t, bin, repo, home, v, 1, "prepare", "full-prepare", map[string]any{"intent": prepared["intent"], "target": prepared["target"]}); v["outcome"] != "ok" {
					t.Fatal(v)
				}
			}
			if v = mutate(t, bin, repo, home, v, "pipeline", name+"pipeline", nil); v["outcome"] != "ok" {
				t.Fatal(v)
			}
			v = waitPipeline(t, bin, repo, home)
			if status := runOf(t, v)["status"]; status != "locally-ready" {
				t.Fatalf("%spipeline = %v, want locally-ready", name, status)
			}
		}
		if got := shardReads(t, home); !slices.Equal(got, twice) {
			t.Fatalf("shard reads = %q, want %q", got, twice)
		}
	})
}

func TestAcceptedHeadWithoutAReviewResultReachesDocs(t *testing.T) {
	t.Parallel()
	docsPlan := func(root string) map[string]any {
		plan := localPlan(root)
		plan["docs"] = [][]string{gateArgv(root, "docs")}
		plan["not_applicable"] = map[string]string{"push": "local fixture", "pr": "local fixture", "ci": "local fixture"}
		return plan
	}
	bin, repo, home, v := pipelineFixture(t, docsPlan)
	root := filepath.Dir(home)
	reviewer := filepath.Join(root, "fake-pi")
	const answer = "if mode=='docs-missing':"
	script := string(mustRead(t, reviewer))
	if !strings.Contains(script, answer) {
		t.Fatal("reviewer answer template not found")
	}
	writeExecutable(t, reviewer, strings.Replace(script, answer, `n=sum(1 for _ in open(root+'/review-invocations'))
if n==1:
    v['coverage']=['sample.txt']
if n==2:
    print(json.dumps({'type':'message_end','message':{'role':'assistant','stopReason':'error','errorMessage':'503: service unavailable'}}))
    sys.exit(0)
`+answer, 1))
	settings := map[string]any{"mode": "ask", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
	v = mutate(t, bin, repo, home, v, "apply", "ask", settings)
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	if v = waitPipeline(t, bin, repo, home); runOf(t, v)["status"] != "paused" {
		t.Fatalf("status = %v, want paused", runOf(t, v)["status"])
	}
	settings["limit"] = 1
	v = mutate(t, bin, repo, home, v, "apply", "lower-limit", settings)
	mutate(t, bin, repo, home, v, "resume", "resume", nil)
	v = waitPipeline(t, bin, repo, home)
	if d := decisionIn(t, v); d["kind"] != "cap" {
		t.Fatalf("decision = %v, want cap", d)
	}
	if accepted := decide(t, bin, repo, home, v, "accept", "accept-head", nil); accepted["outcome"] != "ok" {
		t.Fatal(accepted)
	}
	v = waitPipeline(t, bin, repo, home)
	if run := runOf(t, v); run["status"] != "locally-ready" || run["pipeline"].(map[string]any)["outcome"] != "accepted-risk" {
		t.Fatalf("status = %v, outcome = %v, want locally-ready with accepted-risk", run["status"], run["pipeline"].(map[string]any)["outcome"])
	}
}
