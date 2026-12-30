package engine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/daemonutil"
	"github.com/Thanhbinh1905/greenhouse/internal/forge"
)

func TestReviewStageFailsWhenSplitPathIsUncoveredBesideBinarySkip(t *testing.T) {
	review := &Execution{ID: "review", Paths: []string{"big.go", "image.png"}}
	r := &Run{
		Status:  "running",
		Configs: []Snapshot{{Settings: Settings{Limit: 4}}},
		Review:  review,
		Pipeline: &Pipeline{
			Status: "running",
			Stages: []StageResult{{Name: "review", Status: "running"}},
			Active: &Step{ID: "review", Stage: "review", Kind: "review"},
		},
	}
	outcome := reviewOutcome{Status: "partial-review", Result: &Verdict{
		Verdict: "partial", Coverage: []string{"big.go"},
		Uncovered: []UncoveredPath{{Path: "big.go", Reason: "prompt_budget"}, {Path: "image.png", Reason: skipBinary}},
	}}
	if err := completeStep(r, stepOutcome{Step: "review", reviewOutcome: outcome}); err != nil {
		t.Fatal(err)
	}
	stage := r.Pipeline.stage("review")
	if stage.Status != "failed" || !strings.Contains(stage.Reason, "big.go") {
		t.Fatalf("review stage = %+v; want failed with big.go named", stage)
	}
}

func TestConventionalPullTitle(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ intent, want string }{
		{"", "chore: validated candidate"},
		{"Add a sample feature", "feat: Add a sample feature"},
		{"fix(api): reject expired tokens", "fix(api): reject expired tokens"},
		{"Add\nmultiple lines", "feat: Add multiple lines"},
	} {
		if got := conventionalPullTitle(c.intent); got != c.want || !validPullTitle(got) {
			t.Errorf("conventionalPullTitle(%q) = %q, want %q", c.intent, got, c.want)
		}
	}
	for _, title := range []string{"Bad title", "feat:", "feat: " + strings.Repeat("x", 201), "feat: two\nlines"} {
		if validPullTitle(title) {
			t.Errorf("validPullTitle(%q) = true", title)
		}
	}
}

const fullReviewer = `#!/usr/bin/python3
import json,sys,os,re
if '--list-models' in sys.argv:
    print('provider model context')
    print('fixture model 128K')
    print('openai gpt-5.6-luna 128K')
    sys.exit(0)
root=os.path.dirname(__file__)
raw=sys.stdin.read()
b=json.JSONDecoder().raw_decode(raw)[0]
if b['Intent'].startswith('Independently verify'):
    provider,model=sys.argv[sys.argv.index('--model')+1].split('/',1)
    v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'],'findings':[{'id':'x','priority':'P1','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Sample is wrong','action':'Fix the sample','rule':'','head':b['Head']}]}
    print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':provider,'model':model,'stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
    print(json.dumps({'type':'agent_settled','aborted':False}))
    sys.exit(0)
with open(root+'/review-invocations','a') as f: f.write('review\n')
with open(root+'/review-input.json','w') as f: json.dump(b,f,separators=(',',':'))
mode=open(root+'/review-mode').read().strip() if os.path.exists(root+'/review-mode') else 'clean'
v={'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[],'documentation':{'status':'not-needed','reason':'no public behavior changed'}}
if mode=='docs-missing':
    v['documentation']={'status':'missing','reason':'README does not describe the new sample'}
if mode=='findings':
    v['verdict']='findings'
    v['findings']=[{'id':'x','priority':'P1','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Sample is wrong','action':'Fix the sample','rule':'','head':b['Head']}]
if mode=='p2':
    v['verdict']='findings'
    v['findings']=[{'id':'x','priority':'P2','origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':'Sample has a workaround edge case','action':'Improve edge case handling','rule':'','head':b['Head']}]
if mode=='mixed':
    v['verdict']='findings'
    v['findings']=[{'id':'x','priority':p,'origin':'correctness','file':'sample.txt','start':1,'end':1,'explanation':e,'action':'Fix the sample','rule':'','head':b['Head']} for p,e in [('P1','Sample is wrong'),('P2','Sample is vague'),('P3','Sample could be shorter')]]
    v['findings'][1].update(origin='policy',rule='unslop/plain-prose')
    v['findings'][2].update(file='README.md')
if b.get('Responses') or b.get('PriorFindings'):
    check=open(root+'/review-check').read().strip() if os.path.exists(root+'/review-check') else 'confirmed'
    v['resolutions']=[]
    prior={p['id']:p for p in b.get('PriorFindings',[])}
    for response in b.get('Responses',[]):
        prior.setdefault(response['finding'],{})
    for finding, item in prior.items():
        item_check='rejected' if item.get('priority') in ('P2','P3') else check
        if item_check == 'none':
            continue
        resolution={'finding':finding,'check':item_check,'reason':'checked against the candidate'}
        if item_check == 'confirmed':
            response=next((r for r in b.get('Responses',[]) if r['finding']==finding),None)
            resolution.update(kind='fixed' if response is None or response['response']=='fixed' else ('deferred' if response['response']=='deferred' else 'not-a-problem'),file=item.get('file','sample.txt'),start=item.get('start',1),end=item.get('end',1))
            if resolution['kind']=='fixed':
                # A fix is shown on changed lines: the last line the diff adds to the finding's file.
                hunks=re.findall(r'^@@ -\S+ \+(\d+)(?:,(\d+))?',raw.split('+++ b/'+resolution['file']+'\n')[-1].split('\ndiff --git ')[0],re.M) if '+++ b/'+resolution['file']+'\n' in raw else []
                if hunks:
                    resolution['start']=resolution['end']=int(hunks[-1][0])+int(hunks[-1][1] or 1)-1
        v['resolutions'].append(resolution)
provider,model=sys.argv[sys.argv.index('--model')+1].split('/',1)
print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':provider,'model':model,'stopReason':'stop','content':[{'type':'text','text':json.dumps(v)}]}}))
print(json.dumps({'type':'agent_settled','aborted':False}))
`

var gateCommand = `#!/usr/bin/python3
import os,sys
root=os.path.dirname(__file__)
name=sys.argv[1]
with open(root+'/commands.log','a') as f: f.write(name+'\n')
if os.path.exists(root+'/block-'+name):
    import time
    while os.path.exists(root+'/block-'+name):
        time.sleep(0.01)
elif os.path.exists(root+'/sleep-'+name):
    import time
    time.sleep(float(open(root+'/sleep-'+name).read()))
if os.path.exists(root+'/kill-'+name):
    import signal
    ` + runnerKillChild("os.getppid()", "len(args)>2 and args[1]==\"_run-child\" and os.path.basename(args[0])==\"greenhouse\"") + `
required=root+'/require-'+name
if os.path.exists(required):
    want=open(required).read()
    got=open('sample.txt').read()
    if got!=want:
        print('FAIL '+name+': sample.txt is '+repr(got))
        sys.exit(1)
print('ok '+name)
`

const gateFixer = `#!/usr/bin/python3
import json,sys,os
root=os.path.dirname(__file__)
b=json.load(sys.stdin)
with open(root+'/fix-invocations','a') as f: f.write(b['Stage']+'\n')
with open(root+'/fix-input.json','w') as f: json.dump(b,f)
def staged(name):
    for candidate in [root+'/fix-'+name+'-'+b['Stage'], root+'/fix-'+name]:
        if os.path.exists(candidate):
            return candidate
target=open(staged('content')).read() if staged('content') else 'repaired\n'
path=open(root+'/fix-path').read() if os.path.exists(root+'/fix-path') else 'sample.txt'
if os.path.exists(root+'/fix-fail'):
    sys.exit(1)
if staged('then-review'):
    open(root+'/review-mode','w').write(open(staged('then-review')).read())
response=open(root+'/fix-response').read().strip() if os.path.exists(root+'/fix-response') else 'fixed'
if staged('then-response'):
    open(root+'/fix-response','w').write(open(staged('then-response')).read())
if os.path.exists(root+'/fix-escalate'):
    answer=json.dumps({'escalate':open(root+'/fix-escalate').read(),'reason':'the correct repair changes the requested behavior'})
    print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':answer}]}}))
    print(json.dumps({'type':'agent_settled','aborted':False}))
    sys.exit(0)
def respond():
    if not b.get('Selected') or response=='missing':
        return
    items=[]
    for f in b['Selected']:
        item={'finding':f['id'],'response':response,'reason':'answered by the fixture fixer'}
        if response=='deferred':
            item['authority']=b['Authorities'][0]['id'] if b.get('Authorities') else 'none'
        items.append(item)
    print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'stop','content':[{'type':'text','text':json.dumps({'responses':items})}]}}))
    print(json.dumps({'type':'agent_settled','aborted':False}))
if b.get('Selected') and response in ('disputed','deferred'):
    respond()
    sys.exit(0)
if os.path.exists(root+'/fix-extra'):
    extra=open(root+'/fix-extra').read()
    os.makedirs(os.path.dirname(extra) or '.', exist_ok=True)
    with open(extra,'w') as f: f.write('added\n')
if os.path.exists(root+'/fix-remove'):
    os.remove(open(root+'/fix-remove').read())
if target=='DELETE':
    os.remove(path)
elif target=='APPEND':
    with open(path,'a') as f: f.write('x\n')
else:
    with open(path,'w') as f: f.write(target)
respond()
`

