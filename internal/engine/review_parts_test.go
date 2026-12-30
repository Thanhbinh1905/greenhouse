package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPriorFindingGoesToThePartHoldingItsLines(t *testing.T) {
	prior := []PriorFinding{{Finding: Finding{ID: "late", File: "big.go", Start: 80, End: 82}}}
	parts := []reviewPartSelection{
		{Paths: []string{"big.go"}, Hunks: map[string][][2]int{"big.go": {{1, 40}}}},
		{Paths: []string{"big.go"}, Hunks: map[string][][2]int{"big.go": {{70, 90}}}},
	}
	if assigned := assignPriorFindingsToParts(prior, parts); len(assigned[0]) != 0 || len(assigned[1]) != 1 {
		t.Fatalf("finding went to a part without its lines: %+v", assigned)
	}
}

func TestPriorFindingsAreAssignedToOneReviewPart(t *testing.T) {
	prior := []PriorFinding{
		{Finding: Finding{ID: "changed-file", File: "b.go"}},
		{Finding: Finding{ID: "removed-file", File: "gone.go"}},
	}
	parts := []reviewPartSelection{{Paths: []string{"a.go"}}, {Paths: []string{"b.go"}}}
	assigned := assignPriorFindingsToParts(prior, parts)
	if len(assigned[0]) != 1 || assigned[0][0].ID != "removed-file" || len(assigned[1]) != 1 || assigned[1][0].ID != "changed-file" {
		t.Fatalf("prior findings were not assigned exactly once: %+v", assigned)
	}
	partsResult := []reviewOutcome{
		{Status: "clean-review", Result: &Verdict{Coverage: []string{"a.go"}, Findings: []Finding{}}},
		{Status: "clean-review", Result: &Verdict{Coverage: []string{"b.go"}, Findings: []Finding{}, Resolutions: []ResolutionCheck{{Finding: assigned[1][0].ID, Check: "confirmed", Kind: "fixed", Reason: "fixed"}}}},
	}
	merged := aggregateReviewParts(partsResult, []string{"a.go", "b.go"})
	if len(merged.Result.Resolutions) != 1 || merged.Result.Resolutions[0].Finding != "changed-file" || merged.Result.Resolutions[0].Check != "confirmed" {
		t.Fatalf("split part answer was not retained: %+v", merged.Result.Resolutions)
	}
}

func TestReportedSevereFindingRejectsResolutionFromAnotherPart(t *testing.T) {
	prior := PriorFinding{Finding: Finding{ID: "prior", Priority: "P1", File: "shared.go", Start: 4, End: 4}}
	verdict := &Verdict{Findings: []Finding{{ID: "new-p0", Repeats: []string{prior.ID}, Priority: "P0", File: "shared.go", Start: 4, End: 4}}, Resolutions: []ResolutionCheck{{Finding: prior.ID, Check: "confirmed", Kind: "fixed", Reason: "fixed", File: "other.go", Start: 8, End: 8}}}
	rejectReportedResolutions(verdict, []PriorFinding{prior})
	if verdict.Resolutions[0].Check != "rejected" {
		t.Fatalf("a severe finding in another part did not reopen the prior: %+v", verdict.Resolutions)
	}
}

func TestUncoveredPartOverridesCoverageFromAnotherPart(t *testing.T) {
	covered := reviewOutcome{Status: "clean-review", Result: &Verdict{Coverage: []string{"big.go"}, Findings: []Finding{}}}
	uncovered := reviewOutcome{Status: "partial-review", Result: &Verdict{Coverage: []string{}, Uncovered: []UncoveredPath{{Path: "big.go", Reason: "prompt_budget"}}, Findings: []Finding{}}}
	for _, parts := range [][]reviewOutcome{{covered, uncovered}, {uncovered, covered}} {
		got := aggregateReviewParts(parts, []string{"big.go"})
		if got.Status != "partial-review" || len(got.Result.Coverage) != 0 || len(got.Result.Uncovered) != 1 || got.Result.Uncovered[0].Reason != "prompt_budget" {
			t.Fatalf("aggregate = %+v; uncovered part must override coverage in either order", got)
		}
	}
}

