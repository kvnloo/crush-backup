package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Git obeys the repository's own config, and that config can name programs
// to run. Commands Crush runs without the user's approval (the bash tool's
// read-only fast path, and the git status in the system prompt) are guarded
// two ways: [withGitHardening] switches off what can be switched off, and
// [UntrustedGitConfig] sends anything else to the permission prompt.
//
// Version floor: GIT_CONFIG_COUNT needs git 2.31, safe.bareRepository 2.37,
// and GIT_NO_LAZY_FETCH 2.45. Older gits ignore them silently. The check
// refuses gits older than 2.31 (it relies on --path-format=absolute), and
// its allow list rejects partial clones and nested repositories found by
// discovery, so on 2.31 to 2.44 those cases still reach the prompt.

// gitHardeningConfig is config forced through the environment, which
// outranks every config file and reaches the git processes git starts for
// submodules.
var gitHardeningConfig = [][2]string{
	// Runs on every index refresh: status, diff, ls-files, blame, grep.
	{"core.fsmonitor", "false"},
	// post-index-change runs when an index refresh rewrites the index.
	{"core.hooksPath", os.DevNull},
	// A committed directory holding HEAD, objects/, refs/ and config is
	// otherwise a repository with config of the committer's choosing.
	{"safe.bareRepository", "explicit"},
}

// gitHardeningVars are forced alongside [gitHardeningConfig]. A partial
// clone fetches missing objects on demand, and that fetch runs
// core.sshCommand, remote helpers and the like.
//
// diff.external is not here: an empty GIT_EXTERNAL_DIFF or diff.external
// makes git try to run "" and die, breaking every `git diff` (measured on
// git 2.56). It is left to the allow list instead.
var gitHardeningVars = []string{"GIT_NO_LAZY_FETCH=1"}

// withGitHardening returns env with [gitHardeningConfig] appended to any
// GIT_CONFIG_COUNT entries already present and [gitHardeningVars] forced.
// It must run after [withNonInteractiveEnv], which resets GIT_CONFIG_COUNT
// for the pinentry wrapper.
func withGitHardening(env []string) []string {
	count := 0
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "GIT_CONFIG_COUNT="); ok {
			// A bogus count makes git refuse to start, so restarting at
			// zero loses nothing that worked.
			count, _ = strconv.Atoi(v)
			count = max(count, 0)
		}
	}
	drop := map[string]bool{"GIT_CONFIG_COUNT": true}
	for _, kv := range gitHardeningVars {
		key, _, _ := strings.Cut(kv, "=")
		drop[key] = true
	}
	for i := range gitHardeningConfig {
		drop[fmt.Sprintf("GIT_CONFIG_KEY_%d", count+i)] = true
		drop[fmt.Sprintf("GIT_CONFIG_VALUE_%d", count+i)] = true
	}
	result := make([]string, 0, len(env)+2*len(gitHardeningConfig)+len(gitHardeningVars)+1)
	for _, kv := range env {
		if key, _, _ := strings.Cut(kv, "="); !drop[key] {
			result = append(result, kv)
		}
	}
	for i, kv := range gitHardeningConfig {
		result = append(result,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", count+i, kv[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", count+i, kv[1]),
		)
	}
	result = append(result, gitHardeningVars...)
	return append(result, fmt.Sprintf("GIT_CONFIG_COUNT=%d", count+len(gitHardeningConfig)))
}

// inertGitKeys are the repository config keys known not to make a
// read-only git command run a program, by section. A nil list admits every
// key in the section. Keys in "core" are matched without a subsection;
// keys elsewhere, other than user.*, must have one.
//
// core.fsmonitor and core.hooksPath are overridden by the hardening.
// core.worktree runs nothing but can widen what git status lists. The
// remote, branch, pull, push, init and commit keys are only read by
// commands that write or reach the network, all of which prompt.
var inertGitKeys = map[string][]string{
	"core": {
		"repositoryformatversion", "filemode", "bare", "logallrefupdates",
		"ignorecase", "precomposeunicode", "worktree", "symlinks",
		"autocrlf", "hookspath", "fsmonitor", "sparsecheckout",
		"sparsecheckoutcone", "untrackedcache", "splitindex",
	},
	"extensions": {"objectformat", "refstorage", "worktreeconfig", "relativeworktrees"},
	"remote":     {"url", "fetch", "pushurl", "tagopt", "gh-resolved"},
	"branch":     {"remote", "merge", "rebase", "pushremote", "description", "vscode-merge-base"},
	"index":      {"sparse", "version"},
	"submodule":  {"url", "active"},
	"user":       nil,
	"pull":       nil,
	"push":       nil,
	"init":       nil,
	"commit":     {"gpgsign"},
	"gpg":        {"format"},
	"lfs":        {"repositoryformatversion"},
}

// inertGitKey reports whether a key, as `git config --list` prints it with
// section and name lowercased, is in [inertGitKeys].
func inertGitKey(key string) bool {
	section, rest, ok := strings.Cut(key, ".")
	names, known := inertGitKeys[section]
	if !ok || !known {
		return false
	}
	name := rest
	i := strings.LastIndex(rest, ".")
	if i >= 0 {
		name = rest[i+1:]
	}
	switch hasSub := i >= 0; section {
	case "core", "extensions", "commit", "gpg", "lfs":
		if hasSub {
			return false
		}
	case "remote", "branch", "submodule":
		if !hasSub {
			return false
		}
	}
	return names == nil || slices.Contains(names, name)
}

