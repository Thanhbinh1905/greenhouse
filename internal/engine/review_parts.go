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

func pathDirectory(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[:i]
		}
	}
	return ""
}
