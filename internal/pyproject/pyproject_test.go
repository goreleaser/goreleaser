package pyproject

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpen(t *testing.T) {
	proj, err := Open("./testdata/pyproject.toml")
	require.NoError(t, err)
	require.Equal(t, "python-test", proj.Project.Name)
	require.Equal(t, "0.1.0", proj.Project.Version)
	require.False(t, proj.IsPoetry())
}

func TestOpenLegacyPoetry(t *testing.T) {
	proj, err := Open("../builders/poetry/testdata/pyproject.toml")
	require.NoError(t, err)
	require.Equal(t, "testdata", proj.Project.Name)
	require.Equal(t, "0.1.0", proj.Project.Version)
}

func TestOpenProjectMetadataPrecedence(t *testing.T) {
	proj, err := Open("./testdata/project-and-poetry-pyproject.toml")
	require.NoError(t, err)
	require.Equal(t, "project-name", proj.Project.Name)
	require.Equal(t, "1.2.3", proj.Project.Version)
}

func TestOpenError(t *testing.T) {
	_, err := Open("./testdata/nope.toml")
	require.Error(t, err)
}

func TestName(t *testing.T) {
	proj, err := Open("./testdata/pyproject.toml")
	require.NoError(t, err)
	require.Equal(t, "python_test", proj.Name())
}

func TestNormalizeName(t *testing.T) {
	for name, expected := range map[string]string{
		"My..Pkg":          "my_pkg",
		"my-pkg":           "my_pkg",
		"my__pkg":          "my_pkg",
		"my-_.pkg":         "my_pkg",
		"python-test":      "python_test",
		"already_normal":   "already_normal",
		"package.with.dot": "package_with_dot",
	} {
		t.Run(name, func(t *testing.T) {
			var proj PyProject
			proj.Project.Name = name
			require.Equal(t, expected, proj.Name())
		})
	}
}

func TestMoveBuilt(t *testing.T) {
	var proj PyProject
	proj.Project.Name = "my-pkg"

	const (
		wheel = "my_pkg-1.0.0rc1-py3-none-any.whl"
		sdist = "my_pkg-1.0.0rc1.tar.gz"
	)

	setup := func(t *testing.T, names ...string) (string, string) {
		t.Helper()
		src, dst := t.TempDir(), t.TempDir()
		for _, name := range names {
			require.NoError(t, os.WriteFile(filepath.Join(src, name), nil, 0o644))
		}
		// from another build, using the same dst.
		for _, name := range []string{"my_pkg-2.0.0-py3-none-any.whl", "my_pkg-2.0.0.tar.gz"} {
			require.NoError(t, os.WriteFile(filepath.Join(dst, name), nil, 0o644))
		}
		return src, dst
	}

	t.Run("wheel", func(t *testing.T) {
		src, dst := setup(t, ".gitignore", wheel)
		name, err := proj.MoveBuilt(src, dst, "-none-any.whl")
		require.NoError(t, err)
		require.Equal(t, wheel, name)
		require.FileExists(t, filepath.Join(dst, wheel))
		require.FileExists(t, filepath.Join(dst, ".gitignore"))
		require.NoFileExists(t, filepath.Join(src, wheel))
	})

	t.Run("keep existing gitignore", func(t *testing.T) {
		src, dst := setup(t, wheel)
		require.NoError(t, os.WriteFile(filepath.Join(src, ".gitignore"), []byte("*"), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(dst, ".gitignore"), []byte("!tracked.txt"), 0o644))
		name, err := proj.MoveBuilt(src, dst, "-none-any.whl")
		require.NoError(t, err)
		require.Equal(t, wheel, name)
		require.FileExists(t, filepath.Join(dst, wheel))
		content, err := os.ReadFile(filepath.Join(dst, ".gitignore"))
		require.NoError(t, err)
		require.Equal(t, "!tracked.txt", string(content))
	})

	t.Run("sdist", func(t *testing.T) {
		src, dst := setup(t, sdist)
		name, err := proj.MoveBuilt(src, dst, ".tar.gz")
		require.NoError(t, err)
		require.Equal(t, sdist, name)
		require.FileExists(t, filepath.Join(dst, sdist))
	})

	t.Run("other packages", func(t *testing.T) {
		src, dst := setup(t, sdist, "my_pkg_extra-1.0.0.tar.gz")
		name, err := proj.MoveBuilt(src, dst, ".tar.gz")
		require.NoError(t, err)
		require.Equal(t, sdist, name)
		require.FileExists(t, filepath.Join(dst, "my_pkg_extra-1.0.0.tar.gz"))
	})

	t.Run("not found", func(t *testing.T) {
		src, dst := setup(t, "my_pkg-1.0.0rc1-cp313-cp313-win_amd64.whl")
		_, err := proj.MoveBuilt(src, dst, "-none-any.whl")
		require.ErrorContains(t, err, "found 0")
	})

	t.Run("more than one", func(t *testing.T) {
		src, dst := setup(t, "my_pkg-1.0.0.tar.gz", sdist)
		_, err := proj.MoveBuilt(src, dst, ".tar.gz")
		require.ErrorContains(t, err, "found 2")
	})

	t.Run("no such src", func(t *testing.T) {
		_, err := proj.MoveBuilt(filepath.Join(t.TempDir(), "nope"), t.TempDir(), ".whl")
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("no such dst", func(t *testing.T) {
		src, _ := setup(t, wheel)
		_, err := proj.MoveBuilt(src, filepath.Join(t.TempDir(), "nope"), ".whl")
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestIsPoetry(t *testing.T) {
	proj, err := Open("./testdata/poetry-pyproject.toml")
	require.NoError(t, err)
	require.True(t, proj.IsPoetry())
}

func TestIsPoetryWithoutPackages(t *testing.T) {
	proj, err := Open("../builders/poetry/testdata/pyproject.toml")
	require.NoError(t, err)
	require.True(t, proj.IsPoetry())
}

func TestIsPoetryWithProjectMetadata(t *testing.T) {
	proj, err := Open("./testdata/project-and-poetry-pyproject.toml")
	require.NoError(t, err)
	require.True(t, proj.IsPoetry())
}

func TestIsPoetryPEP621(t *testing.T) {
	proj, err := Open("../builders/uv/testdata/pyproject.toml")
	require.NoError(t, err)
	require.False(t, proj.IsPoetry())
}
