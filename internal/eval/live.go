package eval

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/daemonutil"
)

type runOptions struct {
	cleanup      func(string) error
	Split        string
	JudgeModel   string
	Corpus       string
	Out          string
	Model        string
	Pi           string
	Backend      string
	Agent        string
	BaseURL      string
	Label        string
	Cases        []string
	Parallel     int
	Passes       int
	ReviewShards bool
	Settle       time.Duration
}

type RunConfig struct {
	Split             string    `json:"split"`
	Label             string    `json:"label"`
	Started           time.Time `json:"started"`
	Finished          time.Time `json:"finished"`
	Model             string    `json:"model"`
	Backend           string    `json:"backend"`
	PiVersion         string    `json:"pi_version"`
	BaseURL           string    `json:"base_url,omitempty"`
	GreenhouseVersion string    `json:"greenhouse_version"`
	GoVersion         string    `json:"go_version"`
	CorpusVersion     int       `json:"corpus_version"`
	CorpusRevision    int       `json:"corpus_revision"`
	CorpusDigest      string    `json:"corpus_digest"`
	ScoredRevision    int       `json:"scored_corpus_revision"`
	ScoredDigest      string    `json:"scored_corpus_digest"`
	Cases             []string  `json:"cases"`
	Parallel          int       `json:"parallel"`
	ReviewPasses      int       `json:"review_passes"`
	ReviewShards      bool      `json:"review_shards,omitempty"`
	MaxSpan           int       `json:"max_span"`
	BarHighRecall     float64   `json:"bar_high_recall"`
}

type Usage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheRead  int     `json:"cache_read"`
	CacheWrite int     `json:"cache_write"`
	Reasoning  int     `json:"reasoning"`
	CostUSD    float64 `json:"cost_usd"`
}

type CaseRecord struct {
	ID               string            `json:"id"`
	Target           string            `json:"target"`
	Candidate        string            `json:"candidate"`
	Status           string            `json:"status"`
	Log              string            `json:"log"`
	Args             []string          `json:"args"`
	InputDigest      string            `json:"input_digest"`
	InputVerified    bool              `json:"input_verified"`
	ReportedProvider string            `json:"reported_provider"`
	ReportedModel    string            `json:"reported_model"`
	ThinkingLevel    string            `json:"thinking_level"`
	Usage            Usage             `json:"usage"`
	LatencyMillis    int64             `json:"latency_ms"`
	ShardCount       int               `json:"shard_count,omitempty"`
	ModelAnswer      string            `json:"model_answer"`
	ModelAnswers     map[string]string `json:"model_answers,omitempty"`
	ModelFindings    json.RawMessage   `json:"model_findings"`
	Findings         []Finding         `json:"findings"`
	Error            string            `json:"error,omitempty"`
	Score            CaseScore         `json:"score"`
}

type Report struct {
	Config        RunConfig    `json:"config"`
	Summary       Summary      `json:"summary"`
	CostUSD       float64      `json:"cost_usd"`
	LatencyMillis LatencyStats `json:"latency_ms"`
	Cases         []CaseRecord `json:"cases"`
}

type LatencyStats struct {
	Total int64 `json:"total"`
	Mean  int64 `json:"mean"`
	Max   int64 `json:"max"`
}

func command(dir string, env []string, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var gitEnv = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Eval", "GIT_AUTHOR_EMAIL=eval@example.invalid", "GIT_COMMITTER_NAME=Eval", "GIT_COMMITTER_EMAIL=eval@example.invalid", "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z"}

func writeTree(root string, tree map[string]string) error {
	for name, body := range tree {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// buildRepo commits the base tree, then the head tree, with fixed identities
// and dates so commit IDs are stable across runs.
func buildRepo(dir string, k Case) (string, string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "init", "-q", "-b", "main"); err != nil {
		return "", "", err
	}
	if err := writeTree(dir, k.Base); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "add", "-A"); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		return "", "", err
	}
	target, err := command(dir, gitEnv, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	for name := range k.Base {
		if _, ok := k.Head[name]; !ok {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
				return "", "", err
			}
		}
	}
	if err := writeTree(dir, k.Head); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "add", "-A"); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "commit", "-q", "-m", k.Intent); err != nil {
		return "", "", err
	}
	head, err := command(dir, gitEnv, "git", "rev-parse", "HEAD")
	return target, head, err
}

