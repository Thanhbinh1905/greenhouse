package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Thanhbinh1905/greenhouse/internal/forge"
	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

func TestSafeRemoteRejectsCredentialAndAliasInputs(t *testing.T) {
	t.Parallel()
	for _, remote := range []string{"origin", "https://user:secret@example.invalid/acme/garden.git", "https://example.invalid/garden.git?token=secret"} {
		if safeRemote(remote) {
			t.Errorf("accepted unsafe remote %q", remote)
		}
	}
	for _, remote := range []string{"git@github.com:acme/garden.git", "/srv/git/garden.git"} {
		if !safeRemote(remote) {
			t.Errorf("rejected safe remote %q", remote)
		}
	}
}

func TestCancellingCIWhileForgeCheckIsPendingSettlesAfterDeliveryReturns(t *testing.T) {
	pending := make(chan struct{})
	candidate := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/repos/acme/garden/pulls/8" {
			_, _ = fmt.Fprintf(w, `{"number":8,"head":{"sha":%q}}`, candidate)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			select {
			case <-pending:
			default:
				close(pending)
			}
			_, _ = fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"name":"required","status":"in_progress","head_sha":%q}]}`, candidate)
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	defer server.Close()
	t.Setenv("GREENHOUSE_GITHUB_API", server.URL)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "candidate"), []byte("candidate\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "candidate")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	identity, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	candidate = identity.Head
	p := &Pipeline{Ref: identity.Branch, Worktree: repo, Plan: CommandPlan{Remote: "fixture", GitHubOwner: "acme", GitHubRepo: "garden", RequiredChecks: []string{"required"}}}
	p.Stages = []StageResult{{Name: "pr", Number: 8, Head: candidate}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan StageResult, 1)
	go func() {
		stage, _, _ := runDeliveryStage(ctx, p, "ci", candidate, nil)
		result <- stage
	}()
	select {
	case <-pending:
	case <-time.After(5 * time.Second):
		t.Fatal("forge did not report pending CI")
	}
	cancel()
	stage := <-result
	if stage.Status != "failed" || !strings.HasPrefix(stage.Reason, "check inspection failed:") {
		t.Fatalf("cancelled pending CI returned stage %+v", stage)
	}
	r := &Run{Status: "cancelling", Token: "current", Pipeline: &Pipeline{Status: "running", Active: &Step{ID: "ci-step", Stage: "ci", Kind: "delivery"}, Stages: []StageResult{{Name: "ci", Status: "running"}}}}
	if err := completeStep(r, stepOutcome{Step: "ci-step", reviewOutcome: reviewOutcome{Status: stage.Status, Log: stage.Reason}, Stage: stage}); err != nil {
		t.Fatal(err)
	}
	if r.Status != "cancelled" || r.Pipeline.Status != "cancelled" {
		t.Fatalf("cancelled pending CI left run at %q", r.Status)
	}
}

func TestDeliveryPipelinePushesCreatesPRAndWaitsForExactChecks(t *testing.T) {
	root := t.TempDir()
	repo, bare := filepath.Join(root, "repo"), filepath.Join(root, "remote.git")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-b", "greenhouse/test")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("candidate\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", "README.md")
	git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
	if err := exec.Command("git", "init", "--bare", bare).Run(); err != nil {
		t.Fatal(err)
	}
	id, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	gitDigest, err := executableDigest(gitPath)
	if err != nil {
		t.Fatal(err)
	}
	p := Pipeline{Plan: CommandPlan{Name: "Test", Email: "test@example.invalid", Remote: bare, GitHubOwner: "acme", GitHubRepo: "garden", PullBase: "main", RequiredChecks: []string{"ci"}}, CommandDigests: map[string]string{gitPath: gitDigest}, Worktree: repo, Ref: "refs/heads/greenhouse/test"}
	p.Stages = newPipeline(p.Plan, p.CommandDigests, "per-user").Stages
	var prCreated int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/acme/garden/pulls" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`[]`)) // Best-effort HTTP test response.
		case r.URL.Path == "/repos/acme/garden/pulls/8" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "head": map[string]string{"sha": id.Head}}) // Best-effort HTTP test response.
		case r.URL.Path == "/repos/acme/garden/pulls" && r.Method == http.MethodPost:
			prCreated++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if body["head"] != "greenhouse/test" || body["base"] != "main" {
				t.Errorf("unexpected PR request: %v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 8, "html_url": "https://example.invalid/acme/garden/pull/8", "head": map[string]string{"sha": id.Head}}) // Best-effort test response.
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success","head_sha":"` + id.Head + `"}]}`)) // Best-effort HTTP test response.
		default:
			t.Errorf("unexpected forge request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := os.Getenv("GREENHOUSE_GITHUB_API")
	if err := os.Setenv("GREENHOUSE_GITHUB_API", server.URL); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Setenv("GREENHOUSE_GITHUB_API", old); err != nil {
			t.Errorf("restore test environment: %v", err)
		}
	}()

	push, head, _ := runDeliveryStage(context.Background(), &p, "push", id.Head, nil)
	if push.Status != "passed" || head != id.Head || strings.Contains(strings.Join(commandNames(push.Commands), " "), "push") == false {
		t.Fatalf("push did not pass: %+v", push)
	}
	push, _, _ = runDeliveryStage(context.Background(), &p, "push", id.Head, nil)
	if push.Status != "passed" || !strings.Contains(push.Reason, "reconciled") {
		t.Fatalf("repeat push was not reconciled: %+v", push)
	}
	pr, _, url := runDeliveryStage(context.Background(), &p, "pr", id.Head, nil)
	if pr.Status != "passed" || url != "https://example.invalid/acme/garden/pull/8" || prCreated != 1 {
		t.Fatalf("PR stage failed: %+v creates=%d", pr, prCreated)
	}
	p.stage("pr").Number, p.stage("pr").Head = 8, id.Head
	ci, _, _ := runDeliveryStage(context.Background(), &p, "ci", id.Head, nil)
	if ci.Status != "passed" {
		t.Fatalf("CI stage failed: %+v", ci)
	}
}

