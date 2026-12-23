package engine

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const maxReviewParts = 12

type reviewPartPath struct {
	Path  string
	Bytes int
	Hunks [][2]int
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

func assignPriorFindingsToParts(prior []PriorFinding, parts []reviewPartSelection) [][]PriorFinding {
	assigned := make([][]PriorFinding, len(parts))
	if len(parts) == 0 {
		return assigned
	}
	for _, finding := range prior {
		// A split file goes to the part holding the finding's lines, else to its first part.
		part := -1
		for i, selection := range parts {
			if !slices.Contains(selection.Paths, finding.File) {
				continue
			}
			if slices.ContainsFunc(selection.Hunks[finding.File], func(span [2]int) bool { return finding.Start <= span[1] && span[0] <= finding.End }) {
				part = i
				break
			}
			if part < 0 {
				part = i
			}
		}
		part = max(part, 0)
		assigned[part] = append(assigned[part], finding)
	}
	return assigned
}

func splitReviewPartSelection(selection reviewPartSelection) (reviewPartSelection, reviewPartSelection, bool) {
	left := reviewPartSelection{Hunks: map[string][][2]int{}}
	right := reviewPartSelection{Hunks: map[string][][2]int{}}
	type hunk struct {
		path   string
		range_ [2]int
	}
	var hunks []hunk
	var unranged []string
	total := 0
	for _, path := range selection.Paths {
		if len(selection.Hunks[path]) == 0 {
			unranged = append(unranged, path)
			continue
		}
		for _, span := range selection.Hunks[path] {
			hunks = append(hunks, hunk{path: path, range_: span})
			total += span[1] - span[0] + 1
		}
	}
	if total == 0 {
		if len(selection.Paths) < 2 {
			return left, right, false
		}
		middle := len(selection.Paths) / 2
		left.Paths = slices.Clone(selection.Paths[:middle])
		right.Paths = slices.Clone(selection.Paths[middle:])
		return left, right, true
	}
	target, seen, divided := (total+1)/2, 0, false
	for _, item := range hunks {
		span := item.range_
		lines := span[1] - span[0] + 1
		if !divided && seen < target && seen+lines > target {
			cut := span[0] + target - seen - 1
			left.Paths = appendPath(left.Paths, item.path)
			left.Hunks[item.path] = append(left.Hunks[item.path], [2]int{span[0], cut})
			right.Paths = appendPath(right.Paths, item.path)
			right.Hunks[item.path] = append(right.Hunks[item.path], [2]int{cut + 1, span[1]})
			divided = true
		} else {
			part := &right
			if seen < target {
				part = &left
			}
			part.Paths = appendPath(part.Paths, item.path)
			part.Hunks[item.path] = append(part.Hunks[item.path], span)
			divided = divided || seen+lines >= target
		}
		seen += lines
	}
	middle := (len(unranged) + 1) / 2
	left.Paths = append(left.Paths, unranged[:middle]...)
	right.Paths = append(right.Paths, unranged[middle:]...)
	return left, right, len(left.Paths) > 0 && len(right.Paths) > 0
}

func appendPath(paths []string, name string) []string {
	if !slices.Contains(paths, name) {
		return append(paths, name)
	}
	return paths
}

func trimAddedFileDiffBodies(diff string, files []reviewFile) string {
	fileLines := map[string]map[int]bool{}
	for _, file := range files {
		if strings.HasPrefix(file.Lines, "1: Subproject commit ") {
			continue
		}
		for _, line := range strings.Split(file.Lines, "\n") {
			if before, _, ok := strings.Cut(line, ": "); ok {
				if number, err := strconv.Atoi(before); err == nil {
					if fileLines[file.Path] == nil {
						fileLines[file.Path] = map[int]bool{}
					}
					fileLines[file.Path][number] = true
				}
			}
		}
	}
	changed := changedRanges(diff)
	sections := strings.Split(diff, "\ndiff --git ")
	for i, section := range sections {
		lines := strings.SplitAfter(section, "\n")
		added, path, wholeFileHunk := false, "", false
		for _, line := range lines {
			if strings.HasPrefix(line, "--- /dev/null\n") {
				added = true
			}
			if strings.HasPrefix(line, "+++ b/") {
				path = diffPath(strings.TrimSuffix(strings.TrimPrefix(line, "+++ b/"), "\n"))
			}
			if strings.HasPrefix(line, "@@ ") {
				match := hunkHeader.FindStringSubmatch(line)
				if match != nil {
					start, _ := strconv.Atoi(match[3])
					count := 1
					if match[4] != "" {
						count, _ = strconv.Atoi(match[4])
					}
					wholeFileHunk = wholeFileHunk || start == 1 && count == len(fileLines[path])
				}
			}
		}
		complete := path != "" && len(fileLines[path]) > 0
		if added {
			for _, span := range changed[path] {
				for line := span[0]; line <= span[1]; line++ {
					if !fileLines[path][line] {
						complete = false
						break
					}
				}
			}
		} else {
			for line := 1; line <= len(fileLines[path]); line++ {
				if !fileLines[path][line] {
					complete = false
					break
				}
			}
		}
		if !complete || (!added && !wholeFileHunk) {
			continue
		}
		var out strings.Builder
		inHunk := false
		for _, line := range lines {
			if strings.HasPrefix(line, "@@ ") {
				inHunk = true
				out.WriteString(line)
				continue
			}
			if !inHunk || (!added && strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---")) {
				out.WriteString(line)
			}
		}
		sections[i] = out.String()
	}
	return strings.Join(sections, "\ndiff --git ")
}

func splitHunkRanges(ranges [][2]int, maxLines int) [][][2]int {
	if maxLines < 1 {
		maxLines = 1
	}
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

type compactChangeMapEntry struct {
	Path      string   `json:"p"`
	Hunks     [][2]int `json:"h"`
	Additions int      `json:"a,omitempty"`
	Deletions int      `json:"d,omitempty"`
}

func compactChangeMap(entries []ChangeMapEntry) []compactChangeMapEntry {
	compact := make([]compactChangeMapEntry, len(entries))
	for i, entry := range entries {
		compact[i] = compactChangeMapEntry(entry)
	}
	return compact
}

func selectDiffHunks(diff string, selected map[string][][2]int) string {
	if len(selected) == 0 {
		return diff
	}
	sections := strings.Split(diff, "\ndiff --git ")
	var output strings.Builder
	for i, section := range sections {
		if i > 0 {
			section = "diff --git " + section
		}
		if section == "" {
			continue
		}
		lines := strings.SplitAfter(section, "\n")
		path := ""
		for _, line := range lines {
			if strings.HasPrefix(line, "+++ ") {
				path = diffPath(strings.TrimSuffix(strings.TrimPrefix(line, "+++ "), "\n"))
				if path == "/dev/null" {
					for _, previous := range lines {
						if strings.HasPrefix(previous, "--- ") {
							path = diffPath(strings.TrimSuffix(strings.TrimPrefix(previous, "--- "), "\n"))
							break
						}
					}
				}
				break
			}
		}
		ranges, ok := selected[path]
		if !ok {
			continue
		}
		first := -1
		for j, line := range lines {
			if strings.HasPrefix(line, "@@ ") {
				first = j
				break
			}
		}
		if first < 0 {
			output.WriteString(section)
			continue
		}
		for _, line := range lines[:first] {
			output.WriteString(line)
		}
		for start := first; start < len(lines); {
			if !strings.HasPrefix(lines[start], "@@ ") {
				start++
				continue
			}
			end := start + 1
			for end < len(lines) && !strings.HasPrefix(lines[end], "@@ ") {
				end++
			}
			header := strings.TrimSuffix(lines[start], "\n")
			match := hunkHeader.FindStringSubmatch(header)
			if match == nil {
				start = end
				continue
			}
			oldStart, _ := strconv.Atoi(match[1])
			oldCount := 1
			if match[2] != "" {
				oldCount, _ = strconv.Atoi(match[2])
			}
			newStart, _ := strconv.Atoi(match[3])
			newCount := 1
			if match[4] != "" {
				newCount, _ = strconv.Atoi(match[4])
			}
			oldLine, newLine := oldStart, newStart
			var body []string
			outOld, outNew := 0, 0
			minOld, minNew := 0, 0
			lastIncluded := false
			for _, line := range lines[start+1 : end] {
				if line == "" {
					continue
				}
				prefix := line[0]
				include := false
				at := newLine
				if prefix == '-' || newCount == 0 {
					at = oldLine
				}
				if prefix == '\\' {
					include = lastIncluded
				} else {
					for _, span := range ranges {
						if at >= span[0] && at <= span[1] {
							include = true
							break
						}
					}
				}
				if include {
					if minOld == 0 {
						minOld, minNew = oldLine, newLine
					}
					body = append(body, line)
					lastIncluded = true
					if prefix != '+' {
						outOld++
					}
					if prefix != '-' {
						outNew++
					}
				} else {
					lastIncluded = false
				}
				if prefix != '+' && prefix != '\\' {
					oldLine++
				}
				if prefix != '-' && prefix != '\\' {
					newLine++
				}
			}
			_ = oldCount
			_ = newCount
			if len(body) > 0 {
				oldHeaderStart, newHeaderStart := minOld, minNew
				if outOld == 0 {
					oldHeaderStart = oldStart
				}
				if outNew == 0 {
					newHeaderStart = newStart
				}
				suffix := ""
				if len(match[0]) <= len(header) {
					suffix = header[len(match[0]):]
				}
				fmt.Fprintf(&output, "@@ -%d,%d +%d,%d @@%s\n", oldHeaderStart, outOld, newHeaderStart, outNew, suffix)
				for _, line := range body {
					output.WriteString(line)
				}
			}
			start = end
		}
	}
	return output.String()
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

func pathDirectory(value string) string {
	directory := path.Dir(value)
	if directory == "." {
		return ""
	}
	return directory
}

func packReviewParts(paths []reviewPartPath, budget, maxParts int) ([][]reviewPartPath, []UncoveredPath) {
	ordered := append([]reviewPartPath(nil), paths...)
	sort.SliceStable(ordered, func(i, j int) bool {
		dirI, dirJ := pathDirectory(ordered[i].Path), pathDirectory(ordered[j].Path)
		if dirI != dirJ {
			return dirI < dirJ
		}
		if ordered[i].Path != ordered[j].Path {
			return ordered[i].Path < ordered[j].Path
		}
		if len(ordered[i].Hunks) == 0 || len(ordered[j].Hunks) == 0 {
			return len(ordered[i].Hunks) == 0
		}
		return ordered[i].Hunks[0][0] < ordered[j].Hunks[0][0]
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
	var logs []string
	blocking, partial := false, false
	for i := range parts {
		part := &parts[i]
		if part.Log != "" {
			logs = append(logs, part.Log)
		}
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
		if part.Status == "partial-review" && done.Answer.Diagnostic == "" {
			done.Answer.Diagnostic = part.Answer.Diagnostic
		}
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
		if _, notCovered := uncovered[path]; !notCovered {
			done.Result.Coverage = append(done.Result.Coverage, path)
		}
	}
	sort.Strings(done.Result.Coverage)
	for _, item := range uncovered {
		done.Result.Uncovered = append(done.Result.Uncovered, item)
	}
	sort.Slice(done.Result.Uncovered, func(i, j int) bool { return done.Result.Uncovered[i].Path < done.Result.Uncovered[j].Path })
	done.Result.Findings = findings
	done.Answer.Tokens, done.Answer.CostUSD = done.Answer.Usage.Tokens, done.Answer.Usage.CostUSD
	done.Log = strings.Join(logs, "; ")
	switch {
	case inconclusive != nil:
		done.Status, done.Result = "inconclusive", nil
		done.Answer.Reason, done.Answer.Diagnostic = inconclusive.Answer.Reason, inconclusive.Answer.Diagnostic
	case blocking:
		done.Status, done.Result.Verdict = "outstanding-findings", "findings"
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
