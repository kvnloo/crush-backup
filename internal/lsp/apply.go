package lsp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	powernap "github.com/charmbracelet/x/powernap/pkg/lsp"
	"github.com/charmbracelet/x/powernap/pkg/lsp/protocol"
)

// CheckEdit refuses deletes and URIs outside the working directory, and returns the files the edit touches.
func (c *Client) CheckEdit(edit protocol.WorkspaceEdit) ([]string, error) {
	paths, _, err := checkEdit(c.cwd, edit)
	return paths, err
}

// ApplyEdit applies a workspace edit with every filesystem operation confined to the working directory by [os.Root].
func (c *Client) ApplyEdit(edit protocol.WorkspaceEdit) error {
	return applyWorkspaceEdit(c.cwd, edit, c.GetOffsetEncoding())
}

// ReadFile reads a file inside the working directory through [os.Root].
func (c *Client) ReadFile(path string) ([]byte, error) {
	rel, err := relPath(c.cwd, path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(c.cwd)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(rel)
}

// checkEdit lexically validates every URI in edit, refusing deletes, and
// returns the touched absolute paths and each URI's root-relative name.
func checkEdit(rootDir string, edit protocol.WorkspaceEdit) ([]string, map[protocol.DocumentURI]string, error) {
	var paths []string
	names := make(map[protocol.DocumentURI]string)
	add := func(uri protocol.DocumentURI) error {
		if _, ok := names[uri]; ok {
			return nil
		}
		path, err := uri.Path()
		if err != nil {
			return err
		}
		rel, err := relPath(rootDir, path)
		if err != nil {
			return err
		}
		names[uri] = rel
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
		return nil
	}

	for uri := range edit.Changes {
		if err := add(uri); err != nil {
			return nil, nil, err
		}
	}
	for _, change := range edit.DocumentChanges {
		var uris []protocol.DocumentURI
		switch {
		case change.TextDocumentEdit != nil:
			uris = append(uris, change.TextDocumentEdit.TextDocument.URI)
		case change.CreateFile != nil:
			uris = append(uris, change.CreateFile.URI)
		case change.RenameFile != nil:
			uris = append(uris, change.RenameFile.OldURI, change.RenameFile.NewURI)
		case change.DeleteFile != nil:
			return nil, nil, fmt.Errorf("refusing to delete %s", change.DeleteFile.URI)
		}
		for _, uri := range uris {
			if err := add(uri); err != nil {
				return nil, nil, err
			}
		}
	}
	return paths, names, nil
}

// relPath returns path relative to rootDir, failing unless it is absolute and lexically inside rootDir.
func relPath(rootDir, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("workspace edit path %q is not absolute", path)
	}
	if rel, err := filepath.Rel(rootDir, path); err == nil && filepath.IsLocal(rel) {
		return rel, nil
	}
	// Servers may report symlink-resolved paths, e.g. /private/var on macOS.
	if resolved, err := filepath.EvalSymlinks(rootDir); err == nil {
		if rel, err := filepath.Rel(resolved, path); err == nil && filepath.IsLocal(rel) {
			return rel, nil
		}
	}
	return "", fmt.Errorf("workspace edit path %q is outside the working directory", path)
}

func applyWorkspaceEdit(rootDir string, edit protocol.WorkspaceEdit, encoding powernap.OffsetEncoding) error {
	_, names, err := checkEdit(rootDir, edit)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return err
	}
	defer root.Close()
	for uri, edits := range edit.Changes {
		if err := applyTextEdits(root, names[uri], edits, encoding); err != nil {
			return err
		}
	}
	for _, change := range edit.DocumentChanges {
		if err := applyDocumentChange(root, change, names, encoding); err != nil {
			return err
		}
	}
	return nil
}

func applyTextEdits(root *os.Root, name string, edits []protocol.TextEdit, encoding powernap.OffsetEncoding) error {
	content, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	content, err = editContent(content, edits, encoding)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return root.WriteFile(name, content, 0o644)
}

func applyDocumentChange(root *os.Root, change protocol.DocumentChange, names map[protocol.DocumentURI]string, encoding powernap.OffsetEncoding) error {
	switch {
	case change.TextDocumentEdit != nil:
		edits := make([]protocol.TextEdit, len(change.TextDocumentEdit.Edits))
		for i, edit := range change.TextDocumentEdit.Edits {
			var err error
			if edits[i], err = edit.AsTextEdit(); err != nil {
				return fmt.Errorf("invalid edit type: %w", err)
			}
		}
		return applyTextEdits(root, names[change.TextDocumentEdit.TextDocument.URI], edits, encoding)
	case change.CreateFile != nil:
		opts := change.CreateFile.Options
		flag := os.O_WRONLY | os.O_CREATE | os.O_EXCL
		if opts != nil && opts.Overwrite {
			flag = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		}
		f, err := root.OpenFile(names[change.CreateFile.URI], flag, 0o644)
		if errors.Is(err, fs.ErrExist) && opts != nil && opts.IgnoreIfExists {
			return nil
		}
		if err != nil {
			return err
		}
		return f.Close()
	case change.RenameFile != nil:
		opts := change.RenameFile.Options
		oldName, newName := names[change.RenameFile.OldURI], names[change.RenameFile.NewURI]
		if opts == nil || !opts.Overwrite {
			_, err := root.Lstat(newName)
			if err == nil && opts != nil && opts.IgnoreIfExists {
				return nil
			}
			if err == nil {
				return fmt.Errorf("rename target %s already exists", newName)
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return root.Rename(oldName, newName)
	}
	return nil
}
