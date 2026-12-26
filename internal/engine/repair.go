package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
	"github.com/Thanhbinh1905/greenhouse/internal/runner"
)

type FixerConfig struct {
	Native           bool           `json:"native,omitempty"`
	DisabledMCP      string         `json:"disabled_mcp,omitempty"`
	InstructionsFile string         `json:"instructions_file,omitempty"`
	Backend          string         `json:"backend,omitempty"`
	Executable       string         `json:"executable"`
	Model            string         `json:"model"`
	Effort           string         `json:"effort,omitempty"`
	Provider         ProviderConfig `json:"provider"`
	Name             string         `json:"name"`
	Email            string         `json:"email"`
	Checks           [][]string     `json:"checks"`
}
type CheckResult struct {
	Args             []string `json:"args"`
	ExecutableDigest string   `json:"executable_digest"`
	Exit             int      `json:"exit"`
	Log              string   `json:"log"`
	Output           string   `json:"output,omitempty"`
	Status           string   `json:"status"`
}
type Repair struct {
	ID               string               `json:"id"`
	StartedAt        time.Time            `json:"started_at,omitempty"`
	Stage            string               `json:"stage,omitempty"`
	Actor            string               `json:"actor"`
	Binding          string               `json:"binding"`
	Config           FixerConfig          `json:"config"`
	ConfigDigest     string               `json:"config_digest"`
	ExecutableDigest string               `json:"executable_digest"`
	CheckDigests     []string             `json:"check_executable_digests"`
	Selected         []Finding            `json:"selected"`
	Paths            []string             `json:"paths"`
	Args             []string             `json:"args"`
	Input            []byte               `json:"input"`
	InputDigest      string               `json:"input_digest"`
	Rules            InputIdentity        `json:"rules"`
	Worktree         string               `json:"worktree"`
	Ref              string               `json:"ref"`
	Base             string               `json:"base"`
	Head             string               `json:"head"`
	Parent           string               `json:"parent"`
	Diff             string               `json:"diff"`
	Status           string               `json:"status"`
	Writer           string               `json:"writer"`
	Checks           []CheckResult        `json:"checks"`
	Log              string               `json:"log"`
	Handback         string               `json:"handback"`
	Authority        string               `json:"authority,omitempty"`
	AuthorityPaths   []string             `json:"authority_paths,omitempty"`
	Grants           []Grant              `json:"grants,omitempty"`
	Granted          []string             `json:"granted,omitempty"`
	Run              string               `json:"run,omitempty"`
	Budget           string               `json:"budget,omitempty"`
	Failure          *BackendFailure      `json:"failure,omitempty"`
	Partial          string               `json:"partial,omitempty"`
	PartialDigest    string               `json:"partial_digest,omitempty"`
	PartialBytes     int                  `json:"partial_bytes,omitempty"`
	Resumed          bool                 `json:"resumed,omitempty"`
	CostUSD          float64              `json:"cost_usd,omitempty"`
	Tokens           int                  `json:"tokens,omitempty"`
	Thinking         string               `json:"thinking,omitempty"`
	Confinement      *runner.Confinement  `json:"confinement,omitempty"`
	Authorities      []DeferralAuthority  `json:"authorities,omitempty"`
	Responses        []ResolutionResponse `json:"responses,omitempty"`
	LeaseEpoch       int                  `json:"lease_epoch,omitempty"`
}