func TestInconclusivePartDoesNotExposeAggregateVerdict(t *testing.T) {
	finding := Finding{Priority: "P1", File: "a.go", Start: 1, End: 1, Explanation: "Defect"}
	blocking := reviewOutcome{Status: "outstanding-findings", Result: &Verdict{Head: "head", Verdict: "findings", Coverage: []string{"a.go"}, Findings: []Finding{finding}}}
	inconclusive := reviewOutcome{Status: "inconclusive", Result: &Verdict{Head: "head", Verdict: "partial", Coverage: []string{}, Findings: []Finding{}}, Answer: agentAnswer{Reason: "backend_timeout"}}
	got := aggregateReviewParts([]reviewOutcome{blocking, inconclusive}, []string{"a.go", "b.go"})
	if got.Status != "inconclusive" || got.Result != nil || got.Answer.Reason != "backend_timeout" {
		t.Fatalf("aggregate = %+v; want inconclusive with no verdict", got)
	}
}

func TestBudgetedPartsCoverLargeReviewThroughHost(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	for i := 0; i < 6; i++ {
		path := fmt.Sprintf("pkg%02d/file.txt", i)
		writeFixtureFile(t, repo, path, proseOf(40*1024))
	}
	commitReviewFixture(t, repo, "add six large files")
	installFake(t, home, cleanFakeReview)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-parts")
	v = hostCall(t, bin, repo, home, v, "review", "review-parts", map[string]any{"grant": "round-parts"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	settled := hostSettle(t, bin, repo, home)
	result := settled["host_result"].(map[string]any)
	if result["status"] != "clean-review" || result["verdict"] != "clean" {
		sizes, _ := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
		captured, _ := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
		run := runOf(t, settled)
		t.Fatalf("result = %v review=%v prompt_sizes=%s captured=%s", result, run["review"], sizes, captured)
	}
	parts, ok := result["parts"].([]any)
	if !ok || len(parts) < 2 || len(parts) > maxReviewParts {
		t.Fatalf("parts = %v", result["parts"])
	}
	covered := map[string]bool{}
	for _, value := range parts {
		part := value.(map[string]any)
		if part["status"] != "clean-review" {
			t.Fatalf("part status = %v", part)
		}
		for _, path := range part["paths"].([]any) {
			covered[path.(string)] = true
		}
	}
	if len(covered) != 6 {
		t.Fatalf("covered paths = %v", covered)
	}
	sizes, err := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(sizes)) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("invalid prompt size %q: %v", line, err)
		}
		if promptTokens(make([]byte, n)) > 64_000 {
			t.Fatalf("part prompt is %d bytes, above 64,000 token cap", n)
		}
	}
	var captured struct {
		Input struct{ ChangeMap []compactChangeMapEntry }
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(home), "captured.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &captured); err != nil {
		t.Fatal(err)
	}
	if len(captured.Input.ChangeMap) != 6 || captured.Input.ChangeMap[0].Additions == 0 || captured.Input.ChangeMap[0].Path == "" {
		t.Fatalf("compact ChangeMap lost path or +/- metadata: %+v", captured.Input.ChangeMap)
	}
}

func TestPartCoverageListsFilesOfOtherParts(t *testing.T) {
	for _, tc := range []struct {
		name, omitted, status string
		uncovered             int
	}{
		{"own files covered", "", "clean-review", 0},
		{"own file missing", "pkg00/file.txt", "partial-review", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bin, repo, home := fixture(t)
			target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
			for i := range 4 {
				writeFixtureFile(t, repo, fmt.Sprintf("pkg%02d/file.txt", i), proseOf(40*1024))
			}
			commitReviewFixture(t, repo, "add large files")
			coverage := fmt.Sprintf("[e['p'] for e in b['ChangeMap'] if not (e['p']=='%s' and e['p'] in b['Paths'])]", tc.omitted)
			settled := hostReviewWithContext(t, bin, repo, home, target, strings.Replace(cleanFakeReview, "b['Paths']", coverage, 1), "40K")
			result := settled["host_result"].(map[string]any)
			uncovered, _ := result["uncovered"].([]any)
			if result["status"] != tc.status || len(uncovered) != tc.uncovered {
				t.Fatalf("status = %v, uncovered = %v, log = %v", result["status"], uncovered, runOf(t, settled)["review"].(map[string]any)["log"])
			}
			if tc.omitted != "" && uncovered[0].(map[string]any)["path"] != tc.omitted {
				t.Fatalf("uncovered = %v, want %s", uncovered, tc.omitted)
			}
			invocations, err := os.ReadFile(filepath.Join(filepath.Dir(home), "invocations"))
			if err != nil {
				t.Fatal(err)
			}
			parts, _ := result["parts"].([]any)
			if got := strings.Count(string(invocations), "invoked"); len(parts) < 2 || got != len(parts) {
				t.Fatalf("reviewer calls = %d, parts = %d", got, len(parts))
			}
		})
	}
}

