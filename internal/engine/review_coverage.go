package engine

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

type GeneratedPath struct {
	Path       string   `json:"path"`
	Added      int      `json:"added"`
	Removed    int      `json:"removed"`
	Generators []string `json:"generators,omitempty"`
}

type UncoveredPath struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

const generatedExcerptLimit = 4 * 1024

const generatedContract = ` Generated lists changed paths that the target branch marks as generated. Their Diff hunks are omitted and Files holds only a bounded excerpt of each, plus the content of each named generator that exists at the candidate. Assess them from the diffstat, excerpt and generators, and include them in coverage.`

const uncoveredContract = ` Uncovered lists changed paths that were not reviewed. Their Diff hunks and Files content are omitted, Paths excludes them, and coverage must not include them. Reasons identify binary, binary deleted, vendored, hunk_window, diff_bound, prompt_budget, or review_budget exclusions.`

func pathAttributes(worktree, source string, names []string) (map[string]map[string]string, error) {
	out, err := repository.Read(worktree, append([]string{"check-attr", "--source=" + source, "-z", "linguist-generated", "greenhouse-generator", "linguist-vendored", "--"}, names...)...)
	if err != nil {
		return nil, fmt.Errorf("cannot read target attributes: %w", err)
	}
	fields := strings.Split(string(out), "\x00")
	values := map[string]map[string]string{}
	for i := 0; i+2 < len(fields); i += 3 {
		if values[fields[i]] == nil {
			values[fields[i]] = map[string]string{}
		}
		values[fields[i]][fields[i+1]] = fields[i+2]
	}
	return values, nil
}

func targetAttributes(worktree, target string, names []string) (declared, outsideTarget map[string]map[string]string, err error) {
	empty, err := repository.Read(worktree, "hash-object", "-t", "tree", "/dev/null")
	if err != nil {
		return nil, nil, err
	}
	if declared, err = pathAttributes(worktree, target, names); err != nil {
		return nil, nil, err
	}
	outsideTarget, err = pathAttributes(worktree, strings.TrimSpace(string(empty)), names)
	return declared, outsideTarget, err
}

func targetDeclares(declared, outsideTarget map[string]map[string]string, name, attribute string) bool {
	v := declared[name][attribute]
	return (v == "set" || v == "true") && outsideTarget[name][attribute] == "unspecified"
}

func trustedGenerated(worktree, target, base, candidate string, names []string) ([]GeneratedPath, error) {
	if len(names) == 0 {
		return nil, nil
	}
	declared, outsideTarget, err := targetAttributes(worktree, target, names)
	if err != nil {
		return nil, err
	}
	var generated []GeneratedPath
	for _, name := range names {
		if !targetDeclares(declared, outsideTarget, name, "linguist-generated") {
			continue
		}
		entry := GeneratedPath{Path: name}
		if v := declared[name]["greenhouse-generator"]; outsideTarget[name]["greenhouse-generator"] == "unspecified" && v != "unspecified" && v != "set" && v != "unset" {
			for _, generator := range strings.Split(v, ",") {
				generator = path.Clean(generator)
				if generator != "." && !path.IsAbs(generator) && generator != ".." && !strings.HasPrefix(generator, "../") && !slices.Contains(entry.Generators, generator) {
					entry.Generators = append(entry.Generators, generator)
				}
			}
		}
		generated = append(generated, entry)
	}
	if len(generated) == 0 {
		return nil, nil
	}
	stats, err := repository.Read(worktree, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-relative", "--numstat", "-z", base, candidate, "--")
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(string(stats), "\x00") {
		parts := strings.SplitN(entry, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		for i := range generated {
			if generated[i].Path == parts[2] {
				generated[i].Added, _ = strconv.Atoi(parts[0])
				generated[i].Removed, _ = strconv.Atoi(parts[1])
			}
		}
	}
	return generated, nil
}

func boundedExcerpt(lines string, limit int) string {
	if len(lines) <= limit {
		return lines
	}
	cut := lines[:limit]
	if i := strings.LastIndexByte(cut, '\n'); i >= 0 {
		cut = cut[:i+1]
	} else {
		cut = strings.ToValidUTF8(cut, "") + "\n"
	}
	return cut + "...\n"
}

func omitDiffHunks(worktree, base, candidate, diff, path, note string) (string, error) {
	for _, marker := range []string{"[uncovered: hunks omitted; see Uncovered]", "[generated: hunks omitted; see Generated]"} {
		if strings.Contains(diff, fmt.Sprintf("diff --git a/%s b/%s\n%s\n", path, path, marker)) {
			return diff, nil
		}
	}
	section, err := reviewDiff(worktree, base, candidate, []string{path}, nil, reviewDiffLimit)
	if err != nil {
		return "", err
	}
	if len(section) == 0 {
		return "", fmt.Errorf("cannot isolate the diff of %s", path)
	}
	header, _, found := strings.Cut(section, "\n@@ ")
	if !found {
		return diff, nil
	}
	for _, marker := range []string{"[uncovered: hunks omitted; see Uncovered]", "[generated: hunks omitted; see Generated]"} {
		if strings.Contains(diff, header+"\n"+marker) {
			return diff, nil
		}
	}
	if strings.Contains(diff, section) {
		return strings.Replace(diff, section, header+"\n"+note+"\n", 1), nil
	}
	start := strings.Index(diff, header)
	if start < 0 {
		return diff, nil
	}
	end := strings.Index(diff[start+len(header):], "\ndiff --git ")
	if end < 0 {
		end = len(diff)
	} else {
		end += start + len(header)
	}
	return diff[:start] + header + "\n" + note + "\n" + diff[end:], nil
}

func generatorFiles(worktree, candidate string, generated []GeneratedPath, files []reviewFile) ([]reviewFile, error) {
	for _, entry := range generated {
		for _, generator := range entry.Generators {
			if slices.ContainsFunc(files, func(f reviewFile) bool { return f.Path == generator }) {
				continue
			}
			mode, object, err := treeEntry(worktree, candidate, generator)
			if err != nil {
				return nil, err
			}
			if mode != "100644" && mode != "100755" {
				continue
			}
			content, err := repository.ReadBounded(worktree, reviewBlobLimit, "cat-file", "blob", object)
			if err != nil {
				return nil, fmt.Errorf("cannot read generator %s: %w", generator, err)
			}
			files = append(files, reviewFile{generator, boundedExcerpt(numberedWindow(content, nil, reviewFileLimit), reviewFileLimit)})
		}
	}
	return files, nil
}
