package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

const defaultReviewBudget = 30 * time.Minute

func reviewBudgetForExecution(value string) time.Duration {
	if budget, err := time.ParseDuration(value); err == nil && budget > 0 {
		return budget
	}
	return defaultReviewBudget
}

func reviewBudgetExpired(value string, executorLimit time.Duration, stopErr error) bool {
	return reviewBudgetForExecution(value) < executorLimit && errors.Is(stopErr, context.DeadlineExceeded)
}

func reviewBudget() (time.Duration, string, error) {
	cfg, err := trustedBackends()
	if err != nil {
		return 0, "", err
	}
	if cfg.ReviewBudget != "" {
		budget, err := time.ParseDuration(cfg.ReviewBudget)
		return budget, "backends.json review_budget", err
	}
	return defaultReviewBudget, "default", nil
}

func nameRoundLimit(x *Execution, limit int) {
	if x.Diagnostic == "" {
		x.Diagnostic = fmt.Sprintf("review round limit %d (settings limit) reached before every path was covered", limit)
	}
}

func reviewBudgetExhausted(x *Execution, attempts int) string {
	limit := reviewBudgetForExecution(x.ReviewBudget).String()
	if x.BudgetSource != "" {
		limit += " (" + x.BudgetSource + ")"
	}
	noun := "attempts"
	if attempts == 1 {
		noun = "attempt"
	}
	return fmt.Sprintf("review wall-time budget %s exhausted after %d %s", limit, attempts, noun)
}

type reviewSession struct {
	args    []string
	env     []string
	state   string
	temp    string
	id      string
	backend string
}

func removeArgs(args []string, flags ...string) []string {
	result := []string{}
	for i := 0; i < len(args); i++ {
		drop := false
		for _, flag := range flags {
			if args[i] == flag {
				drop = true
				break
			}
		}
		if !drop {
			result = append(result, args[i])
		}
	}
	return result
}

func newReviewSession(x *Execution, dir string) (reviewSession, error) {
	s := reviewSession{args: append([]string(nil), x.Args...), env: agentEnv(x.Config.Backend), state: filepath.Join(dir, "session"), temp: filepath.Join(dir, "tmp"), backend: BackendOf(x.Config)}
	if err := os.Mkdir(s.state, 0700); err != nil {
		return s, err
	}
	if err := os.Mkdir(s.temp, 0700); err != nil {
		return s, err
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		env := []string{}
		for _, v := range s.env {
			if !strings.HasPrefix(v, key+"=") {
				env = append(env, v)
			}
		}
		s.env = append(env, key+"="+s.temp)
	}
	switch s.backend {
	case BackendPi:
		s.id = filepath.Join(s.state, "review.jsonl")
		s.args = append(removeArgs(s.args, "--no-session"), "--session", s.id)
		s.env = append(s.env, "PI_CODING_AGENT_SESSION_DIR="+s.state)
	case BackendClaude, BackendCodex:
		key, defaultDir := "CLAUDE_CONFIG_DIR", ".claude"
		copied := map[string]bool{".credentials.json": true, "settings.json": true, "settings.local.json": true}
		if s.backend == BackendCodex {
			key, defaultDir = "CODEX_HOME", ".codex"
			copied = map[string]bool{"auth.json": true, "config.toml": true, "models_cache.json": true}
		}
		native := os.Getenv(key)
		if native == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return s, err
			}
			native = filepath.Join(h, defaultDir)
		}
		entries, err := os.ReadDir(native)
		if err != nil && !os.IsNotExist(err) {
			return s, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !copied[name] {
				continue
			}
			data, err := os.ReadFile(filepath.Join(native, name))
			if err != nil {
				return s, err
			}
			if err := os.WriteFile(filepath.Join(s.state, name), data, 0400); err != nil {
				return s, err
			}
		}
		env := []string{}
		for _, v := range s.env {
			if !strings.HasPrefix(v, key+"=") {
				env = append(env, v)
			}
		}
		s.env = append(env, key+"="+s.state)
		if s.backend == BackendClaude {
			source := filepath.Join(native, ".claude.json")
			if os.Getenv(key) == "" {
				h, err := os.UserHomeDir()
				if err != nil {
					return s, err
				}
				source = filepath.Join(h, ".claude.json")
			}
			if data, err := os.ReadFile(source); err == nil {
				if err = os.WriteFile(filepath.Join(s.state, ".claude.json"), data, 0600); err != nil {
					return s, err
				}
			} else if !os.IsNotExist(err) {
				return s, err
			}
			env := []string{}
			for _, v := range s.env {
				if !strings.HasPrefix(v, "HOME=") {
					env = append(env, v)
				}
			}
			s.env = append(env, "HOME="+s.state)
			id := opaque()
			s.id = id[:8] + "-" + id[8:12] + "-4" + id[13:16] + "-a" + id[17:20] + "-" + id[20:]
			s.args = append(removeArgs(s.args, "--no-session-persistence"), "--session-id", s.id)
		} else {
			s.args = removeArgs(s.args, "--ephemeral")
		}
	}
	return s, nil
}

