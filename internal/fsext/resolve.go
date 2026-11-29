package fsext

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// maxSymlinks bounds how many links ResolvePath follows, so a cycle fails.
const maxSymlinks = 255

var errTooManySymlinks = errors.New("too many levels of symbolic links")

// ResolvePath is like [filepath.EvalSymlinks] but also handles missing paths, dangling symlinks and junctions.
func ResolvePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Concatenate, since cleaning "link/.." as text disagrees with the OS.
		path = wd + string(filepath.Separator) + path
	}
	// No EvalSymlinks shortcut: it treats a final Windows junction as ordinary.
	links := 0
	return resolvePath(path, &links)
}

// resolvePath walks the absolute path one component at a time, following links.
func resolvePath(path string, links *int) (string, error) {
	vol := filepath.VolumeName(path)
	resolved := vol + string(filepath.Separator)
	parts := strings.FieldsFunc(path[len(vol):], func(r rune) bool {
		return r == '/' || r == filepath.Separator
	})
	for _, part := range parts {
		switch part {
		case ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, part)
		info, err := os.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			// Keep walking so a later ".." still pops a physical directory.
			resolved = next
			continue
		}
		if err != nil {
			return "", err
		}
		if info.Mode().IsRegular() || info.IsDir() {
			resolved = next
			continue
		}
		// Symlinks and Windows junctions; anything else fails Readlink and counts as outside.
		*links++
		if *links > maxSymlinks {
			return "", errTooManySymlinks
		}
		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = resolved + string(filepath.Separator) + target
		}
		resolved, err = resolvePath(target, links)
		if err != nil {
			return "", err
		}
	}
	return filepath.Clean(resolved), nil
}

// ResolveInside returns the physical path and whether it is inside the physical dir; unresolvable means outside.
func ResolveInside(path, dir string) (string, bool) {
	resolved, err := ResolvePath(path)
	if err != nil {
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return path, false
		}
		return abs, false
	}
	realDir, err := ResolvePath(dir)
	if err != nil {
		return resolved, false
	}
	rel, err := filepath.Rel(realDir, resolved)
	if err != nil {
		return resolved, false
	}
	return resolved, rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PermissionScope returns the path to show and the grant scope: path and dir inside dir, else the physical target twice.
func PermissionScope(path, dir string) (shown, scope string) {
	resolved, inside := ResolveInside(path, dir)
	if inside {
		return path, dir
	}
	return resolved, resolved
}