func TestPartVerdictKeepsOtherPartsApart(t *testing.T) {
	diffOf := func(path string) string {
		return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1 +1,2 @@\n-old\n+one\n+two\n", path)
	}
	x := &Execution{
		Paths: []string{"own.go"}, AllPaths: []string{"other.go", "own.go"},
		Diff: diffOf("own.go"), ChangeMap: buildChangeMap(diffOf("other.go") + diffOf("own.go")),
		Rules: InputIdentity{Candidate: "candidate"},
	}
	parse := func(verdict string, coverage []string, findings ...Finding) (*Verdict, error) {
		if findings == nil {
			findings = []Finding{}
		}
		part := *x
		return verdictFrom(agentAnswer{Text: mustJSON(t, map[string]any{"head": "candidate", "verdict": verdict, "coverage": coverage, "findings": findings}), Provider: "fixture", Model: "model"}, &part)
	}
	for _, coverage := range [][]string{{"own.go", "other.go"}, {"own.go:1-2", "other.go:1-1"}} {
		got, err := parse("clean", coverage)
		if err != nil || got.Verdict != "clean" || !slices.Equal(got.Coverage, []string{"own.go"}) {
			t.Errorf("coverage %v: verdict = %+v, err = %v", coverage, got, err)
		}
	}
	got, err := parse("clean", []string{"other.go"})
	if err != nil || got.Verdict != "partial" || len(got.Coverage) != 0 || !slices.Equal(uncoveredPaths(got.Uncovered), []string{"own.go"}) {
		t.Errorf("only another part listed: verdict = %+v, err = %v", got, err)
	}
	for _, coverage := range [][]string{
		{"own.go", "outside.go"}, {"own.go", "outside.go:1-2"},
		{"own.go", "other.go", "other.go"}, {"own.go", "other.go", "other.go:1-2"},
		{"own.go", "other.go:2-1"}, {"own.go", "other.go:bad"},
	} {
		if got, err := parse("clean", coverage); err == nil {
			t.Errorf("coverage %v was accepted: %+v", coverage, got)
		}
	}
	finding := Finding{Priority: "P1", Origin: "correctness", File: "other.go", Start: 1, End: 1, Explanation: "Defect", Action: "Fix it", Head: "candidate"}
	got, err = parse("findings", []string{"own.go", "other.go"}, finding)
	if err != nil || got.Verdict != "findings" || len(got.Findings) != 1 || !slices.Equal(got.Coverage, []string{"own.go"}) {
		t.Errorf("finding on another part: verdict = %+v, err = %v", got, err)
	}
	finding.Start, finding.End = 9, 9
	got, err = parse("findings", []string{"own.go"}, finding)
	if err != nil || len(got.Findings) != 0 || len(got.RejectedFindings) != 1 {
		t.Errorf("finding outside the changed hunks of another part: verdict = %+v, err = %v", got, err)
	}
}

