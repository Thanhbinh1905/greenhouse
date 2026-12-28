package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

type reviewRefusal struct{ Code, Message string }

func (e *reviewRefusal) Error() string { return e.Message }

type missingPlan struct {
	*reviewRefusal
	next string
}

func (e *missingPlan) Unwrap() error { return e.reviewRefusal }

func prepareRefusal(err error) error {
	var refusal *reviewRefusal
	if errors.As(err, &refusal) {
		return err
	}
	return &reviewRefusal{"prepare_failed", err.Error()}
}

func refusalResponse(v Response, err error) Response {
	v.Outcome, v.Error = "refused", err.Error()
	var refusal *reviewRefusal
	if errors.As(err, &refusal) {
		v.ErrorCode = refusal.Code
		retryable := false
		v.Retryable = &retryable
	}
	var missing *missingPlan
	if errors.As(err, &missing) {
		v.Next = missing.next
	}
	return v
}

func treeEntry(worktree, head, path string) (mode, object string, err error) {
	b, err := repository.Read(worktree, "--literal-pathspecs", "ls-tree", "-z", head, "--", path)
	if err != nil {
		return "", "", err
	}
	for _, entry := range strings.Split(string(b), "\x00") {
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if ok && name == path && len(fields) == 3 {
			return fields[0], fields[2], nil
		}
	}
	return "", "", nil
}

func findingContent(worktree, head, path string) ([]byte, error) {
	mode, pin, err := treeEntry(worktree, head, path)
	if err != nil {
		return nil, err
	}
	switch mode {
	case "":
		return nil, nil
	case "160000":
		return []byte("Subproject commit " + pin + "\n"), nil
	}
	return repository.ReadBounded(worktree, reviewBlobLimit, "cat-file", "blob", head+":"+path)
}

func findingLines(x *Execution, f Finding) ([]string, error) {
	headsBeforeDeletion := append([]string{x.ReviewBase}, x.AcceptedHeads...)
	for _, head := range append([]string{f.Head}, headsBeforeDeletion...) {
		if head == "" {
			continue
		}
		content, err := findingContent(x.Source.Worktree, head, f.File)
		if err != nil {
			return nil, errors.New("cannot read finding content at reviewed head")
		}
		lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
		if len(content) > 0 && f.End <= len(lines) {
			return lines[f.Start-1 : f.End], nil
		}
	}
	return nil, errors.New("finding range outside reviewed file")
}

type reviewSubmodule struct {
	Path, Old, New, Log, Diff string
	Truncated                 bool
}

type reviewSubmoduleMetadata struct {
	Path, Old, New string
	Truncated      bool
}

func reviewSubmoduleHeaders(modules []reviewSubmodule) []reviewSubmoduleMetadata {
	headers := make([]reviewSubmoduleMetadata, len(modules))
	for i, module := range modules {
		headers[i] = reviewSubmoduleMetadata{module.Path, module.Old, module.New, module.Truncated}
	}
	return headers
}

func renderReviewSubmodules(modules []reviewSubmodule) []byte {
	var rendered bytes.Buffer
	if len(modules) == 0 {
		return nil
	}
	rendered.WriteString("\nSubmodules:\n")
	for _, module := range modules {
		fmt.Fprintf(&rendered, "--- %s ---\nOld: %s\nNew: %s\nTruncated: %t\nLog:\n%s\nDiff:\n%s\n", module.Path, module.Old, module.New, module.Truncated, module.Log, module.Diff)
	}
	return rendered.Bytes()
}