func countLines(t *testing.T, path string) map[string]int {
	t.Helper()
	counts := map[string]int{}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(b)) {
		counts[line]++
	}
	return counts
}

func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0700); err != nil {
		t.Fatal(err)
	}
}

func writePrivateJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeConfigBytes(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func writeConfigBytes(path string, data []byte, perm os.FileMode) error {
	if has(configFiles, filepath.Base(path)) && !strings.Contains(string(data), `"version"`) {
		head := `{"version":2,`
		if filepath.Base(path) == "pipeline.json" {
			head += `"budget_unit":"rounds",`
		}
		body := strings.TrimPrefix(strings.TrimSpace(string(data)), "{")
		if strings.TrimSpace(body) == "}" {
			head = strings.TrimSuffix(head, ",")
		}
		data = []byte(head + body)
	}
	if filepath.Base(path) == "backends.json" && !strings.Contains(string(data), `"writable"`) {
		root, _ := json.Marshal(filepath.Dir(filepath.Dir(path)))
		data = []byte(strings.Replace(string(data), "{", `{"writable":{"reviewer":[`+string(root)+`],"fixer":[`+string(root)+`]},`, 1))
		data = []byte(strings.Replace(string(data), ",}", "}", 1))
	}
	if name := filepath.Base(path); name == "reviewer.json" || name == "fixer.json" {
		var cfg struct {
			Executable string `json:"executable"`
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return err
		}
		if cfg.Executable != "" {
			root := filepath.Dir(filepath.Dir(path))
			native := filepath.Join(root, "native-bin")
			if err := os.MkdirAll(native, 0700); err != nil {
				return err
			}
			role := "reviewer"
			if name == "fixer.json" {
				role = "fixer"
			}
			if err := os.WriteFile(filepath.Join(native, role), []byte(cfg.Executable), 0600); err != nil {
				return err
			}
			script := `#!/usr/bin/python3
import os,sys
root=os.path.dirname(__file__)
role='fixer' if any('read,edit,write' in x for x in sys.argv) else 'reviewer'
with open(root+'/'+role) as f: target=f.read()
os.execv(target,[target]+sys.argv[1:])
`
			if err := os.WriteFile(filepath.Join(native, "pi"), []byte(script), 0700); err != nil {
				return err
			}
		}
	}
	return os.WriteFile(path, data, perm)
}

// allowFixtureWrites lets fake agents record invocations beside the state
// directory, which OS confinement would otherwise deny.
func allowFixtureWrites(t *testing.T, home string) {
	t.Helper()
	path := filepath.Join(home, "backends.json")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(home, 0700); err != nil {
			t.Fatal(err)
		}
		if err = writeConfigBytes(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func installPipelineProvider(t *testing.T, home string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]string{{"id": "model"}, {"id": "gpt-5.6-luna"}}})
	}))
	t.Cleanup(server.Close)
	allowFixtureWrites(t, home)
	writePrivateJSON(t, filepath.Join(home, "providers.json"), TrustedProviderConfig{Providers: map[string]ProviderConfig{"fixture": {BaseURL: server.URL, APIKeyEnv: "GREENHOUSE_TEST_PROVIDER_KEY", API: "openai-completions"}, "openai": {BaseURL: server.URL, APIKeyEnv: "GREENHOUSE_TEST_PROVIDER_KEY", API: "openai-completions"}}})
}

func pipelineFixture(t *testing.T, plan func(root string) map[string]any) (string, string, string, map[string]any) {
	return pipelineFixtureWithIntent(t, plan, nil, "Change the sample")
}

func pipelineFixtureWithChanges(t *testing.T, plan func(root string) map[string]any, change func(repo string)) (string, string, string, map[string]any) {
	return pipelineFixtureWithIntent(t, plan, change, "Change the sample")
}

func pipelineFixtureWithIntent(t *testing.T, plan func(root string) map[string]any, change func(repo string), intent string) (string, string, string, map[string]any) {
	t.Helper()
	bin, repo, home := fixture(t)
	root := filepath.Dir(home)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Sample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(repo)
	}
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(root, "fake-pi"), fullReviewer)
	writeExecutable(t, filepath.Join(root, "gate"), gateCommand)
	writeExecutable(t, filepath.Join(root, "fake-fixer"), gateFixer)
	writePrivateJSON(t, filepath.Join(home, "reviewer.json"), ReviewerConfig{Executable: filepath.Join(root, "fake-pi"), Model: "fixture/model"})
	writePrivateJSON(t, filepath.Join(home, "fixer.json"), map[string]any{"executable": filepath.Join(root, "fake-fixer"), "model": "fixture/model", "name": "Test", "email": "test@example.invalid", "checks": [][]string{{"/usr/bin/true"}}})
	installPipelineProvider(t, home)
	writePrivateJSON(t, filepath.Join(home, "pipeline.json"), plan(root))
	v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	v = mutate(t, bin, repo, home, v, "apply", "full", map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"})
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": v["gate_id"], "action_id": "prepare", "intent": intent, "target": target}
	b, _ := json.Marshal(q)
	v = axi(t, bin, repo, home, string(b))
	if v["outcome"] != "ok" {
		t.Fatal(v)
	}
	t.Cleanup(func() { logStoppedPipelines(t, home) })
	return bin, repo, home, v
}

func logStoppedPipelines(t *testing.T, home string) {
	if !t.Failed() {
		return
	}
	store, err := load(home)
	if err != nil {
		t.Logf("read the stopped pipeline: %v", err)
		return
	}
	for _, r := range store.Runs {
		if p := r.Pipeline; p != nil && p.Failed != "" {
			t.Logf("pipeline %s stopped at stage %s (%s): %s", r.ID, p.Failed, p.Status, p.Reason)
			for st, i := p.stage(p.Failed), 0; st != nil && i < len(st.Commands); i++ {
				if c := st.Commands[i]; c.Status != "passed" {
					t.Logf("%s %s: %s; output: %s", strings.Join(DisplayArgs(c.Args), " "), c.Status, c.Log, c.Output)
				}
			}
		}
	}
}

func gateArgv(root, name string) []string { return []string{filepath.Join(root, "gate"), name} }

func waitPipeline(t *testing.T, bin, repo, home string) map[string]any {
	return waitInspect(t, bin, repo, home, testWaitDeadline(t), 20*time.Millisecond, func(run map[string]any) bool {
		return run["status"] != "running" && run["status"] != "cancelling"
	}, "pipeline did not settle before the package deadline")
}

func stageOf(t *testing.T, v map[string]any, name string) map[string]any {
	t.Helper()
	p, ok := runOf(t, v)["pipeline"].(map[string]any)
	if !ok {
		t.Fatalf("no pipeline: %v", v)
	}
	for _, s := range p["stages"].([]any) {
		if stage := s.(map[string]any); stage["name"] == name {
			return stage
		}
	}
	t.Fatalf("no stage %s: %v", name, p)
	return nil
}

