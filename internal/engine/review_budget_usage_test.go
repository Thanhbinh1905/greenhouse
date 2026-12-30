package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const stalledPiReviewer = `print(json.dumps({'type':'message_end','message':{'role':'assistant','provider':'fixture','model':'model','stopReason':'toolUse','content':[],'usage':{'input':100,'output':20,'totalTokens':120,'cost':{'total':0.01}}}}), flush=True)
time.sleep(30)
`

const stalledClaudeReviewer = `#!/usr/bin/python3
import json,sys,time
sys.stdin.read()
args=sys.argv[1:]
print(json.dumps({'type':'system','subtype':'init','model':args[args.index('--model')+1],'tools':[]}), flush=True)
print(json.dumps({'type':'assistant','message':{'model':args[args.index('--model')+1],'role':'assistant','content':[],'usage':{'input_tokens':100,'output_tokens':20}}}), flush=True)
time.sleep(30)
`

func stalledReview(t *testing.T, backend string, budget, timeout string) map[string]any {
	t.Helper()
	bin, repo, home, v := prepareFixture(t)
	if backend == "pi" {
		installFake(t, home, stalledPiReviewer)
	} else {
		var root string
		bin, repo, home, root, v = onePassWith(t, backend, "claude-haiku-5-5")
		writeExecutable(t, filepath.Join(root, "fake-claude"), stalledClaudeReviewer)
	}
	var cfg map[string]any
	data, err := os.ReadFile(filepath.Join(home, "backends.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["review_budget"] = budget
	writePrivateJSON(t, filepath.Join(home, "backends.json"), cfg)
	if timeout != "" {
		configs := runOf(t, v)["configs"].([]any)
		settings := configs[len(configs)-1].(map[string]any)["settings"].(map[string]any)
		settings["executor_timeout"] = timeout
		v = mutate(t, bin, repo, home, v, "apply", "stalled-timeout", settings)
		v = mutate(t, bin, repo, home, v, "resolve-rules", "stalled-rules", nil)
	}
	mutate(t, bin, repo, home, v, "review", "stalled", nil)
	return runOf(t, waitReview(t, bin, repo, home))["review"].(map[string]any)
}

func TestBudgetStoppedReviewNamesLimitAndKeepsObservedUsage(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"pi", "claude"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			// Each of the two attempts gets half, which must cover starting the reviewer on a loaded machine.
			review := stalledReview(t, backend, "20s", "")
			diagnostic, _ := review["diagnostic"].(string)
			if review["status"] != "inconclusive" || review["reason"] != "review_budget" {
				t.Fatalf("budget stop: status=%v reason=%v diagnostic=%q", review["status"], review["reason"], diagnostic)
			}
			for _, want := range []string{"20s", "backends.json review_budget", "2 attempts"} {
				if !strings.Contains(diagnostic, want) {
					t.Errorf("diagnostic %q does not name %q", diagnostic, want)
				}
			}
			usage, _ := review["usage"].(map[string]any)
			if usage["input_tokens"] != float64(200) || usage["output_tokens"] != float64(40) || usage["incomplete"] != true {
				t.Errorf("stopped attempts must keep observed usage and mark it incomplete: %v", usage)
			}
		})
	}
}

func TestExecutorTimeoutStaysDistinctFromReviewBudget(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"pi", "claude"} {
		t.Run(backend, func(t *testing.T) {
			review := stalledReview(t, backend, "1h", "2s")
			if review["status"] != "cancelled" || review["reason"] != "timeout" || !strings.Contains(review["diagnostic"].(string), "2s") {
				t.Fatalf("executor timeout: status=%v reason=%v diagnostic=%v", review["status"], review["reason"], review["diagnostic"])
			}
		})
	}
}