func TestFilesAggregateAbove768KiBSplitsAndReviewsEveryPath(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	paths := make([]string, 16)
	for i := range paths {
		paths[i] = fmt.Sprintf("pkg%02d/file.txt", i)
		writeFixtureFile(t, repo, paths[i], proseOf(56*1024))
	}
	commitReviewFixture(t, repo, "add files above aggregate Files limit")
	diff := git(t, repo, reviewDiffArgs(target, "HEAD")...)
	files, _, err := candidateFiles(repo, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), paths, diff, nil)
	if err != nil {
		t.Fatal(err)
	}
	aggregate := 0
	for _, file := range files {
		aggregate += len(file.Lines)
	}
	if aggregate <= reviewFilesLimit {
		t.Fatalf("Files aggregate is %d bytes, want more than %d", aggregate, reviewFilesLimit)
	}
	trimmed := trimAddedFileDiffBodies(diff, files)
	if len(trimmed) >= len(diff) {
		t.Fatalf("added-file diff bodies were not trimmed: %d -> %d", len(diff), len(trimmed))
	}
	selectedHunks := map[string][][2]int{}
	for _, entry := range buildChangeMap(diff) {
		selectedHunks[entry.Path] = entry.Hunks
	}
	selectedDiff := selectDiffHunks(diff, selectedHunks)
	selectedTrimmed := trimAddedFileDiffBodies(selectedDiff, files)
	if len(selectedTrimmed) >= len(selectedDiff) {
		t.Fatalf("selected added-file diff bodies were not trimmed: %d -> %d, file=%d markers=%v", len(selectedDiff), len(selectedTrimmed), len(files[0].Lines), strings.Contains(files[0].Lines, "...\\n"))
	}
	expectedHunks := buildChangeMap(diff)
	v := prepareReviewAdmission(t, bin, repo, home, target)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "review", "review-large-files-aggregate", nil)
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	review := runOf(t, waitReview(t, bin, repo, home))["review"].(map[string]any)
	if review["status"] != "clean-review" {
		result, _ := review["result"].(map[string]any)
		uncovered, _ := result["uncovered"].([]any)
		t.Fatalf("P1 status=%v coverage=%v uncovered=%v parts=%v", review["status"], result["coverage"], uncovered, review["parts"])
	}
	result := review["result"].(map[string]any)
	coverage, _ := result["coverage"].([]any)
	uncovered, _ := result["uncovered"].([]any)
	if len(coverage) != len(paths) || len(uncovered) != 0 {
		t.Fatalf("coverage/uncovered = %v/%v, want all %d paths covered", coverage, uncovered, len(paths))
	}
	assertPartHunksCoverReviewed(t, review, expectedHunks, coverage)
	parts, _ := review["parts"].([]any)
	if len(parts) < 2 || len(parts) > maxReviewParts {
		t.Fatalf("parts = %v", parts)
	}
	sizes, err := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
	if err != nil {
		t.Fatal(err)
	}
	maxPromptBytes := 0
	for _, line := range strings.Fields(string(sizes)) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		maxPromptBytes = max(maxPromptBytes, n)
		if promptTokens(make([]byte, n)) > promptTokenLimit(ReviewerConfig{Backend: BackendPi}) {
			t.Fatalf("part prompt exceeds model limit: %d bytes", n)
		}
	}
	t.Logf("P1: %d paths, %d parts, zero uncovered paths, max measured part prompt %d bytes (~%d tokens)", len(paths), len(parts), maxPromptBytes, (maxPromptBytes+2)/3)
}

func TestBudgetedPartsStopAtTwelveAndMarkRemainderUncovered(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	for i := 0; i < 13; i++ {
		writeFixtureFile(t, repo, fmt.Sprintf("pkg%02d/file.txt", i), proseOf(25*1024))
	}
	commitReviewFixture(t, repo, "add thirteen bounded files")
	installFake(t, home, cleanFakeReview)
	declareContextWindow(t, home, "40K")
	v := axi(t, bin, repo, home, `{"version":2,"op":"attach","host":{"name":"fake-host","id":"task-7"}}`)
	v = hostPrepare(t, bin, repo, home, v, target, "-parts-cap")
	v = hostCall(t, bin, repo, home, v, "review", "review-parts-cap", map[string]any{"grant": "round-parts-cap"})
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	result := hostSettle(t, bin, repo, home)["host_result"].(map[string]any)
	parts, _ := result["parts"].([]any)
	if len(parts) != maxReviewParts || result["status"] != "partial-review" || result["verdict"] != "partial" {
		t.Fatalf("parts/status/verdict = %d/%v/%v", len(parts), result["status"], result["verdict"])
	}
	uncovered, _ := result["uncovered"].([]any)
	if len(uncovered) != 1 || uncovered[0].(map[string]any)["reason"] != "part_budget" {
		t.Fatalf("uncovered = %v", uncovered)
	}
}

