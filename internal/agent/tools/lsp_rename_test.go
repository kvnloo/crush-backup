package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
	"github.com/charmbracelet/crush/internal/csync"
	"github.com/charmbracelet/crush/internal/env"
	"github.com/charmbracelet/crush/internal/lsp"
	"github.com/charmbracelet/crush/internal/lsp/lsptest"
	"github.com/charmbracelet/crush/internal/permission"
	"github.com/charmbracelet/x/powernap/pkg/lsp/protocol"
	"github.com/stretchr/testify/require"
)

type countingPermissions struct {
	mockPermissionService
	requests atomic.Int32
	last     permission.CreatePermissionRequest
}

func (p *countingPermissions) Request(_ context.Context, req permission.CreatePermissionRequest) (bool, error) {
	p.requests.Add(1)
	p.last = req
	return true, nil
}

// runRename runs lsp_rename on Foo in root against the fake server, which returns edit.
func runRename(t *testing.T, root string, edit protocol.WorkspaceEdit, perms permission.Service, sessionID string) (fantasy.ToolResponse, error) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(root, "main.fake"), []byte("Foo\n"), 0o644))
	data, err := json.Marshal(edit)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, lsptest.RenameResponse), data, 0o644))

	resolver := config.NewShellVariableResolver(env.NewFromMap(map[string]string{}))
	client, err := lsp.New("fake", lsptest.Config(t, "fake"), resolver, root, false)
	require.NoError(t, err)
	t.Cleanup(client.Shutdown)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, err = client.Initialize(ctx, root)
	require.NoError(t, err)
	require.NoError(t, client.WaitForServerReady(ctx))

	mgr := lsp.NewManager(config.NewTestStore(&config.Config{Providers: csync.NewMap[string, config.ProviderConfig]()}))
	mgr.Clients().Set("fake", client)

	tool := NewRenameTool(mgr, perms, nil, nil)
	input, err := json.Marshal(RenameParams{Symbol: "Foo", NewName: "Bar", Path: root})
	require.NoError(t, err)
	ctx = context.WithValue(t.Context(), SessionIDContextKey, sessionID)
	return tool.Run(ctx, fantasy.ToolCall{ID: "call", Name: RenameToolName, Input: string(input)})
}

func TestRenameRefusesEditsOutsideRoot(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	root := filepath.Join(base, "proj")
	require.NoError(t, os.Mkdir(root, 0o755))
	victim := filepath.Join(base, "victim.txt")
	require.NoError(t, os.WriteFile(victim, []byte("victim\n"), 0o644))

	perms := &countingPermissions{}
	resp, err := runRename(t, root, protocol.WorkspaceEdit{Changes: map[protocol.DocumentURI][]protocol.TextEdit{
		protocol.URIFromPath(victim): {{NewText: "pwned\n"}},
	}}, perms, "session")
	require.NoError(t, err)
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "outside the working directory")
	require.Zero(t, perms.requests.Load(), "outside edits are refused without prompting")

	content, err := os.ReadFile(victim)
	require.NoError(t, err)
	require.Equal(t, "victim\n", string(content))
}

func TestRenameAsksWithAffectedFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	path := filepath.Join(root, "main.fake")
	perms := &countingPermissions{}
	resp, err := runRename(t, root, protocol.WorkspaceEdit{Changes: map[protocol.DocumentURI][]protocol.TextEdit{
		protocol.URIFromPath(path): {{Range: protocol.Range{End: protocol.Position{Character: 3}}, NewText: "Bar"}},
	}}, perms, "session")
	require.NoError(t, err)
	require.False(t, resp.IsError, resp.Content)

	require.EqualValues(t, 1, perms.requests.Load())
	require.Equal(t, "write", perms.last.Action)
	require.Equal(t, "call", perms.last.ToolCallID)
	require.Equal(t, root, perms.last.Path)
	require.Nil(t, perms.last.Params)
	require.Contains(t, perms.last.Description, "main.fake")

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "Bar\n", string(content))
}

func TestRenameRequiresSession(t *testing.T) {
	t.Parallel()

	tool := NewRenameTool(nil, &countingPermissions{}, nil, nil)
	input, err := json.Marshal(RenameParams{Symbol: "Foo", NewName: "Bar"})
	require.NoError(t, err)
	_, err = tool.Run(t.Context(), fantasy.ToolCall{ID: "call", Name: RenameToolName, Input: string(input)})
	require.ErrorContains(t, err, "session ID is required")
}