func executableDigest(path string) (digest string, retErr error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, f.Close()) }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, 1<<30))
	if err != nil {
		return "", err
	}
	if n == 1<<30 {
		return "", errors.New("executable exceeds 1 GiB identity limit")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func trustedFixer() (FixerConfig, error) {
	var cfg FixerConfig
	h, e := Home()
	if e != nil {
		return cfg, e
	}
	p := filepath.Join(h, "fixer.json")
	info, e := os.Lstat(p)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 16384 {
		return cfg, errors.New("private per-user fixer.json with required checks is unconfigured")
	}
	b, e := os.ReadFile(p)
	if e != nil {
		return cfg, e
	}
	if e = decodeConfig("fixer.json", b, &cfg); e != nil {
		return cfg, configFailure(e, "invalid trusted fixer configuration or missing required checks")
	}
	if cfg.Name == "" {
		cfg.Name = "Greenhouse"
	}
	if cfg.Email == "" {
		cfg.Email = "greenhouse@example.invalid"
	}
	if !ValidText(cfg.Name) || !ValidText(cfg.Email) || len(cfg.Checks) == 0 || len(cfg.Checks) > 16 {
		return cfg, errors.New("repair requires explicitly trusted check commands in fixer.json")
	}

	for _, args := range cfg.Checks {
		if len(args) == 0 || len(args) > 64 || !filepath.IsAbs(args[0]) {
			return cfg, errors.New("checks require bounded absolute executable argv")
		}
		for _, arg := range args {
			if len(arg) > 8192 || strings.ContainsRune(arg, 0) {
				return cfg, errors.New("invalid check argument")
			}
		}
	}
	return cfg, nil
}
func repairBinding(r *Run, cfg FixerConfig, executable string, checks []string, selected []Finding) string {
	return Digest(struct {
		Intent, Input, Candidate, Target, Diff string
		Config                                 Snapshot
		Review                                 string
		Rules                                  InputIdentity
		Findings                               []Finding
		Writer                                 FixerConfig
		WriterArgs                             []string
		Executable                             string
		Checks                                 []string
		Selected                               []Finding
		Source                                 repository.Identity
	}{r.Intent, r.Input, r.Submitted.Head, r.Target, r.SelectedDiff, r.Configs[len(r.Configs)-1], r.Review.ID, r.Review.Rules, r.Review.Result.Findings, cfg, fixerArgs(cfg.Model, cfg.Effort), executable, checks, selected, r.Submitted})
}
func fixerArgs(model, effort string) []string {
	args := reviewerArgs(model, effort)
	for i, a := range args {
		if a == "read,grep,find,ls" {
			args[i] = "read,edit,write,grep,find,ls"
		}
	}
	args[len(args)-1] = fixerPrompt
	return args
}
func repairable(r *Run) bool {
	if r.Review == nil || r.Review.Result == nil {
		return false
	}
	if _, err := trustedFixer(); err != nil {
		return false
	}
	for _, f := range r.Review.Result.Findings {
		if f.Priority != "P3" && ValidText(f.Action) && f.Head == r.Candidate {
			return true
		}
	}
	return false
}

func admitRepair(s *Store, r *Run, q Request) error {
	if r.Repair != nil {
		return errors.New("optional repair already consumed")
	}
	if r.Status != "outstanding-findings" || r.Review == nil || r.Review.Result == nil || r.Review.Status != "outstanding-findings" || r.Candidate != r.Submitted.Head {
		return errors.New("current completed actionable review required")
	}
	settings := r.Configs[len(r.Configs)-1].Settings
	if settings.Preset != "one-pass" || r.ReviewUsed+r.RepairUsed >= settings.Limit {
		return errors.New("combined budget exhausted or unsupported preset")
	}
	if custodyHeld(s, r) {
		return custodyError(r)
	}
	cfg, e := trustedFixerFor(settings.FixerBackend, settings.FixerModel, settings.FixerEffort)
	if e != nil {
		return e
	}
	if e = gitHazards(r.Submitted.Worktree); e != nil {
		return e
	}
	if r.Submitted.Branch == "" {
		return errors.New("repair requires a source branch")
	}
	if len(q.Selected) == 0 || len(q.Selected) > 128 {
		return errors.New("select current actionable finding IDs")
	}
	found := map[string]Finding{}
	for _, f := range r.Review.Result.Findings {
		found[f.ID] = f
	}
	seen := map[string]bool{}
	paths := map[string]bool{}
	var selected []Finding
	var names []string
	for _, id := range q.Selected {
		f, ok := found[id]
		if !ok || seen[id] || f.Head != r.Candidate || f.Priority == "P3" || !ValidText(f.Action) {
			return errors.New("stale, duplicate, informational or nonactionable finding")
		}
		seen[id] = true
		selected = append(selected, f)
		if !paths[f.File] {
			paths[f.File] = true
			names = append(names, f.File)
		}
	}
	var rules bytes.Buffer
	var snapshot RuleSnapshot
	for _, snap := range r.RuleSnapshots {
		if snap.ID == r.Review.Rules.SnapshotID {
			snapshot = snap
		}
	}
	if snapshot.ConfigID != r.Configs[len(r.Configs)-1].ID {
		return errors.New("review configuration or rules changed")
	}
	identity, e := emitInput(&rules, snapshot, "fixer")
	if e != nil {
		return e
	}
	h, e := Home()
	if e != nil {
		return e
	}
	fixerDigest, e := executableDigest(cfg.Executable)
	if e != nil {
		return e
	}
	checkDigests := make([]string, len(cfg.Checks))
	for i, command := range cfg.Checks {
		checkDigests[i], e = executableDigest(command[0])
		if e != nil {
			return e
		}
	}
	id := opaque()
	args, e := fixerArgsFor(cfg, fixerPrompt)
	if e != nil {
		return e
	}
	x := &Repair{ID: id, StartedAt: time.Now(), Actor: "client", Binding: repairBinding(r, cfg, fixerDigest, checkDigests, selected), Config: cfg, ConfigDigest: Digest(cfg), ExecutableDigest: fixerDigest, CheckDigests: checkDigests, Selected: selected, Budget: "repair", Paths: names, Args: args, Rules: identity, Worktree: filepath.Join(h, "candidates", id), Ref: "refs/heads/greenhouse/" + id, Base: r.Candidate, Status: "admitted", Writer: "not-started", Handback: "not-ready", Run: r.ID}
	x.Authorities = deferralAuthorities(r)
	x.Input, _ = json.Marshal(struct {
		Intent, Head, Diff string
		Paths              []string
		Selected           []Finding
		Authorities        []DeferralAuthority
		Criteria           json.RawMessage
		Respond            string
	}{r.Intent, r.Candidate, r.SelectedDiff, names, selected, x.Authorities, rules.Bytes(), responseContract})
	if len(x.Input) > 2*1024*1024 {
		return errors.New("repair input exceeds 2 MiB")
	}
	x.InputDigest = runner.BytesDigest(x.Input)
	r.Repair = x
	r.RepairUsed++
	r.SettledAt = ""
	r.Status = "writing"
	setRunStage(r, "selected-repair")
	r.Token = opaque()
	return nil
}
func gitHazards(path string) error {
	b, e := repository.Read(path, "config", "--local", "--get-regexp", `^(core\.(hookspath|fsmonitor)|commit\.gpgsign|core\.attributesfile)`)
	if e == nil && len(b) > 0 {
		return errors.New("configured hooks, filters, signing, attributes or fsmonitor requirements unsupported")
	}
	files, e := repository.Read(path, "ls-files", "-z")
	if e != nil {
		return e
	}
	if len(files) > 0 {
		cmd := exec.Command("git", "-C", path, "-c", "core.attributesfile=/dev/null", "check-attr", "--cached", "filter", "--stdin", "-z")
		cmd.Env = append(repository.GitEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		cmd.Stdin = bytes.NewReader(files)
		attrs, err := cmd.Output()
		if err != nil {
			return err
		}
		fields := bytes.Split(attrs, []byte{0})
		for i := 1; i+1 < len(fields); i += 3 {
			if string(fields[i]) == "filter" && string(fields[i+1]) != "unspecified" && string(fields[i+1]) != "unset" {
				return errors.New("candidate attributes require configured filters unsupported")
			}
		}
	}
	hooksCmd := exec.Command("git", "-C", path, "-c", "core.fsmonitor=false", "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	hooksCmd.Env = append(repository.GitEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	hooks, e := hooksCmd.Output()
	if e != nil {
		return e
	}
	entries, e := os.ReadDir(strings.TrimSpace(string(hooks)))
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !strings.HasSuffix(entry.Name(), ".sample") && info.Mode().Perm()&0111 != 0 {
			return fmt.Errorf("executable Git hook %s unsupported; requirements are not bypassed", filepath.Join(strings.TrimSpace(string(hooks)), entry.Name()))
		}
	}
	return nil
}
func controllerGit(path string, args ...string) ([]byte, error) {
	prefix := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "commit.gpgsign=false", "-c", "core.attributesfile=/dev/null"}
	filters, err := repository.Read(path, "config", "--local", "--name-only", "--get-regexp", `^filter\.`)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return nil, err
		}
	}
	for _, key := range strings.Fields(string(filters)) {
		setting := key[strings.LastIndexByte(key, '.')+1:]
		switch setting {
		case "clean", "smudge", "process":
			prefix = append(prefix, "-c", key+"=")
		case "required":
			prefix = append(prefix, "-c", key+"=false")
		}
	}
	cmd := exec.Command("git", append(append([]string{"-C", path}, prefix...), args...)...)
	cmd.Env = append(repository.GitEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out := runner.NewBuffer(1024 * 1024)
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return out.Bytes(), err
	}
	if out.Exceeded() {
		return nil, errors.New("repair Git output exceeded 1 MiB")
	}
	return out.Bytes(), nil
}
func candidateSafe(x *Repair, head string) error {
	id, e := repository.Resolve(x.Worktree)
	if e != nil || id.Worktree != x.Worktree || id.Branch != x.Ref || id.Head != head {
		return errors.New("candidate identity moved; preserve private candidate for recovery")
	}
	return gitHazards(x.Worktree)
}
func validateRepairPaths(root string, paths []string) error {
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	for _, name := range paths {
		if filepath.IsAbs(name) || filepath.Clean(name) != name || name == "." || strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			return errors.New("unsafe authorized path")
		}
		current := root
		parts := strings.Split(name, string(os.PathSeparator))
		for i, part := range parts {
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return errors.New("symbolic links in repair paths are unsupported")
			}
			if i < len(parts)-1 && !info.IsDir() {
				return errors.New("repair path parent is not a directory")
			}
			if i == len(parts)-1 && !info.Mode().IsRegular() {
				return errors.New("repair target is not a regular file")
			}
		}
	}
	return nil
}

