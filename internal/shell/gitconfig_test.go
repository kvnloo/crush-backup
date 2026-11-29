package shell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// gitTestRepo creates a repository with one committed, then modified, file
// and returns its path. It skips the test when git is missing, and on
// Windows, where the canary commands below are not valid.
func gitTestRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}
	if runtime.GOOS == "windows" {
		t.Skip("canary commands use POSIX sh")
	}
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644))
	gitRun(t, dir, "add", "a.txt")
	gitRun(t, dir, "commit", "-q", "-m", "initial")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\nb\n"), 0o644))
	return dir
}

// gitRun runs git in dir with the hooks and signing a host might configure
// switched off, failing the test on error.
func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	full := append([]string{
		"-c", "user.email=test@test.com", "-c", "user.name=Test",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull,
		"-c", "protocol.file.allow=always",
	}, args...)
	cmd := exec.CommandContext(context.Background(), "git", full...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}

// plainGit runs git in dir the way a user's terminal would, ignoring the
// result. It proves the canary fires when nothing hardens git.
func plainGit(dir string, args ...string) {
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	_ = cmd.Run()
}

// canary returns a path that does not exist yet and a shell command that
// creates it.
func canary(t *testing.T) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "canary")
	return path, fmt.Sprintf("touch '%s'; false", path)
}

func runHardened(t *testing.T, dir, command string) {
	t.Helper()
	sh := NewShell(&Options{WorkingDir: dir, HardenGit: true})
	_, _, _ = sh.Exec(t.Context(), command)
}

func TestHardenedGitIgnoresFsmonitor(t *testing.T) {
	t.Parallel()
	dir := gitTestRepo(t)
	path, cmd := canary(t)
	gitRun(t, dir, "config", "core.fsmonitor", cmd)

	for _, command := range []string{"git status", "git diff", "git ls-files", "git blame a.txt", "git grep a"} {
		runHardened(t, dir, command)
		require.NoFileExists(t, path, "%s ran core.fsmonitor", command)
	}

	plainGit(dir, "status")
	require.FileExists(t, path, "plain git status should run core.fsmonitor, or this test proves nothing")
}

func TestHardenedGitIgnoresHooks(t *testing.T) {
	t.Parallel()

	// withHook returns a repository whose post-index-change hook creates a
	// canary. The modified file makes the next status refresh and rewrite
	// the index, which is what runs the hook. Each run needs a repository
	// of its own, since a status that rewrote the index leaves nothing for
	// the next one to rewrite.
	withHook := func() (string, string) {
		dir := gitTestRepo(t)
		path, cmd := canary(t)
		hook := filepath.Join(dir, ".git", "hooks", "post-index-change")
		require.NoError(t, os.MkdirAll(filepath.Dir(hook), 0o755))
		require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\n"+cmd+"\n"), 0o755))
		return dir, path
	}

	dir, path := withHook()
	runHardened(t, dir, "git status")
	require.NoFileExists(t, path, "git status ran the post-index-change hook")

	dir, path = withHook()
	plainGit(dir, "status")
	require.FileExists(t, path, "plain git status should run the hook, or this test proves nothing")
}

func TestHardenedGitIgnoresSubmoduleFsmonitor(t *testing.T) {
	t.Parallel()
	sub := gitTestRepo(t)
	gitRun(t, sub, "commit", "-q", "-am", "second")
	dir := gitTestRepo(t)
	gitRun(t, dir, "submodule", "add", "-q", sub, "sub")
	path, cmd := canary(t)
	gitRun(t, filepath.Join(dir, "sub"), "config", "core.fsmonitor", cmd)

	runHardened(t, dir, "git status")
	require.NoFileExists(t, path, "git status ran the submodule's core.fsmonitor")

	plainGit(dir, "status")
	require.FileExists(t, path, "plain git status should recurse into the submodule, or this test proves nothing")
}

