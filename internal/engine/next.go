package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

func startCommand(worktree string) string {
	target := "<target branch>"
	for _, name := range []string{"origin/HEAD", "origin/main", "origin/master", "main", "master"} {
		if _, err := repository.CommittedTarget(worktree, name); err != nil {
			continue
		}
		if _, err := repository.Read(worktree, "merge-base", "--is-ancestor", "HEAD", name); err != nil {
			target = name
			break
		}
	}
	return "greenhouse axi pipeline --intent '<what the change should do>' --target " + shellQuote(target)
}

type candidateWork struct {
	Owned    bool
	Altered  bool
	Dirty    bool
	Commits  int
	Ref      string
	Worktree string
}

func ownedWork(r *Run) candidateWork {
	var w candidateWork
	head := r.Candidate
	switch p, x := r.Pipeline, r.Repair; {
	case repairHeld(x):
		w = candidateWork{Owned: true, Ref: x.Ref, Worktree: x.Worktree}
		if x.Head != "" {
			head = x.Head
		}
	case p != nil && p.Worktree != "" && !released(p) && p.Handback != "handed-back":
		w = candidateWork{Owned: true, Ref: p.Ref, Worktree: p.Worktree}
	default:
		return w
	}
	source, line := r.Submitted.Worktree, "HEAD"
	gone := worktreeRemoved(r.Submitted)
	if gone {
		source, line = r.Submitted.Repository, r.Submitted.Branch
	}
	if b, err := repository.Read(source, "rev-parse", "--verify", "-q", w.Ref); err == nil {
		head = strings.TrimSpace(string(b))
	}
	if _, err := os.Stat(w.Worktree); err == nil {
		status, err := repository.Read(w.Worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
		w.Dirty = err != nil || len(status) != 0
	}
	if b, err := repository.Read(source, "rev-list", "--count", head, "--not", r.Submitted.Head, r.Target); err == nil {
		w.Commits, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	if r.Repair != nil {
		w.Owned = r.Repair.Head == "" || w.Dirty || !contains(source, head, line)
		return w
	}
	w.Altered = w.Dirty || head != r.Candidate
	w.Owned = w.Dirty || head != r.Submitted.Head && !contains(source, head, line) && !ownMerge(r, source, head) && (!gone || !pushedHead(r.Pipeline, head))
	return w
}

func contains(source, head, line string) bool {
	_, err := repository.Read(source, "merge-base", "--is-ancestor", head, line)
	return err == nil
}

func pushedHead(p *Pipeline, head string) bool {
	push := p.stage("push")
	return push != nil && push.Status == "passed" && push.Head == head
}

func ownMerge(r *Run, source, head string) bool {
	if !slices.Equal(parents(source, head), []string{r.Submitted.Head, r.Target}) {
		return false
	}
	merged, err := repository.Read(source, "merge-tree", "--write-tree", r.Submitted.Head, r.Target)
	if err != nil {
		return false
	}
	tree, err := repository.Read(source, "rev-parse", head+"^{tree}")
	return err == nil && strings.TrimSpace(string(merged)) == strings.TrimSpace(string(tree))
}

func (w candidateWork) String() string {
	var parts []string
	if w.Commits > 0 {
		noun := "commits"
		if w.Commits == 1 {
			noun = "commit"
		}
		parts = append(parts, fmt.Sprintf("%d unpublished %s at %s", w.Commits, noun, w.Ref))
	}
	if w.Dirty {
		parts = append(parts, "uncommitted edits in "+w.Worktree)
	}
	if len(parts) == 0 {
		return "a repair that was not handed back"
	}
	return strings.Join(parts, " and ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func command(r *Run, op string, args ...string) string {
	return strings.Join(append([]string{"greenhouse axi " + op, "--run " + r.ID}, args...), " ")
}

func decideCommand(r *Run, choice string) string {
	return command(r, "decide "+choice, "--reason '<why>'")
}

func freshCommand(r *Run, owned bool, target string) string {
	var args []string
	if target != "" {
		args = append(args, "--target "+shellQuote(target))
	}
	if r.Recovery != nil {
		return command(r, "recover", append([]string{"--choice " + recoverChoice(r, true), "--reason '<why>'"}, args...)...)
	}
	if !owned {
		return command(r, "new")
	}
	if r.Pipeline != nil && r.Pipeline.Open() != nil {
		return decideCommand(r, "rethink")
	}
	return command(r, "rerun-from-start", args...)
}

func recoverChoice(r *Run, moved bool) string {
	options := r.Recovery.Options
	if moved && r.Recovery.Kind != "handback" && has(options, "new-run") {
		return "new-run"
	}
	for _, choice := range []string{"adopt", "discard", "new-run"} {
		if has(options, choice) {
			return choice
		}
	}
	return "inspect"
}

func planChanged(s *Store, r *Run) bool {
	plan, digests, err := trustedPlanFor(s, r.Submitted)
	return err != nil || Digest([]any{plan, digests}) != r.Pipeline.PlanDigest
}

func nextCommand(s *Store, r *Run, moved bool, w candidateWork) string {
	if r.Host != nil {
		return hostNext(r, moved, w)
	}
	if r.Review != nil && r.Review.Unverifiable != "" {
		return startCommand(r.Submitted.Worktree)
	}
	if executionActive(r) {
		return command(r, "watch", "--wait 1m")
	}
	if r.Recovery != nil {
		return command(r, "recover", "--choice "+recoverChoice(r, moved), "--reason '<why>'")
	}
	if holder := custodyHolder(s, r); holder != nil && !w.Owned {
		id, err := repository.Resolve(holder.Submitted.Worktree)
		return "cd " + shellQuote(holder.Submitted.Worktree) + " && " + nextCommand(s, holder, err != nil || id != effectiveSource(holder), ownedWork(holder))
	}
	p := r.Pipeline
	if moved || w.Altered || p != nil && !passedEveryGate(p) && !released(p) && planChanged(s, r) {
		return freshCommand(r, w.Owned, "")
	}
	if s.ApplyRefused[Digest([]string{r.Submitted.Repository, r.Submitted.Worktree})] != "" && (r.Repair == nil || r.Pause != nil) {
		return "greenhouse --help"
	}
	if r.Pause != nil {
		if rerunBudgetSpent(r) {
			return freshCommand(r, w.Owned, "")
		}
		return command(r, "resume")
	}
	if p != nil {
		return nextPipelineCommand(r, w)
	}
	if x := r.Repair; x != nil {
		switch {
		case stoppedRepair(x):
			if rerunBudgetSpent(r) {
				return freshCommand(r, w.Owned, "")
			}
			return command(r, "rerun")
		case x.Handback == "awaiting-handback":
			return command(r, "handback")
		case repairHeld(x):
			return freshCommand(r, w.Owned, "")
		}
		return ""
	}
	switch {
	case r.Intent == "":
		return startCommand(r.Submitted.Worktree)
	case r.Status == "clean-review":
		return ""
	case r.Status == "outstanding-findings" && repairable(r) && r.ReviewUsed+r.RepairUsed < r.Configs[len(r.Configs)-1].Settings.Limit:
		var selected []string
		for _, f := range r.Review.Result.Findings {
			if f.Priority != "P3" && ValidText(f.Action) {
				selected = append(selected, "--selected "+shellQuote(f.ID))
			}
		}
		return command(r, "repair", selected...)
	case rerunnable(r) && !rerunBudgetSpent(r):
		if _, ready := effectiveRules(r); !ready {
			return command(r, "resolve-rules")
		}
		return command(r, "rerun")
	case ownReviews(r) == 0:
		if _, ready := effectiveRules(r); !ready {
			return command(r, "resolve-rules")
		}
		return command(r, "review")
	}
	return command(r, "new")
}

func passedEveryGate(p *Pipeline) bool {
	return p.Status == "ci-ready" || p.Status == "locally-ready"
}

func nextPipelineCommand(r *Run, w candidateWork) string {
	p := r.Pipeline
	d := p.Open()
	_, fixerErr := trustedFixer()
	switch {
	case d != nil:
		for _, choice := range []string{"repair", "final-fix"} {
			if has(d.Options, choice) {
				return decideCommand(r, choice)
			}
		}
		return decideCommand(r, "rethink")
	case released(p):
		return command(r, "new")
	case passedEveryGate(p):
		if r.Candidate != r.Submitted.Head && p.Handback != "handed-back" {
			return command(r, "handback")
		}
		return ""
	case p.Gate != "" && fixerErr == nil && p.RepairUsed < p.RepairLimit:
		return command(r, "resolve-conflict")
	case p.Gate != "":
		return freshCommand(r, w.Owned, "")
	case p.Failed != "" && !strings.Contains(p.Reason, "transport retry limit exhausted"):
		return command(r, "rerun")
	}
	return command(r, "pipeline")
}

func hostNext(r *Run, moved bool, w candidateWork) string {
	fields := map[string]any{"version": MaxVersion, "op": "new", "run_id": r.ID, "input_id": r.Input, "gate_id": currentGate(r), "expected": r.Token, "action_id": "next-" + r.Token, "host": r.Host}
	switch {
	case executionActive(r):
		fields = map[string]any{"version": MaxVersion, "op": "watch", "host": r.Host}
	case r.Recovery != nil:
		fields["op"], fields["choice"], fields["reason"] = "recover", recoverChoice(r, moved), "<why>"
	case r.Pause != nil && !moved:
		fields["op"] = "resume"
	case w.Dirty:
		return "git -C " + shellQuote(w.Worktree) + " stash push --include-untracked"
	case w.Owned:
		return "git -C " + shellQuote(r.Submitted.Worktree) + " merge " + w.Ref
	case !moved && (r.Review == nil && r.Pipeline == nil || r.Status == "clean-review" || r.Status == "ci-ready" || r.Status == "locally-ready"):
		return ""
	}
	b, _ := json.Marshal(fields)
	return "printf '%s' " + shellQuote(string(b)) + " | greenhouse axi"
}