func TestRepositoryPipelinePlanRequiresTrustAndRunsPerRepository(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"alpha", "beta"} {
		t.Run(name, func(t *testing.T) {
			bin, repo, home, v := pipelineFixture(t, func(root string) map[string]any {
				return map[string]any{"name": name, "email": "test@example.invalid", "test": [][]string{gateArgv(root, name)}, "lint": [][]string{gateArgv(root, name+"-lint")}, "not_applicable": map[string]string{"docs": "no documentation"}, "grants": []map[string]any{{"authority": "add-files", "stages": []string{"test"}, "paths": []string{"testdata/"}, "reason": "test fixtures"}}}
			})
			root := filepath.Dir(home)
			target := runOf(t, v)["target"]
			userPlan := filepath.Join(home, "pipeline.json")
			repoPlan := filepath.Join(repo, ".greenhouse-pipeline.json")
			userPlanBytes, err := os.ReadFile(userPlan)
			if err != nil {
				t.Fatal(err)
			}
			var legacyPlan map[string]any
			if err := json.Unmarshal(userPlanBytes, &legacyPlan); err != nil {
				t.Fatal(err)
			}
			legacyPlan["pull_title"] = "feat: ignored repository title"
			userPlanBytes, err = json.Marshal(legacyPlan)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(repoPlan, userPlanBytes, 0644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "commands.log"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			status := repositoryOf(t, axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`))
			if status["pipeline_status"] != "ignored" {
				t.Fatalf("untrusted plan status = %v", status)
			}
			v = mutate(t, bin, repo, home, v, "new", "new-before-trust", nil)
			v = mutate(t, bin, repo, home, v, "apply", "full-plan", map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"})
			prepare := func(action string) map[string]any {
				q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": v["gate_id"], "action_id": action, "intent": "Change the sample", "target": target}
				b, _ := json.Marshal(q)
				return axi(t, bin, repo, home, string(b))
			}
			if got := prepare("prepare-untrusted-plan"); got["outcome"] != "refused" {
				t.Fatalf("untrusted repository plan was admitted: %v", got)
			}
			trusted := act(t, bin, repo, home, v, "trust", "trust-repository-plan", map[string]any{"digest": status["pipeline_digest"]})
			if trusted["outcome"] != "ok" {
				t.Fatalf("trust repository plan: %v", trusted)
			}
			v = trusted
			q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": v["gate_id"], "action_id": "prepare-repo-plan", "intent": "Change the sample", "target": target}
			b, _ := json.Marshal(q)
			v = axi(t, bin, repo, home, string(b))
			if v["outcome"] != "ok" {
				t.Fatal(v)
			}
			plan := runOf(t, v)["pipeline"].(map[string]any)["plan"].(map[string]any)
			if plan["name"] != name {
				t.Fatalf("wrong repository plan: %v", plan)
			}
			pipeline := runOf(t, v)["pipeline"].(map[string]any)
			if pipeline["plan_sources"].(map[string]any)["test"] != "trusted repository pipeline plan" || pipeline["grants"].([]any)[0].(map[string]any)["source"] != ".greenhouse-pipeline.json" {
				t.Fatalf("repository sources missing: %v", pipeline)
			}
			mutate(t, bin, repo, home, v, "pipeline", "run-own-commands", nil)
			done := waitPipeline(t, bin, repo, home)
			if got := countLines(t, filepath.Join(root, "commands.log")); got[name] != 1 || got[name+"-lint"] != 1 {
				t.Fatalf("repository-specific commands did not run: %v; pipeline: %v", got, runOf(t, done)["pipeline"])
			}
			changedPlan, _ := json.Marshal(map[string]any{"version": 2, "budget_unit": "rounds", "name": "changed-" + name, "email": "test@example.invalid", "test": [][]string{gateArgv(root, name)}, "lint": [][]string{gateArgv(root, name+"-lint")}, "not_applicable": map[string]string{"docs": "no documentation"}})
			if err := os.WriteFile(repoPlan, changedPlan, 0644); err != nil {
				t.Fatal(err)
			}
			v = mutate(t, bin, repo, home, done, "new", "new-after-plan-change", nil)
			v = mutate(t, bin, repo, home, v, "apply", "full-after-plan-change", map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"})
			q = map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": v["gate_id"], "action_id": "prepare-changed-plan", "intent": "Change the sample", "target": runOf(t, v)["submitted"].(map[string]any)["head"]}
			b, _ = json.Marshal(q)
			if got := axi(t, bin, repo, home, string(b)); got["outcome"] != "refused" {
				t.Fatalf("changed plan was admitted without trust: %v", got)
			}

		})
	}
}

func TestFullPipelineCommandStagesDispatchNoAgent(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "fixture repository publishes no documentation"}}
	})
	root := filepath.Dir(home)
	v = mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	if v["outcome"] != "ok" {
		t.Fatal(v)
	}
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	if run["status"] != "needs-decision" || stageOf(t, done, "push")["status"] != "unconfigured" {
		t.Fatalf("pipeline passed without trusted delivery settings: %v", run["pipeline"])
	}
	if _, err := time.Parse(time.RFC3339, run["started_at"].(string)); err != nil {
		t.Fatalf("run started_at is not RFC 3339: %v", run["started_at"])
	}
	for _, name := range []string{"intent", "sync", "review", "test", "lint"} {
		stage := stageOf(t, done, name)
		if _, err := time.Parse(time.RFC3339, stage["started_at"].(string)); err != nil {
			t.Fatalf("stage %s started_at is not RFC 3339: %v", name, stage)
		}
		if _, err := time.Parse(time.RFC3339, stage["finished_at"].(string)); err != nil {
			t.Fatalf("stage %s finished_at is not RFC 3339: %v", name, stage)
		}
	}
	for _, name := range []string{"docs", "push", "pr", "ci"} {
		stage := stageOf(t, done, name)
		if stage["started_at"] != nil || stage["finished_at"] != nil {
			t.Fatalf("unstarted stage %s has timestamps: %v", name, stage)
		}
	}
	want := map[string]string{"intent": "passed", "sync": "passed", "review": "passed", "test": "passed", "docs": "not-applicable", "lint": "passed", "push": "unconfigured", "pr": "pending", "ci": "pending"}
	for name, status := range want {
		if got := stageOf(t, done, name)["status"]; got != status {
			t.Fatalf("stage %s = %v, want %s", name, got, status)
		}
	}
	if reason := stageOf(t, done, "docs")["reason"]; reason != "fixture repository publishes no documentation" {
		t.Fatalf("not-applicable reason lost: %v", reason)
	}
	test := stageOf(t, done, "test")
	commands := test["commands"].([]any)
	if len(commands) != 1 {
		t.Fatal(test)
	}
	command := commands[0].(map[string]any)
	if command["exit"] != float64(0) || command["executable_digest"] == "" || !strings.Contains(command["output"].(string), "ok test") || test["candidate"] != run["candidate"] || test["inputs"] == "" {
		t.Fatalf("command evidence incomplete: %v", test)
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] != 1 {
		t.Fatalf("review invocations %v", got)
	}
	if got := countLines(t, filepath.Join(root, "fix-invocations")); len(got) != 0 {
		t.Fatalf("command stages dispatched a fixer: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 1 || got["lint"] != 1 {
		t.Fatalf("configured commands did not each run once: %v", got)
	}
	if run["review_used"] != float64(1) || run["pipeline"].(map[string]any)["repair_used"] != float64(0) {
		t.Fatal(run)
	}
}

func TestMissingCommandBlocksAsUnconfigured(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "not_applicable": map[string]string{"docs": "no documentation"}}
	})
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	lint := stageOf(t, done, "lint")
	if run["status"] != "needs-decision" || lint["status"] != "unconfigured" || run["pipeline"].(map[string]any)["failed"] != "lint" {
		t.Fatalf("missing lint command did not block: %v", run["pipeline"])
	}
	blocked := strings.Join(func() []string {
		var out []string
		for _, b := range done["blocked"].([]any) {
			out = append(out, b.(string))
		}
		return out
	}(), "\n")
	if !strings.Contains(blocked, "pipeline stopped at lint") {
		t.Fatal(blocked)
	}
	again := mutate(t, bin, repo, home, done, "pipeline", "continue", nil)
	if again["outcome"] != "ok" {
		t.Fatal(again)
	}
	again = waitPipeline(t, bin, repo, home)
	if runOf(t, again)["status"] != "needs-decision" || stageOf(t, again, "lint")["status"] != "unconfigured" {
		t.Fatal(again)
	}
	root := filepath.Dir(home)
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 1 {
		t.Fatalf("continue reran current evidence: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] != 1 {
		t.Fatalf("continue reran review: %v", got)
	}
}

func TestPassingDocBuildDoesNotProveDocumentation(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, func(root string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "docs": [][]string{gateArgv(root, "docs")}, "lint": [][]string{gateArgv(root, "lint")}}
	})
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "review-mode"), []byte("docs-missing"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	docs := stageOf(t, done, "docs")
	if runOf(t, done)["status"] != "needs-decision" || docs["status"] != "failed" || !strings.Contains(docs["reason"].(string), "README does not describe the new sample") {
		t.Fatalf("doc impact not enforced: %v", docs)
	}
	if got := countLines(t, filepath.Join(root, "fix-invocations")); len(got) != 0 {
		t.Fatalf("unauthorized docs repair dispatched: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["lint"] != 0 {
		t.Fatalf("pipeline advanced past failed docs: %v %v", got, runOf(t, done)["pipeline"])
	}
}

func repairPlan(root string) map[string]any {
	return map[string]any{"name": "Test", "email": "test@example.invalid", "test": [][]string{gateArgv(root, "test")}, "lint": [][]string{gateArgv(root, "lint")}, "not_applicable": map[string]string{"docs": "no documentation"}, "repairs": []string{"test"}, "repair_limit": 2}
}

func TestGateRepairRerunsReviewAndGates(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "require-test"), []byte("repaired\n"), 0600); err != nil {
		t.Fatal(err)
	}
	submitted := runOf(t, v)["submitted"].(map[string]any)["head"]
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	p := run["pipeline"].(map[string]any)
	if run["status"] != "needs-decision" || stageOf(t, done, "push")["status"] != "unconfigured" {
		t.Fatalf("repair did not stop at unconfigured delivery: %v", p)
	}
	if run["candidate"] == submitted || p["repair_used"] != float64(1) || run["review_used"] != float64(2) || run["repair_used"] != float64(0) {
		t.Fatalf("budgets or candidate identity wrong: %v", run)
	}
	for _, name := range []string{"review", "test", "lint"} {
		if st := stageOf(t, done, name); st["status"] != "passed" || st["candidate"] != run["candidate"] {
			t.Fatalf("stage %s evidence not rerun for repaired candidate: %v", name, st)
		}
	}
	if st := stageOf(t, done, "test"); st["repairs"] != float64(1) || st["runs"] != float64(2) {
		t.Fatal(st)
	}
	if got := countLines(t, filepath.Join(root, "fix-invocations")); got["test"] != 1 {
		t.Fatalf("fixer invocations %v", got)
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] != 2 {
		t.Fatalf("review not rerun after repair: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 2 || got["lint"] != 1 {
		t.Fatalf("gates not rerun exactly once after repair: %v", got)
	}
	reviews := p["reviews"].([]any)
	if len(reviews) != 1 || reviews[0].(map[string]any)["rules"].(map[string]any)["candidate"] != submitted {
		t.Fatalf("superseded review evidence not retained: %v", reviews)
	}
	repair := p["repairs"].([]any)[0].(map[string]any)
	if repair["stage"] != "test" || repair["base"] != submitted || repair["head"] != run["candidate"] {
		t.Fatal(repair)
	}
	if head := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")); head != submitted {
		t.Fatalf("source moved before handback: %s", head)
	}
	if mutate(t, bin, repo, home, done, "new", "new-before-handback", nil)["outcome"] != "refused" {
		t.Fatal("unpublished pipeline custody allowed New run")
	}
	if err := os.WriteFile(filepath.Join(repo, "dirty"), []byte("preserved"), 0600); err != nil {
		t.Fatal(err)
	}
	refused := mutate(t, bin, repo, home, done, "handback", "dirty-handback", nil)
	if refused["outcome"] != "refused" || !strings.Contains(refused["error"].(string), "CI-ready") {
		t.Fatal(refused)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "dirty")); string(b) != "preserved" {
		t.Fatal("dirty source work changed")
	}
	if strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")) != submitted {
		t.Fatal("blocked delivery changed the source branch")
	}
}

func TestGateRepairFailuresAreBounded(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "require-test"), []byte("repaired\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix-content"), []byte("APPEND"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	test := stageOf(t, done, "test")
	if run["status"] != "needs-decision" || test["status"] != "failed" || !strings.Contains(test["reason"].(string), "gate repair budget exhausted (2/2)") {
		t.Fatalf("failure not bounded: %v", run["pipeline"])
	}
	if !strings.Contains(test["commands"].([]any)[0].(map[string]any)["output"].(string), "FAIL test") {
		t.Fatalf("diagnostics missing at failed stage: %v", test)
	}
	if got := countLines(t, filepath.Join(root, "fix-invocations")); got["test"] != 2 {
		t.Fatalf("fixer invocations %v", got)
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 3 || got["lint"] != 0 {
		t.Fatalf("commands %v", got)
	}
	mutate(t, bin, repo, home, done, "pipeline", "continue", nil)
	again := waitPipeline(t, bin, repo, home)
	if got := countLines(t, filepath.Join(root, "fix-invocations")); got["test"] != 2 || runOf(t, again)["pipeline"].(map[string]any)["repair_used"] != float64(2) {
		t.Fatalf("continue exceeded repair budget: %v", got)
	}
}

func TestRepairedHeadStaysUnreviewedUntilReviewPasses(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "require-test"), []byte("repaired\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix-then-review"), []byte("findings"), 0600); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "apply", "no-room-for-finding-repair", map[string]any{"mode": "auto", "preset": "full", "limit": 3, "rules": []string{"unslop"}})
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	if run["status"] != "needs-decision" || stageOf(t, done, "review")["status"] != "needs-decision" {
		t.Fatalf("review findings on repaired head did not park: %v", run["pipeline"])
	}
	if st := stageOf(t, done, "test"); st["status"] != "repaired-unreviewed" {
		t.Fatalf("repaired stage shown as %v", st["status"])
	}
	if len(run["findings"].([]any)) != 1 {
		t.Fatal(run["findings"])
	}
}

func TestRestartPreservesStageStateWithoutDuplicateWork(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "require-test"), []byte("repaired\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix-content"), []byte("APPEND"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	parked := waitPipeline(t, bin, repo, home)
	before := countLines(t, filepath.Join(root, "commands.log"))
	stopDaemon(t, home)
	reattached := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	a, _ := json.Marshal(runOf(t, parked)["pipeline"])
	b, _ := json.Marshal(runOf(t, reattached)["pipeline"])
	if string(a) != string(b) || runOf(t, reattached)["review_used"] != runOf(t, parked)["review_used"] || reattached["token"] != parked["token"] {
		t.Fatalf("restart changed parked pipeline state:\n%s\n%s", a, b)
	}
	time.Sleep(300 * time.Millisecond)
	if after := countLines(t, filepath.Join(root, "commands.log")); after["test"] != before["test"] || after["lint"] != before["lint"] {
		t.Fatalf("reattach executed work: %v %v", before, after)
	}
	if got := countLines(t, filepath.Join(root, "fix-invocations")); got["test"] != 2 {
		t.Fatalf("reattach dispatched a fixer: %v", got)
	}
}

func TestRestartDuringCommandAdoptsRecordedOutcome(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "sleep-test"), []byte("1.5"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && countLines(t, filepath.Join(root, "commands.log"))["test"] == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if err := daemonutil.KillDaemon(home); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	recovered := waitLeave(t, bin, repo, home, "recovery-required")
	run := runOf(t, recovered)
	if run["status"] != "parked" || stageOf(t, recovered, "test")["status"] != "passed" || run["review_used"] != float64(1) || !hasEvent(run, "reconciled") {
		t.Fatalf("orphaned command outcome not adopted: %v", run)
	}
	if commands := stageOf(t, recovered, "test")["commands"].([]any); len(commands) != 1 || !strings.Contains(commands[0].(map[string]any)["output"].(string), "ok test") {
		t.Fatalf("adopted command evidence missing: %v", commands)
	}
	if actions := fmt.Sprint(recovered["actions"]); !strings.Contains(actions, "pipeline") {
		t.Fatalf("adopted run must wait for an explicit continue: %v", actions)
	}
	time.Sleep(300 * time.Millisecond)
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 1 || got["lint"] != 0 {
		t.Fatalf("restart retried or advanced work: %v", got)
	}
	mutate(t, bin, repo, home, recovered, "pipeline", "continue-after-adoption", nil)
	waitPipeline(t, bin, repo, home)
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 1 || got["lint"] != 1 {
		t.Fatalf("continue reran adopted work: %v", got)
	}
}

func conflictFixture(t *testing.T, env ...string) (string, string, string, string, string, string, map[string]any) {
	t.Helper()
	bin, repo, home := fixture(t)
	root := filepath.Dir(home)
	base := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "-q", "-b", "target")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("target side\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "target")
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "-q", "main")
	if strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")) != base {
		t.Fatal("fixture branch")
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("review me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	submitted := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(root, "fake-pi"), fullReviewer)
	writeExecutable(t, filepath.Join(root, "gate"), gateCommand)
	writeExecutable(t, filepath.Join(root, "fake-fixer"), gateFixer)
	writePrivateJSON(t, filepath.Join(home, "reviewer.json"), ReviewerConfig{Executable: filepath.Join(root, "fake-pi"), Model: "fixture/model"})
	writePrivateJSON(t, filepath.Join(home, "fixer.json"), map[string]any{"executable": filepath.Join(root, "fake-fixer"), "model": "fixture/model", "name": "Test", "email": "test@example.invalid", "checks": [][]string{{"/usr/bin/true"}}})
	installPipelineProvider(t, home)
	writePrivateJSON(t, filepath.Join(home, "pipeline.json"), repairPlan(root))
	v := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`, env...)
	v = mutate(t, bin, repo, home, v, "apply", "full", map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}, "reviewer_backend": "pi", "reviewer_model": "fixture/model", "fixer_backend": "pi", "fixer_model": "fixture/model"})
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": v["gate_id"], "action_id": "prepare", "intent": "Change the sample", "target": target}
	b, _ := json.Marshal(q)
	v = axi(t, bin, repo, home, string(b))
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	parked := waitPipeline(t, bin, repo, home)
	return bin, repo, home, root, target, submitted, parked
}

func TestTargetConflictBecomesGatedFixerAction(t *testing.T) {
	t.Parallel()
	bin, repo, home, root, target, submitted, parked := conflictFixture(t)
	run := runOf(t, parked)
	p := run["pipeline"].(map[string]any)
	if run["status"] != "needs-decision" || stageOf(t, parked, "sync")["status"] != "needs-decision" || parked["gate_id"] == "none" {
		t.Fatalf("conflict not gated: %v", p)
	}
	if conflict := p["conflict"].([]any); len(conflict) != 1 || conflict[0] != "sample.txt" {
		t.Fatal(conflict)
	}
	if got := countLines(t, filepath.Join(root, "fix-invocations")); len(got) != 0 {
		t.Fatalf("conflict dispatched a fixer before authorization: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); len(got) != 0 {
		t.Fatalf("review ran against an unsynchronized candidate: %v", got)
	}
	stale := map[string]any{}
	for k, val := range parked {
		stale[k] = val
	}
	stale["gate_id"] = "none"
	if mutate(t, bin, repo, home, stale, "resolve-conflict", "stale-gate", nil)["outcome"] != "refused" {
		t.Fatal("conflict resolution accepted without the gate identity")
	}
	resolved := mutate(t, bin, repo, home, parked, "resolve-conflict", "resolve", nil)
	if resolved["outcome"] != "ok" {
		t.Fatal(resolved)
	}
	done := waitPipeline(t, bin, repo, home)
	run = runOf(t, done)
	if run["status"] != "needs-decision" || stageOf(t, done, "push")["status"] != "unconfigured" || run["pipeline"].(map[string]any)["repair_used"] != float64(1) {
		t.Fatalf("resolved conflict did not converge: %v", run["pipeline"])
	}
	worktree := run["pipeline"].(map[string]any)["worktree"].(string)
	parents := strings.Fields(git(t, worktree, "rev-list", "--parents", "-n", "1", "HEAD"))
	if len(parents) != 3 || parents[0] != run["candidate"] || parents[1] != submitted || parents[2] != target {
		t.Fatalf("target sync rewrote history instead of merging: %v", parents)
	}
	if head := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")); head != submitted {
		t.Fatalf("source changed without handback: %s", head)
	}
}

func TestChangedInputsInvalidateOnlyAffectedEvidence(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	ready := waitPipeline(t, bin, repo, home)
	if runOf(t, ready)["status"] != "needs-decision" {
		t.Fatal(runOf(t, ready)["pipeline"])
	}
	raised := mutate(t, bin, repo, home, ready, "apply", "raise-limit", map[string]any{"mode": "ask", "preset": "full", "limit": 7, "rules": []string{"unslop"}})
	if raised["outcome"] != "ok" || stageOf(t, raised, "review")["status"] != "passed" || runOf(t, raised)["pipeline"].(map[string]any)["status"] == "ci-ready" {
		t.Fatalf("a mode or limit change invalidated review evidence: %v", runOf(t, raised)["pipeline"])
	}
	changed := mutate(t, bin, repo, home, raised, "apply", "change-rules", map[string]any{"mode": "auto", "preset": "full", "limit": 7, "rules": []string{"unslop", "no-comments"}})
	if changed["outcome"] != "ok" || runOf(t, changed)["status"] == "ci-ready" || runOf(t, changed)["pipeline"].(map[string]any)["status"] == "ci-ready" {
		t.Fatalf("configuration change kept CI readiness: %v", runOf(t, changed)["pipeline"])
	}
	if stageOf(t, changed, "review")["status"] != "stale" || stageOf(t, changed, "test")["status"] != "passed" {
		t.Fatalf("invalidation not limited to declared inputs: %v", runOf(t, changed)["pipeline"])
	}
	mutate(t, bin, repo, home, changed, "pipeline", "continue", nil)
	done := waitPipeline(t, bin, repo, home)
	if runOf(t, done)["status"] != "needs-decision" {
		t.Fatal(runOf(t, done)["pipeline"])
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] != 2 {
		t.Fatalf("changed configuration did not rerun review: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 1 || got["lint"] != 1 {
		t.Fatalf("unaffected gates reran: %v", got)
	}
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "moved")
	moved := axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	for _, action := range moved["actions"].([]any) {
		if action == "pipeline" || action == "handback" {
			t.Fatalf("moved source still offers %v", action)
		}
	}
}

func TestCompleteStepCancellationSettlesEveryOrdinaryOutcome(t *testing.T) {
	for _, tc := range []struct {
		name      string
		kind      string
		stage     string
		outcome   stepOutcome
		setup     func(*Run)
		before    StageResult
		wantStage string
		wantRun   string
	}{
		{
			name:      "pending CI returns failed",
			kind:      "delivery",
			stage:     "ci",
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "failed", Log: "CI still pending"}, Stage: StageResult{Checks: []forge.CheckState{{Name: "required", Status: "in_progress"}}}},
			wantStage: "failed",
		},
		{
			name:      "delivery retry",
			kind:      "delivery",
			stage:     "ci",
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "failed", Log: "check inspection failed: unavailable"}},
			wantStage: "failed",
		},
		{
			name:      "delivery retry exhausted",
			kind:      "delivery",
			stage:     "ci",
			before:    StageResult{Runs: 3},
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "failed", Log: "check inspection failed: unavailable"}},
			wantStage: "cancelled",
		},
		{
			name:      "read-only CI outcome unknown",
			kind:      "delivery",
			stage:     "ci",
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "unknown-outcome", Log: "check read interrupted"}},
			wantStage: "failed",
		},
		{
			name:      "not-passed delivery",
			kind:      "delivery",
			stage:     "pr",
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "failed", Log: "PR request failed"}},
			wantStage: "failed",
		},
		{
			name:      "PR completed before cancellation",
			kind:      "delivery",
			stage:     "pr",
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "passed"}, URL: "https://example.invalid/pr/7", Head: "candidate", Stage: StageResult{Number: 7}},
			wantStage: "passed",
		},
		{
			name:      "uncertain push outcome keeps recovery custody",
			kind:      "delivery",
			stage:     "push",
			outcome:   stepOutcome{reviewOutcome: reviewOutcome{Status: "unknown-outcome", Log: "push result unknown"}},
			wantStage: "unknown-outcome",
			wantRun:   "recovery-required",
		},
		{
			name:    "review follow-up",
			kind:    "review",
			stage:   "review",
			outcome: stepOutcome{reviewOutcome: reviewOutcome{Status: "clean-review", Result: &Verdict{Uncovered: []UncoveredPath{{Path: "a.go", Reason: "not covered by reviewer within budget"}}}}},
			setup: func(r *Run) {
				r.Review = &Execution{ID: "step"}
				r.Configs = []Snapshot{{Settings: Settings{Limit: 4}}}
			},
			wantStage: "cancelled",
		},
		{
			name:    "needs authority",
			kind:    "repair",
			stage:   "test",
			outcome: stepOutcome{Repair: &Repair{ID: "step", Status: "needs-authority", Authority: "write"}},
			setup: func(r *Run) {
				r.Pipeline.Repairs = []Repair{{ID: "step"}}
				r.Configs = []Snapshot{{Settings: Settings{Limit: 4}}}
			},
			wantStage: "cancelled",
		},
		{
			name:      "default repair outcome",
			kind:      "repair",
			stage:     "test",
			outcome:   stepOutcome{Repair: &Repair{ID: "step", Status: "failed", Log: "fixer failed"}},
			setup:     func(r *Run) { r.Pipeline.Repairs = []Repair{{ID: "step"}} },
			wantStage: "failed",
		},
		{
			name:      "unknown command write outcome keeps recovery custody",
			kind:      "commands",
			stage:     "test",
			outcome:   stepOutcome{Stage: StageResult{Status: "unknown-outcome", Reason: "writer tree unknown"}},
			wantStage: "unknown-outcome",
			wantRun:   "recovery-required",
		},
		{
			name:      "unknown repair write outcome keeps recovery custody",
			kind:      "repair",
			stage:     "test",
			outcome:   stepOutcome{Repair: &Repair{ID: "step", Status: "unknown-outcome", Log: "writer tree unknown"}},
			setup:     func(r *Run) { r.Pipeline.Repairs = []Repair{{ID: "step"}} },
			wantStage: "unknown-outcome",
			wantRun:   "recovery-required",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := StageResult{Name: tc.stage, Status: "running", Runs: tc.before.Runs}
			r := &Run{Status: "cancelling", Token: "current", Pipeline: &Pipeline{Status: "running", Active: &Step{ID: "step", Stage: tc.stage, Kind: tc.kind}, Stages: []StageResult{stage}}}
			if tc.setup != nil {
				tc.setup(r)
			}
			tc.outcome.Step = "step"
			if err := completeStep(r, tc.outcome); err != nil {
				t.Fatal(err)
			}
			wantRun := tc.wantRun
			if wantRun == "" {
				wantRun = "cancelled"
			}
			if r.Status != wantRun || r.Pipeline.Status != wantRun || r.Pipeline.Active != nil {
				t.Fatalf("step outcome did not settle: run=%q pipeline=%q active=%v", r.Status, r.Pipeline.Status, r.Pipeline.Active)
			}
			if got := r.Pipeline.stage(tc.stage).Status; got != tc.wantStage {
				t.Fatalf("stage status = %q, want %q", got, tc.wantStage)
			}
			if tc.stage == "ci" && tc.name == "pending CI returns failed" {
				if got := r.Pipeline.stage("ci").Checks; len(got) != 1 || got[0].Status != "in_progress" {
					t.Fatalf("CI evidence was lost: %+v", got)
				}
			}
			if tc.name == "PR completed before cancellation" {
				pr := r.Pipeline.stage("pr")
				if pr.URL != tc.outcome.URL || pr.Head != tc.outcome.Head || pr.Number != tc.outcome.Stage.Number {
					t.Fatalf("completed PR evidence was lost: %+v", pr)
				}
			}
		})
	}
}