func assertPartHunksCoverReviewed(t *testing.T, review map[string]any, expected []ChangeMapEntry, coverage []any) {
	t.Helper()
	coveredPaths := map[string]bool{}
	for _, value := range coverage {
		coveredPaths[value.(string)] = true
	}
	partRanges := map[string][][2]int{}
	parts, _ := review["parts"].([]any)
	for _, value := range parts {
		part := value.(map[string]any)
		hunks, _ := part["changed_hunks"].(map[string]any)
		for path, raw := range hunks {
			spans, _ := raw.([]any)
			for _, spanRaw := range spans {
				span := spanRaw.([]any)
				partRanges[path] = append(partRanges[path], [2]int{int(span[0].(float64)), int(span[1].(float64))})
			}
		}
	}
	for _, entry := range expected {
		if !coveredPaths[entry.Path] {
			continue
		}
		ranges := partRanges[entry.Path]
		slices.SortFunc(ranges, func(a, b [2]int) int { return a[0] - b[0] })
		for _, wanted := range entry.Hunks {
			cursor := wanted[0]
			for _, got := range ranges {
				if got[0] <= cursor && got[1] >= cursor {
					cursor = got[1] + 1
				}
			}
			if cursor <= wanted[1] {
				t.Fatalf("reviewed path %s has uncovered hunk lines %d-%d; part ranges=%v", entry.Path, cursor, wanted[1], ranges)
			}
		}
	}
}

func TestLargeDeletionDiffWithEmptyFilesDoesNotRefuse(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	var paths []string
	for i := 0; i < 24; i++ {
		path := fmt.Sprintf("deleted/bulk-%02d.log", i)
		writeFixtureFile(t, repo, path, strings.Repeat("deleted line 0123456789 abcdefghijklmnop\n", 1300))
		paths = append(paths, path)
	}
	for i := 0; i < 20; i++ {
		path := fmt.Sprintf("docs/evidence/empty-%02d.log", i)
		writeFixtureFile(t, repo, path, "")
		paths = append(paths, path)
	}
	const t228Path = "docs/evidence/fixer-eval/03-scope-contract-repeat/cases/fix-needless-comments/events.jsonl"
	t228Content := strings.Repeat("{\"event\":\"review\"}\n", 2600)
	writeFixtureFile(t, repo, t228Path, t228Content)
	paths = append(paths, t228Path)
	target := commitReviewFixture(t, repo, "add files for large deletion")
	for _, path := range paths {
		if err := os.Remove(filepath.Join(repo, path)); err != nil {
			t.Fatal(err)
		}
	}
	writeFixtureFile(t, repo, "small.txt", "small change\n")
	paths = append(paths, "small.txt")
	commitReviewFixture(t, repo, "delete files including empty files")
	diff := git(t, repo, reviewDiffArgs(target, "HEAD")...)
	if len(diff) <= 1024*1024 {
		t.Fatalf("fixture diff is %d bytes, want over 1 MiB", len(diff))
	}
	changeMap := buildChangeMap(diff)
	if len(changeMap) != len(paths) {
		t.Fatalf("ChangeMap has %d paths, want all %d changed paths", len(changeMap), len(paths))
	}
	bounded, _, err := boundedReviewDiff(repo, target, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), paths, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if _, err := omitDiffHunks(repo, target, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), bounded, path, "[uncovered: hunks omitted; see Uncovered]"); err != nil {
			t.Fatalf("could not isolate omitted path %s: %v", path, err)
		}
	}
	v := prepareReviewAdmission(t, bin, repo, home, target)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "review", "large-empty-file-deletion", nil)
	if v["outcome"] != "ok" {
		t.Fatalf("large deletion review refused: code=%v error=%v", v["error_code"], v["error"])
	}
	settled := runOf(t, waitReview(t, bin, repo, home))
	review := settled["review"].(map[string]any)
	if review["status"] != "clean-review" {
		t.Fatalf("P6 deletion fixture should cover every reviewable hunk: %v", review)
	}
	result, _ := review["result"].(map[string]any)
	if result == nil {
		t.Fatalf("large deletion settled without aggregate result: %+v", review)
	}
	accounted := map[string]bool{}
	coverage, _ := result["coverage"].([]any)
	for _, path := range coverage {
		accounted[path.(string)] = true
	}
	uncovered, _ := result["uncovered"].([]any)
	assertPartHunksCoverReviewed(t, review, changeMap, coverage)
	if len(uncovered) != 0 || len(coverage) != len(paths) {
		t.Fatalf("P6 left changed paths uncovered: coverage=%v uncovered=%v", coverage, uncovered)
	}
	for _, item := range uncovered {
		entry := item.(map[string]any)
		if entry["reason"] == "" {
			t.Fatalf("untyped uncovered path: %v", entry)
		}
		accounted[entry["path"].(string)] = true
	}
	for _, path := range paths {
		if !accounted[path] {
			t.Fatalf("changed path %s is neither reviewed nor uncovered: %v", path, result)
		}
	}
	sizes, err := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(sizes)) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		if promptTokens(make([]byte, n)) > promptTokenLimit(ReviewerConfig{Backend: BackendPi}) {
			t.Fatalf("part prompt exceeds model cap: %d bytes", n)
		}
	}
}

