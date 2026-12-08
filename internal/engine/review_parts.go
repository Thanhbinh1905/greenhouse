package engine

import "sort"

type reviewPartPath struct {
	Path  string
	Bytes int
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
