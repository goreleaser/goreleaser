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

func TestFindBuilt(t *testing.T) {
	var proj PyProject
	proj.Project.Name = "my-pkg"

	dir := t.TempDir()
	for _, name := range []string{
		".gitignore",
		"my_pkg-1.0.0rc1-py3-none-any.whl",
		"my_pkg-1.0.0rc1-cp313-cp313-win_amd64.whl",
		"my_pkg-1.0.0rc1.tar.gz",
		"my_pkg_extra-2.0.0.tar.gz",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o644))
	}

	t.Run("wheel", func(t *testing.T) {
		name, err := proj.FindBuilt(dir, "-none-any.whl")
		require.NoError(t, err)
		require.Equal(t, "my_pkg-1.0.0rc1-py3-none-any.whl", name)
	})

	t.Run("sdist", func(t *testing.T) {
		name, err := proj.FindBuilt(dir, ".tar.gz")
		require.NoError(t, err)
		require.Equal(t, "my_pkg-1.0.0rc1.tar.gz", name)
	})

	t.Run("not found", func(t *testing.T) {
		_, err := proj.FindBuilt(dir, ".zip")
		require.ErrorContains(t, err, "found 0")
	})

	t.Run("more than one", func(t *testing.T) {
		_, err := proj.FindBuilt(dir, ".whl")
		require.ErrorContains(t, err, "found 2")
	})

	t.Run("no such dir", func(t *testing.T) {
		_, err := proj.FindBuilt(filepath.Join(dir, "nope"), ".whl")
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
