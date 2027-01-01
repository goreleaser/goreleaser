package semver

import (
	"testing"

	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
	"github.com/stretchr/testify/require"
)

func TestDescription(t *testing.T) {
	require.NotEmpty(t, Pipe{}.String())
}

func TestValidSemver(t *testing.T) {
	ctx := testctx.Wrap(t.Context(), testctx.WithCurrentTag("v1.5.2-rc1"))
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, context.Semver{
		Major:      1,
		Minor:      5,
		Patch:      2,
		Prerelease: "rc1",
	}, ctx.Semver)
}

func TestGoModuleTag(t *testing.T) {
	ctx := testctx.Wrap(t.Context(), testctx.WithCurrentTag("net/v1.5.2-rc1"))
	require.NoError(t, Pipe{}.Run(ctx))
	require.Equal(t, context.Semver{
		Major:      1,
		Minor:      5,
		Patch:      2,
		Prerelease: "rc1",
	}, ctx.Semver)
}

func TestInvalidGoModuleTag(t *testing.T) {
	ctx := testctx.Wrap(t.Context(), testctx.WithCurrentTag("../v1.5.2"))
	require.ErrorContains(t, Pipe{}.Run(ctx), "failed to parse tag '../v1.5.2' as semver")
}

func TestInvalidSemver(t *testing.T) {
	ctx := testctx.Wrap(t.Context(), testctx.WithCurrentTag("aaaav1.5.2-rc1"))
	err := Pipe{}.Run(ctx)
	require.ErrorContains(t, err, "failed to parse tag 'aaaav1.5.2-rc1' as semver")
}

func TestInvalidSemverSkipValidate(t *testing.T) {
	ctx := testctx.Wrap(t.Context(),
		testctx.WithCurrentTag("aaaav1.5.2-rc1"),
		testctx.Skip(skips.Validate))

	testlib.AssertSkipped(t, Pipe{}.Run(ctx))
	require.Equal(t, context.Semver{
		Major:      0,
		Minor:      0,
		Patch:      0,
		Prerelease: "",
	}, ctx.Semver)
}