// UntrustedGitConfig reports whether git run in dir would read repository
// config outside [inertGitKeys], for the repository or any populated
// submodule. When it would, or when the check cannot finish, reason says
// why and the command belongs at the permission prompt. System, global and
// command-line config belongs to the user and is not judged.
func UntrustedGitConfig(ctx context.Context, dir string) (reason string, untrusted bool) {
	reason, untrusted, _ = checkGitConfig(ctx, dir)
	return reason, untrusted
}

// checkGitConfig is [UntrustedGitConfig], also returning the files whose
// change could change the verdict.
func checkGitConfig(ctx context.Context, dir string) (string, bool, []string) {
	base := withNonInteractiveEnv(os.Environ())
	c := gitChecker{base: base, env: withGitHardening(base), seen: map[string]bool{}}
	reason, untrusted := c.check(ctx, dir)
	if c.failed {
		return reason, untrusted, nil // Not cached, so the check is retried.
	}
	return reason, untrusted, c.stamps
}

type gitChecker struct {
	base, env []string
	seen      map[string]bool
	stamps    []string
	failed    bool // The check could not finish, so its verdict is not cached.
}

// fail records an unfinished check, which counts as untrusted.
func (c *gitChecker) fail(reason string) (string, bool) {
	c.failed = true
	return reason, true
}

func (c *gitChecker) check(ctx context.Context, dir string) (string, bool) {
	out, err := probeGit(ctx, dir, c.env, "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--git-dir", "--git-common-dir", "--git-path", "index")
	if err != nil {
		if !isExitError(err) {
			return c.fail(fmt.Sprintf("could not check the git config: %v", err))
		}
		// No work tree under hardened discovery. If plain discovery still
		// finds a repository, it is bare, or one only discovery finds.
		if _, err := probeGit(ctx, dir, c.base, "rev-parse", "--git-dir"); err == nil || !isExitError(err) {
			return "the directory is in a bare repository or one found by discovery", true
		}
		return "", false
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || slices.ContainsFunc(lines, func(l string) bool { return !filepath.IsAbs(l) }) {
		return c.fail("could not locate the git directory")
	}
	top, gitDir, commonDir, index := lines[0], lines[1], lines[2], lines[3]
	if c.seen[top] {
		return "", false
	}
	c.seen[top] = true
	c.stamps = append(c.stamps, filepath.Join(top, ".git"), filepath.Join(gitDir, "config"),
		filepath.Join(gitDir, "config.worktree"), filepath.Join(commonDir, "config"), index)

	out, err = probeGit(ctx, top, c.env, "config", "--list", "--show-scope", "-z")
	if err != nil {
		return c.fail(fmt.Sprintf("could not read the git config: %v", err))
	}
	// Each entry is "scope NUL key LF value NUL".
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		scope := fields[i]
		key, _, _ := strings.Cut(fields[i+1], "\n")
		if scope != "system" && scope != "global" && scope != "command" && !inertGitKey(key) {
			return fmt.Sprintf("%s: %s git config sets %s", top, scope, key), true
		}
	}

	// Git runs inside populated submodules on behalf of commands such as
	// `git status`, under each submodule's own config.
	out, err = probeGit(ctx, top, c.env, "ls-files", "-z", "--stage")
	if err != nil {
		return c.fail(fmt.Sprintf("could not list submodules: %v", err))
	}
	for entry := range strings.SplitSeq(out, "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(meta, "160000 ") {
			continue
		}
		sub := filepath.Join(top, filepath.FromSlash(path))
		c.stamps = append(c.stamps, filepath.Join(sub, ".git"))
		if _, err := os.Lstat(filepath.Join(sub, ".git")); err != nil {
			continue
		}
		if reason, untrusted := c.check(ctx, sub); untrusted {
			return reason, true
		}
	}
	return "", false
}

// GitConfigCache remembers [UntrustedGitConfig] verdicts per directory
// until one of the files they were read from changes, so a caller that
// checks on every turn does not spawn git on every turn. The zero value is
// ready to use.
type GitConfigCache struct {
	mu      sync.Mutex
	entries map[string]gitConfigVerdict
}

type gitConfigVerdict struct {
	reason    string
	untrusted bool
	stamps    map[string]string
}

// Check is [UntrustedGitConfig], cached.
func (c *GitConfigCache) Check(ctx context.Context, dir string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.entries[dir]; ok && v.stamps != nil && stampsCurrent(v.stamps) {
		return v.reason, v.untrusted
	}
	reason, untrusted, files := checkGitConfig(ctx, dir)
	if untrusted {
		slog.Debug("Repository git config is not known to be inert", "reason", reason, "dir", dir)
	}
	v := gitConfigVerdict{reason: reason, untrusted: untrusted}
	// A directory outside any repository has nothing to stamp, so it is
	// checked again next time in case a repository appears.
	if len(files) > 0 {
		v.stamps = make(map[string]string, len(files))
		for _, f := range files {
			v.stamps[f] = stamp(f)
		}
	}
	if c.entries == nil {
		c.entries = map[string]gitConfigVerdict{}
	}
	c.entries[dir] = v
	return reason, untrusted
}

func stampsCurrent(stamps map[string]string) bool {
	for f, s := range stamps {
		if stamp(f) != s {
			return false
		}
	}
	return true
}

// stamp identifies a file's current version, including its absence.
func stamp(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

// gitProbeTimeout bounds each git process the check starts.
const gitProbeTimeout = 5 * time.Second

// probeGit runs git with args in dir and returns its standard output.
func probeGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	return stdout.String(), nil
}

// isExitError reports whether git ran and exited non-zero, as opposed to
// not starting or being cut off.
func isExitError(err error) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr)
}