func (s reviewSession) finalArgs(stdout []byte) ([]string, bool) {
	switch s.backend {
	case BackendPi:
		args := []string{}
		for i := 0; i < len(s.args); i++ {
			if s.args[i] == "--tools" {
				i++
				continue
			}
			args = append(args, s.args[i])
		}
		return append(args, "--no-tools"), true
	case BackendClaude:
		args := []string{}
		for i := 0; i < len(s.args); i++ {
			if s.args[i] == "--session-id" {
				i++
				continue
			}
			if s.args[i] == "--tools" {
				args = append(args, "--tools", "")
				i++
				continue
			}
			args = append(args, s.args[i])
		}
		return append(args, "--resume", s.id), true
	case BackendCodex:
		id := ""
		jsonLines(stdout, func(event map[string]json.RawMessage) {
			if field(event, "type") == "thread.started" {
				id = field(event, "thread_id")
			}
		})
		if id == "" {
			return nil, false
		}
		args := []string{"exec", "resume"}
		for i := 1; i < len(s.args)-1; i++ {
			if s.args[i] == "--sandbox" {
				i++
				continue
			}
			args = append(args, s.args[i])
		}
		return append(args, "-c", `sandbox_mode="read-only"`, id, "-"), true
	}
	return nil, false
}

func largeReview(x *Execution) bool {
	return len(x.Paths) > 25 || len(x.Diff) > 60*1024
}

func failedReviewPartial(x *Execution, done, previous reviewOutcome) reviewOutcome {
	if !largeReview(x) {
		return done
	}
	var retained *Verdict
	if usableReviewResult(done.Result) {
		retained = cloneReviewVerdict(done.Result)
	}
	if usableReviewResult(previous.Result) && moreCompleteReviewResult(previous.Result, retained) {
		retained = cloneReviewVerdict(previous.Result)
	}
	if retained == nil {
		retained = &Verdict{Head: x.Rules.Candidate, Coverage: []string{}, Findings: []Finding{}}
	}
	covered := make(map[string]bool, len(retained.Coverage))
	for _, path := range retained.Coverage {
		covered[path] = true
	}
	uncoveredByPath := make(map[string]UncoveredPath)
	addUncovered := func(paths []UncoveredPath) {
		for _, path := range paths {
			if !covered[path.Path] {
				if _, exists := uncoveredByPath[path.Path]; !exists {
					uncoveredByPath[path.Path] = path
				}
			}
		}
	}
	addUncovered(retained.Uncovered)
	if done.Result != nil {
		addUncovered(done.Result.Uncovered)
	}
	addUncovered(x.Uncovered)
	for _, path := range x.Paths {
		if !covered[path] {
			if _, exists := uncoveredByPath[path]; !exists {
				uncoveredByPath[path] = UncoveredPath{Path: path, Reason: "reviewer did not return a valid verdict"}
			}
		}
	}
	retained.Uncovered = retained.Uncovered[:0]
	for _, path := range uncoveredByPath {
		retained.Uncovered = append(retained.Uncovered, path)
	}
	slices.SortFunc(retained.Uncovered, func(a, b UncoveredPath) int { return strings.Compare(a.Path, b.Path) })
	if len(retained.Uncovered) > 0 || retained.Verdict == "partial" {
		retained.Verdict = "partial"
		done.Status = "partial-review"
	} else {
		switch retained.Verdict {
		case "clean":
			done.Status = "clean-review"
		case "findings":
			done.Status = "outstanding-findings"
		default:
			retained.Verdict = "partial"
			done.Status = "partial-review"
		}
	}
	done.Result = retained
	done.Answer.Reason = ""
	done.Answer.Diagnostic = diagnosticExcerpt("reviewer did not return a valid verdict; retained usable coverage and findings and marked unfinished paths uncovered\n"+done.Answer.Diagnostic, false)
	return done
}

