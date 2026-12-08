package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

func initHazardRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "init", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	if output, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	return repo
}

func TestGitHazardsRefusesRepositoryLocalExecutionConfiguration(t *testing.T) {
	for _, setting := range []struct {
		key   string
		value string
	}{
		{"core.hooksPath", "hooks"},
		{"core.fsmonitor", "true"},
		{"commit.gpgsign", "true"},
		{"core.attributesfile", "attributes"},
	} {
		t.Run(setting.key, func(t *testing.T) {
			repo := initHazardRepo(t)
			if output, err := exec.Command("git", "-C", repo, "config", "--local", setting.key, setting.value).CombinedOutput(); err != nil {
				t.Fatalf("git config: %v: %s", err, output)
			}
			if err := gitHazards(repo); err == nil {
				t.Fatalf("gitHazards accepted repository-local %s", setting.key)
			}
		})
	}
}

func TestGitHazardsRefusesCandidateAttributesUsingGlobalFilter(t *testing.T) {
	repo := initHazardRepo(t)
	globalConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalConfig, []byte("[filter \"lfs\"]\n\tprocess = git-lfs filter-process\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for name, content := range map[string]string{".gitattributes": "*.bin filter=lfs\n", "sample.bin": "data\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".gitattributes", "sample.bin"} {
		if output, err := exec.Command("git", "-C", repo, "add", name).CombinedOutput(); err != nil {
			t.Fatalf("git add: %v: %s", err, output)
		}
	}
	if output, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "add filter attribute").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	if err := gitHazards(repo); err == nil {
		t.Fatal("gitHazards accepted a candidate tree that uses the global filter")
	}
}

func TestCandidateSafeRefusesFilterAddedToStagedRepairTree(t *testing.T) {
	repo := initHazardRepo(t)
	for name, content := range map[string]string{".gitattributes": "*.bin filter=lfs\n", "sample.bin": "data\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".gitattributes", "sample.bin"} {
		if output, err := exec.Command("git", "-C", repo, "add", name).CombinedOutput(); err != nil {
			t.Fatalf("git add: %v: %s", err, output)
		}
	}
	id, err := repository.Resolve(repo)
	if err != nil {
		t.Fatal(err)
	}
	x := &Repair{Worktree: repo, Ref: id.Branch}
	if err := candidateSafe(x, id.Head); err == nil {
		t.Fatal("candidateSafe accepted a staged repair tree that adds a filter attribute")
	}
}

func TestGitHazardsRefusesReferencedRepositoryLocalFilter(t *testing.T) {
	repo := initHazardRepo(t)
	for name, content := range map[string]string{".gitattributes": "*.bin filter=lfs\n", "sample.bin": "data\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".gitattributes", "sample.bin"} {
		if output, err := exec.Command("git", "-C", repo, "add", name).CombinedOutput(); err != nil {
			t.Fatalf("git add: %v: %s", err, output)
		}
	}
	if output, err := exec.Command("git", "-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "add filter attribute").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, output)
	}
	if output, err := exec.Command("git", "-C", repo, "config", "--local", "filter.lfs.process", "git-lfs filter-process").CombinedOutput(); err != nil {
		t.Fatalf("git config: %v: %s", err, output)
	}
	if err := gitHazards(repo); err == nil {
		t.Fatal("gitHazards accepted a candidate tree that uses the repository-local filter")
	}
}

func TestControllerGitDoesNotRunConfiguredFilter(t *testing.T) {
	repo := initHazardRepo(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "filter-ran")
	clean := filepath.Join(dir, "clean-filter")
	if err := os.WriteFile(clean, []byte("#!/bin/sh\nprintf ran > \""+marker+"\"\ncat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(dir, "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	hookMarker := filepath.Join(dir, "hook-ran")
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\nprintf ran > \""+hookMarker+"\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	fsmonitor := filepath.Join(dir, "fsmonitor")
	fsmonitorMarker := filepath.Join(dir, "fsmonitor-ran")
	if err := os.WriteFile(fsmonitor, []byte("#!/bin/sh\nprintf ran > \""+fsmonitorMarker+"\"\nprintf token\n"), 0700); err != nil {
		t.Fatal(err)
	}
	globalConfig := filepath.Join(dir, ".gitconfig")
	config := "[filter \"test\"]\n\tclean = " + clean + "\n\trequired = true\n[core]\n\thooksPath = " + hooks + "\n\tfsmonitor = " + fsmonitor + "\n"
	if err := os.WriteFile(globalConfig, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for name, content := range map[string]string{".gitattributes": "*.txt filter=test\n", "sample.txt": "data\n"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range map[string]string{"filter.test.clean": clean, "filter.test.required": "true"} {
		if output, err := exec.Command("git", "-C", repo, "config", "--local", key, value).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v: %s", err, output)
		}
	}
	if _, err := controllerGit(repo, "add", "--", ".gitattributes", "sample.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerGit(repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "repair"); err != nil {
		t.Fatal(err)
	}
	if _, err := controllerGit(repo, "status", "--porcelain=v1"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{marker, hookMarker, fsmonitorMarker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("configured Git command ran during repair worktree operation (%s): %v", path, err)
		}
	}
}
