package engine

import (
	"fmt"
	"strings"
	"testing"
)

func TestOmitDiffHunksToleratesPreviouslyOmittedSectionInLargeDiff(t *testing.T) {
	_, repo, _ := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	paths := []string{"target.txt"}
	for i := 0; i < 24; i++ {
		name := fmt.Sprintf("bulk-%02d.txt", i)
		writeFixtureFile(t, repo, name, strings.Repeat(fmt.Sprintf("bulk line %02d with stable fixture content\n", i), 1200))
		paths = append(paths, name)
	}
	writeFixtureFile(t, repo, "target.txt", "target changed line\n")
	commitReviewFixture(t, repo, "large synthetic diff")
	diff := git(t, repo, reviewDiffArgs(target, "HEAD")...)
	if len(diff) <= 1024*1024 {
		t.Fatalf("synthetic diff is %d bytes, want more than 1 MiB", len(diff))
	}
	targetSection := git(t, repo, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--no-color", "--no-relative", "--src-prefix=a/", "--dst-prefix=b/", "--binary", target, "HEAD", "--", "target.txt")
	header, _, found := strings.Cut(targetSection, "\n@@ ")
	if !found {
		t.Fatalf("target diff has no hunk: %s", targetSection)
	}
	shortened := strings.Replace(diff, targetSection, header+"\n[earlier hunk omission]\n", 1)
	if shortened == diff {
		t.Fatal("failed to simulate a shortened diff section")
	}
	got, err := omitDiffHunks(repo, target, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), shortened, "target.txt", "[uncovered: hunks omitted; see Uncovered]")
	if err != nil {
		t.Fatalf("omitDiffHunks rejected a previously shortened section: %v", err)
	}
	if !strings.Contains(got, header+"\n[uncovered: hunks omitted; see Uncovered]\n") || strings.Contains(got, "+target changed line") {
		t.Fatalf("target section was not safely replaced: %q", got[len(got)-min(len(got), 128)])
	}
	targetHeader := "diff --git a/target.txt b/target.txt\n"
	targetStart := strings.Index(diff, targetHeader)
	if targetStart < 0 {
		t.Fatal("target diff section missing")
	}
	alreadyOmitted := strings.Replace(diff, targetSection, targetHeader+"[uncovered: hunks omitted; see Uncovered]\n", 1)
	got, err = omitDiffHunks(repo, target, strings.TrimSpace(git(t, repo, "rev-parse", "HEAD")), alreadyOmitted, "target.txt", "[uncovered: hunks omitted; see Uncovered]")
	if err != nil || got != alreadyOmitted {
		t.Fatalf("already omitted section changed: err=%v diff=%q", err, got[len(got)-min(len(got), 128):])
	}
	for _, path := range paths[1:] {
		if !strings.Contains(got, "diff --git a/"+path+" b/"+path) {
			t.Fatalf("unrelated diff section %s was lost", path)
		}
	}
}