type axiClient struct {
	bin, repo string
	env       []string
}

func (a axiClient) call(q map[string]any) (map[string]any, error) {
	q["version"] = 1
	b, _ := json.Marshal(q)
	c := exec.Command(a.bin, "axi")
	c.Dir = a.repo
	c.Env = append(os.Environ(), a.env...)
	c.Stdin = bytes.NewReader(b)
	out, err := c.Output()
	var v map[string]any
	if json.Unmarshal(out, &v) != nil {
		return nil, fmt.Errorf("axi %s: %v: %s", q["op"], err, out)
	}
	return v, nil
}

func (a axiClient) mutate(v map[string]any, op string, extra map[string]any) (map[string]any, error) {
	q := map[string]any{"op": op, "run_id": v["run_id"], "input_id": v["input_id"], "expected": v["token"], "gate_id": "none", "action_id": "eval-" + op}
	maps.Copy(q, extra)
	r, err := a.call(q)
	if err != nil {
		return nil, err
	}
	if r["outcome"] != "ok" {
		return nil, fmt.Errorf("%s refused: %v", op, r["error"])
	}
	return r, nil
}

type piEvents struct {
	Answer, Provider, Model, Thinking string
	Usage                             Usage
}

func parseEvents(b []byte) piEvents {
	var p piEvents
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 4096), 8*1024*1024)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Role     string `json:"role"`
				Provider string `json:"provider"`
				Model    string `json:"model"`
				Thinking string `json:"thinkingLevel"`
				Content  []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				Usage struct {
					Input      int `json:"input"`
					Output     int `json:"output"`
					CacheRead  int `json:"cacheRead"`
					CacheWrite int `json:"cacheWrite"`
					Reasoning  int `json:"reasoning"`
					Cost       struct {
						Total float64 `json:"total"`
					} `json:"cost"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "message_end" || ev.Message.Role != "assistant" {
			continue
		}
		m := ev.Message
		p.Provider, p.Model, p.Thinking = m.Provider, m.Model, m.Thinking
		p.Usage.Input += m.Usage.Input
		p.Usage.Output += m.Usage.Output
		p.Usage.CacheRead += m.Usage.CacheRead
		p.Usage.CacheWrite += m.Usage.CacheWrite
		p.Usage.Reasoning += m.Usage.Reasoning
		p.Usage.CostUSD += m.Usage.Cost.Total
		p.Answer = ""
		for _, c := range m.Content {
			if c.Type == "text" {
				p.Answer += c.Text
			}
		}
	}
	return p
}

var credentialExpiry = regexp.MustCompile(`"credential_expires_at":"[^"]*"`)