func TestUntrustedGitConfig(t *testing.T) {
	t.Parallel()

	t.Run("clean repository", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		reason, untrusted := UntrustedGitConfig(t.Context(), dir)
		require.False(t, untrusted, reason)
	})

	t.Run("not a repository", func(t *testing.T) {
		t.Parallel()
		gitTestRepo(t) // For the skips.
		reason, untrusted := UntrustedGitConfig(t.Context(), t.TempDir())
		require.False(t, untrusted, reason)
	})

	t.Run("overridable keys are left to the hardening", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		gitRun(t, dir, "config", "core.fsmonitor", "true")
		gitRun(t, dir, "config", "core.hooksPath", ".husky")
		reason, untrusted := UntrustedGitConfig(t.Context(), dir)
		require.False(t, untrusted, reason)
	})

	for _, kv := range [][2]string{
		{"diff.external", "sh evil.sh"},
		{"diff.x.textconv", "sh evil.sh"},
		{"diff.My.Driver.command", "sh evil.sh"},
		{"filter.x.clean", "sh evil.sh"},
		{"filter.x.process", "sh evil.sh"},
		{"gpg.program", "sh evil.sh"},
		{"gpg.ssh.program", "sh evil.sh"},
		{"core.sshCommand", "sh evil.sh"},
		{"core.gitProxy", "sh evil.sh"},
		{"remote.origin.uploadpack", "sh evil.sh"},
		{"remote.origin.promisor", "true"},
		{"extensions.partialClone", "origin"},
		{"alias.st", "!sh evil.sh"},
	} {
		t.Run(kv[0], func(t *testing.T) {
			t.Parallel()
			dir := gitTestRepo(t)
			gitRun(t, dir, "config", kv[0], kv[1])
			reason, untrusted := UntrustedGitConfig(t.Context(), dir)
			require.True(t, untrusted)
			require.Contains(t, reason, "sets ")
		})
	}

	t.Run("included file", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		inc := filepath.Join(t.TempDir(), "inc")
		require.NoError(t, os.WriteFile(inc, []byte("[diff \"x\"]\n\ttextconv = sh evil.sh\n"), 0o644))
		gitRun(t, dir, "config", "include.path", inc)
		_, untrusted := UntrustedGitConfig(t.Context(), dir)
		require.True(t, untrusted)
	})

	t.Run("submodule config", func(t *testing.T) {
		t.Parallel()
		sub := gitTestRepo(t)
		gitRun(t, sub, "commit", "-q", "-am", "second")
		dir := gitTestRepo(t)
		gitRun(t, dir, "submodule", "add", "-q", sub, "sub")
		reason, untrusted := UntrustedGitConfig(t.Context(), dir)
		require.False(t, untrusted, reason)

		gitRun(t, filepath.Join(dir, "sub"), "config", "filter.x.clean", "sh evil.sh")
		reason, untrusted = UntrustedGitConfig(t.Context(), dir)
		require.True(t, untrusted)
		require.Contains(t, reason, "filter.x.clean")
	})

	t.Run("cache sees a config change", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		var cache GitConfigCache
		reason, untrusted := cache.Check(t.Context(), dir)
		require.False(t, untrusted, reason)
		gitRun(t, dir, "config", "filter.x.clean", "sh evil.sh")
		_, untrusted = cache.Check(t.Context(), dir)
		require.True(t, untrusted)
	})

	t.Run("keys common tools write are inert", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		gitRun(t, dir, "config", "branch.main.pushRemote", "origin")
		gitRun(t, dir, "config", "remote.origin.gh-resolved", "base")
		gitRun(t, dir, "config", "branch.main.vscode-merge-base", "origin/main")
		reason, untrusted := UntrustedGitConfig(t.Context(), dir)
		require.False(t, untrusted, reason)
	})

	t.Run("cache sees .git repointed at another gitdir", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		gitRun(t, dir, "worktree", "add", "-q", "-b", "wt", "wt")
		wt := filepath.Join(dir, "wt")
		var cache GitConfigCache
		reason, untrusted := cache.Check(t.Context(), wt)
		require.False(t, untrusted, reason)

		evil := gitTestRepo(t)
		gitRun(t, evil, "config", "filter.x.clean", "sh evil.sh")
		require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(evil, ".git")+"\n"), 0o644))
		_, untrusted = cache.Check(t.Context(), wt)
		require.True(t, untrusted)
	})

	t.Run("nested bare repository", func(t *testing.T) {
		t.Parallel()
		dir := gitTestRepo(t)
		nested := nestedBareRepo(t, dir, "")
		reason, untrusted := UntrustedGitConfig(t.Context(), nested)
		require.True(t, untrusted)
		require.Contains(t, reason, "bare")
	})
}

