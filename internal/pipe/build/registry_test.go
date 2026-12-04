package build

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	builders "github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestRegisteredBuildersMatchSchemaEnum(t *testing.T) {
	t.Parallel()

	discovered := discoverBuilderRegistrations(t, filepath.Join("..", "..", "builders"))
	require.NotEmpty(t, discovered)

	unregisteredType := reflect.TypeOf(builders.For("__unregistered__"))
	for _, name := range discovered {
		require.NotEqual(
			t,
			unregisteredType,
			reflect.TypeOf(builders.For(name)),
			"builder %q calls Register() under internal/builders/ but is not blank-imported in internal/pipe/build/build.go",
			name,
		)
	}

	enumValues := builderSchemaEnum(t)
	for _, name := range enumValues {
		require.NotEqual(
			t,
			unregisteredType,
			reflect.TypeOf(builders.For(name)),
			"builder %q is in config.Build.Builder jsonschema enum but not registered in pkg/build",
			name,
		)
	}

	require.ElementsMatch(
		t,
		discovered,
		enumValues,
		"registered builders under internal/builders/ must match config.Build.Builder jsonschema enum (then run 'task schema:generate')",
	)
}

func discoverBuilderRegistrations(t *testing.T, root string) []string {
	t.Helper()

	entries, err := os.ReadDir(root)
	require.NoError(t, err)

	fset := token.NewFileSet()
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		files, err := os.ReadDir(dir)
		require.NoError(t, err)
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(fset, filepath.Join(dir, f.Name()), nil, 0)
			require.NoError(t, err)
			buildPkgAlias := findImportName(parsed, "github.com/goreleaser/goreleaser/v2/pkg/build")
			if buildPkgAlias == "" {
				continue
			}
			ast.Inspect(parsed, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Register" {
					return true
				}
				pkgIdent, ok := sel.X.(*ast.Ident)
				if !ok || pkgIdent.Name != buildPkgAlias {
					return true
				}
				lit, ok := call.Args[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("%s: %s.Register() name argument must be a string literal", fset.Position(call.Pos()), buildPkgAlias)
				}
				name, err := strconv.Unquote(lit.Value)
				require.NoError(t, err)
				names = append(names, name)
				return true
			})
		}
	}
	return names
}

func findImportName(file *ast.File, importPath string) string {
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != importPath {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "_" || imp.Name.Name == "." {
				return ""
			}
			return imp.Name.Name
		}
		parts := strings.Split(p, "/")
		return parts[len(parts)-1]
	}
	return ""
}

func builderSchemaEnum(t *testing.T) []string {
	t.Helper()

	field, ok := reflect.TypeFor[config.Build]().FieldByName("Builder")
	require.True(t, ok, "config.Build must have a Builder field")

	tag := field.Tag.Get("jsonschema")
	require.NotEmpty(t, tag, "config.Build.Builder must have a jsonschema tag")

	var values []string
	for part := range strings.SplitSeq(tag, ",") {
		val, ok := strings.CutPrefix(part, "enum=")
		if !ok || val == "" {
			continue
		}
		values = append(values, val)
	}
	return values
}
