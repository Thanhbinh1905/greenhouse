package engine

import (
	"sort"
	"strings"
)

const maxReviewParts = 12

type reviewPartPath struct {
	Path  string
	Bytes int
}

type ReviewPart struct {
	Index        int                 `json:"index"`
	Paths        []string            `json:"paths"`
	ChangedHunks map[string][][2]int `json:"changed_hunks,omitempty"`
	Status       string              `json:"status"`
	Verdict      string              `json:"verdict,omitempty"`
}

type reviewPartSelection struct {
	Paths []string
	Hunks map[string][][2]int
}

func splitHunkRanges(ranges [][2]int, maxLines int) [][][2]int {
	var parts [][][2]int
	for _, span := range ranges {
		for start := span[0]; start <= span[1]; {
			end := min(span[1], start+maxLines-1)
			parts = append(parts, [][2]int{{start, end}})
			start = end + 1
		}
	}
	return parts
}

type ChangeMapEntry struct {
	Path      string   `json:"path"`
	Hunks     [][2]int `json:"hunks"`
	Additions int      `json:"additions"`
	Deletions int      `json:"deletions"`
}

func buildChangeMap(diff string) []ChangeMapEntry {
	ranges := changedRanges(diff)
	counts := make(map[string]*ChangeMapEntry, len(ranges))
	for path, hunks := range ranges {
		counts[path] = &ChangeMapEntry{Path: path, Hunks: hunks}
	}
	current, old := "", ""
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			current, old = "", ""
			if rest, ok := strings.CutPrefix(line, "diff --git a/"); ok {
				if separator := strings.Index(rest, " b/"); separator >= 0 {
					current = diffPath(rest[:separator])
					if counts[current] == nil {
						counts[current] = &ChangeMapEntry{Path: current}
					}
				}
			}
			continue
		}
		if strings.HasPrefix(line, "--- ") {
			old = diffPath(strings.TrimPrefix(line, "--- "))
			continue
		}
		if strings.HasPrefix(line, "+++ ") {
			current = diffPath(strings.TrimPrefix(line, "+++ "))
			if current == "/dev/null" {
				current = old
			}
			if current != "" && counts[current] == nil {
				counts[current] = &ChangeMapEntry{Path: current}
			}
			continue
		}
		entry := counts[current]
		if entry == nil || strings.HasPrefix(line, "@@") {
			continue
		}
		switch {
		case strings.HasPrefix(line, "+"):
			entry.Additions++
		case strings.HasPrefix(line, "-"):
			entry.Deletions++
		}
	}
	entries := make([]ChangeMapEntry, 0, len(counts))
	for _, entry := range counts {
		entries = append(entries, *entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries
}

func packReviewParts(paths []reviewPartPath, budget, maxParts int) ([][]reviewPartPath, []UncoveredPath) {
	ordered := append([]reviewPartPath(nil), paths...)
	sort.SliceStable(ordered, func(i, j int) bool {
		dirI, dirJ := pathDirectory(ordered[i].Path), pathDirectory(ordered[j].Path)
		if dirI != dirJ {
			return dirI < dirJ
		}
		return ordered[i].Path < ordered[j].Path
	})
	parts := make([][]reviewPartPath, 0)
	used := make([]int, 0)
	var uncovered []UncoveredPath
	for _, path := range ordered {
		if path.Bytes > budget || budget <= 0 {
			uncovered = append(uncovered, UncoveredPath{Path: path.Path, Reason: "part_budget"})
			continue
		}
		part := -1
		for i := range parts {
			if used[i]+path.Bytes <= budget {
				part = i
				break
			}
		}
		if part < 0 {
			if len(parts) == maxParts {
				uncovered = append(uncovered, UncoveredPath{Path: path.Path, Reason: "part_budget"})
				continue
			}
			parts = append(parts, nil)
			used = append(used, 0)
			part = len(parts) - 1
		}
		parts[part] = append(parts[part], path)
		used[part] += path.Bytes
	}
	return parts, uncovered
}

func aggregateReviewParts(parts []reviewOutcome, paths []string) reviewOutcome {
	done := reviewOutcome{Snapshot: "unchanged"}
	coverage := map[string]bool{}
	uncovered := map[string]UncoveredPath{}
	findings := []Finding{}
	var inconclusive *reviewOutcome
	blocking, partial := false, false
	for i := range parts {
		part := &parts[i]
		done.InputDigests = mergeInputDigests(done.InputDigests, part.InputDigests)
		done.Answer.Usage = addUsage(done.Answer.Usage, part.Answer.Usage)
		done.Answer.UsageBreakdown = append(done.Answer.UsageBreakdown, part.Answer.UsageBreakdown...)
		done.Finalization = done.Finalization || part.Finalization
		if done.Answer.Model == "" {
			done.Answer.Model = part.Answer.Model
		}
		if part.Status == "inconclusive" || part.Result == nil {
			if inconclusive == nil {
				inconclusive = part
			}
			for _, path := range partPathsFromOutcome(part) {
				uncovered[path] = UncoveredPath{Path: path, Reason: "part_inconclusive"}
			}
			continue
		}
		if part.Status == "outstanding-findings" || len(blockingFindings(part.Result.Findings)) > 0 {
			blocking = true
		}
		partial = partial || part.Status == "partial-review"
		if done.Result == nil {
			copy := *part.Result
			copy.Coverage, copy.Uncovered, copy.Findings = nil, nil, nil
			done.Result = &copy
		} else {
			mergeVerdictRecords(done.Result, part.Result)
		}
		for _, path := range part.Result.Coverage {
			coverage[path] = true
		}
		for _, item := range part.Result.Uncovered {
			uncovered[item.Path] = item
		}
		for _, finding := range part.Result.Findings {
			findings = addMergedFinding(findings, finding)
		}
	}
	if done.Result == nil {
		done.Result = &Verdict{Coverage: []string{}, Findings: []Finding{}}
	}
	for _, path := range paths {
		if !coverage[path] {
			if _, exists := uncovered[path]; !exists {
				uncovered[path] = UncoveredPath{Path: path, Reason: "part_inconclusive"}
			}
		}
	}
	for path := range coverage {
		delete(uncovered, path)
	}
	for path := range coverage {
		done.Result.Coverage = append(done.Result.Coverage, path)
	}
	sort.Strings(done.Result.Coverage)
	for _, item := range uncovered {
		done.Result.Uncovered = append(done.Result.Uncovered, item)
	}
	sort.Slice(done.Result.Uncovered, func(i, j int) bool { return done.Result.Uncovered[i].Path < done.Result.Uncovered[j].Path })
	done.Result.Findings = findings
	done.Answer.Tokens, done.Answer.CostUSD = done.Answer.Usage.Tokens, done.Answer.Usage.CostUSD
	switch {
	case blocking:
		done.Status, done.Result.Verdict = "outstanding-findings", "findings"
	case inconclusive != nil:
		done.Status, done.Result.Verdict = "inconclusive", "partial"
		done.Answer.Reason, done.Answer.Diagnostic = inconclusive.Answer.Reason, inconclusive.Answer.Diagnostic
	case len(done.Result.Uncovered) > 0 || partial:
		done.Status, done.Result.Verdict = "partial-review", "partial"
	default:
		done.Status, done.Result.Verdict = "clean-review", "clean"
	}
	return done
}

func partPathsFromOutcome(part *reviewOutcome) []string {
	if part.Result == nil {
		return nil
	}
	return append(append([]string(nil), part.Result.Coverage...), uncoveredPaths(part.Result.Uncovered)...)
}

func uncoveredPaths(paths []UncoveredPath) []string {
	result := make([]string, len(paths))
	for i, path := range paths {
		result[i] = path.Path
	}
	return result
}

func pathDirectory(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[:i]
		}
	}
	return ""
}