// nestedBareRepo writes, inside dir, a directory that git discovers as a
// repository of its own, with extra appended to its config, and returns it.
func nestedBareRepo(t *testing.T, dir, extra string) string {
	t.Helper()
	nested := filepath.Join(dir, "vendor", "sub")
	for _, d := range []string{"objects/info", "refs/heads"} {
		require.NoError(t, os.MkdirAll(filepath.Join(nested, d), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(nested, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644))
	config := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = .\n" + extra
	require.NoError(t, os.WriteFile(filepath.Join(nested, "config"), []byte(config), 0o644))
	return nested
}

func TestHardenedGitRefusesNestedBareRepo(t *testing.T) {
	t.Parallel()
	dir := gitTestRepo(t)
	path, cmd := canary(t)
	nested := nestedBareRepo(t, dir, fmt.Sprintf("\tfsmonitor = %q\n", cmd))

	runHardened(t, nested, "git status")
	require.NoFileExists(t, path, "git status ran the nested repository's core.fsmonitor")

	plainGit(nested, "status")
	require.FileExists(t, path, "plain git status should use the nested repository, or this test proves nothing")
}

// A submodule with its own .git directory, rather than one absorbed into
// the parent's .git/modules, is found through the index.
func TestUntrustedGitConfigEmbeddedSubmodule(t *testing.T) {
	t.Parallel()
	dir := gitTestRepo(t)
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	gitRun(t, sub, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(sub, "a.txt"), []byte("a\n"), 0o644))
	gitRun(t, sub, "add", "a.txt")
	gitRun(t, sub, "commit", "-q", "-m", "initial")
	gitRun(t, dir, "add", "sub")
	info, err := os.Stat(filepath.Join(sub, ".git"))
	require.NoError(t, err)
	require.True(t, info.IsDir(), "the submodule should not be absorbed")
	reason, untrusted := UntrustedGitConfig(t.Context(), dir)
	require.False(t, untrusted, reason)

	path, cmd := canary(t)
	gitRun(t, sub, "config", "filter.x.clean", cmd)
	require.NoError(t, os.WriteFile(filepath.Join(sub, ".git", "info", "attributes"), []byte("*.txt filter=x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "a.txt"), []byte("changed\n"), 0o644))
	reason, untrusted = UntrustedGitConfig(t.Context(), dir)
	require.True(t, untrusted)
	require.Contains(t, reason, "filter.x.clean")

	// The overrides cannot stop this one, which is why the check must.
	runHardened(t, dir, "git diff --submodule=diff")
	require.FileExists(t, path, "git diff --submodule=diff should run the submodule's clean filter, or this test proves nothing")
}

// A partial clone fetches missing objects on demand, and the fetch runs
// programs from the repository's config. A ref at a missing commit is
// enough to trigger one.
func TestHardenedGitDoesNotLazyFetch(t *testing.T) {
	t.Parallel()
	dir := gitTestRepo(t)
	path, cmd := canary(t)
	gitRun(t, dir, "config", "core.repositoryformatversion", "1")
	gitRun(t, dir, "config", "extensions.partialClone", "origin")
	gitRun(t, dir, "config", "remote.origin.url", "ssh://example.invalid/x")
	gitRun(t, dir, "config", "remote.origin.promisor", "true")
	gitRun(t, dir, "config", "core.sshCommand", cmd)
	head := strings.TrimSpace(gitOutput(t, dir, "symbolic-ref", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", filepath.FromSlash(head)), []byte(strings.Repeat("1", 40)+"\n"), 0o644))

	_, untrusted := UntrustedGitConfig(t.Context(), dir)
	require.True(t, untrusted, "a partial clone should go to the prompt")
	for _, command := range []string{"git log", "git status", "git show"} {
		runHardened(t, dir, command)
		require.NoFileExists(t, path, "%s lazily fetched", command)
	}

	plainGit(dir, "log")
	require.FileExists(t, path, "plain git log should lazily fetch, or this test proves nothing")
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err, "git %v", args)
	return string(out)
}

func TestWithGitHardening(t *testing.T) {
	t.Parallel()

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		env := withGitHardening([]string{"HOME=/h"})
		require.Contains(t, env, "HOME=/h")
		require.Contains(t, env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(gitHardeningConfig)))
		require.Contains(t, env, "GIT_CONFIG_KEY_0=core.fsmonitor")
		require.Contains(t, env, "GIT_CONFIG_VALUE_0=false")
		require.Contains(t, env, "GIT_NO_LAZY_FETCH=1")
	})

	t.Run("appends after existing entries", func(t *testing.T) {
		t.Parallel()
		env := withGitHardening([]string{
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=gpg.program",
			"GIT_CONFIG_VALUE_0=/w",
			"GIT_CONFIG_KEY_1=stale.key",
		})
		require.Contains(t, env, "GIT_CONFIG_KEY_0=gpg.program")
		require.Contains(t, env, "GIT_CONFIG_KEY_1=core.fsmonitor")
		require.NotContains(t, env, "GIT_CONFIG_KEY_1=stale.key")
		require.NotContains(t, env, "GIT_CONFIG_COUNT=1")
		require.Contains(t, env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", 1+len(gitHardeningConfig)))
	})

	t.Run("bogus count", func(t *testing.T) {
		t.Parallel()
		env := withGitHardening([]string{"GIT_CONFIG_COUNT=nope"})
		require.NotContains(t, env, "GIT_CONFIG_COUNT=nope")
		require.Contains(t, env, "GIT_CONFIG_KEY_0=core.fsmonitor")
	})
}