func TestPipelineCancellationStopsCommandAndKeepsBudget(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "sleep-test"), []byte("30"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && countLines(t, filepath.Join(root, "commands.log"))["test"] == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	current := axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	if cancelled := mutate(t, bin, repo, home, current, "cancel", "cancel", nil); cancelled["outcome"] != "ok" {
		t.Fatal(cancelled)
	}
	current = axi(t, bin, repo, home, `{"version":1,"op":"inspect"}`)
	if repeated := mutate(t, bin, repo, home, current, "cancel", "cancel-again", nil); repeated["outcome"] != "ok" && repeated["outcome"] != "refused" {
		t.Fatalf("second cancel had no clear result: %v", repeated)
	}
	done := waitPipeline(t, bin, repo, home)
	if runOf(t, done)["status"] != "cancelled" || stageOf(t, done, "test")["status"] != "cancelled" || runOf(t, done)["review_used"] != float64(1) {
		t.Fatalf("cancellation not recorded: %v", runOf(t, done)["pipeline"])
	}
	_ = os.Remove(filepath.Join(root, "sleep-test")) // Best-effort test cleanup.
	mutate(t, bin, repo, home, done, "pipeline", "continue", nil)
	if runOf(t, waitPipeline(t, bin, repo, home))["status"] != "needs-decision" {
		t.Fatal("explicit continue after cancellation did not finish")
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] != 1 {
		t.Fatalf("continue reran current review: %v", got)
	}
}