func TestCIWaitsForCheckProgressAndBoundsIdleAndTotal(t *testing.T) {
	for _, tc := range []struct {
		name       string
		responses  []string
		wantStatus string
		wantReason string
		rerun      bool
	}{
		{
			name: "running optional check outlives idle limit",
			responses: []string{
				`{"total_count":1,"check_runs":[{"name":"race","status":"waiting","head_sha":"HEAD"}]}`,
				`{"total_count":2,"check_runs":[{"name":"race","status":"completed","conclusion":"success","head_sha":"HEAD"},{"name":"test","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`,
			},
			wantStatus: "passed",
		},
		{
			name:       "idle names missing required check",
			responses:  []string{`{"total_count":1,"check_runs":[{"name":"optional","status":"completed","conclusion":"failure","head_sha":"HEAD"}]}`, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`},
			wantStatus: "needs-decision",
			wantReason: "no check is running and required check test has not appeared for 1 minute",
			rerun:      true,
		},
		{
			name: "state change resets idle limit",
			responses: []string{
				`{"total_count":1,"check_runs":[{"name":"optional","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`,
				`{"total_count":1,"check_runs":[{"name":"optional","status":"completed","conclusion":"failure","head_sha":"HEAD"}]}`,
				`{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`,
			},
			wantStatus: "passed",
		},
		{
			name:       "failed optional check does not fail stage",
			responses:  []string{`{"total_count":2,"check_runs":[{"name":"optional","status":"completed","conclusion":"failure","head_sha":"HEAD"},{"name":"test","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`},
			wantStatus: "passed",
		},
		{
			name:       "total names running check",
			responses:  []string{`{"total_count":1,"check_runs":[{"name":"race","status":"in_progress","head_sha":"HEAD"}]}`, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`},
			wantStatus: "needs-decision",
			wantReason: "CI still running after 1 minute: race",
			rerun:      true,
		},
		{
			name: "incomplete pages do not count as idle",
			responses: []string{
				`{"total_count":2,"check_runs":[{"name":"race","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`,
				`{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","head_sha":"HEAD"}]}`,
			},
			wantStatus: "passed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "repo")
			if err := os.Mkdir(repo, 0700); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "init", "-b", "greenhouse/test")
			if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("candidate\\n"), 0600); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "add", "README.md")
			git(t, repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "candidate")
			id, err := repository.Resolve(repo)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			var rerunning atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/repos/acme/garden/pulls/8" {
					_, _ = w.Write([]byte(`{"number":8,"head":{"sha":"` + id.Head + `"}}`))
					return
				}
				if strings.HasSuffix(r.URL.Path, "/check-runs") {
					i := int(calls.Add(1)) - 1
					if tc.rerun {
						if rerunning.Load() {
							i = 1
						} else {
							i = 0
						}
					}
					if tc.name == "running optional check outlives idle limit" && i == 0 || tc.name == "state change resets idle limit" && i == 1 {
						time.Sleep(150 * time.Millisecond)
					}
					if i >= len(tc.responses) {
						i = len(tc.responses) - 1
					}
					_, _ = w.Write([]byte(strings.ReplaceAll(tc.responses[i], `HEAD`, id.Head)))
					return
				}
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
			}))
			defer server.Close()
			t.Setenv("GREENHOUSE_GITHUB_API", server.URL)
			p := Pipeline{Plan: CommandPlan{Remote: "fixture", GitHubOwner: "acme", GitHubRepo: "garden", RequiredChecks: []string{"test"}}, Worktree: repo, Ref: id.Branch}
			p.Stages = []StageResult{{Name: "pr", Number: 8, Head: id.Head}}
			idle, total := 100*time.Millisecond, 3*time.Second
			if tc.name == "total names running check" {
				idle, total = 100*time.Millisecond, time.Second
			}
			var observed [][]forge.CheckState
			ctx := withCILimits(context.Background(), idle, total, time.Millisecond)
			ctx = context.WithValue(ctx, checkProgressKey{}, func(checks []forge.CheckState) {
				observed = append(observed, checks)
			})
			ci, _, _ := runDeliveryStage(ctx, &p, "ci", id.Head, nil)
			if ci.Status != tc.wantStatus || tc.wantReason != "" && ci.Reason != tc.wantReason {
				t.Fatalf("CI stage = %q %q, want %q %q (calls=%d)", ci.Status, ci.Reason, tc.wantStatus, tc.wantReason, calls.Load())
			}
			if tc.name == "running optional check outlives idle limit" && (calls.Load() < 2 || len(ci.Checks) != 1 || ci.Checks[0].Name != "test" || len(observed) < 2 || observed[0][0].Name != "test" || observed[0][0].Status != "missing") {
				t.Fatalf("running check did not stay under observation until test appeared or leaked into required checks: calls=%d checks=%v progress=%v", calls.Load(), ci.Checks, observed)
			}
			if tc.name == "state change resets idle limit" && calls.Load() < 3 {
				t.Fatalf("state change did not reset idle timer: calls=%d", calls.Load())
			}
			if tc.name == "incomplete pages do not count as idle" && calls.Load() < 2 {
				t.Fatalf("incomplete page response incorrectly ended CI polling: calls=%d", calls.Load())
			}
			if tc.rerun {
				if !ciRetryReason(ci.Reason) {
					t.Fatalf("CI stop reason is not retryable: %q", ci.Reason)
				}
				rerunning.Store(true)
				ctx = withCILimits(context.Background(), idle, total, time.Millisecond)
				ci, _, _ = runDeliveryStage(ctx, &p, "ci", id.Head, nil)
				if ci.Status != "passed" || calls.Load() < 2 {
					t.Fatalf("rerun did not poll green check: stage=%+v calls=%d", ci, calls.Load())
				}
			}
		})
	}
}

func commandNames(results []CheckResult) []string {
	var names []string
	for _, result := range results {
		if len(result.Args) > 0 {
			names = append(names, strings.Join(result.Args, " "))
		}
	}
	return names
}
