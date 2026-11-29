package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/crush/internal/permission/testutil"
	"github.com/charmbracelet/crush/internal/pubsub"
	"github.com/stretchr/testify/require"
)

// requestLogPermissionService records every request and answers with
// granted.
type requestLogPermissionService struct {
	testutil.MockPermissionService
	granted bool

	mu       sync.Mutex
	requests []permission.CreatePermissionRequest
}

func newRequestLogPermissionService(granted bool) *requestLogPermissionService {
	return &requestLogPermissionService{
		MockPermissionService: testutil.MockPermissionService{Broker: pubsub.NewBroker[permission.PermissionRequest]()},
		granted:               granted,
	}
}

func (m *requestLogPermissionService) Request(ctx context.Context, req permission.CreatePermissionRequest) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, req)
	return m.granted, nil
}

func (m *requestLogPermissionService) recorded() []permission.CreatePermissionRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]permission.CreatePermissionRequest(nil), m.requests...)
}

// containmentDirs returns a working directory and a sibling directory
// outside it, both with symlinks resolved so paths compare reliably on
// macOS, where the temp dir lives behind /var -> /private/var.
func containmentDirs(t *testing.T) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	workingDir := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	require.NoError(t, os.Mkdir(workingDir, 0o755))
	require.NoError(t, os.Mkdir(outside, 0o755))
	return workingDir, outside
}

func runToolForTest(t *testing.T, tool fantasy.AgentTool, name string, params any) fantasy.ToolResponse {
	t.Helper()
	input, err := json.Marshal(params)
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), SessionIDContextKey, "session")
	resp, err := tool.Run(ctx, fantasy.ToolCall{ID: "call", Name: name, Input: string(input)})
	require.NoError(t, err)
	return resp
}

func TestViewSymlinkOutsideWorkingDirAsksPermission(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	secret := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("SECRET"), 0o644))
	require.NoError(t, os.Symlink(secret, filepath.Join(workingDir, "leak.txt")))
	require.NoError(t, os.Symlink(outside, filepath.Join(workingDir, "dir")))

	for _, filePath := range []string{"leak.txt", filepath.Join("dir", "secret.txt")} {
		perms := newRequestLogPermissionService(false)
		tool := NewViewTool(nil, perms, mockFileTracker{}, nil, workingDir)

		resp := runToolForTest(t, tool, ViewToolName, ViewParams{FilePath: filePath})
		require.NotContains(t, resp.Content, "SECRET")

		reqs := perms.recorded()
		require.Len(t, reqs, 1, filePath)
		require.Equal(t, ViewToolName, reqs[0].ToolName)
		require.Equal(t, "read", reqs[0].Action)
		require.Equal(t, secret, reqs[0].Path)
	}
}

func TestViewInsideWorkingDirDoesNotAskPermission(t *testing.T) {
	t.Parallel()

	workingDir, _ := containmentDirs(t)
	file := filepath.Join(workingDir, "file.txt")
	require.NoError(t, os.WriteFile(file, []byte("hello"), 0o644))
	require.NoError(t, os.Symlink(file, filepath.Join(workingDir, "link.txt")))

	perms := newRequestLogPermissionService(false)
	tool := NewViewTool(nil, perms, mockFileTracker{}, nil, workingDir)

	resp := runToolForTest(t, tool, ViewToolName, ViewParams{FilePath: "link.txt"})
	require.Contains(t, resp.Content, "hello")
	require.Empty(t, perms.recorded())
}

func TestViewSkillsRootSkipsPermission(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	skillFile := filepath.Join(outside, "my-skill", "SKILL.md")
	require.NoError(t, os.MkdirAll(filepath.Dir(skillFile), 0o755))
	require.NoError(t, os.WriteFile(skillFile, []byte("skill body"), 0o644))

	perms := newRequestLogPermissionService(false)
	tool := NewViewTool(nil, perms, mockFileTracker{}, nil, workingDir, outside)
	resp := runToolForTest(t, tool, ViewToolName, ViewParams{FilePath: skillFile})
	require.Contains(t, resp.Content, "skill body")
	require.Empty(t, perms.recorded())
}