func TestAddedFileDiffUsesNumberedFilesWithoutDuplicatingContent(t *testing.T) {
	diff := "diff --git a/new.txt b/new.txt\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,2 @@\n+first line\n+second line\n"
	files := []reviewFile{{Path: "new.txt", Lines: "1: first line\n2: second line\n"}}
	got := trimAddedFileDiffBodies(diff, files)
	if strings.Contains(got, "+first line") || strings.Contains(got, "+second line") {
		t.Fatalf("added file content remains duplicated in Diff: %q", got)
	}
	if !strings.Contains(got, "@@ -0,0 +1,2 @@") {
		t.Fatalf("added-file hunk metadata was lost: %q", got)
	}
}

func TestWholeFileHunkUsesNumberedFilesWithoutDuplicatingCurrentContent(t *testing.T) {
	diff := "diff --git a/file.txt b/file.txt\nindex 1111111..2222222 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1,2 +1,2 @@\n stable line\n-old line\n+new line\n"
	files := []reviewFile{{Path: "file.txt", Lines: "1: stable line\n2: new line\n"}}
	got := trimAddedFileDiffBodies(diff, files)
	if strings.Contains(got, " stable line") || strings.Contains(got, "+new line") {
		t.Fatalf("current file content remains duplicated: %q", got)
	}
	if !strings.Contains(got, "-old line") {
		t.Fatalf("deleted content was lost from Diff: %q", got)
	}
}

func TestSelectDiffHunksSplitsOversizedHunkByLineRange(t *testing.T) {
	diff := "diff --git a/large.txt b/large.txt\nindex 1111111..2222222 100644\n--- a/large.txt\n+++ b/large.txt\n@@ -1,6 +1,6 @@\n old-1\n-old-2\n+new-2\n old-3\n-old-4\n+new-4\n old-5\n-old-6\n+new-6\n"
	selected := map[string][][2]int{"large.txt": {{2, 4}}}
	got := selectDiffHunks(diff, selected)
	if strings.Contains(got, "new-6") || !strings.Contains(got, "new-2") || !strings.Contains(got, "new-4") {
		t.Fatalf("selected diff hunk body = %q", got)
	}
	if !strings.Contains(got, "@@ -2,3 +2,3 @@") {
		t.Fatalf("selected hunk header does not describe the selected line range: %q", got)
	}
}

