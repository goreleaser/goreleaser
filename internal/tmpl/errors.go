package tmpl

import (
	"fmt"
	"regexp"

	"github.com/goreleaser/goreleaser/v2/internal/redact"
)

var res = []*regexp.Regexp{
	regexp.MustCompile(`^template: tmpl:\d+:\d+: executing ".+" at .+: `),
	regexp.MustCompile(`^template: tmpl:\d+:\d+: `),
	regexp.MustCompile(`^template: tmpl:\d+: `),
}

func newTmplError(str string, err error) error {
	if err == nil {
		return nil
	}
	details := err.Error()
	for _, re := range res {
		if re.MatchString(details) {
			details = re.ReplaceAllString(details, "")
			break
		}
	}
	return Error{str, details, err}
}

// Error is returned on any template error.
type Error struct {
	str     string
	details string
	err     error
}

func (e Error) Unwrap() error {
	return e.err
}

func (e Error) Error() string {
	return fmt.Sprintf(
		"template: failed to apply %q: %s",
		e.str,
		e.details,
	)
}

// Redact returns a copy of the error with secrets in its template input and
// details masked before formatting, preserving the underlying error.
func (e Error) Redact(env []string) error {
	e.str = redact.String(e.str, env)
	e.details = redact.String(e.details, env)
	return e
}