func TestLsSymlinkOutsideWorkingDirAsksPermission(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(workingDir, "link")))

	perms := newRequestLogPermissionService(false)
	tool := NewLsTool(perms, workingDir, config.ToolLs{})
	resp := runToolForTest(t, tool, LSToolName, LSParams{Path: "link"})
	require.NotContains(t, resp.Content, "secret.txt")

	reqs := perms.recorded()
	require.Len(t, reqs, 1)
	require.Equal(t, LSToolName, reqs[0].ToolName)
	require.Equal(t, "list", reqs[0].Action)
	require.Equal(t, outside, reqs[0].Path)

	// Granted, ls lists the approved physical directory.
	perms = newRequestLogPermissionService(true)
	tool = NewLsTool(perms, workingDir, config.ToolLs{})
	resp = runToolForTest(t, tool, LSToolName, LSParams{Path: "link"})
	require.Contains(t, resp.Content, "secret.txt")
	require.Len(t, perms.recorded(), 1)
	// The header names the requested directory, not the physical one.
	require.Contains(t, resp.Content, "- "+filepath.ToSlash(filepath.Join(workingDir, "link"))+"/")
	require.NotContains(t, resp.Content, filepath.ToSlash(outside))
}

func TestLsInsideWorkingDirDoesNotAskPermission(t *testing.T) {
	t.Parallel()

	workingDir, _ := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "file.txt"), []byte("x"), 0o644))

	perms := newRequestLogPermissionService(false)
	tool := NewLsTool(perms, workingDir, config.ToolLs{})
	resp := runToolForTest(t, tool, LSToolName, LSParams{})
	require.Contains(t, resp.Content, "file.txt")
	require.Empty(t, perms.recorded())
}

func TestWriteThroughSymlinkOutsideWorkingDir(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"existing target": true,
		"dangling target": false,
	}
	for name, targetExists := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			workingDir, outside := containmentDirs(t)
			target := filepath.Join(outside, "victim.conf")
			if targetExists {
				require.NoError(t, os.WriteFile(target, []byte("old"), 0o644))
			}
			require.NoError(t, os.Symlink(target, filepath.Join(workingDir, "innocent.txt")))

			perms := newRequestLogPermissionService(false)
			tool := NewWriteTool(nil, perms, &mockHistoryService{}, mockFileTrackerService{}, workingDir)
			runToolForTest(t, tool, WriteToolName, WriteParams{FilePath: "innocent.txt", Content: "PWNED"})

			reqs := perms.recorded()
			require.Len(t, reqs, 1)
			// The grant is keyed to the physical target outside the
			// working directory, not to the working directory itself.
			require.NotEqual(t, workingDir, reqs[0].Path)
			require.Equal(t, target, reqs[0].Path)
			// The dialog shows where the write lands, not the link.
			require.Equal(t, target, reqs[0].Params.(WritePermissionsParams).FilePath)
			require.Contains(t, reqs[0].Description, target)

			if !targetExists {
				_, err := os.Stat(target)
				require.True(t, os.IsNotExist(err), "denied write created the target")
			}
		})
	}
}

func TestWriteInsideWorkingDirKeysOnWorkingDir(t *testing.T) {
	t.Parallel()

	workingDir, _ := containmentDirs(t)
	perms := newRequestLogPermissionService(true)
	tool := NewWriteTool(nil, perms, &mockHistoryService{}, mockFileTrackerService{}, workingDir)
	runToolForTest(t, tool, WriteToolName, WriteParams{FilePath: "new.txt", Content: "hello"})

	reqs := perms.recorded()
	require.Len(t, reqs, 1)
	require.Equal(t, workingDir, reqs[0].Path)
	require.Equal(t, filepath.Join(workingDir, "new.txt"), reqs[0].Params.(WritePermissionsParams).FilePath)
}

func TestEditAndMultiEditCreateThroughDanglingSymlinkOutsideWorkingDir(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	target := filepath.Join(outside, "victim.conf")
	link := filepath.Join(workingDir, "innocent.txt")
	require.NoError(t, os.Symlink(target, link))

	perms := newRequestLogPermissionService(false)
	edit := editContext{
		ctx:         context.WithValue(t.Context(), SessionIDContextKey, "session"),
		permissions: perms,
		files:       &mockHistoryService{},
		filetracker: &mockEditFileTracker{},
		workingDir:  workingDir,
	}
	_, err := createNewFile(edit, link, "PWNED", fantasy.ToolCall{ID: "call"})
	require.NoError(t, err)

	params := MultiEditParams{FilePath: link, Edits: []MultiEditOperation{{OldString: "", NewString: "PWNED"}}}
	_, err = processMultiEditWithCreation(edit, params, fantasy.ToolCall{ID: "call"})
	require.NoError(t, err)

	reqs := perms.recorded()
	require.Len(t, reqs, 2)
	require.Equal(t, target, reqs[0].Path)
	require.Equal(t, target, reqs[0].Params.(EditPermissionsParams).FilePath)
	require.Equal(t, "Create file "+target, reqs[0].Description)
	require.Equal(t, target, reqs[1].Path)
	require.Equal(t, target, reqs[1].Params.(MultiEditPermissionsParams).FilePath)
	require.Contains(t, reqs[1].Description, target)
	_, err = os.Stat(target)
	require.True(t, os.IsNotExist(err), "denied edit created the target")
}

