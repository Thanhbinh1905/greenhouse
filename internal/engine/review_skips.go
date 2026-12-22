package engine

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

const (
	skipBinary        = "binary"
	skipBinaryDeleted = "binary deleted"
	skipVendored      = "vendored"
)

const uncoveredMarker = "[uncovered: hunks omitted; see Uncovered]"

func onlySkips(uncovered []UncoveredPath) bool {
	return !slices.ContainsFunc(uncovered, func(u UncoveredPath) bool {
		return u.Reason != skipBinary && u.Reason != skipBinaryDeleted && u.Reason != skipVendored
	})
}

func NotReviewedLines(uncovered []UncoveredPath) []string {
	lines := make([]string, len(uncovered))
	for i, u := range uncovered {
		lines[i] = fmt.Sprintf("not reviewed: %s (%s)", printablePath(u.Path), u.Reason)
	}
	return lines
}

func printablePath(path string) string {
	if !utf8.ValidString(path) || strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(path)
	}
	return path
}

func reviewPathNames(worktree, base, candidate string) ([]string, error) {
	out, err := repository.Read(worktree, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--no-relative", "--name-only", "-z", base, candidate, "--")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(nulSeparatedNames(out), func(name string) bool { return name == "" }), nil
}

// Git also reports a file as binary when attributes say so or when it holds a
// single NUL byte, and the candidate controls both, so content must confirm it.
// Files Git treats as text stay reviewable: legacy encodings such as Shift-JIS
// look unreadable here.
func binaryPaths(worktree, base, candidate string) ([]UncoveredPath, error) {
	stats, err := repository.ReadBounded(worktree, reviewDiffLimit, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--no-relative", "--numstat", "-z", base, candidate, "--")
	if err != nil {
		return nil, fmt.Errorf("cannot list binary changes: %w", err)
	}
	var binary []UncoveredPath
	for _, entry := range strings.Split(string(stats), "\x00") {
		name, flagged := strings.CutPrefix(entry, "-\t-\t")
		if !flagged {
			continue
		}
		content, exists, err := changedBlob(worktree, candidate, name)
		if err != nil {
			return nil, err
		}
		if len(content) == 0 {
			if content, _, err = changedBlob(worktree, base, name); err != nil {
				return nil, err
			}
		}
		if readableText(content) {
			continue
		}
		reason := skipBinary
		if !exists {
			reason = skipBinaryDeleted
		}
		binary = append(binary, UncoveredPath{Path: name, Reason: reason})
	}
	return binary, nil
}

func changedBlob(worktree, commit, name string) (content []byte, exists bool, err error) {
	mode, object, err := treeEntry(worktree, commit, name)
	if err != nil || mode == "" || mode == "040000" || mode == "160000" {
		return nil, mode == "160000", err
	}
	content, err = repository.ReadBounded(worktree, reviewBlobLimit, "cat-file", "blob", object)
	if err != nil && !errors.Is(err, repository.ErrReadLimit) {
		return nil, true, fmt.Errorf("cannot read %s: %w", name, err)
	}
	return content, true, nil
}

// UTF-16 source is up to half NUL bytes, so NULs are ignored up to that share.
func readableText(content []byte) bool {
	nul, unreadable := 0, 0
	for i := 0; i < len(content); {
		r, size := utf8.DecodeRune(content[i:])
		switch {
		case r == 0:
			nul++
		case r == utf8.RuneError && size == 1, r < ' ' && r != '\t' && r != '\n' && r != '\r' && r != '\f', r == 0x7f:
			unreadable++
		}
		i += size
	}
	text := len(content) - nul
	return len(content) == 0 || text >= nul && unreadable*10 <= text
}

func reviewDiff(worktree, base, candidate string, names []string, binary []UncoveredPath, limit int, options ...string) (string, error) {
	args := reviewDiffArgs(base, candidate, options...)
	var markers strings.Builder
	if names != nil || len(binary) > 0 {
		if names == nil {
			var err error
			if names, err = reviewPathNames(worktree, base, candidate); err != nil {
				return "", err
			}
		}
		text := withoutPaths(names, binary)
		for _, u := range binary {
			if slices.Contains(names, u.Path) {
				fmt.Fprintf(&markers, "diff --git %s %s\n%s\n", printablePath("a/"+u.Path), printablePath("b/"+u.Path), uncoveredMarker)
			}
		}
		if len(text) == 0 {
			return markers.String(), nil
		}
		args = append(append([]string{"--literal-pathspecs"}, args...), text...)
	}
	diff, err := repository.ReadBounded(worktree, limit, args...)
	if err != nil {
		return "", err
	}
	return strings.ToValidUTF8(string(diff), "\uFFFD") + markers.String(), nil
}

func withoutPaths(names []string, uncovered []UncoveredPath) []string {
	excluded := make(map[string]bool, len(uncovered))
	for _, u := range uncovered {
		excluded[u.Path] = true
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return excluded[name] })
}

func markVendored(worktree, target string, uncovered []UncoveredPath) error {
	tooLarge := func(u UncoveredPath) bool {
		return u.Reason == "part_budget" || u.Reason == "diff_bound" || strings.HasPrefix(u.Reason, "prompt exceeds model context")
	}
	var names []string
	for _, u := range uncovered {
		if tooLarge(u) {
			names = append(names, u.Path)
		}
	}
	if len(names) == 0 {
		return nil
	}
	declared, outsideTarget, err := targetAttributes(worktree, target, names)
	if err != nil {
		return err
	}
	for i, u := range uncovered {
		if tooLarge(u) && targetDeclares(declared, outsideTarget, u.Path, "linguist-vendored") {
			uncovered[i].Reason = skipVendored
		}
	}
	return nil
}

func nothingReviewable(x *Execution) bool {
	return len(x.Paths) > 0 && len(withoutPaths(x.Paths, x.Uncovered)) == 0
}

func unreviewedOutcome(x *Execution, uncovered []UncoveredPath, log string) reviewOutcome {
	result := &Verdict{Head: x.Rules.Candidate, Verdict: "partial", Coverage: []string{}, Findings: []Finding{}, Uncovered: uncovered}
	if x.Full {
		result.Documentation = &DocAssessment{Status: "not-needed", Reason: "no reviewable text changed"}
	}
	return reviewOutcome{Status: "partial-review", Result: result, Log: log}
}