func submoduleLocations(worktree, candidate, path string) []string {
	locations := []string{filepath.Join(worktree, path)}
	if b, err := os.ReadFile(filepath.Join(worktree, path, ".git")); err == nil {
		if gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			if !filepath.IsAbs(gitdir) {
				gitdir = filepath.Join(worktree, path, gitdir)
			}
			locations = append(locations, gitdir)
		}
	}
	b, err := repository.Read(worktree, "config", "--blob", candidate+":.gitmodules", "--null", "--get-regexp", `^submodule\..*\.path$`)
	if err != nil {
		return locations
	}
	common, err := repository.Read(worktree, "rev-parse", "--git-common-dir")
	if err != nil {
		return locations
	}
	root := strings.TrimSpace(string(common))
	if !filepath.IsAbs(root) {
		root = filepath.Join(worktree, root)
	}
	for _, entry := range strings.Split(string(b), "\x00") {
		key, value, ok := strings.Cut(entry, "\n")
		if !ok || value != path {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(key, "submodule."), ".path")
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(filepath.Clean(name), ".."+string(filepath.Separator)) {
			continue
		}
		locations = append(locations, filepath.Join(root, "modules", name))
	}
	return locations
}

func reviewSubmodules(worktree, base, candidate string, names []string) ([]reviewSubmodule, []UncoveredPath, error) {
	var modules []reviewSubmodule
	var uncovered []UncoveredPath
	rangeBytes := 0
	for _, path := range names {
		mode, newPin, err := treeEntry(worktree, candidate, path)
		if err != nil {
			return nil, nil, err
		}
		oldMode, oldPin, err := treeEntry(worktree, base, path)
		if err != nil {
			return nil, nil, err
		}
		if mode != "160000" && oldMode != "160000" {
			continue
		}
		if mode != "160000" {
			newPin = ""
		}
		if oldMode != "160000" {
			oldPin = ""
		}
		m := reviewSubmodule{Path: path, Old: oldPin, New: newPin}
		if oldMode != "160000" || mode != "160000" {
			modules = append(modules, m)
			continue
		}
		found := ""
		for _, location := range submoduleLocations(worktree, candidate, path) {
			good := true
			for _, pin := range []string{oldPin, newPin} {
				if pin == "" {
					continue
				}
				if _, err := repository.Read(location, "cat-file", "-e", pin+"^{commit}"); err != nil {
					good = false
					break
				}
			}
			if good {
				found = location
				break
			}
		}
		if found == "" {
			return nil, nil, &reviewRefusal{"submodule_unavailable", fmt.Sprintf("submodule unavailable: path=%s old=%s new=%s; both pins must be local", path, oldPin, newPin)}
		}
		stats, err := repository.Read(found, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--numstat", "-z", oldPin, newPin, "--")
		if err != nil {
			if errors.Is(err, repository.ErrReadLimit) {
				return nil, nil, &reviewRefusal{"review_input_too_large", "submodule change listing exceeds 1 MiB: " + path}
			}
			return nil, nil, err
		}
		binary, err := binaryPaths(found, oldPin, newPin)
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range strings.Split(string(stats), "\x00") {
			if strings.HasPrefix(entry, "-\t-\t") {
				name := strings.TrimPrefix(entry, "-\t-\t")
				if i := slices.IndexFunc(binary, func(item UncoveredPath) bool { return item.Path == name }); i >= 0 {
					uncovered = append(uncovered, UncoveredPath{Path: path + "/" + name, Reason: binary[i].Reason})
				}
			}
		}
		log, err := repository.ReadBounded(found, 128*1024, "log", "--no-color", "--oneline", oldPin+".."+newPin, "--")
		if err != nil && !errors.Is(err, repository.ErrReadLimit) {
			return nil, nil, err
		}
		m.Log = string(log)
		m.Truncated = errors.Is(err, repository.ErrReadLimit)
		var diff string
		if len(binary) > 0 {
			diff, err = reviewDiff(found, oldPin, newPin, nil, binary, 128*1024)
		} else {
			var content []byte
			content, err = repository.ReadBounded(found, 128*1024, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--no-color", "--text", oldPin, newPin, "--")
			diff = string(content)
		}
		if err != nil && !errors.Is(err, repository.ErrReadLimit) {
			return nil, nil, err
		}
		m.Diff = diff
		m.Truncated = m.Truncated || errors.Is(err, repository.ErrReadLimit)
		if m.Truncated {
			m.Diff += "\n... [submodule range truncated]\n"
		}
		rangeBytes += len(m.Log) + len(m.Diff)
		if rangeBytes > reviewBundleLimit {
			return nil, nil, &reviewRefusal{"review_input_too_large", fmt.Sprintf("review input too large: submodules=%d bytes at %s; diff, files, criteria, responses and total not yet measured", rangeBytes, path)}
		}
		modules = append(modules, m)
	}
	return modules, uncovered, nil
}

const (
	reviewBlobLimit   = 64 * 1024 * 1024
	reviewFileLimit   = 64 * 1024
	reviewFilesLimit  = 768 * 1024
	reviewBundleLimit = 2 * 1024 * 1024
)

func numberedWindow(content []byte, spans [][2]int, limit int) string {
	var out strings.Builder
	omitted := false
	i, spanIndex := 0, 0
	for line := range strings.SplitAfterSeq(string(content), "\n") {
		i++
		if line == "" {
			continue
		}
		include := spans == nil
		for spanIndex < len(spans) && i > spans[spanIndex][1]+3 {
			spanIndex++
		}
		if spanIndex < len(spans) && i >= spans[spanIndex][0]-3 {
			include = true
		}
		if !include {
			if !omitted {
				out.WriteString("...\n")
			}
			omitted = true
			continue
		}
		omitted = false
		fmt.Fprintf(&out, "%d: %s\n", i, strings.TrimSuffix(line, "\n"))
		if out.Len() > limit {
			break
		}
	}
	return out.String()
}

func inputTooLarge(diff, files, criteria, responses, total int, paths []reviewFile) *reviewRefusal {
	ranked := append([]reviewFile(nil), paths...)
	fileBytes := func(file reviewFile) int {
		return len("--- ") + len(file.Path) + len(" ---\n") + len(file.Lines)
	}
	sort.Slice(ranked, func(i, j int) bool { return fileBytes(ranked[i]) > fileBytes(ranked[j]) })
	var largest []string
	for _, file := range ranked[:min(5, len(ranked))] {
		largest = append(largest, fmt.Sprintf("%s=%d", file.Path, fileBytes(file)))
	}
	return &reviewRefusal{"review_input_too_large", fmt.Sprintf("review input too large: diff=%d files=%d criteria=%d responses=%d total=%d; largest paths: %s", diff, files, criteria, responses, total, strings.Join(largest, ", "))}
}

func checkReviewInput(input []byte, diff string, files []reviewFile, criteria []byte, responses []reviewResponse, modules []reviewSubmodule) error {
	if len(input) <= reviewBundleLimit {
		return nil
	}
	fileBytes := 0
	for _, file := range files {
		fileBytes += len("--- ") + len(file.Path) + len(" ---\n") + len(file.Lines)
	}
	responseBytes := 0
	if len(responses) > 0 {
		encoded, _ := json.Marshal(responses)
		responseBytes = len(encoded)
	}
	err := inputTooLarge(len(diff), fileBytes, len(bytes.TrimSpace(criteria)), responseBytes, len(input), files)
	if len(modules) > 0 {
		metadataBytes, _ := json.Marshal(reviewSubmoduleHeaders(modules))
		err.Message += fmt.Sprintf("; submodules=%d", len(renderReviewSubmodules(modules))+len(metadataBytes))
	}
	return err
}

const promptBytesPerToken = 3

var defaultContextTokens = map[string]int{BackendPi: 128_000, BackendClaude: 200_000, BackendCodex: 272_000}

func promptTokens(input []byte) int {
	return (len(input) + promptBytesPerToken - 1) / promptBytesPerToken
}

func promptTokenLimit(cfg ReviewerConfig) int {
	window := defaultContextTokens[cfg.Backend]
	if cfg.Backend == BackendPi && cfg.Model != "" {
		if catalog, err := nativeModelCatalog(cfg.Executable); err == nil && catalog[cfg.Model] > 0 {
			window = catalog[cfg.Model]
		}
	}
	return window / 2
}