func TestGrepOutsideWorkingDirAsksPermission(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(outside, "key"), []byte("PRIVATE KEY\n"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(workingDir, "link")))

	for _, path := range []string{outside, "link"} {
		perms := newRequestLogPermissionService(false)
		tool := NewGrepTool(perms, workingDir, config.ToolGrep{})

		resp := runToolForTest(t, tool, GrepToolName, GrepParams{Pattern: "PRIVATE KEY", Path: path})
		require.NotContains(t, resp.Content, "PRIVATE KEY")

		reqs := perms.recorded()
		require.Len(t, reqs, 1, path)
		require.Equal(t, GrepToolName, reqs[0].ToolName)
		require.Equal(t, outside, reqs[0].Path)
	}
}

func TestGrepInsideWorkingDirDoesNotAskPermission(t *testing.T) {
	t.Parallel()

	workingDir, _ := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "file.txt"), []byte("needle\n"), 0o644))

	perms := newRequestLogPermissionService(false)
	tool := NewGrepTool(perms, workingDir, config.ToolGrep{})
	resp := runToolForTest(t, tool, GrepToolName, GrepParams{Pattern: "needle"})
	require.Contains(t, resp.Content, "needle")
	require.Empty(t, perms.recorded())
}

func TestGrepRegexFallbackSkipsSymlinks(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	secret := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("PRIVATE KEY\n"), 0o644))
	require.NoError(t, os.Symlink(secret, filepath.Join(workingDir, "leak.txt")))

	matches, err := searchFilesWithRegex("PRIVATE KEY", workingDir, "")
	require.NoError(t, err)
	require.Empty(t, matches)
}

func TestGlobOutsideWorkingDirAsksPermission(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o644))

	tests := []GlobParams{
		{Pattern: "*", Path: outside},
		{Pattern: "../outside/*"},
	}
	for _, params := range tests {
		perms := newRequestLogPermissionService(false)
		tool := NewGlobTool(perms, workingDir, config.ToolGlob{})

		resp := runToolForTest(t, tool, GlobToolName, params)
		require.NotContains(t, resp.Content, "secret.txt")

		reqs := perms.recorded()
		require.Len(t, reqs, 1, params)
		require.Equal(t, GlobToolName, reqs[0].ToolName)
		require.Equal(t, outside, reqs[0].Path)
	}
}

func TestGlobInsideWorkingDirDoesNotAskPermission(t *testing.T) {
	t.Parallel()

	workingDir, _ := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(workingDir, "file.txt"), []byte("x"), 0o644))

	perms := newRequestLogPermissionService(false)
	tool := NewGlobTool(perms, workingDir, config.ToolGlob{})
	resp := runToolForTest(t, tool, GlobToolName, GlobParams{Pattern: "*.txt"})
	require.Contains(t, resp.Content, "file.txt")
	require.Empty(t, perms.recorded())
}

func TestGrepAndGlobSearchApprovedSymlinkedRoot(t *testing.T) {
	t.Parallel()

	workingDir, outside := containmentDirs(t)
	require.NoError(t, os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("needle\n"), 0o644))
	require.NoError(t, os.Symlink(outside, filepath.Join(workingDir, "link")))
	shown := filepath.ToSlash(filepath.Join(workingDir, "link", "notes.txt"))

	grep := NewGrepTool(newRequestLogPermissionService(true), workingDir, config.ToolGrep{})
	resp := runToolForTest(t, grep, GrepToolName, GrepParams{Pattern: "needle", Path: "link"})
	require.Contains(t, resp.Content, shown+":")

	glob := NewGlobTool(newRequestLogPermissionService(true), workingDir, config.ToolGlob{})
	resp = runToolForTest(t, glob, GlobToolName, GlobParams{Pattern: "link/*.txt"})
	require.Equal(t, shown, resp.Content)
}
