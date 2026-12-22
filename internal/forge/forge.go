package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

type PullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"html_url"`
	Head   string `json:"head"`
}
type OpenPullRequest struct {
	Number int
	URL    string
	Head   string
	Base   string
}

type Forge interface {
	EnsurePullRequest(context.Context, string, string, string, string, string, string, string) (PullRequest, error)
	FindPullRequests(context.Context, string, string, string) ([]OpenPullRequest, error)
	Checks(context.Context, string, string, string, int, []string) (bool, string, error)
}

type GitHubForge struct {
	BaseURL     string
	Token       string
	Client      *http.Client
	requireAuth bool
}

type AuthError struct {
	message string
}

func (e AuthError) Error() string {
	return "forge auth: " + e.message
}

func IsAuthError(err error) bool {
	var authErr AuthError
	return errors.As(err, &authErr)
}

func resolveToken(ctx context.Context) (string, error) {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			return token, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	token, err := exec.CommandContext(ctx, "gh", "auth", "token").Output()
	if err == nil {
		if token := strings.TrimSpace(string(token)); token != "" {
			return token, nil
		}
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "", AuthError{message: "no GitHub token; set GH_TOKEN or run gh auth login"}
}

func (g GitHubForge) client() *http.Client {
	if g.Client != nil {
		return g.Client
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (g GitHubForge) request(ctx context.Context, method, path string, body any, out any) error {
	base := strings.TrimRight(g.BaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	token := g.Token
	if g.requireAuth && token == "" {
		token, err = resolveToken(ctx)
		if err != nil {
			return err
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := g.client().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // The response body is read-only and already consumed.
	if resp.StatusCode == http.StatusUnauthorized {
		return AuthError{message: "GitHub rejected the token (HTTP 401); set GH_TOKEN or run gh auth login"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("forge returned HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
	}
	return nil
}

func (g GitHubForge) EnsurePullRequest(ctx context.Context, owner, repo, branch, base, head, title, body string) (PullRequest, error) {
	var found []struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls?state=open&per_page=100&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.request(ctx, http.MethodGet, path, nil, &found); err != nil {
		return PullRequest{}, err
	}
	if len(found) > 1 {
		return PullRequest{}, errors.New("multiple open pull requests match the configured branch")
	}
	if len(found) == 1 {
		item := found[0]
		if item.Number == 0 || item.URL == "" {
			return PullRequest{}, errors.New("existing pull request is missing identity")
		}
		if item.Head.SHA == head && item.Title == title && item.Body == body && item.Base.Ref == base {
			return PullRequest{Number: item.Number, URL: item.URL, Head: item.Head.SHA}, nil
		}
		var updated struct {
			Number int    `json:"number"`
			URL    string `json:"html_url"`
			Head   struct {
				SHA string `json:"sha"`
			} `json:"head"`
		}
		if err := g.request(ctx, http.MethodPatch, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo)+"/pulls/"+fmt.Sprint(item.Number), map[string]string{"title": title, "body": body, "base": base}, &updated); err != nil {
			return PullRequest{}, err
		}
		if updated.Head.SHA != head {
			return PullRequest{}, errors.New("pull request does not point to the requested head")
		}
		return PullRequest{Number: updated.Number, URL: updated.URL, Head: updated.Head.SHA}, nil
	}
	var created struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := g.request(ctx, http.MethodPost, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo)+"/pulls", map[string]string{"title": title, "body": body, "head": branch, "base": base}, &created); err != nil {
		return PullRequest{}, err
	}
	if created.Number == 0 || created.URL == "" {
		return PullRequest{}, errors.New("forge created a PR without identity")
	}
	if created.Head.SHA != head {
		return PullRequest{}, errors.New("created pull request does not point to the requested head")
	}
	return PullRequest{Number: created.Number, URL: created.URL, Head: created.Head.SHA}, nil
}

func (g GitHubForge) FindPullRequests(ctx context.Context, owner, repo, branch string) ([]OpenPullRequest, error) {
	var found []struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
		Base   struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Head struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/pulls?state=open&per_page=100&head=" + url.QueryEscape(owner+":"+branch)
	if err := g.request(ctx, http.MethodGet, path, nil, &found); err != nil {
		return nil, err
	}
	result := make([]OpenPullRequest, 0, len(found))
	for _, item := range found {
		if item.Number > 0 && item.URL != "" && item.Head.SHA != "" {
			result = append(result, OpenPullRequest{Number: item.Number, URL: item.URL, Head: item.Head.SHA, Base: item.Base.Ref})
		}
	}
	return result, nil
}

func (g GitHubForge) Checks(ctx context.Context, owner, repo, head string, pullNumber int, required []string) (bool, string, error) {
	var result struct {
		TotalCount int `json:"total_count"`
		CheckRuns  []struct {
			Name       string  `json:"name"`
			Status     string  `json:"status"`
			Conclusion *string `json:"conclusion"`
			HeadSHA    string  `json:"head_sha"`
		} `json:"check_runs"`
	}
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/commits/" + url.PathEscape(head) + "/check-runs?per_page=100"
	if err := g.request(ctx, http.MethodGet, path, nil, &result); err != nil {
		return false, "", err
	}
	progress := CheckProgress{Known: result.TotalCount <= len(result.CheckRuns)}
	progressStates := make([]CheckState, 0, len(result.CheckRuns))
	for _, check := range result.CheckRuns {
		if check.HeadSHA != head {
			continue
		}
		state := CheckState{Name: check.Name, Status: check.Status, Conclusion: check.Conclusion, Head: check.HeadSHA}
		progressStates = append(progressStates, state)
		if check.Status != "completed" {
			progress.Running = append(progress.Running, check.Name)
		}
	}
	sort.Slice(progressStates, func(i, j int) bool {
		if progressStates[i].Name != progressStates[j].Name {
			return progressStates[i].Name < progressStates[j].Name
		}
		return progressStates[i].Status < progressStates[j].Status
	})
	sort.Strings(progress.Running)
	progress.Checks = progressStates
	stateBytes, _ := json.Marshal(progressStates)
	progress.State = string(stateBytes)
	if observe, ok := ctx.Value(checkProgressObserverKey{}).(func(CheckProgress)); ok {
		observe(progress)
	}
	if observe, ok := ctx.Value(checkObserverKey{}).(func([]CheckState)); ok {
		states := make([]CheckState, 0, len(required))
		for _, name := range required {
			state := CheckState{Name: name, Status: "missing", Head: head}
			matches := 0
			for _, check := range result.CheckRuns {
				if check.Name == name {
					matches++
					state.Status, state.Conclusion, state.Head = check.Status, check.Conclusion, check.HeadSHA
				}
			}
			if matches > 1 {
				state.Status = "duplicate"
			} else if matches == 1 && state.Head != head {
				state.Status = "stale"
			}
			states = append(states, state)
		}
		observe(states)
	}
	if pullNumber <= 0 || len(required) == 0 {
		return false, "trusted PR identity and required check names are missing", nil
	}
	var pr struct {
		Number int `json:"number"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := g.request(ctx, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(repo)+"/pulls/"+fmt.Sprint(pullNumber), nil, &pr); err != nil {
		return false, "", err
	}
	if pr.Number != pullNumber || pr.Head.SHA != head {
		return false, "pull request head moved from authorized candidate", nil
	}
	if len(result.CheckRuns) == 0 {
		return false, "missing required check: " + required[0], nil
	}
	if result.TotalCount > len(result.CheckRuns) {
		return false, "checks incomplete: additional pages remain", nil
	}
	byName := make(map[string][]struct {
		Status     string
		Conclusion *string
		HeadSHA    string
	}, len(result.CheckRuns))
	for _, check := range result.CheckRuns {
		byName[check.Name] = append(byName[check.Name], struct {
			Status     string
			Conclusion *string
			HeadSHA    string
		}{check.Status, check.Conclusion, check.HeadSHA})
	}
	for _, name := range required {
		checks := byName[name]
		if len(checks) == 0 {
			return false, "missing required check: " + name, nil
		}
		if len(checks) != 1 {
			return false, "duplicate required check: " + name, nil
		}
		check := checks[0]
		if check.HeadSHA != head {
			return false, "stale check: " + name, nil
		}
		if check.Status != "completed" || check.Conclusion == nil {
			return false, "checks pending: " + name, nil
		}
		if *check.Conclusion != "success" {
			return false, "check failed: " + name + " (" + *check.Conclusion + ")", nil
		}
	}
	return true, "all required checks passed for exact head", nil
}

func Configured() (GitHubForge, error) {
	base := os.Getenv("GREENHOUSE_GITHUB_API")
	if base != "" {
		parsed, err := url.Parse(base)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return GitHubForge{}, errors.New("invalid GREENHOUSE_GITHUB_API")
		}
	}
	return GitHubForge{BaseURL: base, requireAuth: base == ""}, nil
}
