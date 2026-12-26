// Package pyproject provides a way to parse a pyproject.toml file.
package pyproject

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// PyProject represents a pyproject.toml file.
type PyProject struct {
	Project struct {
		Name    string
		Version string
	}
	Tool struct {
		Poetry struct {
			Name     string
			Version  string
			Packages []any
		}
	}

	// hasPoetry is true when the file defines a [tool.poetry] table.
	// Poetry projects usually don't set Tool.Poetry.Packages, so the table
	// itself is what identifies them.
	hasPoetry bool
}

// IsPoetry reports whether the file defines a [tool.poetry] table.
func (p PyProject) IsPoetry() bool {
	return p.hasPoetry
}

// Name returns the project name.
func (p PyProject) Name() string {
	return normalizeName(p.Project.Name)
}

// MoveBuilt moves everything the build tool created in src to dst, and returns
// the name of the file with the given suffix that belongs to the project.
//
// The version in the name can't be known upfront: tools normalize it, each in
// their own way, and it might not even be in the pyproject.toml file.
// This is why src should have the output of a single build, whereas dst may be
// shared with others.
func (p PyProject) MoveBuilt(src, dst, suffix string) (string, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return "", err
	}
	prefix := p.Name() + "-"
	var found []string
	for _, entry := range entries {
		name := entry.Name()
		target := filepath.Join(dst, name)
		if name == ".gitignore" {
			// uv creates one, but leaves an existing one alone. It might be from
			// a hook, or from another build.
			if _, err := os.Lstat(target); err == nil {
				continue
			}
		}
		if err := os.Rename(filepath.Join(src, name), target); err != nil {
			return "", err
		}
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix) {
			found = append(found, name)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("expected the build to create a single %s*%s file in %s, found %d: %v", prefix, suffix, dst, len(found), found)
	}
	return found[0], nil
}

func normalizeName(name string) string {
	var b strings.Builder
	previousWasSeparator := false
	for _, r := range strings.ToLower(name) {
		switch r {
		case '-', '_', '.':
			if !previousWasSeparator {
				b.WriteRune('_')
			}
			previousWasSeparator = true
		default:
			b.WriteRune(r)
			previousWasSeparator = false
		}
	}
	return b.String()
}

// Open opens and parses a pyproject.toml file.
func Open(name string) (PyProject, error) {
	var proj PyProject
	data, err := os.ReadFile(name)
	if err != nil {
		return proj, err
	}
	md, err := toml.Decode(string(data), &proj)
	if err != nil {
		return proj, err
	}
	proj.hasPoetry = md.IsDefined("tool", "poetry")
	if proj.Project.Name == "" {
		proj.Project.Name = proj.Tool.Poetry.Name
	}
	if proj.Project.Version == "" {
		proj.Project.Version = proj.Tool.Poetry.Version
	}
	return proj, nil
}