func TestOversizedSingleHunkSplitsAcrossReviewParts(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	var content strings.Builder
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&content, "line %05d original content remains stable\n", i+1)
	}
	writeFixtureFile(t, repo, "large/single-hunk.txt", content.String())
	commitReviewFixture(t, repo, "add single-hunk fixture")
	updated := strings.ReplaceAll(content.String(), "original", "revised")
	writeFixtureFile(t, repo, "large/single-hunk.txt", updated)
	commitReviewFixture(t, repo, "change one oversized hunk")
	v := prepareReviewAdmission(t, bin, repo, home, target)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "review", "review-split-hunk", nil)
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	review := runOf(t, waitReview(t, bin, repo, home))["review"].(map[string]any)
	if review["status"] != "clean-review" {
		t.Fatalf("review = %v", review)
	}
	parts, ok := review["parts"].([]any)
	if !ok || len(parts) < 2 {
		t.Fatalf("oversized hunk was not split into parts: %v", review["parts"])
	}
	expected := buildChangeMap(git(t, repo, reviewDiffArgs(target, "HEAD")...))
	assertPartHunksCoverReviewed(t, review, expected, review["result"].(map[string]any)["coverage"].([]any))
	var coveredLines [][2]int
	for _, item := range parts {
		part := item.(map[string]any)
		hunks := part["changed_hunks"].(map[string]any)["large/single-hunk.txt"].([]any)
		for _, value := range hunks {
			span := value.([]any)
			coveredLines = append(coveredLines, [2]int{int(span[0].(float64)), int(span[1].(float64))})
		}
	}
	if len(coveredLines) < 2 || coveredLines[0][0] != 1 || coveredLines[len(coveredLines)-1][1] != 6000 {
		t.Fatalf("part hunk ranges = %v", coveredLines)
	}
	sizes, err := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(sizes)) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		if promptTokens(make([]byte, n)) > promptTokenLimit(ReviewerConfig{Backend: BackendPi}) {
			t.Fatalf("part prompt exceeds model limit: %d bytes", n)
		}
	}
}

func TestOversizedHunkBesideSmallPathKeepsBothCovered(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	var content strings.Builder
	for i := 1; i <= 8000; i++ {
		fmt.Fprintf(&content, "line %05d original explanatory text for candidate context\n", i)
	}
	writeFixtureFile(t, repo, "large/multi-range.txt", content.String())
	target := commitReviewFixture(t, repo, "add multi-range fixture")
	updated := strings.Builder{}
	lines := strings.Split(content.String(), "\n")
	for i := 0; i < len(lines)-1; i++ {
		if i >= 1999 && i < 4000 {
			lines[i] = strings.Replace(lines[i], "original", "revised", 1)
		}
		updated.WriteString(lines[i] + "\n")
	}
	writeFixtureFile(t, repo, "large/multi-range.txt", updated.String())
	writeFixtureFile(t, repo, "small.txt", "small change\n")
	commitReviewFixture(t, repo, "change an oversized hunk beside a small path")
	v := prepareReviewAdmission(t, bin, repo, home, target)
	installFake(t, home, cleanFakeReview)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "review", "review-multi-range", nil)
	if v["outcome"] != "ok" {
		t.Fatalf("review refused: %v", v)
	}
	review := runOf(t, waitReview(t, bin, repo, home))["review"].(map[string]any)
	result := review["result"].(map[string]any)
	if result["verdict"] != "clean" {
		t.Fatalf("review result = %v; review=%v", result, review)
	}
	coverage := result["coverage"].([]any)
	expected := buildChangeMap(git(t, repo, reviewDiffArgs(target, "HEAD")...))
	assertPartHunksCoverReviewed(t, review, expected, coverage)
	if !slices.Contains(coverage, "large/multi-range.txt") || !slices.Contains(coverage, "small.txt") {
		t.Fatalf("coverage = %v", coverage)
	}
	parts := review["parts"].([]any)
	if len(parts) < 2 {
		t.Fatalf("oversized hunk was not split: %v", parts)
	}
	var spans [][2]int
	for _, raw := range parts {
		part := raw.(map[string]any)
		for _, rawSpan := range part["changed_hunks"].(map[string]any)["large/multi-range.txt"].([]any) {
			pair := rawSpan.([]any)
			spans = append(spans, [2]int{int(pair[0].(float64)), int(pair[1].(float64))})
		}
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })
	if len(spans) < 2 || spans[0][0] > 2000 || spans[len(spans)-1][1] < 4000 {
		t.Fatalf("part ChangedHunks do not cover the oversized range: %v", spans)
	}
	for i := 1; i < len(spans); i++ {
		if spans[i][0] > spans[i-1][1]+1 {
			t.Fatalf("ChangedHunks have a gap: %v", spans)
		}
	}
	sizes, err := os.ReadFile(filepath.Join(filepath.Dir(home), "prompt-sizes"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Fields(string(sizes)) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		if promptTokens(make([]byte, n)) > promptTokenLimit(ReviewerConfig{Backend: BackendPi}) {
			t.Fatalf("part prompt exceeds model cap: %d bytes", n)
		}
	}
}

