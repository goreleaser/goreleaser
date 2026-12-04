package www_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	percentHTMLShortcode = regexp.MustCompile(`\{\{%\s*(g_button|g_version|g_inline_version|g_featpro|g_inline_pro|g_experimental|g_templates|tabs|tab)\b`)
	angleInclude         = regexp.MustCompile(`\{\{<\s*g_include\b`)
	includeFileArg       = regexp.MustCompile(`\{\{%\s*g_include\s+[^%]*file="([^"]+)"`)
	unreleasedVersion    = regexp.MustCompile(`g_(?:inline_)?version\s+"(v\d+\.\d+)(\.\d+)?-unreleased"`)
)

func TestDocsShortcodes(t *testing.T) {
	t.Parallel()

	contentDir := "content"
	blogDir := filepath.Join(contentDir, "blog")

	err := filepath.WalkDir(contentDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := string(data)

		if m := percentHTMLShortcode.FindString(text); m != "" {
			t.Errorf("%s: HTML shortcode must use {{< ... >}}, found %q", path, m)
		}
		if m := angleInclude.FindString(text); m != "" {
			t.Errorf("%s: g_include must use {{%% ... %%}}, found %q", path, m)
		}
		for _, match := range includeFileArg.FindAllStringSubmatch(text, -1) {
			target := filepath.Join(contentDir, match[1])
			if _, err := os.Stat(target); err != nil {
				t.Errorf("%s: g_include target %q does not exist", path, target)
			}
		}
		for _, match := range unreleasedVersion.FindAllStringSubmatch(text, -1) {
			minor, patch := match[1], match[2]
			if patch != "" {
				t.Errorf("%s: %s%s-unreleased must omit the patch version; use %s-unreleased", path, minor, patch, minor)
			}
			blogPost := filepath.Join(blogDir, "goreleaser-"+minor+".md")
			if _, err := os.Stat(blogPost); err == nil {
				t.Errorf("%s: %s-unreleased is stale because %s already exists", path, minor, blogPost)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking %s: %v", contentDir, err)
	}
}
