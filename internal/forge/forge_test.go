package forge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGitHubForgeResolvesTokenForEachRequest(t *testing.T) {
	var authorization []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = append(authorization, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nprintf gh-token"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(gh))
	client := GitHubForge{BaseURL: server.URL, Client: server.Client(), requireAuth: true}
	for _, tc := range []struct{ gh, github, want string }{
		{"gh-env-token", "github-env-token", "Bearer gh-env-token"},
		{"", "github-env-token", "Bearer github-env-token"},
		{"", "", "Bearer gh-token"},
	} {
		t.Setenv("GH_TOKEN", tc.gh)
		t.Setenv("GITHUB_TOKEN", tc.github)
		if err := client.request(context.Background(), http.MethodGet, "/", nil, nil); err != nil {
			t.Fatal(err)
		}
		if got := authorization[len(authorization)-1]; got != tc.want {
			t.Errorf("Authorization = %q, want %q", got, tc.want)
		}
	}
}

func TestResolveTokenPreservesCancelledAndTimedOutContextErrors(t *testing.T) {
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nexec /bin/sleep 30"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(gh))
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		{"cancelled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, func() {}
		}, context.Canceled},
		{"timed out", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			return ctx, cancel
		}, context.DeadlineExceeded},
		{"gh command timed out", func() (context.Context, context.CancelFunc) {
			return context.Background(), func() {}
		}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.ctx()
			defer cancel()
			_, err := resolveToken(ctx)
			if err != tc.want || IsAuthError(err) {
				t.Fatalf("token lookup error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestGitHubForgeMissingTokenAndUnauthorizedResponseAreAuthErrors(t *testing.T) {
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nexit 1"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(gh))
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	client := GitHubForge{BaseURL: "https://api.github.com", requireAuth: true}
	err := client.request(context.Background(), http.MethodGet, "/", nil, nil)
	if !IsAuthError(err) || err.Error() != "forge auth: no GitHub token; set GH_TOKEN or run gh auth login" {
		t.Fatalf("missing token error = %v", err)
	}

	t.Setenv("GH_TOKEN", "test-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	client.BaseURL, client.Client = server.URL, server.Client()
	err = client.request(context.Background(), http.MethodGet, "/", nil, nil)
	if !IsAuthError(err) || err.Error() != "forge auth: GitHub rejected the token (HTTP 401); set GH_TOKEN or run gh auth login" {
		t.Fatalf("401 error = %v", err)
	}
}

func TestGitHubForgeReusesExistingPullRequest(t *testing.T) {
	creates, updates := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/garden/pulls/7" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"number":7,"head":{"sha":"head-a"}}`))
			return
		}
		if r.URL.Path == "/repos/acme/garden/commits/head-a/check-runs" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"trusted-ci","status":"completed","conclusion":"success","head_sha":"head-a"},{"name":"optional-lint","status":"completed","conclusion":"success","head_sha":"head-a"}]}`))
			return
		}
		if r.URL.Path == "/repos/acme/garden/pulls/7" && r.Method == http.MethodPatch {
			updates++
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
				return
			}
			if body["title"] != "title" || body["base"] != "main" {
				t.Errorf("unexpected PR update: %v", body)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"number":7,"html_url":"https://example.invalid/acme/garden/pull/7","head":{"sha":"head-a"}}`))
			return
		}
		if r.URL.Path != "/repos/acme/garden/pulls" {
			t.Fatalf("unexpected forge path %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"number":7,"html_url":"https://example.invalid/acme/garden/pull/7","head":{"sha":"head-a"}}]`))
		case http.MethodPost:
			creates++
			t.Fatal("existing PR should not be recreated")
		default:
			t.Fatalf("unexpected method %s", r.Method)
		}
	}))
	defer server.Close()

	forge := GitHubForge{BaseURL: server.URL, Client: server.Client()}
	pr, err := forge.EnsurePullRequest(context.Background(), "acme", "garden", "topic", "main", "head-a", "title", "body")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 7 || pr.URL != "https://example.invalid/acme/garden/pull/7" || creates != 0 || updates != 1 {
		t.Fatalf("PR was not reconciled: %+v creates=%d", pr, creates)
	}
	passed, reason, err := forge.Checks(context.Background(), "acme", "garden", "head-a", 7, []string{"trusted-ci"})
	if err != nil || !passed || reason != "all required checks passed for exact head" {
		t.Fatalf("exact-head checks not accepted: passed=%t reason=%q err=%v", passed, reason, err)
	}
}

