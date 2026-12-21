package engine

import (
	"reflect"
	"strings"
	"testing"
)

func TestAgentArgsPassEffortNatively(t *testing.T) {
	for _, test := range []struct {
		backend string
		want    []string
	}{
		{BackendPi, []string{"--model", "openai/gpt-6.2-sol", "--thinking", "medium"}},
		{BackendClaude, []string{"--model", "claude-sonnet-4", "--effort", "medium"}},
		{BackendCodex, []string{"-m", "gpt-5.6-luna", "-c", "model_reasoning_effort=medium"}},
	} {
		t.Run(test.backend, func(t *testing.T) {
			model := map[string]string{BackendPi: "openai/gpt-6.2-sol", BackendClaude: "claude-sonnet-4", BackendCodex: "gpt-5.6-luna"}[test.backend]
			args, err := agentArgs(ReviewerConfig{Backend: test.backend, Model: model, Effort: "medium", DisabledMCP: "[]"}, "reviewer", "{}", "prompt")
			if err != nil {
				t.Fatal(err)
			}
			if !containsArgs(args, test.want) {
				t.Fatalf("reviewer args %v do not contain %v", args, test.want)
			}
			fixerArgs, err := fixerArgsFor(FixerConfig{Native: true, Backend: test.backend, Model: model, Effort: "medium", DisabledMCP: "[]"}, "prompt")
			if err != nil {
				t.Fatal(err)
			}
			if !containsArgs(fixerArgs, test.want) {
				t.Fatalf("fixer args %v do not contain %v", fixerArgs, test.want)
			}
		})
	}
	for _, backend := range []string{BackendPi, BackendClaude, BackendCodex} {
		for _, role := range []string{"reviewer", "fixer"} {
			args, err := agentArgs(ReviewerConfig{Backend: backend, Model: "model", DisabledMCP: "[]"}, role, "{}", "prompt")
			if err != nil {
				t.Fatal(err)
			}
			if containsArg(args, "--thinking") || containsArg(args, "--effort") || containsArg(args, "model_reasoning_effort=") {
				t.Fatalf("empty effort changed native defaults for %s %s: %v", backend, role, args)
			}
			if role == "fixer" {
				fixer, err := fixerArgsFor(FixerConfig{Native: true, Backend: backend, Model: "model", DisabledMCP: "[]"}, "prompt")
				if err != nil || containsArg(fixer, "--thinking") || containsArg(fixer, "--effort") || containsArg(fixer, "model_reasoning_effort=") {
					t.Fatalf("empty fixer effort changed native defaults for %s: %v %v", backend, fixer, err)
				}
			}
		}
	}
}

func TestReviewFinalizationKeepsConfiguredEffort(t *testing.T) {
	for _, backend := range []string{BackendPi, BackendClaude, BackendCodex} {
		model := map[string]string{BackendPi: "openai/gpt-6.2-sol", BackendClaude: "claude-sonnet-4", BackendCodex: "gpt-5.6-luna"}[backend]
		args, err := agentArgs(ReviewerConfig{Backend: backend, Model: model, Effort: "medium", DisabledMCP: "[]"}, "reviewer", "{}", "prompt")
		if err != nil {
			t.Fatal(err)
		}
		session := reviewSession{args: args, backend: backend, id: "session"}
		final, ok := session.finalArgs([]byte(`{"type":"thread.started","thread_id":"thread"}`))
		if !ok {
			t.Fatalf("%s finalization was not resumable", backend)
		}
		want := map[string][]string{
			BackendPi:     {"--thinking", "medium"},
			BackendClaude: {"--effort", "medium"},
			BackendCodex:  {"model_reasoning_effort=medium"},
		}[backend]
		if !containsArgs(final, want) {
			t.Fatalf("%s finalization args %v do not contain %v", backend, final, want)
		}
	}
}

func containsArgs(args, subsequence []string) bool {
	for start := 0; start+len(subsequence) <= len(args); start++ {
		if reflect.DeepEqual(args[start:start+len(subsequence)], subsequence) {
			return true
		}
	}
	return false
}

func containsArg(args []string, target string) bool {
	for _, arg := range args {
		if arg == target || strings.HasPrefix(arg, target) {
			return true
		}
	}
	return false
}