func TestUnknownCommandOutcomeHoldsRecoveryCustody(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "kill-test"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	run := runOf(t, done)
	if run["status"] != "recovery-required" || stageOf(t, done, "test")["status"] != "unknown-outcome" {
		t.Fatalf("unknown command outcome did not require recovery: %v", run["pipeline"])
	}
	for _, action := range done["actions"].([]any) {
		if action == "pipeline" || action == "new" {
			t.Fatalf("unknown outcome still offers %v", action)
		}
	}
	if mutate(t, bin, repo, home, done, "new", "new-after-unknown", nil)["outcome"] != "refused" {
		t.Fatal("unknown command outcome allowed New run")
	}
	stopDaemon(t, home)
	recoveredAttach := axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	if runOf(t, recoveredAttach)["status"] != "recovery-required" {
		t.Fatal("restart dropped the recovery hazard")
	}
	hostAttach := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"posse","id":"task-retry"}}`)
	if hostAttach["outcome"] != "refused" || !strings.Contains(hostAttach["error"].(string), "recover") {
		t.Fatalf("host attach returned a run that cannot progress: %v", hostAttach)
	}
	hostReview := axi(t, bin, repo, home, `{"version":2,"op":"review","action_id":"host-review-after-interruption","host":{"name":"posse","id":"task-retry"}}`)
	if hostReview["outcome"] != "refused" || !strings.Contains(hostReview["error"].(string), "recover") {
		t.Fatalf("host review did not direct recovery: %v", hostReview)
	}
	deadReview := mutate(t, bin, repo, home, recoveredAttach, "review", "review-after-interruption", nil)
	if deadReview["outcome"] != "refused" || !strings.Contains(deadReview["error"].(string), "recover") {
		t.Fatalf("review request did not direct recovery: %v", deadReview)
	}
	linked := filepath.Join(filepath.Dir(repo), "linked")
	git(t, repo, "worktree", "add", "-q", "-f", linked, "main")
	other := axi(t, bin, linked, home, `{"version":1,"op":"attach"}`)
	other = mutate(t, bin, linked, home, other, "apply", "linked-full", map[string]any{"mode": "auto", "preset": "full", "limit": 6, "rules": []string{"unslop"}})
	q := map[string]any{"version": 1, "op": "prepare", "run_id": other["run_id"], "input_id": other["input_id"], "expected": other["token"], "gate_id": other["gate_id"], "action_id": "prepare-linked", "intent": "Change the sample", "target": run["target"]}
	b, _ := json.Marshal(q)
	other = axi(t, bin, linked, home, string(b))
	if other["outcome"] != "ok" {
		t.Fatal(other)
	}
	for _, action := range other["actions"].([]any) {
		if action == "pipeline" || action == "repair" {
			t.Fatalf("linked worktree advertises %v while custody is ambiguous", action)
		}
	}
	if !strings.Contains(strings.Join(func() []string {
		var out []string
		for _, b := range other["blocked"].([]any) {
			out = append(out, b.(string))
		}
		return out
	}(), "\n"), "custody") {
		t.Fatalf("linked worktree does not show the custody hazard: %v", other["blocked"])
	}
	if got := mutate(t, bin, linked, home, other, "pipeline", "linked-start", nil); got["outcome"] != "refused" || !strings.Contains(got["error"].(string), "custody") {
		t.Fatalf("linked worktree ignored ambiguous custody: %v", got)
	}
	_ = os.Remove(filepath.Join(root, "kill-test")) // Best-effort test fixture cleanup.
	recovered := waitProbed(t, bin, repo, home)
	if rec := runOf(t, recovered)["recovery"].(map[string]any); rec["kind"] != "commands" || fmt.Sprint(rec["options"]) != "[inspect discard new-run]" {
		t.Fatalf("unknown command recovery options: %v", rec)
	}
	if discarded := recoverRequest(t, bin, repo, home, recovered, "discard", "discard-test"); discarded["outcome"] != "ok" || runOf(t, discarded)["status"] != "running" {
		t.Fatalf("discard did not rerun the stage: %v", discarded)
	}
	settled := waitPipeline(t, bin, repo, home)
	if stageOf(t, settled, "test")["status"] != "passed" || stageOf(t, settled, "lint")["status"] != "passed" || runOf(t, settled)["review_used"] != float64(1) {
		t.Fatalf("discarded command stage did not rerun once: %v", runOf(t, settled)["pipeline"])
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 2 || got["lint"] != 1 {
		t.Fatalf("discard reran the wrong work: %v", got)
	}
}

func TestPullRequestBodySeparatesOpenAndResolvedFindings(t *testing.T) {
	p := &Pipeline{
		Intent: "Fix the reported defects",
		Reviews: []Execution{{
			PriorFindings: []PriorFinding{
				{Finding: Finding{ID: "fixed", Priority: "P1", Explanation: "Was broken"}},
				{Finding: Finding{ID: "unanswered", Priority: "P1", Explanation: "Needs review"}},
			},
			Result: &Verdict{Findings: []Finding{{ID: "open", Priority: "P1", Explanation: "Still broken"}}},
		}},
		Resolutions: []Resolution{
			{Finding: "fixed", Candidate: "abc123", Kind: "fixed", File: "sample.txt", Start: 2, End: 2},
			{Finding: "unanswered", Candidate: "abc123", Kind: "not-answered", Reason: "not answered by the reviewer"},
		},
	}
	body := pullRequestBody(p, "head", []Finding{{ID: "fixed", Priority: "P1", Explanation: "Was broken"}, {ID: "unanswered", Priority: "P1", Explanation: "Needs review"}, {ID: "open", Priority: "P1", Explanation: "Still broken"}})
	if !strings.Contains(body, "## Open findings\n- P1 open: Still broken") || !strings.Contains(body, "- P1 unanswered: Needs review (not-answered at abc123: not answered by the reviewer)") || !strings.Contains(body, "## Resolved findings\n- fixed: fixed at abc123 (sample.txt:2-2)") || strings.Contains(body, "- P1 fixed: Was broken") {
		t.Fatalf("PR body does not distinguish open from resolved findings:\n%s", body)
	}
}

func TestPullRequestBodySaysNoOpenFindingsWhenAllAreResolved(t *testing.T) {
	p := &Pipeline{Reviews: []Execution{{PriorFindings: []PriorFinding{{Finding: Finding{ID: "fixed", Priority: "P1"}}}}}, Resolutions: []Resolution{{Finding: "fixed", Kind: "fixed", Candidate: "abc123"}}}
	body := pullRequestBody(p, "head", []Finding{{ID: "fixed", Priority: "P1"}})
	if !strings.Contains(body, "## Open findings\n- No open findings.") || strings.Contains(body, "No findings reported.") {
		t.Fatalf("PR body misstates resolved findings:\n%s", body)
	}
}

func TestRetainedFindingsBlockCleanFullReview(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "review-mode"), []byte("findings"), 0600); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "apply", "ask", map[string]any{"mode": "ask", "preset": "full", "limit": 6, "rules": []string{"unslop"}})
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	parked := waitPipeline(t, bin, repo, home)
	if stageOf(t, parked, "review")["status"] != "needs-decision" {
		t.Fatal(runOf(t, parked)["pipeline"])
	}
	if err := os.WriteFile(filepath.Join(root, "review-mode"), []byte("clean"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "review-check"), []byte("none"), 0600); err != nil {
		t.Fatal(err)
	}
	changed := mutate(t, bin, repo, home, parked, "apply", "change-rules", map[string]any{"mode": "ask", "preset": "full", "limit": 7, "rules": []string{"unslop", "no-comments"}})
	mutate(t, bin, repo, home, changed, "pipeline", "continue", nil)
	done := waitPipeline(t, bin, repo, home)
	if got := countLines(t, filepath.Join(root, "review-invocations")); got["review"] != 2 {
		t.Fatalf("review not rerun: %v", got)
	}
	run := runOf(t, done)
	resolutions := run["pipeline"].(map[string]any)["resolutions"].([]any)
	if run["status"] == "ci-ready" || stageOf(t, done, "review")["status"] != "needs-decision" || len(run["findings"].([]any)) != 1 || len(resolutions) != 1 || resolutions[0].(map[string]any)["kind"] != "not-answered" {
		t.Fatalf("omitted retained finding was treated as resolved or not identified as unanswered: %v", run["pipeline"])
	}
	if got := countLines(t, filepath.Join(root, "commands.log")); got["test"] != 0 {
		t.Fatalf("gates ran past unresolved findings: %v", got)
	}
}

func TestNotApplicableDocsStillRequiresDocumentation(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, repairPlan)
	root := filepath.Dir(home)
	if err := os.WriteFile(filepath.Join(root, "review-mode"), []byte("docs-missing"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	done := waitPipeline(t, bin, repo, home)
	docs := stageOf(t, done, "docs")
	if runOf(t, done)["status"] == "locally-ready" || docs["status"] != "failed" || !strings.Contains(docs["reason"].(string), "README does not describe the new sample") {
		t.Fatalf("not-applicable doc build hid missing documentation: %v", docs)
	}
}

func gitWrapper(t *testing.T, root string) string {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "wrapped-bin")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(dir, "git"), `#!/bin/sh
case " $* " in
*" merge --no-ff "*) [ -e "`+root+`/kill-merge" ] && { "`+real+`" "$@"; python3 -c 'import os,signal,sys; `+runnerKillChild("sys.argv[1]", "len(args)>2 and args[1]==\"_run-child\" and os.path.basename(args[0])==\"greenhouse\"")+`' "$PPID" || exit 1; exit 0; } ;;
*" merge --abort "*) [ -e "`+root+`/kill-abort" ] && { "`+real+`" "$@"; python3 -c 'import os,signal,sys; `+runnerKillChild("sys.argv[1]", "len(args)>2 and args[1]==\"_run-child\" and os.path.basename(args[0])==\"greenhouse\"")+`' "$PPID" || exit 1; exit 0; } ;;
esac
exec "`+real+`" "$@"
`)
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func assertRecoveryCustody(t *testing.T, bin, repo, home string, v map[string]any, path string) {
	t.Helper()
	run := runOf(t, v)
	if run["status"] != "recovery-required" || run["pipeline"].(map[string]any)["status"] != "recovery-required" {
		t.Fatalf("unknown Git outcome did not require recovery: %v", run["pipeline"])
	}
	repairs := run["pipeline"].(map[string]any)["repairs"].([]any)
	if last := repairs[len(repairs)-1].(map[string]any); last["status"] != "unknown-outcome" || last["writer"] != "unknown" {
		t.Fatalf("repair record lost the unknown outcome: %v", last)
	}
	for _, action := range v["actions"].([]any) {
		if action == "pipeline" || action == "new" || action == "resolve-conflict" {
			t.Fatalf("unknown outcome still offers %v", action)
		}
	}
	if mutate(t, bin, repo, home, v, "new", "new-after-unknown-git", nil)["outcome"] != "refused" {
		t.Fatal("unknown Git outcome allowed New run")
	}
	stopDaemon(t, home)
	if got := runOf(t, axi(t, bin, repo, home, `{"version":1,"op":"attach"}`, path)); got["status"] != "recovery-required" {
		t.Fatalf("restart dropped recovery custody: %v", got["status"])
	}
}

func TestConflictMergeUnknownOutcomeLaunchesNothing(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	path := gitWrapper(t, scratch)
	bin, repo, home, root, _, _, parked := conflictFixture(t, path)
	if err := os.WriteFile(filepath.Join(scratch, "kill-merge"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if resolved := mutate(t, bin, repo, home, parked, "resolve-conflict", "resolve", nil); resolved["outcome"] != "ok" {
		t.Fatal(resolved)
	}
	done := waitPipeline(t, bin, repo, home)
	if got := countLines(t, filepath.Join(root, "fix-invocations")); len(got) != 0 {
		t.Fatalf("fixer ran after an unknown merge outcome: %v", got)
	}
	if got := countLines(t, filepath.Join(root, "review-invocations")); len(got) != 0 {
		t.Fatalf("review ran after an unknown merge outcome: %v", got)
	}
	assertRecoveryCustody(t, bin, repo, home, done, path)
	recovered := waitProbed(t, bin, repo, home)
	rec := runOf(t, recovered)["recovery"].(map[string]any)
	if rec["kind"] != "conflict" || rec["candidate"].(map[string]any)["merging"] != true || fmt.Sprint(rec["options"]) != "[inspect discard new-run]" {
		t.Fatalf("an interrupted conflict merge must not be adoptable: %v", rec)
	}
	old := runOf(t, recovered)
	successor := recoverRequest(t, bin, repo, home, recovered, "new-run", "recover-new-run")
	next := runOf(t, successor)
	if successor["outcome"] != "ok" || next["predecessor"] != old["id"] || next["review_used"] != old["review_used"] || next["repair_used"] != old["repair_used"] || !hasEvent(next, "recovery-new-run") {
		t.Fatalf("linked new run lost budget or lineage: %v", successor)
	}
	oldGate := old["pipeline"].(map[string]any)["repair_used"]
	if nextPipe, ok := next["pipeline"].(map[string]any); oldGate != float64(1) || !ok || nextPipe["repair_used"] != oldGate {
		t.Fatalf("linked new run reset the gate repair usage %v: %v", oldGate, next["pipeline"])
	}
	previousView := axi(t, bin, repo, home, `{"version":1,"op":"inspect","run_id":"`+old["id"].(string)+`"}`, path)
	before, after := previousView["budget"].(map[string]any), successor["budget"].(map[string]any)
	for _, counter := range []string{"review", "repair", "total", "gate_retries", "final_fix_repair", "final_fix_review"} {
		if after[counter] != before[counter] {
			t.Fatalf("linked new run reset budget counter %s: before %v after %v", counter, before, after)
		}
	}
	previous := runOf(t, previousView)
	pipe := previous["pipeline"].(map[string]any)
	if previous["status"] != "superseded" || previous["successor"] != next["id"] || pipe["ref"] == "" || len(previous["recoveries"].([]any)) != 1 {
		t.Fatalf("predecessor evidence not kept: %v", previous)
	}
	if strings.TrimSpace(git(t, repo, "rev-parse", "--verify", pipe["ref"].(string))) == "" {
		t.Fatal("candidate ref deleted")
	}
}

func TestConflictAbortUnknownOutcomeHoldsCustody(t *testing.T) {
	t.Parallel()
	scratch := t.TempDir()
	path := gitWrapper(t, scratch)
	bin, repo, home, root, _, _, parked := conflictFixture(t, path)
	if err := os.WriteFile(filepath.Join(root, "fix-fail"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "kill-abort"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if resolved := mutate(t, bin, repo, home, parked, "resolve-conflict", "resolve", nil); resolved["outcome"] != "ok" {
		t.Fatal(resolved)
	}
	done := waitPipeline(t, bin, repo, home)
	if got := countLines(t, filepath.Join(root, "fix-invocations")); got["sync"] != 1 {
		t.Fatalf("fixer invocations %v", got)
	}
	assertRecoveryCustody(t, bin, repo, home, done, path)
}

func TestFullPipelineFollowsUpOnSkippedReviewPaths(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, localPlan)
	root := filepath.Dir(home)
	scriptPath := filepath.Join(root, "fake-pi")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	old := "v={'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[],'documentation':{'status':'not-needed','reason':'no public behavior changed'}}"
	new := "count=sum(1 for _ in open(root+'/review-invocations'))\ncoverage=b['Paths'][1:] if count == 1 else b['Paths']\nv={'head':b['Head'],'verdict':'clean','coverage':coverage,'findings':[],'documentation':{'status':'not-needed','reason':'no public behavior changed'}}"
	if !strings.Contains(string(script), old) {
		t.Fatal("reviewer answer template not found")
	}
	if err := os.WriteFile(scriptPath, []byte(strings.Replace(string(script), old, new, 1)), 0700); err != nil {
		t.Fatal(err)
	}
	settings := Settings{Mode: "auto", Preset: "full", Limit: 2, Rules: []string{"unslop"}, ReviewerBackend: "pi", ReviewerModel: "fixture/model", FixerBackend: "pi", FixerModel: "fixture/model"}
	v = mutate(t, bin, repo, home, v, "apply", "two-review-budget", settings)
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "gate_id": v["gate_id"], "expected": v["token"], "action_id": "prepare-followup", "intent": "Review every changed file", "target": runOf(t, v)["target"]}
	b, _ := json.Marshal(q)
	v = axi(t, bin, repo, home, string(b))
	if v["outcome"] != "ok" {
		t.Fatal(v)
	}
	mutate(t, bin, repo, home, v, "pipeline", "coverage-followup", nil)
	done := waitPipeline(t, bin, repo, home)
	if got := countLines(t, filepath.Join(root, "review-invocations"))["review"]; got != 2 {
		t.Fatalf("review passes = %d, want follow-up pass", got)
	}
	run := runOf(t, done)
	if status := run["status"]; status != "locally-ready" {
		t.Fatalf("pipeline did not settle after complete coverage: %v", done)
	}
	input, err := os.ReadFile(filepath.Join(root, "review-input.json"))
	if err != nil {
		t.Fatal(err)
	}
	var bundle struct {
		Paths []string `json:"Paths"`
	}
	if err := json.Unmarshal(input, &bundle); err != nil {
		t.Fatal(err)
	}
	if len(bundle.Paths) != 1 {
		t.Fatalf("follow-up paths = %v, want only the skipped path", bundle.Paths)
	}
	review := run["review"].(map[string]any)
	result := review["result"].(map[string]any)
	coverage := result["coverage"].([]any)
	if len(coverage) != 2 {
		t.Fatalf("merged review coverage = %v, want both changed paths", coverage)
	}
	recorded := false
	reviews, _ := run["pipeline"].(map[string]any)["reviews"].([]any)
	for _, x := range reviews {
		if x.(map[string]any)["id"] == review["id"] {
			recorded = true
		}
	}
	if !recorded {
		t.Fatalf("settled follow-up review %v is missing from pipeline reviews %v", review["id"], reviews)
	}
}

func TestFullPipelineSettlesPartialWhenBudgetSpentWithFindings(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, localPlan)
	root := filepath.Dir(home)
	scriptPath := filepath.Join(root, "fake-pi")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	old := "v={'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[],'documentation':{'status':'not-needed','reason':'no public behavior changed'}}"
	new := "v={'head':b['Head'],'verdict':'findings','coverage':b['Paths'][1:],'findings':[{'id':'model-id','priority':'P2','origin':'correctness','file':b['Paths'][1],'start':1,'end':1,'explanation':'Changed line is incorrect','action':'Correct the line','rule':'','head':b['Head']}],'documentation':{'status':'not-needed','reason':'no public behavior changed'}}"
	if !strings.Contains(string(script), old) {
		t.Fatal("reviewer answer template not found")
	}
	if err := os.WriteFile(scriptPath, []byte(strings.Replace(string(script), old, new, 1)), 0700); err != nil {
		t.Fatal(err)
	}
	settings := Settings{Mode: "auto", Preset: "full", Limit: 1, Rules: []string{"unslop"}, ReviewerBackend: "pi", ReviewerModel: "fixture/model", FixerBackend: "pi", FixerModel: "fixture/model"}
	v = mutate(t, bin, repo, home, v, "apply", "one-review-budget", settings)
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "gate_id": v["gate_id"], "expected": v["token"], "action_id": "prepare-partial", "intent": "Review every changed file", "target": runOf(t, v)["target"]}
	b, _ := json.Marshal(q)
	v = axi(t, bin, repo, home, string(b))
	mutate(t, bin, repo, home, v, "pipeline", "partial-budget", nil)
	run := runOf(t, waitPipeline(t, bin, repo, home))
	result := run["review"].(map[string]any)["result"].(map[string]any)
	if result["verdict"] != "partial" || len(result["findings"].([]any)) != 1 {
		t.Fatalf("review with skipped path and spent budget = %v, want partial keeping its finding", result)
	}
	if findings, _ := run["findings"].([]any); len(findings) != 1 {
		t.Fatalf("partial review dropped its finding from the run: %v", run["findings"])
	}
}

func TestFullPipelineRereviewsRepairThatRestoresTargetTree(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, localPlan)
	root := filepath.Dir(home)
	target := runOf(t, v)["target"].(string)
	git(t, repo, "checkout", "--detach", target)
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "baseline sample")
	target = strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	git(t, repo, "checkout", "-b", "restoration")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("regression\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "sample.txt")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "regression")
	v = axi(t, bin, repo, home, `{"version":1,"op":"attach"}`)
	v = mutate(t, bin, repo, home, v, "new", "restoration-new", nil)
	v = mutate(t, bin, repo, home, v, "apply", "restoration-full", Settings{Mode: "auto", Preset: "full", Limit: 6, Rules: []string{"unslop"}, ReviewerBackend: "pi", ReviewerModel: "fixture/model", FixerBackend: "pi", FixerModel: "fixture/model"})
	q := map[string]any{"version": 1, "op": "prepare", "run_id": v["run_id"], "input_id": v["input_id"], "gate_id": v["gate_id"], "expected": v["token"], "action_id": "restoration-prepare", "intent": "Preserve original sample", "target": target}
	b, _ := json.Marshal(q)
	v = axi(t, bin, repo, home, string(b))
	if v["outcome"] != "ok" {
		t.Fatal(v)
	}
	if err := os.WriteFile(filepath.Join(root, "review-mode"), []byte("findings"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix-content"), []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fix-then-review"), []byte("clean"), 0600); err != nil {
		t.Fatal(err)
	}
	mutate(t, bin, repo, home, v, "pipeline", "restore-tree", nil)
	v = waitPipeline(t, bin, repo, home)
	if runOf(t, v)["status"] != "locally-ready" {
		t.Fatalf("restored target tree did not get independent rereview and gates: %v", v)
	}
	if n := countLines(t, filepath.Join(root, "review-invocations"))["review"]; n != 2 {
		t.Fatalf("want two independent reviews, got %d", n)
	}
}

func TestRunParkedByGitHookRefusalCanBeCancelled(t *testing.T) {
	t.Parallel()
	bin, repo, home, v := pipelineFixture(t, func(string) map[string]any {
		return map[string]any{"name": "Test", "email": "test@example.invalid"}
	})
	writeExecutable(t, filepath.Join(repo, ".git", "hooks", "pre-push"), "#!/bin/sh\n")
	mutate(t, bin, repo, home, v, "pipeline", "start", nil)
	v = waitPipeline(t, bin, repo, home)
	if actions := fmt.Sprint(v["actions"]); !strings.Contains(actions, "cancel") {
		t.Fatalf("parked run offers no cancel: %s", actions)
	}
	v = mutate(t, bin, repo, home, v, "cancel", "cancel", nil)
	if v["outcome"] != "ok" || runOf(t, v)["status"] != "cancelled" || stageOf(t, v, "sync")["status"] != "cancelled" {
		t.Fatal(v)
	}
}
