package fsext

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResolveInside(t *testing.T) {
	t.Parallel()

	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	ws := filepath.Join(root, "ws")
	outside := filepath.Join(root, "outside")
	require.NoError(t, os.MkdirAll(filepath.Join(ws, "sub"), 0o755))
	require.NoError(t, os.Mkdir(outside, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws, "file"), nil, 0o644))

	require.NoError(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(ws, "leak")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "missing"), filepath.Join(ws, "dangling")))
	require.NoError(t, os.Symlink("../outside/missing", filepath.Join(ws, "relative-dangling")))
	require.NoError(t, os.Symlink(outside, filepath.Join(ws, "dirlink")))
	require.NoError(t, os.Symlink("file", filepath.Join(ws, "inner")))
	require.NoError(t, os.Symlink("loop", filepath.Join(ws, "loop")))

	tests := map[string]struct {
		path     string
		resolved string
		inside   bool
	}{
		"plain file":              {filepath.Join(ws, "file"), filepath.Join(ws, "file"), true},
		"working dir":             {ws, ws, true},
		"new file":                {filepath.Join(ws, "a", "b.txt"), filepath.Join(ws, "a", "b.txt"), true},
		"inner symlink":           {filepath.Join(ws, "inner"), filepath.Join(ws, "file"), true},
		"symlink to outside":      {filepath.Join(ws, "leak"), filepath.Join(outside, "secret"), false},
		"dangling symlink":        {filepath.Join(ws, "dangling"), filepath.Join(outside, "missing"), false},
		"relative dangling":       {filepath.Join(ws, "relative-dangling"), filepath.Join(outside, "missing"), false},
		"through dir symlink":     {filepath.Join(ws, "dirlink", "secret"), filepath.Join(outside, "secret"), false},
		"new file in dir symlink": {filepath.Join(ws, "dirlink", "new", "x"), filepath.Join(outside, "new", "x"), false},
		"dotdot after symlink":    {ws + "/dirlink/../ws/file", filepath.Join(ws, "file"), true},
		"dotdot lexical escape":   {filepath.Join(ws, "..", "outside", "secret"), filepath.Join(outside, "secret"), false},
		"dotdot-prefixed name":    {filepath.Join(ws, "..foo"), filepath.Join(ws, "..foo"), true},
		"dotdot after missing":    {ws + "/missing/../dirlink/x", filepath.Join(outside, "x"), false},
		"dotdot back inside":      {ws + "/missing/../sub/x", filepath.Join(ws, "sub", "x"), true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resolved, inside := ResolveInside(tt.path, ws)
			require.Equal(t, tt.resolved, resolved)
			require.Equal(t, tt.inside, inside)
		})
	}

	t.Run("symlink loop is outside", func(t *testing.T) {
		t.Parallel()
		_, inside := ResolveInside(filepath.Join(ws, "loop"), ws)
		require.False(t, inside)
	})

	t.Run("permission scope", func(t *testing.T) {
		t.Parallel()
		shown, scope := PermissionScope(filepath.Join(ws, "file"), ws)
		require.Equal(t, filepath.Join(ws, "file"), shown)
		require.Equal(t, ws, scope)
		shown, scope = PermissionScope(filepath.Join(ws, "dangling"), ws)
		require.Equal(t, filepath.Join(outside, "missing"), shown)
		require.Equal(t, filepath.Join(outside, "missing"), scope)
	})
}
