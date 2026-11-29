package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/fsext"
	"github.com/charmbracelet/crush/internal/permission"
)

// outsideRequest describes a tool acting on a path that may be outside the working directory.
type outsideRequest struct {
	Path       string
	WorkingDir string
	ToolName   string
	Action     string
	// Description is completed with ": <physical path>".
	Description string
	Params      any
	// Exempt, when set, skips the request for physical paths it accepts.
	Exempt func(resolved string) bool
}

// askIfOutside asks permission when req.Path physically lies outside the working directory and returns the physical path to use.
func askIfOutside(ctx context.Context, permissions permission.Service, call fantasy.ToolCall, req outsideRequest) (string, bool, error) {
	resolved, inside := fsext.ResolveInside(req.Path, req.WorkingDir)
	if inside || (req.Exempt != nil && req.Exempt(resolved)) {
		return resolved, true, nil
	}

	sessionID := GetSessionFromContext(ctx)
	if sessionID == "" {
		return "", false, fmt.Errorf("session ID is required for accessing paths outside working directory")
	}

	granted, err := permissions.Request(
		ctx,
		permission.CreatePermissionRequest{
			SessionID:   sessionID,
			Path:        resolved,
			ToolCallID:  call.ID,
			ToolName:    req.ToolName,
			Action:      req.Action,
			Description: fmt.Sprintf("%s: %s", req.Description, resolved),
			Params:      req.Params,
		},
	)
	if err != nil {
		return "", false, err
	}
	return resolved, granted, nil
}

// rebasePath maps a path below realRoot back below shownRoot, so output keeps the paths that were asked for.
func rebasePath(path, realRoot, shownRoot string) string {
	rel, err := filepath.Rel(realRoot, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return filepath.Join(shownRoot, rel)
}
