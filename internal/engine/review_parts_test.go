package engine

import "testing"

func TestBuildChangeMapSummarizesAllChangedPaths(t *testing.T) {
	diff := "diff --git a/z.go b/z.go\n--- a/z.go\n+++ b/z.go\n@@ -1 +1,2 @@\n-old\n+new\n+second\ndiff --git a/a.go b/a.go\n--- a/a.go\n+++ /dev/null\n@@ -3 +2,0 @@\n-removed\n"
	got := buildChangeMap(diff)
	if len(got) != 2 || got[0].Path != "a.go" || got[0].Deletions != 1 || got[1].Path != "z.go" || got[1].Additions != 2 || got[1].Deletions != 1 || len(got[1].Hunks) != 1 {
		t.Fatalf("change map = %+v", got)
	}
}

func TestPackReviewPartsFirstFitDeterministically(t *testing.T) {
	paths := []reviewPartPath{
		{Path: "b/file.go", Bytes: 6},
		{Path: "a/one.go", Bytes: 6},
		{Path: "a/two.go", Bytes: 4},
	}
	got, uncovered := packReviewParts(paths, 10, 12)
	if len(uncovered) != 0 {
		t.Fatalf("uncovered = %v", uncovered)
	}
	if len(got) != 2 || len(got[0]) != 2 || got[0][0].Path != "a/one.go" || got[0][1].Path != "a/two.go" || len(got[1]) != 1 || got[1][0].Path != "b/file.go" {
		t.Fatalf("parts = %#v", got)
	}
}

func TestPackReviewPartsMarksPathsBeyondCap(t *testing.T) {
	paths := make([]reviewPartPath, 13)
	for i := range paths {
		paths[i] = reviewPartPath{Path: string(rune('a' + i)), Bytes: 6}
	}
	got, uncovered := packReviewParts(paths, 6, 12)
	if len(got) != 12 || len(uncovered) != 1 || uncovered[0].Path != "m" || uncovered[0].Reason != "part_budget" {
		t.Fatalf("parts=%d uncovered=%v", len(got), uncovered)
	}
}
