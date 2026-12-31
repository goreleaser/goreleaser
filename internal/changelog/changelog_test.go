package changelog

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractCoAuthors(t *testing.T) {
	authors := ExtractCoAuthors(`foo lala

Co-authored-by: Name <name@example.com>
co-authored-by: Another Name <another-name@example.com>
Co-authored-by: no email
Co-authored-by: <no name>
Assisted-by: Crush <charm@lalla>

`)
	require.Len(t, authors, 2)
	require.Equal(t, []Author{
		{
			Name:  "Name",
			Email: "name@example.com",
		},
		{
			Name:  "Another Name",
			Email: "another-name@example.com",
		},
	}, authors)
}

func TestExtractCoAuthorsSingleCharName(t *testing.T) {
	authors := ExtractCoAuthors(`Co-authored-by: A <a@example.com>
Co-authored-by: ? <li@example.com>
Co-authored-by:   <blank@example.com>
`)
	require.Equal(t, []Author{
		{
			Name:  "A",
			Email: "a@example.com",
		},
		{
			Name:  "?",
			Email: "li@example.com",
		},
	}, authors)
}