func settleReviewBudget(done, previous reviewOutcome, exhausted string) reviewOutcome {
	settled := done
	best := done.Result
	if moreCompleteReviewResult(previous.Result, best) {
		best = previous.Result
	}
	if !usableReviewResult(best) {
		settled.Status, settled.Result = "inconclusive", nil
		settled.Answer.Reason = "review_budget"
		settled.Answer.Diagnostic = exhausted
		return settled
	}
	settled.Result = cloneReviewVerdict(best)
	if settled.Result.Verdict == "partial" || len(settled.Result.Uncovered) > 0 {
		for i := range settled.Result.Uncovered {
			if settled.Result.Uncovered[i].Reason == "not covered by reviewer within budget" {
				settled.Result.Uncovered[i].Reason = "review_budget"
			}
		}
		settled.Result.Verdict, settled.Status = "partial", "partial-review"
		settled.Answer.Reason, settled.Answer.Diagnostic = "", exhausted
		return settled
	} else {
		switch settled.Result.Verdict {
		case "clean":
			settled.Status = "clean-review"
		case "findings":
			settled.Status = "outstanding-findings"
		default:
			settled.Status, settled.Result = "inconclusive", nil
			settled.Answer.Reason = "review_budget"
			settled.Answer.Diagnostic = exhausted
			return settled
		}
	}
	settled.Answer.Reason = ""
	settled.Answer.Diagnostic = ""
	return settled
}

func usableReviewResult(result *Verdict) bool {
	return result != nil && result.Verdict != "inconclusive"
}

func moreCompleteReviewResult(candidate, current *Verdict) bool {
	candidateRank, currentRank := reviewResultRank(candidate), reviewResultRank(current)
	if candidateRank != currentRank {
		return candidateRank > currentRank
	}
	return candidateRank > 0 && len(candidate.Coverage) > len(current.Coverage)
}

func reviewResultRank(result *Verdict) int {
	if !usableReviewResult(result) {
		return 0
	}
	if result.Verdict == "partial" || len(result.Uncovered) > 0 {
		return 1
	}
	if result.Verdict == "clean" || result.Verdict == "findings" {
		return 2
	}
	if len(result.Coverage) > 0 {
		return 1
	}
	return 0
}

func cloneReviewVerdict(result *Verdict) *Verdict {
	cloned := *result
	cloned.Uncovered = append([]UncoveredPath(nil), result.Uncovered...)
	return &cloned
}

func addUsage(a, b TokenUsage) TokenUsage {
	source := "unknown"
	if a.CostSource == "provider" || b.CostSource == "provider" {
		source = "provider"
	} else if a.CostSource == "estimate" || b.CostSource == "estimate" {
		source = "estimate"
	}
	return TokenUsage{InputTokens: a.InputTokens + b.InputTokens, OutputTokens: a.OutputTokens + b.OutputTokens, CachedInputTokens: a.CachedInputTokens + b.CachedInputTokens, Tokens: a.Tokens + b.Tokens, CostUSD: a.CostUSD + b.CostUSD, CacheWriteTokens: a.CacheWriteTokens + b.CacheWriteTokens, CostSource: source, ModelCalls: a.ModelCalls + b.ModelCalls, WallMS: a.WallMS + b.WallMS, Incomplete: a.Incomplete || b.Incomplete}
}

