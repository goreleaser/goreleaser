// Package version validates versions before they are embedded in generated files.
package version

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
)

var (
	safe         = regexp.MustCompile(`^[0-9A-Za-z._+-]*$`)
	modulePrefix = regexp.MustCompile(`^[0-9A-Za-z_][0-9A-Za-z._-]*(/[0-9A-Za-z_][0-9A-Za-z._-]*)*$`)
)

// Check returns an error if the version has characters that are not safe to
// embed in generated files.
func Check(version string) error {
	if !safe.MatchString(version) {
		return fmt.Errorf("version %q has invalid characters: only letters, digits, '.', '_', '+', and '-' are allowed", version)
	}
	return nil
}

// FromTag returns the version of the given Git tag, without the "v" prefix.
//
// For a Go module tag such as "net/v1.2.3", it returns the semver suffix
// ("1.2.3").
// The result always passes [Check].
func FromTag(tag string) (string, error) {
	if i := strings.LastIndex(tag, "/"); i > 0 && modulePrefix.MatchString(tag[:i]) {
		if suffix, ok := strings.CutPrefix(tag[i+1:], "v"); ok {
			if _, err := semver.StrictNewVersion(suffix); err == nil {
				return suffix, Check(suffix)
			}
		}
	}
	v := strings.TrimPrefix(tag, "v")
	return v, Check(v)
}
