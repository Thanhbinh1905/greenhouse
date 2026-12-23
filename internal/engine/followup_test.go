package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFollowupPassKeepsTheWholeReview(t *testing.T) {
	t.Parallel()
	const down = `print(json.dumps({'type':'message_end','message':{'role':'assistant','stopReason':'error','errorMessage':'503: service unavailable'}}));sys.exit(0)`
	for _, c := range []struct {
		name, second, status, reason string
		host, newRules               bool
		calls                        int
	}{
		{name: "standalone-resume", second: down, status: "outstanding-findings", calls: 3},
		{name: "standalone-resume-with-new-rules", second: down, status: "clean-review", newRules: true, calls: 3},
		{name: "host-timeout", second: "time.sleep(60)", status: "partial-review", reason: "timeout", host: true, calls: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home := fixture(t)
			root := filepath.Dir(home)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			writeFixtureFile(t, repo, "a.txt", "review me\n")
			writeFixtureFile(t, repo, "b.txt", "review me\n")
			commitReviewFixture(t, repo, "two paths")
			installFake(t, home, "")
			writeExecutable(t, filepath.Join(root, "fake-pi"), `#!/usr/bin/python3
import sys,json,os,time
if '--list-models' in sys.argv:
 print('provider model context'); print('fixture model 128K'); sys.exit(0)
root=os.path.dirname(__file__)
with open(root+'/invocations','a') as f: f.write('invoked\n')
n=open(root+'/invocations').read().count('invoked')
if n>1 and not os.path.exists(root+'/up'):
 `+c.second+`
b=json.JSONDecoder().raw_decode(sys.stdin.read())[0]
v={'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[]}
if n==1: v.update(verdict='findings',coverage=['a.txt'],findings=[{'id':'x','priority':'P2','origin':'correctness','file':'a.txt','start':1,'end':1,'explanation':'Wrong line','action':'Fix it','rule':'','head':b['Head']}])
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
`)
			var v map[string]any
			call := func(op, action string, extra map[string]any) {
				if c.host {
					v = hostCall(t, bin, repo, home, v, op, action, extra)
				} else {
					fields := map[string]any{"reason": "test"}
					for key, value := range extra {
						fields[key] = value
					}
					v = tokenRequest(t, bin, repo, home, v, 2, op, action, fields)
				}
				if v["outcome"] != "ok" {
					t.Fatalf("%s: %v", op, v)
				}
			}
			settings := map[string]any{"mode": "ask", "preset": "one-pass", "limit": 4, "executor_timeout": "45m", "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
			v = axi(t, bin, repo, home, `{"version":2,"op":"attach"}`)
			if c.host {
				settings["executor_timeout"] = "10s"
				v = axi(t, bin, repo, home, `{"version":2,"op":"new","action_id":"host","host":{"name":"fake-host","id":"task-7"},"run_id":"`+v["run_id"].(string)+`","input_id":"`+v["input_id"].(string)+`","gate_id":"none","expected":"`+v["token"].(string)+`"}`)
			}
			call("apply", "apply", map[string]any{"settings": settings})
			call("resolve-rules", "rules", nil)
			call("prepare", "prepare", map[string]any{"intent": "Review sample change", "target": target})
			var grant map[string]any
			if c.host {
				grant = map[string]any{"grant": "round-1"}
			}
			call("review", "review", grant)
			v = waitReview(t, bin, repo, home)
			if !c.host {
				if status := runOf(t, v)["status"]; status != "paused" {
					t.Fatalf("status = %v, want paused", status)
				}
				if c.newRules {
					settings["rules"] = []string{}
					call("apply", "new-rules", map[string]any{"settings": settings})
					call("resolve-rules", "resolve-new-rules", nil)
				}
				if err := os.WriteFile(filepath.Join(root, "up"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				call("resume", "resume", nil)
				v = waitReview(t, bin, repo, home)
			} else {
				v = hostSettle(t, bin, repo, home)
			}
			review := runOf(t, v)["review"].(map[string]any)
			result, _ := review["result"].(map[string]any)
			coverage, findings, uncovered := []string{"a.txt", "b.txt"}, 1, 0
			if c.host {
				coverage, uncovered = []string{"a.txt"}, 1
				if got := v["host_result"].(map[string]any)["grant"]; got != "round-1" {
					t.Fatalf("grant = %v, want round-1", got)
				}
			}
			if c.newRules {
				findings = 0
			}
			reason, _ := review["reason"].(string)
			found, _ := result["findings"].([]any)
			unread, _ := result["uncovered"].([]any)
			calls := countLines(t, filepath.Join(root, "invocations"))["invoked"]
			if review["status"] != c.status || reason != c.reason || !slices.Equal(stringsOf(result["coverage"]), coverage) || len(found) != findings || len(unread) != uncovered || calls != c.calls {
				t.Fatalf("reviewer calls = %d, want %d; review = %v", calls, c.calls, review)
			}
		})
	}
}

func TestPipelineFollowupAfterPauseUsesTheRulesOfTheReview(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name           string
		rules          []string
		read, findings int
		kept           bool
	}{
		{name: "same-rules", rules: []string{"unslop"}, read: 1, findings: 1, kept: true},
		{name: "new-rules", rules: []string{}, read: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home, v := pipelineFixture(t, localPlan)
			root := filepath.Dir(home)
			reviewer := filepath.Join(root, "fake-pi")
			script, err := os.ReadFile(reviewer)
			if err != nil {
				t.Fatal(err)
			}
			const answer = "if mode=='docs-missing':"
			if !strings.Contains(string(script), answer) {
				t.Fatal("reviewer answer template not found")
			}
			writeExecutable(t, reviewer, strings.Replace(string(script), answer, `n=sum(1 for _ in open(root+'/review-invocations'))
if n==1:
    v.update(verdict='findings',coverage=['sample.txt'],findings=[{'id':'x','priority':'P2','origin':'policy','file':'sample.txt','start':1,'end':1,'explanation':'Changed prose is redundant','action':'Remove repetition','rule':'unslop/plain-prose','head':b['Head']}])
if n==2:
    print(json.dumps({'type':'message_end','message':{'role':'assistant','stopReason':'error','errorMessage':'503: service unavailable'}}))
    sys.exit(0)
`+answer, 1))
			settings := map[string]any{"mode": "ask", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"}
			call := func(op, action string, settings any) {
				t.Helper()
				if v = mutate(t, bin, repo, home, v, op, action, settings); v["outcome"] != "ok" {
					t.Fatalf("%s: %v", action, v)
				}
			}
			call("apply", "ask", settings)
			call("pipeline", "start", nil)
			v = waitPipeline(t, bin, repo, home)
			if status := runOf(t, v)["status"]; status != "paused" {
				t.Fatalf("status = %v, want paused", status)
			}
			settings["rules"], settings["limit"] = c.rules, 5
			call("apply", "settings-in-pause", settings)
			call("resume", "resume", nil)
			run := runOf(t, waitPipeline(t, bin, repo, home))
			if run["status"] != "locally-ready" {
				t.Fatalf("status = %v, want locally-ready", run["status"])
			}
			data, err := os.ReadFile(filepath.Join(root, "review-input.json"))
			if err != nil {
				t.Fatal(err)
			}
			var input struct{ Paths []string }
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatal(err)
			}
			result := run["review"].(map[string]any)["result"].(map[string]any)
			found, _ := result["findings"].([]any)
			coverage := stringsOf(result["coverage"])
			slices.Sort(coverage)
			calls := countLines(t, filepath.Join(root, "review-invocations"))["review"]
			if len(input.Paths) != c.read || len(found) != c.findings || !slices.Equal(coverage, []string{"README.md", "sample.txt"}) || calls != 3 {
				t.Errorf("last pass read %v, want %d paths; %d findings, want %d; coverage = %v; calls = %d, want 3", input.Paths, c.read, len(found), c.findings, coverage, calls)
			}
			store, err := load(home)
			if err != nil {
				t.Fatal(err)
			}
			stored := store.Runs[run["id"].(string)]
			if body := pullRequestBody(stored.Pipeline, stored.Candidate, stored.Findings); strings.Contains(body, "Changed prose is redundant") != c.kept {
				t.Errorf("PR text names the first pass finding = %t, want %t:\n%s", !c.kept, c.kept, body)
			}
		})
	}
}
