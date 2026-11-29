package tools

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"charm.land/fantasy"

	"github.com/charmbracelet/crush/internal/filetracker"
	"github.com/charmbracelet/crush/internal/history"
	"github.com/charmbracelet/crush/internal/lsp"
	"github.com/charmbracelet/crush/internal/permission"
)

type RenameParams struct {
	Symbol  string `json:"symbol" description:"The symbol name to rename"`
	NewName string `json:"new_name" description:"The new name for the symbol"`
	Path    string `json:"path,omitempty" description:"The directory to search in. Defaults to the current working directory."`
}

const RenameToolName = "lsp_rename"

//go:embed lsp_rename.md
var renameDescription string

func NewRenameTool(
	lspManager *lsp.Manager,
	permissions permission.Service,
	files history.Service,
	filetracker filetracker.Service,
) fantasy.AgentTool {
	return fantasy.NewAgentTool(
		RenameToolName,
		renameDescription,
		func(ctx context.Context, params RenameParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			if params.Symbol == "" {
				return fantasy.NewTextErrorResponse("symbol is required"), nil
			}
			if params.NewName == "" {
				return fantasy.NewTextErrorResponse("new_name is required"), nil
			}
			sessionID := GetSessionFromContext(ctx)
			if sessionID == "" {
				return fantasy.ToolResponse{}, errors.New("session ID is required for renaming symbols")
			}
			if permissions == nil {
				return fantasy.ToolResponse{}, errors.New("permission service is required for renaming symbols")
			}
			workingDir := cmp.Or(params.Path, ".")
			resolved, err := resolveSymbol(ctx, lspManager, params.Symbol, workingDir)
			if err != nil {
				return fantasy.NewTextErrorResponse(fmt.Sprintf("Symbol '%s' not found", params.Symbol)), nil
			}

			edit, err := resolved.client.Rename(ctx, resolved.path, resolved.line, resolved.char, params.NewName)
			if err != nil {
				slog.Error("Failed to rename symbol", "error", err, "symbol", params.Symbol)
				return fantasy.NewTextErrorResponse(fmt.Sprintf("rename failed: %s", err)), nil
			}
			if edit == nil {
				return fantasy.NewTextResponse(fmt.Sprintf("No rename edits generated for symbol '%s'", params.Symbol)), nil
			}

			// Refuse deletes and outside paths before prompting; ApplyEdit enforces containment.
			affectedFiles, err := resolved.client.CheckEdit(*edit)
			if err != nil {
				slog.Warn("Refused rename edit from LSP server", "error", err, "symbol", params.Symbol)
				return fantasy.NewTextErrorResponse(fmt.Sprintf("refusing rename edits: %s", err)), nil
			}

			workDir := resolved.client.WorkDir()
			granted, err := permissions.Request(ctx, permission.CreatePermissionRequest{
				SessionID:   sessionID,
				ToolCallID:  call.ID,
				ToolName:    RenameToolName,
				Action:      "write",
				Path:        workDir,
				Description: renameDescriptionFor(params, workDir, affectedFiles),
			})
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("permission request failed: %w", err)
			}
			if !granted {
				return NewPermissionDeniedResponse(), nil
			}

			if files != nil {
				for _, path := range affectedFiles {
					content, err := resolved.client.ReadFile(path)
					if err != nil {
						slog.Warn("Failed to read file for version tracking", "path", path, "error", err)
						continue
					}
					if _, err := files.CreateVersion(ctx, sessionID, path, string(content)); err != nil {
						slog.Warn("Failed to create file version", "path", path, "error", err)
					}
				}
			}

			if err := resolved.client.ApplyEdit(*edit); err != nil {
				// Edits are not atomic, so servers must still hear about any that landed.
				notifyLSPs(ctx, lspManager, "")
				return fantasy.NewTextErrorResponse(fmt.Sprintf("failed to apply rename edits, some may already be applied to %s: %s", strings.Join(affectedFiles, ", "), err)), nil
			}

			if filetracker != nil {
				for _, path := range affectedFiles {
					filetracker.RecordRead(ctx, sessionID, path)
				}
			}

			notifyLSPs(ctx, lspManager, "")

			var b strings.Builder
			fmt.Fprintf(&b, "Renamed '%s' to '%s' in %d file(s):\n\n", params.Symbol, params.NewName, len(affectedFiles))
			for _, f := range affectedFiles {
				fmt.Fprintf(&b, "  %s\n", f)
			}

			text := b.String()
			if len(affectedFiles) > 0 {
				text += "\n" + getDiagnostics(affectedFiles[0], lspManager)
			}

			return fantasy.NewTextResponse(text), nil
		},
	)
}

// renameDescriptionFor describes a rename and lists the files it touches.
func renameDescriptionFor(params RenameParams, workDir string, files []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Rename '%s' to '%s' in %d file(s):", params.Symbol, params.NewName, len(files))
	for _, f := range files {
		if rel, err := filepath.Rel(workDir, f); err == nil && filepath.IsLocal(rel) {
			f = rel
		}
		fmt.Fprintf(&b, "\n  %s", f)
	}
	return b.String()
}
