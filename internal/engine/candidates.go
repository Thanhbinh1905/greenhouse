package engine

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

func candidateFolders(home string) []string {
	root, err := filepath.EvalSymlinks(filepath.Join(home, "candidates"))
	if err != nil {
		return nil
	}
	entries, _ := os.ReadDir(root) // An unreadable root is swept after a later commit.
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() {
			paths = append(paths, filepath.Join(root, entry.Name()))
		}
	}
	return paths
}

// sweepCandidate removes a run work folder that no run can still use. The
// commits stay on its greenhouse/ branch. It runs on the daemon loop, so no
// request reads a half-removed folder.
func sweepCandidate(s *Store, path string) {
	name, slots := filepath.Base(path), slotOwners(s)
	for _, r := range s.Runs {
		_, holds := leasesOf(r)[heldLease{"refs/heads/greenhouse/" + name, r.ID}]
		if (holds || r.ID == name) && !candidateFinished(r, slots[r.ID]) {
			return
		}
	}
	id, err := repository.Resolve(path)
	if err != nil || id.Worktree != path || id.Branch != "refs/heads/greenhouse/"+name || worktreeClean(path, id.Head) != nil {
		return
	}
	// Without --force git also refuses a locked or modified worktree.
	_, _ = controllerGit(id.Repository, "worktree", "remove", path)
}

func candidateFinished(r *Run, holdsSlot bool) bool {
	// Covers live execution, recovery, pending auto-resume and unexported work.
	if !hostReplaceable(r) {
		return false
	}
	if !holdsSlot {
		return true
	}
	if p := r.Pipeline; p != nil {
		ready := p.Status == "ci-ready" || p.Status == "locally-ready"
		// A ready candidate with new commits still awaits its handback.
		return released(p) && p.Status != "discarded" || p.Handback == "handed-back" || ready && (r.Candidate == r.Submitted.Head || worktreeRemoved(r.Submitted))
	}
	return !repairHeld(r.Repair)
}

func candidateRefAt(source repository.Identity, ref, head string) bool {
	b, err := repository.Read(source.Repository, "rev-parse", "--verify", "-q", ref)
	return err == nil && strings.TrimSpace(string(b)) == head
}