func TestSeventeenMiBBlobDoesNotRefuseOtherReviewPaths(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "small.txt", "base\n")
	writeFixtureFile(t, repo, "large/blob.txt", strings.Repeat("x", 17*1024*1024))
	commitReviewFixture(t, repo, "add small file and over-16-MiB blob")
	writeFixtureFile(t, repo, "small.txt", "changed\n")
	commitReviewFixture(t, repo, "edit small file")
	v := prepareReviewAdmission(t, bin, repo, home, target)
	fake := filepath.Join(filepath.Dir(home), "fake-pi")
	script, err := os.ReadFile(fake)
	if err != nil {
		t.Fatal(err)
	}
	instrumented := strings.Replace(string(script), "raw=sys.stdin.read()", "raw=sys.stdin.read()\nwith open(root+'/prompt-sizes','a') as f: f.write(str(len(raw))+'\\n')", 1)
	if instrumented == string(script) {
		t.Fatal("fake reviewer input hook not found")
	}
	if err := os.WriteFile(fake, []byte(instrumented), 0700); err != nil {
		t.Fatal(err)
	}
	v = mutate(t, bin, repo, home, v, "review", "review-over-16-mib-blob", nil)
	if v["outcome"] != "ok" {
		t.Fatalf("17 MiB blob caused a whole-review refusal: %v", v)
	}
	review := runOf(t, waitReview(t, bin, repo, home))["review"].(map[string]any)
	if review["status"] != "partial-review" {
		t.Fatalf("review = %v", review)
	}
	result := review["result"].(map[string]any)
	coverage, _ := result["coverage"].([]any)
	uncovered, _ := result["uncovered"].([]any)
	accounted := map[string]bool{}
	for _, value := range coverage {
		accounted[value.(string)] = true
	}
	for _, value := range uncovered {
		item := value.(map[string]any)
		if item["reason"] == "" {
			t.Fatalf("untyped uncovered path: %v", item)
		}
		accounted[item["path"].(string)] = true
	}
	if !accounted["small.txt"] || !accounted["large/blob.txt"] {
		t.Fatalf("changed paths are not accounted: %v", result)
	}
	if !slices.Contains(coverage, "small.txt") {
		t.Fatalf("small path was not reviewed: %v", result)
	}
	for _, line := range strings.Fields(string(mustRead(t, filepath.Join(filepath.Dir(home), "prompt-sizes")))) {
		n, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		if promptTokens(make([]byte, n)) > promptTokenLimit(ReviewerConfig{Backend: BackendPi}) {
			t.Fatalf("part prompt exceeds model cap: %d bytes", n)
		}
	}
}

func TestBuildChangeMapIncludesHeaderOnlyDeletedFile(t *testing.T) {
	diff := "diff --git a/empty.txt b/empty.txt\nindex e69de29..0000000\n--- a/empty.txt\n+++ /dev/null\n"
	entries := buildChangeMap(diff)
	if len(entries) != 1 || entries[0].Path != "empty.txt" || len(entries[0].Hunks) != 0 || entries[0].Deletions != 0 {
		t.Fatalf("header-only deletion ChangeMap = %+v", entries)
	}
}