func TestGitHubForgeUpdatesTextWhenCandidateHeadMoves(t *testing.T) {
	var patched map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/garden/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 7, "html_url": "https://example.invalid/acme/garden/pull/7", "title": "feat: old", "body": "Validated head: `head-a`", "base": map[string]string{"ref": "main"}, "head": map[string]string{"sha": "head-a"}}})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/garden/pulls/7":
			if err := json.NewDecoder(r.Body).Decode(&patched); err != nil {
				t.Errorf("decode request: %v", err)
				return
			}
			_, _ = w.Write([]byte(`{"number":7,"html_url":"https://example.invalid/acme/garden/pull/7","head":{"sha":"head-b"}}`))
		default:
			t.Errorf("unexpected forge request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	pr, err := (GitHubForge{BaseURL: server.URL, Client: server.Client()}).EnsurePullRequest(context.Background(), "acme", "garden", "topic", "main", "head-b", "feat: new", "Validated head: `head-b`")
	if err != nil || pr.Head != "head-b" || patched["title"] != "feat: new" || patched["body"] != "Validated head: `head-b`" {
		t.Fatalf("moved candidate PR text was not updated: pr=%+v patched=%v err=%v", pr, patched, err)
	}
}

func TestGitHubForgeReconcilesAlreadyExactPullRequestWithoutMutation(t *testing.T) {
	var mutations int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/garden/pulls" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 12, "html_url": "https://example.invalid/acme/garden/pull/12", "title": "title", "body": "body", "base": map[string]string{"ref": "main"}, "head": map[string]string{"sha": "head-a"}}})
			return
		}
		if r.Method == http.MethodPatch || r.Method == http.MethodPost {
			mutations++
		}
		http.Error(w, "unexpected request", http.StatusNotFound)
	}))
	defer server.Close()
	pr, err := (GitHubForge{BaseURL: server.URL, Client: server.Client()}).EnsurePullRequest(context.Background(), "acme", "garden", "topic", "main", "head-a", "title", "body")
	if err != nil || pr.Number != 12 || pr.Head != "head-a" || mutations != 0 {
		t.Fatalf("exact PR was mutated or not reconciled: pr=%+v mutations=%d err=%v", pr, mutations, err)
	}
}

func TestGitHubForgeMissingAndStaleChecksDoNotPass(t *testing.T) {
	for _, tc := range []struct{ name, payload, want string }{
		{"missing", `{"check_runs":[]}`, "missing required check: trusted-ci"},
		{"stale", `{"check_runs":[{"name":"trusted-ci","status":"completed","conclusion":"success","head_sha":"old-head"}]}`, "stale check: trusted-ci"},
		{"unknown", `{"check_runs":[{"name":"trusted-ci","status":"completed","head_sha":"head-a"}]}`, "checks pending: trusted-ci"},
		{"ancillary-only", `{"check_runs":[{"name":"optional-ci","status":"completed","conclusion":"success","head_sha":"head-a"}]}`, "missing required check: trusted-ci"},
		{"pr-head-moved", `{"check_runs":[{"name":"trusted-ci","status":"completed","conclusion":"success","head_sha":"head-a"}]}`, "pull request head moved from authorized candidate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/repos/acme/garden/pulls/4" {
					sha := "head-a"
					if tc.name == "pr-head-moved" {
						sha = "head-b"
					}
					_, _ = w.Write([]byte(`{"number":4,"head":{"sha":"` + sha + `"}}`))
					return
				}
				_, _ = w.Write([]byte(tc.payload))
			}))
			defer server.Close()
			passed, reason, err := (GitHubForge{BaseURL: server.URL, Client: server.Client()}).Checks(context.Background(), "acme", "garden", "head-a", 4, []string{"trusted-ci"})
			if err != nil || passed || reason != tc.want {
				t.Fatalf("unexpected result: %t %q %v", passed, reason, err)
			}
		})
	}
}