func finalReviewAnswer(first, final agentAnswer) agentAnswer {
	if final.Model == "" {
		final.Model = first.Model
	}
	if final.Provider == "" {
		final.Provider = first.Provider
	}
	final.Usage = addUsage(first.Usage, final.Usage)
	final.UsageBreakdown = append(append([]UsageBreakdown(nil), first.UsageBreakdown...), final.UsageBreakdown...)
	final.Tokens, final.CostUSD = final.Usage.Tokens, final.Usage.CostUSD
	return final
}

func runBoundedReview(parent context.Context, x *Execution, dir, tree string) (reviewOutcome, runner.Confinement) {
	s, err := newReviewSession(x, dir)
	if err != nil {
		return reviewOutcome{Status: "inconclusive", Log: "private review session unavailable: " + err.Error()}, runner.Confinement{}
	}
	if x.Config.Backend == BackendCodex {
		if err = os.WriteFile(filepath.Join(dir, "schema.json"), []byte(verdictSchema(x.Full, len(x.PriorFindings) > 0 || len(x.Responses) > 0)), 0600); err != nil {
			return reviewOutcome{Status: "inconclusive", Log: "review schema unavailable"}, runner.Confinement{}
		}
	}
	policy, confinement := confinementFor("reviewer", x.Config, []string{s.state, s.temp})
	budget := reviewBudgetForExecution(x.ReviewBudget)
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	ctx = runner.WithExecutor(ctx, x.ID, Home)
	ctx, stop := runner.ProcessContext(ctx)
	defer stop()
	deadline, _ := ctx.Deadline()
	exploration, stopExploring := context.WithDeadline(ctx, time.Now().Add(time.Until(deadline)/2))
	defer stopExploring()
	spent := false
	run := func(turn context.Context, args []string, input []byte, budget int, stage string) (reviewOutcome, []byte) {
		exe, argv, err := runner.ConfinedCommand(policy, x.Config.Executable, args)
		if err != nil {
			return reviewOutcome{Status: "inconclusive", Log: "confinement launcher unavailable"}, nil
		}
		out, stderr := runner.NewBuffer(runner.StdoutLimit), runner.NewBuffer(runner.StderrLimit)
		turn, stopTurn := context.WithCancel(turn)
		defer stopTurn()
		var filtered *reviewOutput
		var stdout io.Writer = out
		if s.backend == BackendPi {
			filtered = newReviewOutput(stdout)
			stdout = filtered
		}
		stdout = stallWatch(stdout, x.Config.Backend, stopTurn)
		var calls *toolCallWatch
		if budget > 0 && s.backend == BackendPi {
			calls = &toolCallWatch{w: stdout, budget: budget, cancel: stopTurn}
			stdout = calls
		}
		started := time.Now()
		code, err := runner.RunProcess(turn, tree, exe, argv, input, reviewerExecutionEnv(s.env, x.ID), stdout, stderr)
		if filtered != nil {
			filtered.Flush()
		}
		_ = appendTranscript(x.Run, fmt.Sprintf("reviewer %s | %s %s | exit=%d", x.ID, s.backend, x.Config.Model, code), out.Bytes(), stderr.Bytes()) // Transcript capture supplements the authoritative bounded execution record.
		stopErr := executorStop(turn)
		result := reviewFrom(x, code, out, stderr, err, stopErr)
		if filtered != nil {
			result.Log += fmt.Sprintf("; stdout streamed=%d retained=%d", filtered.rawBytes, filtered.keptBytes)
			if result.Result == nil {
				diagnostic := result.Answer.Diagnostic
				diagnostic += fmt.Sprintf("\nprocess exit=%d", code)
				if err != nil {
					diagnostic += "; " + err.Error()
				}
				diagnostic += "\nlast stdout bytes:\n" + string(filtered.tail)
				result.Answer.Diagnostic = diagnosticExcerpt(diagnostic, false)
			}
		}
		if (errors.Is(stopErr, context.DeadlineExceeded) || calls != nil && calls.spent.Load()) && result.Result == nil {
			if completed := reviewFrom(x, 0, out, stderr, nil, nil); completed.Result != nil {
				result = completed
			}
		}
		result.Answer.Usage.WallMS = time.Since(started).Milliseconds()
		model := result.Answer.Model
		if model == "" {
			model = x.Config.Model
		}
		result.Answer.UsageBreakdown = []UsageBreakdown{{Stage: stage, Backend: x.Config.Backend, Model: model, Usage: result.Answer.Usage}}
		if errors.Is(err, runner.ErrWriterTreeUnknown) {
			result.Answer.Reason = "writer_tree_unknown"
		}
		if reason, failed := runner.ConfinementFailed(code, stderr.Bytes()); failed {
			result.Status, result.Result = "inconclusive", nil
			result.Log += "; " + reason
		}
		if calls != nil && calls.spent.Load() {
			spent = true
			result.Log += fmt.Sprintf("; tool-call budget %d spent", budget)
		}
		digest := x.InputDigest
		if digest == "" {
			digest = runner.BytesDigest(input)
		}
		result.InputDigests = map[string]string{x.ID: digest}
		return result, out.Bytes()
	}
	first, stdout := run(exploration, s.args, x.Input, x.ToolCallBudget, "review")
	nearLimit := errors.Is(exploration.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	stopped := nearLimit || spent
	if ctx.Err() == nil && first.Answer.Reason != "writer_tree_unknown" && (stopped || first.Answer.Reason == "invalid_output" || largeReview(x) && (first.Answer.Reason == "crash" || first.Answer.Reason == "detached_output" || first.Answer.Reason == "output_limit" || first.Answer.Reason == "context_overflow")) {
		args, ok := s.finalArgs(stdout)
		if !ok {
			return failedReviewPartial(x, first, reviewOutcome{}), confinement
		}
		data, inputErr := reviewFinalizationInput(x, first, stopped)
		if inputErr != nil {
			previous := first
			first.Status, first.Result = "inconclusive", nil
			first.Log += "; finalization input invalid: " + inputErr.Error()
			return failedReviewPartial(x, first, previous), confinement
		}
		final, _ := run(ctx, args, data, 0, "finalization")
		if final.Result == nil && final.Answer.Reason == "invalid_output" && ctx.Err() == nil {
			retryInput, retryErr := reviewFinalizationInput(x, final, false)
			if retryErr == nil {
				retry, _ := run(ctx, args, retryInput, 0, "finalization-retry")
				retry.Log = final.Log + "; one validation retry: " + retry.Log
				final = retry
			}
		}
		if final.Result == nil && (final.Answer.Reason == "invalid_output" || final.Answer.Reason == "crash" || final.Answer.Reason == "detached_output" || final.Answer.Reason == "output_limit" || final.Answer.Reason == "context_overflow") {
			reason, diagnostic := final.Answer.Reason, final.Answer.Diagnostic
			final = failedReviewPartial(x, final, first)
			final.Answer.Reason, final.Answer.Diagnostic = reason, diagnostic
		}
		final.Answer = finalReviewAnswer(first.Answer, final.Answer)
		final.InputDigests = mergeInputDigests(first.InputDigests, final.InputDigests)
		final.Log = first.Log + "; one finalization turn: " + final.Log
		final.Finalization = true
		if ctx.Err() != nil && parent.Err() == nil && budget < runner.ProcessTimeout(parent) {
			final = settleReviewBudget(final, first, reviewBudgetExhausted(x, 2))
		}
		return final, confinement
	}
	if (ctx.Err() != nil || nearLimit) && parent.Err() == nil && budget < runner.ProcessTimeout(parent) {
		first = settleReviewBudget(first, reviewOutcome{}, reviewBudgetExhausted(x, 1))
	}
	return first, confinement
}

func reviewFinalizationInput(x *Execution, first reviewOutcome, nearLimit bool) ([]byte, error) {
	original, evidence, ok := strings.Cut(string(x.Input), "\n\nDiff:\n")
	if !ok {
		var legacy map[string]json.RawMessage
		if err := json.Unmarshal(x.Input, &legacy); err != nil {
			return nil, errors.New("decode original review input: missing diff section")
		}
		encoded, _ := json.Marshal(legacy)
		original = string(encoded)
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal([]byte(original), &metadata); err != nil {
		return nil, fmt.Errorf("decode original review input: %w", err)
	}
	input := map[string]any{}
	for _, key := range []string{"Head", "Paths", "PriorFindings", "ClosedFindings", "Responses", "Contract"} {
		if value := metadata[key]; len(value) > 0 {
			var decoded any
			if err := json.Unmarshal(value, &decoded); err != nil {
				return nil, fmt.Errorf("decode original review %s: %w", key, err)
			}
			input[key] = decoded
		}
	}
	if paths, ok := input["Paths"].([]any); ok && len(x.Uncovered) > 0 {
		excluded := make(map[string]bool, len(x.Uncovered))
		for _, path := range x.Uncovered {
			excluded[path.Path] = true
		}
		covered := make([]any, 0, len(paths))
		for _, path := range paths {
			if name, ok := path.(string); ok && !excluded[name] {
				covered = append(covered, name)
			}
		}
		input["Paths"] = covered
	}
	input["Controller"] = "Return your verdict now. Stop exploring. No further tools or investigation. Use the evidence already gathered in this session and the supplied changed hunks. Return only the required JSON object."
	if !nearLimit {
		defect := safeMessage(first.Answer.Diagnostic)
		input["PreviousAnswerError"] = defect
		input["Controller"] = "The previous answer failed validation: " + defect + ". Correct that defect in your verdict. " + input["Controller"].(string)
	}
	header, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return append(append(header, []byte("\n\nDiff:\n")...), []byte(evidence)...), nil
}

func hunkContext(files []reviewFile, ranges map[string][][2]int) []reviewFile {
	const contextLines = 20
	for i := range files {
		spans := ranges[files[i].Path]
		if len(spans) == 0 {
			continue
		}
		lines := strings.SplitAfter(files[i].Lines, "\n")
		var excerpt strings.Builder
		omitted := false
		for n, line := range lines {
			if line == "" {
				continue
			}
			number := n + 1
			if prefix, _, ok := strings.Cut(line, ": "); ok {
				if parsed, err := strconv.Atoi(prefix); err == nil {
					number = parsed
				}
			}
			keep := false
			for _, span := range spans {
				if number >= span[0]-contextLines && number <= span[1]+contextLines {
					keep = true
					break
				}
			}
			if keep {
				if omitted {
					excerpt.WriteString("[omitted]\n")
					omitted = false
				}
				excerpt.WriteString(line)
			} else {
				omitted = true
			}
		}
		if omitted {
			excerpt.WriteString("[omitted]\n")
		}
		files[i].Lines = excerpt.String()
	}
	return files
}

func toolCallBudget(paths int) int {
	return min(max(2+paths, 6), 40)
}

const maxWatchedLineBytes = 64 * 1024

type toolCallWatch struct {
	w          io.Writer
	partial    []byte
	discarding bool
	calls      int
	budget     int
	spent      atomic.Bool
	cancel     func()
}

func (t *toolCallWatch) Write(p []byte) (int, error) {
	original := p
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if !t.discarding {
				if len(t.partial)+len(p) > maxWatchedLineBytes {
					t.partial = t.partial[:0]
					t.discarding = true
				} else {
					t.partial = append(t.partial, p...)
				}
			}
			break
		}
		if !t.discarding {
			if len(t.partial)+i > maxWatchedLineBytes {
				t.partial = t.partial[:0]
			} else {
				t.partial = append(t.partial, p[:i]...)
				t.observe(t.partial)
				t.partial = t.partial[:0]
			}
		}
		t.discarding = false
		p = p[i+1:]
	}
	return t.w.Write(original)
}

func (t *toolCallWatch) observe(line []byte) {
	var event struct {
		Type string `json:"type"`
	}
	if !bytes.Contains(line, []byte("tool_execution_start")) && !bytes.Contains(line, []byte("turn_end")) {
		return
	}
	_ = json.Unmarshal(line, &event)
	switch event.Type {
	case "tool_execution_start":
		t.calls++
	case "turn_end":
		if t.calls >= t.budget && !t.spent.Swap(true) {
			t.cancel()
		}
	}
}
