package skills

import (
	"log/slog"
	"path/filepath"

	"github.com/charmbracelet/crush/internal/fsext"
)

// TrustPaths replaces SkillsPaths with their trusted physical roots (see TrustedRoots) and returns them.
func (c *DiscoveryConfig) TrustPaths(projectDir string) []string {
	c.SkillsPaths = TrustedRoots(c.ResolvePaths(), projectDir)
	return c.SkillsPaths
}

// TrustedRoots returns physical skills roots, dropping project roots that lead outside projectDir; call it once at load.
func TrustedRoots(paths []string, projectDir string) []string {
	roots := make([]string, 0, len(paths))
	for _, pth := range paths {
		root, err := fsext.ResolvePath(pth)
		if err != nil {
			slog.Warn("Skipping skills directory that cannot be resolved", "path", pth, "error", err)
			continue
		}
		if projectDir != "" && inProject(pth, projectDir) {
			if _, inside := fsext.ResolveInside(root, projectDir); !inside {
				slog.Warn("Skipping project skills directory that leads outside the project", "path", pth, "target", root)
				continue
			}
		}
		roots = append(roots, root)
	}
	return roots
}

// inProject reports whether any parent directory of pth physically lies in projectDir.
func inProject(pth, projectDir string) bool {
	abs, err := filepath.Abs(pth)
	if err != nil {
		return false
	}
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		if _, inside := fsext.ResolveInside(dir, projectDir); inside {
			return true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return false
		}
	}
}
