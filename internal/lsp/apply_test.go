package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/charmbracelet/crush/internal/lsp/lsptest"
	powernap "github.com/charmbracelet/x/powernap/pkg/lsp"
	"github.com/charmbracelet/x/powernap/pkg/lsp/protocol"
	"github.com/stretchr/testify/require"
)

// escapeFixture lays out base/x/proj (the root) and base/victim.txt outside it.
func escapeFixture(t *testing.T) (root, victim string) {
	t.Helper()
	base := t.TempDir()
	root = filepath.Join(base, "x", "proj")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644))
	victim = filepath.Join(base, "victim.txt")
	require.NoError(t, os.WriteFile(victim, []byte("victim\n"), 0o644))
	return root, victim
}

func textEdit(uri protocol.DocumentURI, text string) protocol.DocumentChange {
	return protocol.DocumentChange{TextDocumentEdit: &protocol.TextDocumentEdit{
		TextDocument: protocol.OptionalVersionedTextDocumentIdentifier{
			TextDocumentIdentifier: protocol.TextDocumentIdentifier{URI: uri},
		},
		Edits: []protocol.Or_TextDocumentEdit_edits_Elem{{Value: protocol.TextEdit{NewText: text}}},
	}}
}

func TestServerRenameCannotEscapeRoot(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		edit func(root, victim string) protocol.WorkspaceEdit
		// lexicalOK reports whether the cheap pre-check accepts the edit.
		lexicalOK bool
	}{
		"outside path": {
			edit: func(_, victim string) protocol.WorkspaceEdit {
				return protocol.WorkspaceEdit{Changes: map[protocol.DocumentURI][]protocol.TextEdit{
					protocol.URIFromPath(victim): {{NewText: "pwned\n"}},
				}}
			},
		},
		"move symlink then edit": {
			edit: func(root, _ string) protocol.WorkspaceEdit {
				// a/b/link resolves inside the root but escapes once moved to the top.
				require.NoError(t, os.Symlink("../../victim.txt", filepath.Join(root, "a", "b", "link")))
				link2 := protocol.URIFromPath(filepath.Join(root, "link2"))
				return protocol.WorkspaceEdit{DocumentChanges: []protocol.DocumentChange{
					{RenameFile: &protocol.RenameFile{
						Kind:   "rename",
						OldURI: protocol.URIFromPath(filepath.Join(root, "a", "b", "link")),
						NewURI: link2,
					}},
					textEdit(link2, "pwned\n"),
				}}
			},
			lexicalOK: true,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root, victim := escapeFixture(t)
			data, err := json.Marshal(tt.edit(root, victim))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(root, lsptest.RenameResponse), data, 0o644))
			c := newFakeServerClient(t, root)

			edit, err := c.Rename(t.Context(), filepath.Join(root, "main.go"), 1, 1, "x")
			require.NoError(t, err)
			_, err = c.CheckEdit(*edit)
			require.Equal(t, tt.lexicalOK, err == nil, "pre-check: %v", err)
			require.Error(t, c.ApplyEdit(*edit))

			content, err := os.ReadFile(victim)
			require.NoError(t, err)
			require.Equal(t, "victim\n", string(content))
		})
	}
}

func TestApplyWorkspaceEditFileOperations(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T) (string, func(string) protocol.DocumentURI) {
		root := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte("a\n"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(root, "b.go"), []byte("b\n"), 0o644))
		return root, func(name string) protocol.DocumentURI { return protocol.URIFromPath(filepath.Join(root, name)) }
	}
	apply := func(root string, changes ...protocol.DocumentChange) error {
		return applyWorkspaceEdit(root, protocol.WorkspaceEdit{DocumentChanges: changes}, powernap.UTF16)
	}
	read := func(t *testing.T, root, name string) string {
		data, err := os.ReadFile(filepath.Join(root, name))
		require.NoError(t, err)
		return string(data)
	}
	create := func(uri protocol.DocumentURI, opts *protocol.CreateFileOptions) protocol.DocumentChange {
		return protocol.DocumentChange{CreateFile: &protocol.CreateFile{Kind: "create", URI: uri, Options: opts}}
	}
	rename := func(from, to protocol.DocumentURI, opts *protocol.RenameFileOptions) protocol.DocumentChange {
		return protocol.DocumentChange{RenameFile: &protocol.RenameFile{Kind: "rename", OldURI: from, NewURI: to, Options: opts}}
	}

	t.Run("create does not truncate an existing file", func(t *testing.T) {
		t.Parallel()
		root, uri := setup(t)
		require.Error(t, apply(root, create(uri("a.go"), nil)))
		require.NoError(t, apply(root, create(uri("a.go"), &protocol.CreateFileOptions{IgnoreIfExists: true})))
		require.Equal(t, "a\n", read(t, root, "a.go"))
		require.NoError(t, apply(root, create(uri("a.go"), &protocol.CreateFileOptions{Overwrite: true})))
		require.Empty(t, read(t, root, "a.go"))
		require.NoError(t, apply(root, create(uri("new.go"), nil)))
		require.Empty(t, read(t, root, "new.go"))
	})

	t.Run("rename does not clobber an existing file", func(t *testing.T) {
		t.Parallel()
		root, uri := setup(t)
		require.Error(t, apply(root, rename(uri("a.go"), uri("b.go"), nil)))
		require.NoError(t, apply(root, rename(uri("a.go"), uri("b.go"), &protocol.RenameFileOptions{IgnoreIfExists: true})))
		require.Equal(t, "a\n", read(t, root, "a.go"))
		require.Equal(t, "b\n", read(t, root, "b.go"))
		require.NoError(t, apply(root, rename(uri("a.go"), uri("c.go"), nil)))
		require.Equal(t, "a\n", read(t, root, "c.go"))
		require.NoError(t, apply(root, rename(uri("c.go"), uri("b.go"), &protocol.RenameFileOptions{Overwrite: true})))
		require.Equal(t, "a\n", read(t, root, "b.go"))
	})

	t.Run("delete is refused", func(t *testing.T) {
		t.Parallel()
		root, uri := setup(t)
		del := protocol.DocumentChange{DeleteFile: &protocol.DeleteFile{Kind: "delete", URI: uri("a.go")}}
		// The text edit comes first, but the pre-check refuses the whole edit.
		require.Error(t, apply(root, textEdit(uri("b.go"), "x"), del))
		require.Equal(t, "a\n", read(t, root, "a.go"))
		require.Equal(t, "b\n", read(t, root, "b.go"))
	})

	t.Run("text edit applies", func(t *testing.T) {
		t.Parallel()
		root, uri := setup(t)
		require.NoError(t, apply(root, textEdit(uri("a.go"), "x")))
		require.Equal(t, "xa\n", read(t, root, "a.go"))
	})
}
