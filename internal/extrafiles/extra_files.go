// Package extrafiles handles extra files.
package extrafiles

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/caarlos0/log"
	"github.com/goreleaser/fileglob"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

// Entry is a resolved extra file name and path.
type Entry struct {
	Name string
	Path string
}

// Find resolves extra files globs et al into a map of names/paths or an error.
func Find(ctx *context.Context, files []config.ExtraFile) (map[string]string, error) {
	entries, err := FindAll(ctx, files)
	result := make(map[string]string, len(entries))
	for _, entry := range entries {
		if old, ok := result[entry.Name]; ok {
			log.Warnf("overriding %s with %s for name %s", old, entry.Path, entry.Name)
		}
		result[entry.Name] = entry.Path
	}
	return result, err
}

// FindAll resolves extra files globs et al into an ordered slice of entries without collapsing duplicate names.
func FindAll(ctx *context.Context, files []config.ExtraFile) ([]Entry, error) {
	t := tmpl.New(ctx)
	var result []Entry
	for _, extra := range files {
		glob, err := t.Apply(extra.Glob)
		if err != nil {
			return result, fmt.Errorf("failed to apply template to glob %q: %w", extra.Glob, err)
		}
		if glob == "" {
			log.Warn("ignoring empty glob")
			continue
		}
		files, err := fileglob.Glob(glob)
		if err != nil {
			return result, fmt.Errorf("globbing failed for pattern %s: %w", extra.Glob, err)
		}
		if len(files) > 1 && extra.NameTemplate != "" {
			return result, fmt.Errorf("failed to add extra_file: %q -> %q: glob matches multiple files", extra.Glob, extra.NameTemplate)
		}
		for _, file := range files {
			info, err := os.Stat(file)
			if err == nil && info.IsDir() {
				log.Debugf("ignoring directory %s", file)
				continue
			}
			n, err := t.Apply(extra.NameTemplate)
			if err != nil {
				return result, fmt.Errorf("failed to apply template to name %q: %w", extra.NameTemplate, err)
			}
			name := filepath.Base(file)
			if n != "" {
				name = n
			}
			result = append(result, Entry{
				Name: name,
				Path: file,
			})
		}
	}
	return result, nil
}