func parseClaudeEvents(b []byte) piEvents {
	p := piEvents{Provider: "claude"}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 4096), 8*1024*1024)
	for sc.Scan() {
		var ev struct {
			Type       string          `json:"type"`
			Result     string          `json:"result"`
			Structured json.RawMessage `json:"structured_output"`
			Cost       float64         `json:"total_cost_usd"`
			Usage      map[string]struct {
				Input      int `json:"inputTokens"`
				Output     int `json:"outputTokens"`
				CacheRead  int `json:"cacheReadInputTokens"`
				CacheWrite int `json:"cacheCreationInputTokens"`
				Thinking   int `json:"thinkingTokens"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "result" {
			continue
		}
		p.Answer = ev.Result
		if len(ev.Structured) > 0 && string(ev.Structured) != "null" {
			p.Answer = string(ev.Structured)
		}
		p.Usage.CostUSD = ev.Cost
		for model, u := range ev.Usage {
			p.Model = model
			p.Usage.Input, p.Usage.Output, p.Usage.CacheRead, p.Usage.CacheWrite, p.Usage.Reasoning = u.Input, u.Output, u.CacheRead, u.CacheWrite, u.Thinking
		}
	}
	return p
}

// compactEvents drops message_update events. They stream deltas whose final
// content the matching message_end event repeats.
func compactEvents(b []byte) []byte {
	var out bytes.Buffer
	for _, line := range bytes.SplitAfter(b, []byte("\n")) {
		var ev struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.Type == "message_update" {
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}

func reviewShardCount(review map[string]any) int {
	shardRecord, _ := review["shards"].(map[string]any)
	shards, _ := shardRecord["shards"].([]any)
	if len(shards) == 0 {
		return 1
	}
	return len(shards)
}

func modelFindings(answer string) json.RawMessage {
	var v struct {
		Findings json.RawMessage `json:"findings"`
	}
	if json.Unmarshal([]byte(answer), &v) != nil || v.Findings == nil {
		return json.RawMessage("null")
	}
	return v.Findings
}

func buildExternalRepo(dir string, k Case) (string, string, error) {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", "", err
	}
	if _, err := command("", gitEnv, "git", "clone", "--no-checkout", "--quiet", k.Source.Repo, dir); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "fetch", "--no-tags", "origin", k.Source.Target, k.Source.Head); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "checkout", "--detach", k.Source.Head); err != nil {
		return "", "", err
	}
	if _, err := command(dir, gitEnv, "git", "merge-base", "--is-ancestor", k.Source.Target, k.Source.Head); err != nil {
		return "", "", fmt.Errorf("external case %s target is not an ancestor of its head: %w", k.ID, err)
	}
	for _, e := range append(append([]Expected(nil), k.Expected...), k.Avoid...) {
		cmd := exec.Command("git", "cat-file", "blob", k.Source.Head+":"+e.File)
		cmd.Dir = dir
		body, err := cmd.Output()
		if err != nil {
			return "", "", fmt.Errorf("external case %s file %s: %w", k.ID, e.File, err)
		}
		if err := checkRange(map[string]string{e.File: string(body)}, e.File, e.Start, e.End); err != nil {
			return "", "", fmt.Errorf("external case %s: %w", k.ID, err)
		}
	}
	return k.Source.Target, k.Source.Head, nil
}

func runCase(o runOptions, bin, shimBin, work string, k Case, capture string) (rec CaseRecord) {
	rec = CaseRecord{ID: k.ID}
	fail := func(err error) CaseRecord {
		rec.Error = err.Error()
		rec.Status = "eval-error"
		rec.Score, _ = ScoreCase(k, rec.Status, nil, nil)
		return rec
	}
	repo, home := filepath.Join(work, "repo"), filepath.Join(work, "state")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(capture, 0o755); err != nil {
		return fail(err)
	}
	var target, head string
	var err error
	if k.Source.Kind == "external" {
		target, head, err = buildExternalRepo(repo, k)
	} else {
		target, head, err = buildRepo(repo, k)
	}
	if err != nil {
		return fail(err)
	}
	rec.Target, rec.Candidate = target, head
	executable := o.Pi
	backends := map[string]any{"version": 2, "writable": map[string][]string{"reviewer": {capture}}}
	if o.Passes > 0 {
		backends["review_passes"] = o.Passes
	}
	if o.ReviewShards {
		backends["review_shards"] = true
	}
	if o.Backend == "claude" {
		executable = o.Agent
	}
	backendsJSON, _ := json.Marshal(backends)
	if err := os.WriteFile(filepath.Join(home, "backends.json"), backendsJSON, 0o600); err != nil {
		return fail(err)
	}
	cfg, _ := json.Marshal(shimConfig{Pi: executable, Capture: capture})
	cfgPath := filepath.Join(work, "shim.json")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return fail(err)
	}
	native := filepath.Join(work, "bin")
	if err := os.MkdirAll(native, 0700); err != nil {
		return fail(err)
	}
	name := o.Backend
	if name == "" {
		name = "pi"
	}
	if err := os.Symlink(shimBin, filepath.Join(native, name)); err != nil {
		return fail(err)
	}
	a := axiClient{bin: bin, repo: repo, env: []string{"GREENHOUSE_HOME=" + home, shimEnv + "=" + cfgPath, "PATH=" + native + ":" + os.Getenv("PATH")}}

	defer func() {
		stop := o.cleanup
		if stop == nil {
			stop = daemonutil.StopDaemon
		}
		if err := stop(home); err != nil {
			rec.Error = err.Error()
			rec.Status = "eval-error"
		}
	}()
	v, err := a.call(map[string]any{"op": "attach"})
	if err != nil {
		return fail(err)
	}
	settings := map[string]any{"mode": "auto", "preset": "one-pass", "limit": 4, "rules": append([]string{}, k.Rules...), "reviewer_backend": o.Backend, "reviewer_model": o.Model, "fixer_backend": "pi", "fixer_model": "openai/gpt-5.6-luna"}
	if v, err = a.mutate(v, "apply", map[string]any{"settings": settings, "reason": "evaluation case " + k.ID}); err != nil {
		return fail(err)
	}
	if v, err = a.mutate(v, "resolve-rules", nil); err != nil {
		return fail(err)
	}
	if v, err = a.mutate(v, "prepare", map[string]any{"intent": k.Intent, "target": target}); err != nil {
		return fail(err)
	}
	if _, err = a.mutate(v, "review", nil); err != nil {
		return fail(err)
	}
	deadline := time.Now().Add(o.Settle)
	var review map[string]any
	for {
		v, err = a.call(map[string]any{"op": "inspect"})
		if err != nil {
			return fail(err)
		}
		run, _ := v["run"].(map[string]any)
		review, _ = run["review"].(map[string]any)
		if review != nil && review["status"] != "running" {
			break
		}
		if time.Now().After(deadline) {
			return fail(errors.New("review did not settle"))
		}
		time.Sleep(time.Second)
	}
	rec.ShardCount = reviewShardCount(review)
	var x struct {
		Status      string   `json:"status"`
		Log         string   `json:"log"`
		Args        []string `json:"args"`
		Input       []byte   `json:"input"`
		InputDigest string   `json:"input_digest"`
		AllPaths    []string `json:"all_paths"`
		Result      *struct {
			Coverage []string  `json:"coverage"`
			Findings []Finding `json:"findings"`
		} `json:"result"`
	}
	b, _ := json.Marshal(review)
	if err := json.Unmarshal(b, &x); err != nil {
		return fail(err)
	}
	rec.Status, rec.Log, rec.Args, rec.InputDigest = x.Status, x.Log, x.Args, x.InputDigest
	captures, err := readReviewCaptures(capture)
	if err != nil {
		return fail(err)
	}
	rec.InputVerified = reviewCapturesVerified(review, captures, o.Passes, x.Input)
	var firstStart, lastEnd time.Time
	for _, item := range captures {
		if !item.HasTiming {
			continue
		}
		if firstStart.IsZero() || item.Timing.Start.Before(firstStart) {
			firstStart = item.Timing.Start
		}
		if lastEnd.IsZero() || item.Timing.End.After(lastEnd) {
			lastEnd = item.Timing.End
		}
	}
	if !firstStart.IsZero() && lastEnd.After(firstStart) {
		rec.LatencyMillis = lastEnd.Sub(firstStart).Milliseconds()
	}
	answers := make(map[string]string)
	for i := range captures {
		item := &captures[i]
		item.Events = credentialExpiry.ReplaceAll(compactEvents(item.Events), []byte(`"credential_expires_at":"<redacted>"`))
		if item.HasEvents {
			if err := os.WriteFile(filepath.Join(item.Dir, "events.jsonl"), item.Events, 0o600); err != nil {
				return fail(err)
			}
		}
		p := parseEvents(item.Events)
		if o.Backend == "claude" {
			p = parseClaudeEvents(item.Events)
		}
		if rec.ReportedProvider == "" && p.Provider != "" {
			rec.ReportedProvider = p.Provider
		}
		if rec.ReportedModel == "" && p.Model != "" {
			rec.ReportedModel = p.Model
		}
		if rec.ThinkingLevel == "" && p.Thinking != "" {
			rec.ThinkingLevel = p.Thinking
		}
		rec.Usage.Input += p.Usage.Input
		rec.Usage.Output += p.Usage.Output
		rec.Usage.CacheRead += p.Usage.CacheRead
		rec.Usage.CacheWrite += p.Usage.CacheWrite
		rec.Usage.Reasoning += p.Usage.Reasoning
		rec.Usage.CostUSD += p.Usage.CostUSD
		if p.Answer != "" {
			answers[item.ID] = p.Answer
		}
	}
	rec.ModelAnswers = answers
	if len(answers) == 1 {
		for _, answer := range answers {
			rec.ModelAnswer = answer
		}
	}
	rec.ModelFindings = modelFindingsFromAnswers(answers)
	compatibilityID, _ := review["id"].(string)
	if o.Passes > 1 {
		compatibilityID += "-pass-1"
	}
	for _, item := range captures {
		if item.ID != compatibilityID {
			continue
		}
		for _, name := range []string{"input.json", "argv.json", "events.jsonl", "stderr.log", "timing.json"} {
			if err := copyCaptureFile(filepath.Join(item.Dir, name), filepath.Join(capture, name)); err != nil {
				return fail(err)
			}
		}
		break
	}
	rec.Findings = []Finding{}
	if x.Result != nil {
		rec.Findings = x.Result.Findings
		paths := x.AllPaths
		if len(paths) == 0 {
			var input struct {
				Paths []string `json:"Paths"`
			}
			if json.Unmarshal(x.Input, &input) == nil {
				paths = input.Paths
			}
		}
		if len(paths) > 0 && len(paths) == len(x.Result.Coverage) {
			covered := map[string]bool{}
			for _, path := range x.Result.Coverage {
				covered[path] = true
			}
			rec.Score.FullCoverage = len(covered) == len(paths)
			for _, path := range paths {
				if !covered[path] {
					rec.Score.FullCoverage = false
				}
			}
		}
	}
	score, _ := ScoreCase(k, rec.Status, rec.Findings, nil)
	score.FullCoverage = rec.Score.FullCoverage
	rec.Score = score
	return rec
}

func redactText(s string, secrets []string) string {
	for _, v := range secrets {
		s = strings.ReplaceAll(s, v, "<redacted>")
	}
	return s
}

// redactRecord removes credentials from the finding text before it is judged,
// so adjudication digests match the published report.
func redactRecord(rec *CaseRecord, secrets []string) {
	for i := range rec.Findings {
		rec.Findings[i].Explanation = redactText(rec.Findings[i].Explanation, secrets)
		rec.Findings[i].Action = redactText(rec.Findings[i].Action, secrets)
	}
	rec.ModelAnswer = redactText(rec.ModelAnswer, secrets)
	for id, answer := range rec.ModelAnswers {
		rec.ModelAnswers[id] = redactText(answer, secrets)
	}
	if len(rec.ModelFindings) > 0 {
		rec.ModelFindings = json.RawMessage(redactText(string(rec.ModelFindings), secrets))
	}
}

func secretValues() []string {
	var out []string
	for _, v := range os.Environ() {
		name, value, _ := strings.Cut(v, "=")
		name = strings.ToUpper(name)
		if len(value) >= 8 && (strings.Contains(name, "KEY") || strings.Contains(name, "TOKEN") || strings.Contains(name, "SECRET") || strings.Contains(name, "PASSWORD")) {
			out = append(out, value)
		}
	}
	return out
}

func redactTree(dir string) error {
	secrets := secretValues()
	return filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		changed := b
		for _, s := range secrets {
			changed = bytes.ReplaceAll(changed, []byte(s), []byte("<redacted>"))
		}
		if !bytes.Equal(changed, b) {
			return os.WriteFile(p, changed, info.Mode())
		}
		return nil
	})
}

func aggregateRun[T any](records []T, fields func(T) (string, float64, int64)) ([]string, float64, LatencyStats) {
	cases := make([]string, 0, len(records))
	var cost float64
	var latency LatencyStats
	for _, record := range records {
		id, price, duration := fields(record)
		cases = append(cases, id)
		cost += price
		latency.Total += duration
		latency.Max = max(latency.Max, duration)
	}
	if len(records) > 0 {
		latency.Mean = latency.Total / int64(len(records))
	}
	return cases, cost, latency
}

func runParallel[T any](parallel, count int, run func(int) T) []T {
	results := make([]T, count)
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < parallel; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = run(i)
			}
		}()
	}
	for i := range count {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

func runLive(o runOptions) (*Report, error) {
	if o.BaseURL != "" {
		return nil, errors.New("configure evaluation routing in native agent settings; -base-url is retired")
	}
	c, err := LoadCorpus(o.Corpus)
	if err != nil {
		return nil, err
	}
	cases, err := selectCases(c, o.Split, o.Cases)
	if err != nil {
		return nil, err
	}
	split, _ := normalizedSplit(o.Split)
	if o.Out, err = filepath.Abs(o.Out); err != nil {
		return nil, err
	}
	if _, err := os.Stat(o.Out); err == nil {
		return nil, fmt.Errorf("output %s already exists", o.Out)
	}
	root, err := command("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "ge")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }() // Best-effort temporary workspace cleanup.
	bin := filepath.Join(work, "greenhouse")
	if _, err := command(root, nil, "go", "build", "-o", bin, "./cmd/greenhouse"); err != nil {
		return nil, err
	}
	shimBin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	agent, backend := o.Pi, "pi-json-v1"
	if o.Backend == "claude" {
		agent, backend = o.Agent, "claude-stream-json-v1"
	}
	piVersion, err := command("", nil, agent, "--version")
	if err != nil {
		return nil, err
	}
	version, err := command(root, nil, "git", "describe", "--always", "--dirty", "--abbrev=40")
	if err != nil {
		return nil, err
	}
	r := &Report{Config: RunConfig{Split: split, Label: o.Label, Started: time.Now().UTC(), Model: o.Model, Backend: backend, PiVersion: piVersion, BaseURL: o.BaseURL, GreenhouseVersion: version, GoVersion: runtime.Version(), CorpusVersion: c.Version, CorpusRevision: c.Revision, CorpusDigest: c.Digest, ScoredRevision: c.Revision, ScoredDigest: c.Digest, Parallel: o.Parallel, ReviewPasses: o.Passes, ReviewShards: o.ReviewShards, MaxSpan: maxSpan, BarHighRecall: barHighRecall}}
	secrets := secretValues()
	records := runParallel(o.Parallel, len(cases), func(i int) CaseRecord {
		k := cases[i]
		rec := runCase(o, bin, shimBin, filepath.Join(work, fmt.Sprintf("h%02d", i)), k, filepath.Join(o.Out, "cases", k.ID))
		redactRecord(&rec, secrets)
		fmt.Fprintf(os.Stderr, "%s: %s detected=%d/%d false_positives=%d %dms\n", k.ID, rec.Status, rec.Score.Detected, rec.Score.Expected, rec.Score.FalsePositives, rec.LatencyMillis)
		return rec
	})
	r.Config.Finished = time.Now().UTC()
	r.Config.Cases, r.CostUSD, r.LatencyMillis = aggregateRun(records, func(rec CaseRecord) (string, float64, int64) {
		return rec.ID, rec.Usage.CostUSD, rec.LatencyMillis
	})
	r.Cases = records
	r.Summary = summarizeRecords(records)
	if o.JudgeModel != "" {
		a, err := judgeReport(r, c, judgeOptions{o.JudgeModel, o.Pi, o.BaseURL, o.Parallel})
		if err != nil {
			return nil, err
		}
		if err := rescoreReport(r, c, a); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(o.Out, 0o755); err != nil {
			return nil, err
		}
		if err := writeAdjudications(o.Out, a); err != nil {
			return nil, err
		}
	}
	if err := writeReport(o.Out, r); err != nil {
		return nil, err
	}
	return r, redactTree(o.Out)
}

func summarizeRecords(records []CaseRecord) Summary {
	var scores []CaseScore
	for _, rec := range records {
		if rec.Status != "eval-error" {
			scores = append(scores, rec.Score)
		}
	}
	return Summarize(scores)
}

func rescoreReport(r *Report, c *Corpus, a *Adjudications) error {
	cases := map[string]Case{}
	for _, k := range c.Cases {
		cases[k.ID] = k
	}
	records := map[string][]Record{}
	if a != nil {
		for _, rec := range a.Records {
			records[rec.Case] = append(records[rec.Case], rec)
		}
	}
	for i := range r.Cases {
		rec := &r.Cases[i]
		k, ok := cases[rec.ID]
		if !ok {
			return fmt.Errorf("case %s not in corpus", rec.ID)
		}
		score, err := ScoreCase(k, rec.Status, rec.Findings, records[rec.ID])
		score.FullCoverage = rec.Score.FullCoverage
		if err != nil {
			return err
		}
		rec.Score = score
		delete(records, rec.ID)
	}
	for id := range records {
		return fmt.Errorf("adjudication records name case %s, which the report lacks", id)
	}
	r.Config.ScoredRevision, r.Config.ScoredDigest = c.Revision, c.Digest
	r.Summary = summarizeRecords(r.Cases)
	return nil
}

func pct(p *float64) string {
	if p == nil {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", *p*100)
}

func writeReport(dir string, r *Report) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	var md strings.Builder
	s := r.Summary
	fmt.Fprintf(&md, "# Review evaluation: %s\n\n", r.Config.Label)
	agent, pricing := "Pi "+r.Config.PiVersion, "Pi catalog pricing"
	if r.Config.Backend == "claude-stream-json-v1" {
		agent, pricing = "Claude Code "+strings.TrimSuffix(r.Config.PiVersion, " (Claude Code)"), "Claude Code list pricing"
	}
	fmt.Fprintf(&md, "- Model: `%s` through `%s`, %s\n", r.Config.Model, r.Config.Backend, agent)
	fmt.Fprintf(&md, "- Greenhouse: `%s`, corpus v%d revision %d `%s`\n", r.Config.GreenhouseVersion, r.Config.CorpusVersion, r.Config.CorpusRevision, r.Config.CorpusDigest)
	fmt.Fprintf(&md, "- Split: `%s`; counts by split: %v; counts by stratum: %v\n", r.Config.Split, s.BySplit, s.ByStratum)
	fmt.Fprintf(&md, "- Scored with corpus revision %d `%s`\n", r.Config.ScoredRevision, r.Config.ScoredDigest)
	fmt.Fprintf(&md, "- Started %s, finished %s, parallel %d, review passes %d\n\n", r.Config.Started.Format(time.RFC3339), r.Config.Finished.Format(time.RFC3339), r.Config.Parallel, r.Config.ReviewPasses)
	bar := "not met"
	if s.BarMet {
		bar = "met"
	}
	fmt.Fprintf(&md, "Bar (high-severity recall >= %.0f%%, no blocking result on clean cases): **%s**\n\n", r.Config.BarHighRecall*100, bar)
	fmt.Fprintf(&md, "| Metric | Value |\n|---|---|\n")
	fmt.Fprintf(&md, "| High-severity recall | %s (%d/%d) |\n", pct(s.HighRecall), s.HighDetected, s.HighExpected)
	fmt.Fprintf(&md, "| Recall | %s (%d/%d) |\n", pct(s.Recall), s.Detected, s.Expected)
	fmt.Fprintf(&md, "| Full-coverage reviews | %s (%d/%d) |\n", pct(s.FullCoverageRate), s.FullCoverageCases, s.Cases)
	fmt.Fprintf(&md, "| Recall on full-coverage reviews | %s (%d/%d) |\n", pct(s.FullCoverageRecall), s.FullCoverageDetected, s.FullCoverageExpected)
	fmt.Fprintf(&md, "| Precision | %s (%d/%d) |\n", pct(s.Precision), s.Matched, s.Findings-s.Allowed)
	fmt.Fprintf(&md, "| Allowed judgment findings (excluded from precision) | %d |\n", s.Allowed)
	fmt.Fprintf(&md, "| Priority accuracy | %s (%d/%d) |\n", pct(s.PriorityAccuracy), s.PriorityCorrect, s.PriorityJudged)
	fmt.Fprintf(&md, "| False positives (clean / noise / all) | %d / %d / %d |\n", s.CleanFalsePositives, s.NoiseFalsePositives, s.FalsePositives)
	fmt.Fprintf(&md, "| False positives judged a different defect at an expected location | %d |\n", s.WrongDefect)
	fmt.Fprintf(&md, "| Eligible findings without an adjudication record (not credited) | %d |\n", s.Unadjudicated)
	fmt.Fprintf(&md, "| Blocking results on clean cases | %d |\n", s.CleanBlocking)
	fmt.Fprintf(&md, "| Inconclusive reviews | %d/%d |\n", s.Inconclusive, s.Cases)
	fmt.Fprintf(&md, "| Cost (%s) | $%.4f |\n", pricing, r.CostUSD)
	fmt.Fprintf(&md, "| Latency total / mean / max | %.1fs / %.1fs / %.1fs |\n\n", float64(r.LatencyMillis.Total)/1000, float64(r.LatencyMillis.Mean)/1000, float64(r.LatencyMillis.Max)/1000)
	fmt.Fprintf(&md, "| Case | Status | Shards | Detected | False positives | Blocking | Priority | Cost | Latency |\n|---|---|---:|---|---|---|---|---|---|\n")
	recs := append([]CaseRecord(nil), r.Cases...)
	sort.SliceStable(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
	for _, c := range recs {
		shards := "unknown"
		if c.ShardCount > 0 {
			shards = fmt.Sprint(c.ShardCount)
		}
		fmt.Fprintf(&md, "| %s | %s | %s | %d/%d | %d | %d | %d/%d | $%.4f | %.1fs |\n", c.ID, c.Status, shards, c.Score.Detected, c.Score.Expected, c.Score.FalsePositives, c.Score.Blocking, c.Score.PriorityCorrect, c.Score.PriorityJudged, c.Usage.CostUSD, float64(c.LatencyMillis)/1000)
	}
	fmt.Fprintf(&md, "\nPer-execution `reviews/<execution-id>/input.json` holds the exact bytes Greenhouse delivered to the reviewer on stdin; `argv.json`, `events.jsonl` and `timing.json` are isolated by reviewer execution through `%s`. Unsplit cases also keep compatibility copies at the case root.\n", r.Config.Backend)
	return os.WriteFile(filepath.Join(dir, "report.md"), []byte(md.String()), 0o644)
}
