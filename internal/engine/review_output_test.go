package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

func TestReviewOutputKeepsBackendContextFailure(t *testing.T) {
	input := []byte(`{"type":"compaction_start","reason":"overflow"}` + "\n" + `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"context overflow"}}` + "\n")
	captured := new(bytes.Buffer)
	filtered := newReviewOutput(captured)
	if _, err := filtered.Write(input); err != nil {
		t.Fatal(err)
	}
	filtered.Flush()
	if failure := classifyBackend(BackendPi, 255, captured.Bytes(), nil, time.Now()); failure == nil || failure.Reason != "context_overflow" {
		t.Fatalf("filtered events lost backend context failure: output=%s failure=%+v", captured, failure)
	}
}

func TestReviewOutputKeepsVerdictUnderExecutorCaptureLimit(t *testing.T) {
	candidate := strings.Repeat("a", 40)
	verdict, err := json.Marshal(Verdict{Head: candidate, Verdict: "clean", Coverage: []string{"large.go"}, Findings: []Finding{}})
	if err != nil {
		t.Fatal(err)
	}
	stream := bytes.Join([][]byte{
		[]byte(`{"type":"tool_result","result":"` + strings.Repeat("x", runner.StdoutLimit+1) + `"}`),
		[]byte(`{"type":"message_end","message":{"role":"assistant","provider":"fixture","model":"model","stopReason":"stop","content":[{"type":"thinking","thinkingSignature":"` + strings.Repeat("z", 1024*1024) + `"},{"type":"text","text":` + mustJSON(t, string(verdict)) + `}],"usage":{"input":7,"output":3,"totalTokens":10}}}`),
		[]byte(`{"type":"agent_settled","aborted":false}`),
	}, []byte("\n"))

	captured := runner.NewBuffer(runner.StdoutLimit)
	filtered := newReviewOutput(captured)
	if n, err := filtered.Write(stream); err != nil || n != len(stream) {
		t.Fatalf("write = %d, %v; want %d, nil", n, err, len(stream))
	}
	filtered.Flush()
	if captured.Exceeded() || filtered.rawBytes <= runner.StdoutLimit || filtered.keptBytes > runner.StdoutLimit {
		t.Fatalf("raw=%d kept=%d capture=%d overflow=%t", filtered.rawBytes, filtered.keptBytes, captured.Len(), captured.Exceeded())
	}
	answer, err := piAnswer(captured.Bytes())
	if err != nil {
		t.Fatalf("Pi answer: %v, captured=%s", err, captured.String())
	}
	if answer.Text != string(verdict) {
		t.Fatalf("answer = %s; want %s", answer.Text, verdict)
	}
	usage := agentTokenUsage(BackendPi, captured.Bytes(), nil)
	if usage.Tokens != 10 || strings.Contains(captured.String(), "thinkingSignature") {
		t.Fatalf("filtered usage/output: %+v %s", usage, captured.String())
	}
	if !strings.Contains(string(filtered.tail), "agent_settled") {
		t.Fatalf("tail capture does not include the last event: %s", filtered.tail)
	}
	if strings.Contains(captured.String(), "tool_result") {
		t.Fatal("tool-result event reached bounded verdict capture")
	}
}