func repairScope(x *Repair) (string, error) {
	if e := candidateSafe(x, x.Base); e != nil {
		return "", e
	}
	b, e := controllerGit(x.Worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if e != nil {
		return "", e
	}
	allowed := map[string]bool{}
	for _, p := range x.Paths {
		allowed[p] = true
	}
	var added, deleted []string
	for _, entry := range strings.Split(string(b), "\x00") {
		if entry == "" {
			continue
		}
		switch {
		case len(entry) < 4:
			return "", errors.New("out-of-scope, staged, deleted, renamed or new path; recovery required")
		case entry[:2] == "??" || entry[:2] == " A":
			added = append(added, entry[3:])
		case entry[:2] == " D":
			deleted = append(deleted, entry[3:])
		case !allowed[entry[3:]]:
			return "", authorityError{"scope", "the fixer changed " + entry[3:] + " outside the authorized paths", nil}
		case entry[:2] != " M":
			return "", errors.New("out-of-scope, staged, deleted, renamed or new path; recovery required")
		}
	}
	if e := classifyGranted(x, added, deleted); e != nil {
		return "", e
	}
	present := append([]string(nil), added...)
	for _, name := range x.Paths {
		if !has(deleted, name) {
			present = append(present, name)
		}
	}
	if e := validateRepairPaths(x.Worktree, present); e != nil {
		return "", e
	}
	if len(added) > 0 {
		if _, e := controllerGit(x.Worktree, append([]string{"--literal-pathspecs", "add", "--intent-to-add", "--"}, added...)...); e != nil {
			return "", e
		}
	}
	diff, e := controllerGit(x.Worktree, "diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
	if e != nil {
		return "", e
	}
	if bytes.Contains(diff, []byte("GIT binary patch")) || bytes.Contains(diff, []byte("Subproject commit")) {
		return "", errors.New("binary or submodule repair unsupported")
	}
	if bytes.Contains(diff, []byte("\nold mode ")) || bytes.Contains(diff, []byte("\nnew file mode 100755")) {
		return "", authorityError{"permissions", "the fixer changed a file mode", nil}
	}
	return string(diff), nil
}

func runBounded(ctx context.Context, dir, exe string, args []string, input []byte, agentDir string) (int, string, error) {
	env := reviewerEnv()
	if agentDir != "" {
		env = append(env, "PI_CODING_AGENT_DIR="+agentDir)
	}
	out, stderr := runner.NewBuffer(65536), runner.NewBuffer(65536)
	code, e := runner.RunProcess(ctx, dir, exe, args, input, env, out, stderr)
	log := fmt.Sprintf("exit=%d stdout=%d stderr=%d overflow=%t; raw logs withheld", code, out.Len(), stderr.Len(), out.Exceeded() || stderr.Exceeded())
	if e == nil && (out.Exceeded() || stderr.Exceeded()) {
		e = errors.New("bounded output exceeded")
	}
	return code, log, e
}

func executeRepair(ctx context.Context, x *Repair, source repository.Identity, checkpoint func(*Repair) bool) {
	save := func() bool { return checkpoint(x) }
	fail := func(status string, e error) { x.Status = status; x.Log = e.Error(); save() }
	unlock, err := lockWriter(source)
	if errors.Is(err, errWriterConflict) {
		fail("writer-conflict", err)
		return
	}
	if err != nil {
		fail("failed", err)
		return
	}
	defer func() {
		if err := unlock(); err != nil {
			fail("failed", err)
		}
	}()
	current, e := repository.Resolve(source.Worktree)
	if e != nil || current != source {
		fail("refused", errors.New("source moved before writer start"))
		return
	}
	if !fixerUnchanged(x) {
		fail("refused", errors.New("trusted fixer or checks changed after authorization"))
		return
	}
	if x.Stage == "" && !x.Resumed {
		if e = os.MkdirAll(filepath.Dir(x.Worktree), 0700); e != nil {
			fail("failed", e)
			return
		}
		if x.LeaseEpoch, e = acquireLease(source.Repository, x.Ref, x.LeaseEpoch); e != nil {
			fail("refused", e)
			return
		}
		x.Status = "creating-candidate"
		if !save() {
			return
		}
		if _, e = controllerGit(source.Worktree, "worktree", "add", "-b", strings.TrimPrefix(x.Ref, "refs/heads/"), x.Worktree, x.Base); e != nil {
			fail("unknown-outcome", e)
			return
		}
	}
	if e = candidateSafe(x, x.Base); e != nil {
		fail("unknown-outcome", e)
		return
	}
	if e = checkLease(source.Repository, x.Ref, x.LeaseEpoch); e != nil {
		fail("refused", e)
		return
	}
	if e = validateRepairPaths(x.Worktree, x.Paths); e != nil {
		fail("scope-refused", e)
		return
	}
	agentDir, e := os.MkdirTemp(os.TempDir(), "greenhouse-fixer-")
	if e != nil {
		fail("failed", e)
		return
	}
	defer func() { _ = os.RemoveAll(agentDir) }() // Best-effort cleanup of the temporary agent directory.
	x.Writer = "unknown"
	x.Status = "fixing"
	if !save() {
		return
	}
	run := runFixer(ctx, x, filepath.Join(agentDir, "agent"))
	e = run.err
	x.Log = run.log
	if errors.Is(e, runner.ErrWriterTreeUnknown) {
		x.Writer = "unknown"
		fail("unknown-outcome", e)
		return
	}
	x.Writer = "stopped"
	if run.failure != nil {
		pauseRepair(x, run.failure)
		save()
		return
	}
	if errors.Is(e, context.Canceled) {
		x.Status = "cancelled"
		save()
		return
	}
	if e != nil {
		fail("fixer-failed", e)
		return
	}
	if e = fixerModelReported(x, run); e != nil {
		fail("fixer-failed", e)
		return
	}
	if category, reason := fixerEscalation(x, run); x.Stage != "" && category != "" {
		x.Authority = category
		x.Log = reason
		refuseAuthority(x)
		save()
		return
	}
	diff, e := repairScope(x)
	var authority authorityError
	if errors.As(e, &authority) && x.Stage != "" {
		x.Authority, x.AuthorityPaths = authority.category, authority.paths
		x.Log = authority.reason
		refuseAuthority(x)
		save()
		return
	}
	if e != nil {
		fail("scope-refused", e)
		return
	}
	if len(x.Selected) > 0 {
		var ignored []string
		if x.Responses, ignored, e = parseResponseItems(run.answer.Text, x, false); e != nil {
			fail("fixer-failed", e)
			return
		}
		if e = fixedResponsesEdited(x); e != nil {
			fail("fixer-failed", e)
			return
		}
		if diff == "" && len(x.Responses) > 0 && !anyFixed(x.Responses) {
			x.Status = "responded-no-change"
			x.Log = strings.Join(append([]string{"the fixer made no edit; the next independent review checks its disputes and deferrals"}, ignored...), "; ")
			save()
			return
		}
		x.Log = strings.Join(append([]string{x.Log}, ignored...), "; ")
		// An edit may belong to a finding left without a valid answer.
		if diff != "" && len(x.Responses) == len(x.Selected) && !anyFixed(x.Responses) {
			fail("fixer-failed", errors.New("the fixer edited the candidate without a fixed resolution response"))
			return
		}
	}
	if diff == "" {
		x.Status = "no-change"
		save()
		return
	}
	x.Diff = diff
	checks := x.Config.Checks
	if x.Stage != "" {
		checks = nil
	}
	for i, args := range checks {
		checkDigest, err := executableDigest(args[0])
		if err != nil || i >= len(x.CheckDigests) || checkDigest != x.CheckDigests[i] {
			fail("authority-changed", errors.New("trusted check executable changed after authorization"))
			return
		}
		x.Checks = append(x.Checks, CheckResult{Args: args, ExecutableDigest: checkDigest, Exit: -1, Status: "running"})
		x.Status = "checking"
		if !save() {
			return
		}
		code, log, err := runBounded(ctx, x.Worktree, args[0], args[1:], nil, "")
		res := &x.Checks[len(x.Checks)-1]
		res.Exit = code
		res.Log = log
		res.Status = "passed"
		if errors.Is(err, runner.ErrWriterTreeUnknown) {
			res.Status = "unknown-outcome"
			x.Status = "unknown-outcome"
			x.Writer = "unknown"
			x.Log = log
			save()
			return
		}
		if errors.Is(err, context.Canceled) {
			res.Status = "cancelled"
			x.Status = "cancelled"
			x.Log = log
			save()
			return
		}
		if err != nil || code != 0 {
			res.Status = "failed"
			x.Status = "failed-check"
			x.Log = log
			save()
			return
		}
		after, err := repairScope(x)
		if err != nil || after != diff {
			fail("scope-refused", errors.New("checks changed candidate or authority"))
			return
		}
		if !save() {
			return
		}
	}
	if !fixerUnchanged(x) {
		fail("authority-changed", errors.New("trusted fixer or check configuration changed before commit"))
		return
	}
	x.Status = "committing"
	if ctx.Err() != nil {
		x.Status = "cancelled"
		save()
		return
	}
	if !save() {
		if ctx.Err() != nil {
			x.Status = "cancelled"
			x.Log = "cancelled before commit admission"
			save()
		}
		return
	}
	if ctx.Err() != nil {
		x.Status = "cancelled"
		save()
		return
	}
	if e = checkLease(source.Repository, x.Ref, x.LeaseEpoch); e != nil {
		fail("refused", e)
		return
	}
	if _, e = controllerGit(x.Worktree, append(append([]string{"--literal-pathspecs", "add", "--"}, x.Paths...), grantedPaths(x)...)...); e != nil {
		fail("unknown-outcome", e)
		return
	}
	if e = candidateSafe(x, x.Base); e != nil {
		fail("unknown-outcome", e)
		return
	}
	staged, e := controllerGit(x.Worktree, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--")
	if e != nil || string(staged) != diff {
		fail("unknown-outcome", errors.New("staged diff differs from checked diff"))
		return
	}
	if _, e = controllerGit(x.Worktree, "-c", "user.name="+x.Config.Name, "-c", "user.email="+x.Config.Email, "commit", "-m", commitMessage(x)); e != nil {
		fail("unknown-outcome", e)
		return
	}
	id, e := repository.Resolve(x.Worktree)
	if e != nil {
		fail("unknown-outcome", e)
		return
	}
	x.Head = id.Head
	parent, e := controllerGit(x.Worktree, "rev-parse", "HEAD^")
	if e != nil || strings.TrimSpace(string(parent)) != x.Base {
		fail("unknown-outcome", errors.New("unexpected commit parent"))
		return
	}
	x.Parent = x.Base
	x.Status = "fixed-not-independently-rereviewed"
	x.Handback = "awaiting-handback"
	if x.Stage != "" {
		x.Handback = "pipeline-custody"
	}
	save()
}
func commitMessage(x *Repair) string {
	if x.Stage != "" {
		return "fix: repair " + x.Stage + " gate"
	}
	return "fix: selected review findings"
}
func authorizeHandback(r *Run) error {
	x := r.Repair
	if x == nil {
		return errors.New("no repair candidate")
	}
	if x.Handback == "handed-back" || x.Handback == "handback-in-progress" {
		return nil
	}
	if x.Handback != "awaiting-handback" || x.Status != "fixed-not-independently-rereviewed" || x.Writer != "stopped" {
		return errors.New("candidate is not eligible for handback")
	}
	x.Handback = "handback-in-progress"
	return nil
}

func handback(r *Run, trusted string) (retErr error) {
	x := r.Repair
	if x == nil {
		return errors.New("no repair candidate")
	}
	if x.Handback == "handed-back" {
		id, e := repository.Resolve(r.Submitted.Worktree)
		if e == nil && id.Repository == r.Submitted.Repository && id.Worktree == r.Submitted.Worktree && id.Branch == r.Submitted.Branch && id.Head == x.Head {
			return nil
		}
		return errors.New("recorded handback outcome does not match source; preserve recovery evidence")
	}
	sourceNow, sourceErr := repository.Resolve(r.Submitted.Worktree)
	if sourceErr == nil && sourceNow.Repository == r.Submitted.Repository && sourceNow.Worktree == r.Submitted.Worktree && sourceNow.Branch == r.Submitted.Branch && sourceNow.Head == x.Head {
		candidateNow, err := repository.Resolve(x.Worktree)
		parent, parentErr := controllerGit(x.Worktree, "rev-parse", "HEAD^")
		if removed(x.Worktree) && candidateRefAt(r.Submitted, x.Ref, x.Head) || err == nil && candidateNow.Head == x.Head && candidateNow.Branch == x.Ref && parentErr == nil && strings.TrimSpace(string(parent)) == x.Base {
			x.Handback = "handed-back"
			r.Candidate = x.Head
			r.Status = "fixed-not-independently-rereviewed"
			return nil
		}
		return errors.New("source contains candidate commit but candidate evidence differs; preserve recovery evidence")
	}
	if x.Status != "fixed-not-independently-rereviewed" || x.Writer != "stopped" || x.Head == "" || x.Parent != r.Submitted.Head {
		return errors.New("candidate is not eligible for handback")
	}
	unlock, e := lockWriter(r.Submitted)
	if e != nil {
		return e
	}
	defer func() { retErr = errors.Join(retErr, unlock()) }()
	if e := gitHazards(r.Submitted.Worktree); e != nil {
		return e
	}
	source, e := repository.Resolve(r.Submitted.Worktree)
	if e != nil || source != r.Submitted {
		return errors.New("source branch, head or worktree moved; candidate preserved")
	}
	candidate, e := repository.Resolve(x.Worktree)
	if e != nil || candidate.Head != x.Head || candidate.Branch != x.Ref {
		return errors.New("candidate identity changed; preserve recovery evidence")
	}
	candidateStatus, e := controllerGit(x.Worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if e != nil || len(candidateStatus) != 0 {
		return errors.New("candidate dirty state is ambiguous; preserve recovery evidence")
	}
	parent, e := controllerGit(x.Worktree, "rev-parse", "HEAD^")
	if e != nil || strings.TrimSpace(string(parent)) != x.Base {
		return errors.New("candidate lineage changed")
	}
	if e = sourceClean(r.Submitted.Worktree, trusted); e != nil {
		return e
	}
	index, e := repository.Read(r.Submitted.Worktree, "rev-parse", "--path-format=absolute", "--git-path", "index.lock")
	if e != nil {
		return e
	}
	if _, e = os.Stat(strings.TrimSpace(string(index))); e == nil {
		return errors.New("source index is locked")
	}
	if !os.IsNotExist(e) {
		return e
	}
	latest, e := repository.Resolve(r.Submitted.Worktree)
	if e != nil || latest != r.Submitted {
		return errors.New("source moved before guarded handback; candidate preserved")
	}
	if e := gitHazards(x.Worktree); e != nil {
		return e
	}
	if _, e = controllerGit(r.Submitted.Worktree, "merge", "--ff-only", x.Head); e != nil {
		return errors.New("guarded handback outcome unknown or refused; candidate preserved")
	}
	after, e := repository.Resolve(r.Submitted.Worktree)
	if e != nil || after.Head != x.Head {
		return errors.New("handback outcome unknown; inspect source and candidate refs")
	}
	x.Handback = "handed-back"
	r.Candidate = x.Head
	r.Status = "fixed-not-independently-rereviewed"
	return nil
}
