package packslip

import (
	"crypto/sha256"
	"crypto/sha512"
	"debug/macho"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/builders/golang"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/archive"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/universalbinary"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/upx"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/internal/testlib"
	"github.com/goreleaser/goreleaser/v2/pkg/build"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	upstream "github.com/jdx/packslip/go"
	validator "github.com/santhosh-tekuri/jsonschema/v5"
	"github.com/stretchr/testify/require"
)

func fixtureIdentity() upstream.Identity {
	return upstream.Identity{
		Scheme: "sigstore-oidc",
		KeyID:  "https://github.com/acme/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
		Issuer: "https://token.actions.githubusercontent.com",
	}
}

func writeTempFile(t *testing.T, dir, name string, content []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, content, 0o644))
	return p
}

func makeArchiveArtifact(t *testing.T, dir, name, format, entryName, goos string, target artifact.GoTarget, data []byte) *artifact.Artifact {
	t.Helper()
	return &artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: name,
		Path: writeTempFile(t, dir, name, data),
		Extra: map[string]any{
			artifact.ExtraFormat: format,
		},
		ArchiveOutput: &artifact.ArchiveOutput{
			Members: []artifact.ArchiveMember{{
				EntryName: entryName,
				GOOS:      goos,
				Target:    target,
			}},
		},
	}
}

func makeRawArtifact(t *testing.T, dir, name, rawBasename, goos string, target artifact.GoTarget, data []byte) *artifact.Artifact {
	t.Helper()
	return &artifact.Artifact{
		Type: artifact.UploadableBinary,
		Name: name,
		Path: writeTempFile(t, dir, name, data),
		Extra: map[string]any{
			artifact.ExtraFormat: "binary",
		},
		ArchiveOutput: &artifact.ArchiveOutput{
			Members: []artifact.ArchiveMember{{
				RawBasename: rawBasename,
				GOOS:        goos,
				Target:      target,
			}},
		},
	}
}

func TestArchiveOutputExcludedFromJSON(t *testing.T) {
	a := artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "tool_1.0.0_linux_amd64.tar.gz",
		UniversalOutput: &artifact.UniversalBinaryOutput{
			Slices: []artifact.UniversalSlice{{
				Name: "tool",
				GOOS: "darwin",
			}},
		},
		ArchiveOutput: &artifact.ArchiveOutput{
			Members: []artifact.ArchiveMember{{
				EntryName: "tool",
				GOOS:      "linux",
				Target:    artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
			}},
		},
	}
	raw, err := json.Marshal(a)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "ArchiveOutput")
	require.NotContains(t, string(raw), "UniversalOutput")
	require.NotContains(t, string(raw), "EntryName")
	require.NotContains(t, string(raw), "UniversalSlices")
}

func TestBuildStatementFromRealArchivesAndRaw(t *testing.T) {
	dist := t.TempDir()
	linuxBin := writeTempFile(t, dist, "src-linux", []byte("linux-elf-bytes"))
	winBin := writeTempFile(t, dist, "src-windows", []byte("windows-pe-bytes"))
	macBin := writeTempFile(t, dist, "src-darwin", []byte("darwin-macho-bytes"))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist:        dist,
		ProjectName: "tool",
		Archives: []config.Archive{
			{
				ID:                   "archives",
				IDs:                  []string{"go-build"},
				Formats:              []string{"tar.gz"},
				FormatOverrides:      []config.FormatOverride{{Goos: "windows", Formats: []string{"zip"}}},
				NameTemplate:         "tool_{{ .Version }}_{{ .Os }}_{{ .Arch }}",
				WrapInDirectory:      "tool_{{ .Version }}",
				StripBinaryDirectory: true,
			},
			{
				ID:           "raw",
				IDs:          []string{"go-build"},
				Formats:      []string{"binary"},
				NameTemplate: "tool_raw_{{ .Version }}_{{ .Os }}_{{ .Arch }}",
			},
		},
	}, testctx.WithVersion("1.2.3"), testctx.WithCurrentTag("v1.2.3"))

	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Binary, Name: "bin/tool", Path: linuxBin,
		Goos: "linux", Goarch: "amd64", Goamd64: "v1",
		GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
		Extra:   map[string]any{artifact.ExtraID: "go-build", artifact.ExtraBuilder: "go"},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Binary, Name: "bin/tool.exe", Path: winBin,
		Goos: "windows", Goarch: "arm64", Goarm64: "v8.0",
		GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
		Extra:   map[string]any{artifact.ExtraID: "go-build", artifact.ExtraExt: ".exe", artifact.ExtraBuilder: "go"},
	})
	ctx.Artifacts.Add(&artifact.Artifact{
		Type: artifact.Binary, Name: "tool", Path: macBin,
		Goos: "darwin", Goarch: "arm64", Goarm64: "v8.0",
		GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
		Extra:   map[string]any{artifact.ExtraID: "go-build", artifact.ExtraBuilder: "go"},
	})

	require.NoError(t, archive.Pipe{}.Default(ctx))
	require.NoError(t, archive.Pipe{}.Run(ctx))

	outputs := ctx.Artifacts.Filter(artifact.ByTypes(artifact.UploadableArchive, artifact.UploadableBinary)).List()
	require.Len(t, outputs, 6)

	candidates := make([]StatementCandidate, 0, len(outputs))
	for _, a := range outputs {
		uploadName := a.Name
		if a.Type == artifact.UploadableBinary && a.Goos == "windows" {
			uploadName = "renamed_tool_windows_arm64.exe"
		}
		candidates = append(candidates, StatementCandidate{
			Artifact:    a,
			UploadName:  uploadName,
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/" + uploadName,
		})
	}

	prepared, err := PrepareStatement(candidates)
	require.NoError(t, err)
	require.False(t, prepared.Empty())

	fixedTime := time.Date(2026, 4, 10, 15, 30, 0, 0, time.FixedZone("BRT", -3*3600))
	stmt, err := BuildStatement(StatementMetadata{
		Project:      "github.com/acme/tools",
		Version:      "v1.2.3",
		SourceRemote: "git@github.com:acme/tools.git",
		SourceCommit: "0123456789abcdef0123456789abcdef01234567",
		SourceTag:    "v1.2.3",
		Now:          func() time.Time { return fixedTime },
	}, prepared, fixtureIdentity())
	require.NoError(t, err)
	require.NoError(t, stmt.Validate())

	require.Equal(t, upstream.StatementType, stmt.Type)
	require.Equal(t, upstream.ReleasePredicateType, stmt.PredicateType)
	require.Equal(t, "1.2.3", stmt.Predicate.Version)
	require.Equal(t, fixedTime.UTC(), stmt.Predicate.PublishedAt)
	require.Equal(t, &upstream.Source{
		Repo:   "https://github.com/acme/tools",
		Commit: "0123456789abcdef0123456789abcdef01234567",
		Tag:    "v1.2.3",
	}, stmt.Predicate.Source)

	byName := map[string]upstream.Artifact{}
	for _, a := range stmt.Predicate.Artifacts {
		byName[a.Name] = a
		// Never promise libc or static linkage without evidence.
		require.Empty(t, a.Libc)
		require.Nil(t, a.Requires)
	}

	// Verify archive entry paths match real tar.gz and zip headers.
	linuxArchive := byName["tool_1.2.3_linux_amd64.tar.gz"]
	require.Equal(t, []upstream.Bin{upstream.NewBin("tool_1.2.3/tool")}, linuxArchive.Bin)
	require.Equal(t, []string{"tool_1.2.3/tool"}, testlib.LsArchive(t, filepath.Join(dist, "tool_1.2.3_linux_amd64.tar.gz"), "tar.gz"))

	winArchive := byName["tool_1.2.3_windows_arm64.zip"]
	require.Equal(t, []upstream.Bin{upstream.NewBin("tool_1.2.3/tool.exe")}, winArchive.Bin)
	require.Equal(t, []string{"tool_1.2.3/tool.exe"}, testlib.LsArchive(t, filepath.Join(dist, "tool_1.2.3_windows_arm64.zip"), "zip"))

	// Verify raw upload rename keeps original RawBasename command (without .exe).
	winRaw := byName["renamed_tool_windows_arm64.exe"]
	require.Equal(t, "raw", winRaw.Format)
	require.Equal(t, []upstream.Bin{upstream.NamedBin("renamed_tool_windows_arm64.exe", "tool")}, winRaw.Bin)

	// Verify independent SHA-256, SHA-512, and size for every subject.
	subjects := map[string]upstream.Subject{}
	for _, s := range stmt.Subject {
		subjects[s.Name] = s
	}
	for _, c := range candidates {
		rawBytes, err := os.ReadFile(c.Artifact.Path)
		require.NoError(t, err)
		sum256 := sha256.Sum256(rawBytes)
		sum512 := sha512.Sum512(rawBytes)
		require.Equal(t, hex.EncodeToString(sum256[:]), subjects[c.UploadName].Digest.SHA256)
		require.Equal(t, hex.EncodeToString(sum512[:]), subjects[c.UploadName].Digest.SHA512)
		require.Equal(t, int64(len(rawBytes)), byName[c.UploadName].Size)
	}

	// Canonical JSON round-trip, JSON Schema validation, and Go validator check.
	canonical, err := stmt.CanonicalJSON()
	require.NoError(t, err)
	require.Contains(t, string(canonical), `"published_at":"2026-04-10T18:30:00Z"`)

	schemaBytes, err := os.ReadFile(filepath.Join("testdata", "release-v1.json"))
	require.NoError(t, err)
	schema, err := validator.CompileString("release-v1.json", string(schemaBytes))
	require.NoError(t, err)
	var doc any
	require.NoError(t, json.Unmarshal(canonical, &doc))
	require.NoError(t, schema.Validate(doc))

	var decoded upstream.Statement
	require.NoError(t, json.Unmarshal(canonical, &decoded))
	require.NoError(t, decoded.Validate())
}

func TestArchiveEntryPathWithRealWriter(t *testing.T) {
	for name, tt := range map[string]struct {
		wrap, binary string
		backslash    bool
	}{
		"plain":                      {binary: "tool"},
		"wrap directory":             {wrap: "tools/bin", binary: "tool"},
		"binary in a directory":      {wrap: "tools", binary: "bin/tool"},
		"backslash in the wrap":      {wrap: `tools\bin`, binary: "tool", backslash: true},
		"backslash in the binary":    {wrap: "tools", binary: `bin\tool`, backslash: true},
		"backslash without wrapping": {binary: `bin\tool`, backslash: true},
	} {
		t.Run(name, func(t *testing.T) {
			dist := t.TempDir()
			binPath := writeTempFile(t, dist, "tool", []byte("tool"))
			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Archives: []config.Archive{{
					ID:              "tool",
					IDs:             []string{"tool"},
					Formats:         []string{"tar.gz"},
					NameTemplate:    "tool_{{ .Os }}_{{ .Arch }}",
					WrapInDirectory: tt.wrap,
				}},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Type: artifact.Binary, Name: tt.binary, Path: binPath,
				Goos: "darwin", Goarch: "arm64", Goarm64: "v8.0",
				GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
				Extra:   map[string]any{artifact.ExtraID: "tool", artifact.ExtraBuilder: "go"},
			})

			require.NoError(t, archive.Pipe{}.Default(ctx))
			require.NoError(t, archive.Pipe{}.Run(ctx))

			outputs := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, outputs, 1)
			entries := testlib.LsArchive(t, outputs[0].Path, "tar.gz")
			require.Len(t, entries, 1)
			entry := entries[0]

			prepared, err := PrepareStatement([]StatementCandidate{{
				Artifact:    outputs[0],
				UploadName:  outputs[0].Name,
				DownloadURL: "https://example.com/" + outputs[0].Name,
			}})
			if runtime.GOOS != "windows" {
				require.Equal(t, tt.backslash, strings.Contains(entry, `\`))
			}
			if strings.Contains(entry, `\`) {
				require.ErrorContains(t, err, "cannot contain a backslash")
				require.ErrorContains(t, err, outputs[0].Name)
				return
			}
			require.NoError(t, err)
			stmt, err := BuildStatement(StatementMetadata{
				Project: "example.com/tool",
				Version: "1.0.0",
				Now:     func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
			}, prepared, fixtureIdentity())
			require.NoError(t, err)
			require.Equal(t, []upstream.Bin{upstream.NewBin(entry)}, stmt.Predicate.Artifacts[0].Bin)
		})
	}
}

func TestPrepareStatementStableOrdering(t *testing.T) {
	dir := t.TempDir()
	a1 := makeArchiveArtifact(t, dir, "z_linux_amd64.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, []byte("one"))
	a2 := makeArchiveArtifact(t, dir, "a_darwin_arm64.tar.gz", "tar.gz", "tool", "darwin", artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"}, []byte("two"))
	a3 := makeRawArtifact(t, dir, "m_windows_amd64.exe", "tool.exe", "windows", artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, []byte("three"))

	c1 := []StatementCandidate{
		{Artifact: a1, UploadName: a1.Name, DownloadURL: "https://example.com/" + a1.Name},
		{Artifact: a2, UploadName: a2.Name, DownloadURL: "https://example.com/" + a2.Name},
		{Artifact: a3, UploadName: a3.Name, DownloadURL: "https://example.com/" + a3.Name},
	}
	c2 := []StatementCandidate{c1[2], c1[0], c1[1]}

	p1, err := PrepareStatement(c1)
	require.NoError(t, err)
	p2, err := PrepareStatement(c2)
	require.NoError(t, err)

	meta := StatementMetadata{
		Project: "example.com/tool",
		Version: "1.0.0",
		Now:     func() time.Time { return time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC) },
	}
	s1, err := BuildStatement(meta, p1, fixtureIdentity())
	require.NoError(t, err)
	s2, err := BuildStatement(meta, p2, fixtureIdentity())
	require.NoError(t, err)

	j1, err := s1.CanonicalJSON()
	require.NoError(t, err)
	j2, err := s2.CanonicalJSON()
	require.NoError(t, err)
	require.Equal(t, string(j1), string(j2))
	require.Equal(t, []string{"a_darwin_arm64.tar.gz", "m_windows_amd64.exe", "z_linux_amd64.tar.gz"}, []string{
		s1.Predicate.Artifacts[0].Name,
		s1.Predicate.Artifacts[1].Name,
		s1.Predicate.Artifacts[2].Name,
	})
}

func TestPrepareStatementEmptyForMetaAndLibraryOnly(t *testing.T) {
	dir := t.TempDir()
	metaArt := &artifact.Artifact{
		Type:  artifact.UploadableArchive,
		Name:  "docs.tar.gz",
		Path:  writeTempFile(t, dir, "docs.tar.gz", []byte("docs")),
		Extra: map[string]any{artifact.ExtraFormat: "tar.gz"},
	}
	libArt := &artifact.Artifact{
		Type:  artifact.UploadableBinary,
		Name:  "libtool.a",
		Path:  writeTempFile(t, dir, "libtool.a", []byte("lib")),
		Extra: map[string]any{artifact.ExtraFormat: "binary"},
	}

	prepared, err := PrepareStatement([]StatementCandidate{
		{Artifact: metaArt, UploadName: metaArt.Name, DownloadURL: "https://example.com/docs.tar.gz"},
		{Artifact: libArt, UploadName: libArt.Name, DownloadURL: "https://example.com/libtool.a"},
	})
	require.NoError(t, err)
	require.True(t, prepared.Empty())

	_, err = BuildStatement(StatementMetadata{
		Project: "example.com/tool",
		Version: "1.0.0",
	}, prepared, fixtureIdentity())
	require.ErrorContains(t, err, "no artifacts")
}

func TestPrepareStatementGoTargets(t *testing.T) {
	dir := t.TempDir()

	for name, tt := range map[string]struct {
		goos        string
		target      artifact.GoTarget
		wantArch    string
		wantVariant string
		wantErr     string
	}{
		// Baseline targets omit variant.
		"amd64 v1":          {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, wantArch: "x86_64"},
		"amd64 default":     {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64"}, wantArch: "x86_64"},
		"arm64 v8.0":        {goos: "darwin", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"}, wantArch: "aarch64"},
		"arm64 default":     {goos: "darwin", target: artifact.GoTarget{GOARCH: "arm64"}, wantArch: "aarch64"},
		"386 sse2":          {goos: "windows", target: artifact.GoTarget{GOARCH: "386", GO386: "sse2"}, wantArch: "i686"},
		"386 default":       {goos: "windows", target: artifact.GoTarget{GOARCH: "386"}, wantArch: "i686"},
		"arm 7 hardfloat":   {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "hardfloat"}, wantArch: "armv7"},
		"arm 7 inline hard": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7,hardfloat"}, wantArch: "armv7"},
		"arm 6 default":     {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "6"}, wantArch: "armv6"},
		"arm 5 default":     {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5"}, wantArch: "armv5"},
		"arm 5 softfloat":   {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5", FloatABI: "softfloat"}, wantArch: "armv5"},
		"arm 5 inline soft": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5,softfloat"}, wantArch: "armv5"},
		"ppc64 power8":      {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64", GOPPC64: "power8"}, wantArch: "powerpc64"},
		"ppc64le power8":    {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64le", GOPPC64: "power8"}, wantArch: "powerpc64le"},
		"riscv64 rva20u64":  {goos: "linux", target: artifact.GoTarget{GOARCH: "riscv64", GORISCV64: "rva20u64"}, wantArch: "riscv64"},
		"mips hardfloat":    {goos: "linux", target: artifact.GoTarget{GOARCH: "mips", GOMIPS: "hardfloat"}, wantArch: "mips"},
		"mipsle hardfloat":  {goos: "linux", target: artifact.GoTarget{GOARCH: "mipsle", GOMIPS: "hardfloat"}, wantArch: "mipsel"},
		"mips64 default":    {goos: "linux", target: artifact.GoTarget{GOARCH: "mips64"}, wantArch: "mips64"},
		"mips64le default":  {goos: "linux", target: artifact.GoTarget{GOARCH: "mips64le"}, wantArch: "mips64el"},
		"s390x":             {goos: "linux", target: artifact.GoTarget{GOARCH: "s390x"}, wantArch: "s390x"},
		"loong64":           {goos: "linux", target: artifact.GoTarget{GOARCH: "loong64"}, wantArch: "loongarch64"},

		// Explicit non-baseline variants.
		"goamd64 v2":              {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v2"}, wantArch: "x86_64", wantVariant: "v2"},
		"goamd64 v3":              {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}, wantArch: "x86_64", wantVariant: "v3"},
		"goamd64 v4":              {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v4"}, wantArch: "x86_64", wantVariant: "v4"},
		"go386 softfloat":         {goos: "linux", target: artifact.GoTarget{GOARCH: "386", GO386: "softfloat"}, wantArch: "i686", wantVariant: "softfloat"},
		"arm 6 inline softfloat":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "6,softfloat"}, wantArch: "armv6", wantVariant: "softfloat"},
		"arm 6 split softfloat":   {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "6", FloatABI: "softfloat"}, wantArch: "armv6", wantVariant: "softfloat"},
		"arm 7 split softfloat":   {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "softfloat"}, wantArch: "armv7", wantVariant: "softfloat"},
		"arm 7 matching inline":   {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7,softfloat", FloatABI: "softfloat"}, wantArch: "armv7", wantVariant: "softfloat"},
		"goarm64 v8.0 lse":        {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0,lse"}, wantArch: "aarch64", wantVariant: "v8.0-lse"},
		"goarm64 v8.0 crypto lse": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0,crypto,lse"}, wantArch: "aarch64", wantVariant: "v8.0-lse-crypto"},
		"goarm64 v8.2 lse crypto": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2,lse,crypto"}, wantArch: "aarch64", wantVariant: "v8.2-lse-crypto"},
		"goarm64 v8.2 crypto lse": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2,crypto,lse"}, wantArch: "aarch64", wantVariant: "v8.2-lse-crypto"},
		"goarm64 v9.0":            {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v9.0"}, wantArch: "aarch64", wantVariant: "v9.0"},
		"goarm64 v9.5 crypto":     {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v9.5,crypto"}, wantArch: "aarch64", wantVariant: "v9.5-crypto"},
		"goppc64 power9":          {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64le", GOPPC64: "power9"}, wantArch: "powerpc64le", wantVariant: "power9"},
		"goppc64 power10":         {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64", GOPPC64: "power10"}, wantArch: "powerpc64", wantVariant: "power10"},
		"goriscv64 rva22u64":      {goos: "linux", target: artifact.GoTarget{GOARCH: "riscv64", GORISCV64: "rva22u64"}, wantArch: "riscv64", wantVariant: "rva22u64"},
		"goriscv64 rva23u64":      {goos: "linux", target: artifact.GoTarget{GOARCH: "riscv64", GORISCV64: "rva23u64"}, wantArch: "riscv64", wantVariant: "rva23u64"},
		"gomips softfloat":        {goos: "linux", target: artifact.GoTarget{GOARCH: "mipsle", GOMIPS: "softfloat"}, wantArch: "mipsel", wantVariant: "softfloat"},
		"gomips64 softfloat":      {goos: "linux", target: artifact.GoTarget{GOARCH: "mips64le", GOMIPS: "softfloat"}, wantArch: "mips64el", wantVariant: "softfloat"},

		// Rejections.
		"unknown goos":            {goos: "bogus", target: artifact.GoTarget{GOARCH: "amd64"}, wantErr: "unsupported GOOS"},
		"js goos":                 {goos: "js", target: artifact.GoTarget{GOARCH: "wasm"}, wantErr: "unsupported GOOS"},
		"wasip1 goos":             {goos: "wasip1", target: artifact.GoTarget{GOARCH: "wasm"}, wantErr: "unsupported GOOS"},
		"wasm goarch":             {goos: "linux", target: artifact.GoTarget{GOARCH: "wasm"}, wantErr: "unsupported GOARCH"},
		"universal without proof": {goos: "darwin", target: artifact.GoTarget{GOARCH: "all"}, wantErr: "universal binary has no recorded slice metadata"},
		"linux goarch all":        {goos: "linux", target: artifact.GoTarget{GOARCH: "all"}, wantErr: `universal binary requires GOOS "darwin"`},
		"unknown goarch":          {goos: "linux", target: artifact.GoTarget{GOARCH: "sparc64"}, wantErr: "unsupported GOARCH"},
		"unknown goamd64":         {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v5"}, wantErr: "unsupported GOAMD64"},
		"unknown go386":           {goos: "linux", target: artifact.GoTarget{GOARCH: "386", GO386: "387"}, wantErr: "unsupported GO386"},
		"missing explicit goarm":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm"}, wantErr: "GOARM must be set explicitly"},
		"arm 5 hardfloat inline":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5,hardfloat"}, wantErr: `unsupported GOARM "5" with float ABI "hardfloat"`},
		"arm 5 hardfloat split":   {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5", FloatABI: "hardfloat"}, wantErr: `unsupported GOARM "5" with float ABI "hardfloat"`},
		"arm conflicting abi":     {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7,softfloat", FloatABI: "hardfloat"}, wantErr: "conflicting GOARM"},
		"arm unknown abi":         {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "gnueabi"}, wantErr: "unsupported ARM float ABI"},
		"arm unknown inline abi":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7,bogus"}, wantErr: "unsupported GOARM"},
		"goarm64 invalid base":    {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v9.6"}, wantErr: "unsupported GOARM64"},
		"goarm64 unknown feature": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2,sve"}, wantErr: "unsupported GOARM64"},
		"goarm64 dup feature":     {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2,lse,lse"}, wantErr: "duplicate GOARM64 feature"},
		"unknown goppc64":         {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64le", GOPPC64: "power11"}, wantErr: "unsupported GOPPC64"},
		"unknown goriscv64":       {goos: "linux", target: artifact.GoTarget{GOARCH: "riscv64", GORISCV64: "rva24u64"}, wantErr: "unsupported GORISCV64"},
		"unknown gomips":          {goos: "linux", target: artifact.GoTarget{GOARCH: "mipsle", GOMIPS: "bogus"}, wantErr: "unsupported GOMIPS"},
		"mismatched target field": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOAMD64: "v1"}, wantErr: "unexpected GOAMD64"},
		"abi on non-arm":          {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", FloatABI: "softfloat"}, wantErr: "unexpected FloatABI"},
	} {
		t.Run(name, func(t *testing.T) {
			a := makeArchiveArtifact(t, dir, "tool.tar.gz", "tar.gz", "tool", tt.goos, tt.target, []byte("x"))
			prepared, err := PrepareStatement([]StatementCandidate{{
				Artifact:    a,
				UploadName:  a.Name,
				DownloadURL: "https://example.com/tool.tar.gz",
			}})
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, prepared.inputs, 1)
			require.Equal(t, tt.wantArch, prepared.inputs[0].Artifact.Arch)
			require.Equal(t, tt.wantVariant, prepared.inputs[0].Artifact.Variant)
		})
	}
}

func TestPrepareStatementErrors(t *testing.T) {
	dir := t.TempDir()
	valid := func(name string) *artifact.Artifact {
		return makeArchiveArtifact(t, dir, name, "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, []byte("data"))
	}

	t.Run("unsupported reason propagated with asset name", func(t *testing.T) {
		a := valid("multi.tar.gz")
		a.ArchiveOutput = &artifact.ArchiveOutput{UnsupportedReason: "archive mixes executable and non-executable build artifacts"}
		_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/multi.tar.gz"}})
		require.ErrorContains(t, err, "multi.tar.gz")
		require.ErrorContains(t, err, "mixes")
	})

	t.Run("non-nil ArchiveOutput with empty members rejected", func(t *testing.T) {
		a := valid("empty.tar.gz")
		a.ArchiveOutput = &artifact.ArchiveOutput{}
		_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/empty.tar.gz"}})
		require.ErrorContains(t, err, "empty.tar.gz")
		require.ErrorContains(t, err, "no executable members")
	})

	t.Run("unsupported formats rejected", func(t *testing.T) {
		for _, format := range []string{"tar.bz2", "tbz", "tbz2", "zst", "bz2", "7z", "none", ""} {
			a := makeArchiveArtifact(t, dir, "tool."+format, format, "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
			_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: "tool.bin", DownloadURL: "https://example.com/tool.bin"}})
			require.ErrorContains(t, err, "unsupported archive format", "format %q should fail", format)
		}
	})

	t.Run("format aliases collide on canonical selector and keep upload names", func(t *testing.T) {
		for _, pair := range [][3]string{
			{"tar.gz", "tgz", "tar.gz"},
			{"tar.xz", "txz", "tar.xz"},
			{"tar.zst", "tzst", "tar.zst"},
		} {
			a1 := makeArchiveArtifact(t, dir, "tool."+pair[0], pair[0], "tool", "linux", artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, []byte("a"))
			a2 := makeArchiveArtifact(t, dir, "tool."+pair[1], pair[1], "tool", "linux", artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, []byte("b"))
			_, err := PrepareStatement([]StatementCandidate{
				{Artifact: a1, UploadName: a1.Name, DownloadURL: "https://example.com/" + a1.Name},
				{Artifact: a2, UploadName: a2.Name, DownloadURL: "https://example.com/" + a2.Name},
			})
			require.ErrorContains(t, err, "duplicate install selector")
			require.ErrorContains(t, err, "format "+pair[2])
			require.ErrorContains(t, err, a1.Name)
			require.ErrorContains(t, err, a2.Name)
		}
	})

	t.Run("swapped GOARM64 feature order collides on canonical variant", func(t *testing.T) {
		a1 := makeArchiveArtifact(t, dir, "a.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2,lse,crypto"}, []byte("a"))
		a2 := makeArchiveArtifact(t, dir, "b.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2,crypto,lse"}, []byte("b"))
		_, err := PrepareStatement([]StatementCandidate{
			{Artifact: a1, UploadName: a1.Name, DownloadURL: "https://example.com/a.tar.gz"},
			{Artifact: a2, UploadName: a2.Name, DownloadURL: "https://example.com/b.tar.gz"},
		})
		require.ErrorContains(t, err, "duplicate install selector")
		require.ErrorContains(t, err, "v8.2-lse-crypto")
		require.ErrorContains(t, err, "a.tar.gz")
		require.ErrorContains(t, err, "b.tar.gz")
	})

	t.Run("bare format rejects multiple members defensively", func(t *testing.T) {
		for _, format := range []string{"gz", "xz"} {
			a := makeArchiveArtifact(t, dir, "tool."+format, format, "tool1", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
			a.ArchiveOutput.Members = []artifact.ArchiveMember{
				{RawBasename: "tool1", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64"}},
				{RawBasename: "tool2", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64"}},
			}
			_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/" + a.Name}})
			require.ErrorContains(t, err, "requires exactly 1 executable")
		}
	})

	t.Run("multi-executable homogeneous container succeeds and sorts bins deterministically", func(t *testing.T) {
		a := makeArchiveArtifact(t, dir, "suite.tar.gz", "tar.gz", "z", "linux", artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}, []byte("suite"))
		a.ArchiveOutput.Members = []artifact.ArchiveMember{
			{EntryName: "suite/bin/zeta", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}},
			{EntryName: "suite/bin/alpha", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}},
		}
		prepared, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/suite.tar.gz"}})
		require.NoError(t, err)
		require.Equal(t, []upstream.Bin{
			{Path: "suite/bin/alpha", Name: "alpha"},
			{Path: "suite/bin/zeta", Name: "zeta"},
		}, prepared.inputs[0].Artifact.Bin)
	})

	t.Run("multi-executable duplicate path or ambiguous command name rejected", func(t *testing.T) {
		cases := map[string]struct {
			goos    string
			entries []string
			wantErr string
		}{
			"duplicate exact path":   {goos: "linux", entries: []string{"bin/tool", "bin/tool"}, wantErr: "duplicate archive entry"},
			"duplicate command name": {goos: "linux", entries: []string{"a/tool", "b/tool"}, wantErr: "duplicate command name"},
			"exe suffix collision":   {goos: "linux", entries: []string{"a/tool", "b/tool.exe"}, wantErr: "duplicate command name"},
			"windows case folding":   {goos: "windows", entries: []string{"a/Tool.exe", "b/tool.exe"}, wantErr: "duplicate command name"},
		}
		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				a := makeArchiveArtifact(t, dir, "dup.tar.gz", "tar.gz", "x", tc.goos, artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
				a.ArchiveOutput.Members = []artifact.ArchiveMember{
					{EntryName: tc.entries[0], GOOS: tc.goos, Target: artifact.GoTarget{GOARCH: "amd64"}},
					{EntryName: tc.entries[1], GOOS: tc.goos, Target: artifact.GoTarget{GOARCH: "amd64"}},
				}
				_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/dup.tar.gz"}})
				require.ErrorContains(t, err, tc.wantErr)
			})
		}
	})

	t.Run("heterogeneous multi-executable container rejected in both orders", func(t *testing.T) {
		mismatches := map[string][2]artifact.ArchiveMember{
			"os": {
				{EntryName: "a", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}},
				{EntryName: "b", GOOS: "darwin", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}},
			},
			"arch": {
				{EntryName: "a", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}},
				{EntryName: "b", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"}},
			},
			"cpu variant": {
				{EntryName: "a", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}},
				{EntryName: "b", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}},
			},
			"arm float abi": {
				{EntryName: "a", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "hardfloat"}},
				{EntryName: "b", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "softfloat"}},
			},
		}
		for name, pair := range mismatches {
			for _, reversed := range []bool{false, true} {
				t.Run(name, func(t *testing.T) {
					members := []artifact.ArchiveMember{pair[0], pair[1]}
					if reversed {
						members = []artifact.ArchiveMember{pair[1], pair[0]}
					}
					a := makeArchiveArtifact(t, dir, "mixed.tar.gz", "tar.gz", "a", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
					a.ArchiveOutput.Members = members
					_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/mixed.tar.gz"}})
					require.ErrorContains(t, err, "mismatched targets")
					require.ErrorContains(t, err, `"a"`)
					require.ErrorContains(t, err, `"b"`)
				})
			}
		}
	})

	t.Run("unsafe archive entry paths rejected", func(t *testing.T) {
		for _, bad := range []string{
			"",
			"/tool",
			"C:/tool",
			"../tool",
			"a/../tool",
			"./tool",
			"a//tool",
			"bin/",
			`bin\tool`,
			"tool\x00",
		} {
			a := makeArchiveArtifact(t, dir, "bad.tar.gz", "tar.gz", bad, "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
			_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/bad.tar.gz"}})
			require.Error(t, err, "entry %q should fail", bad)
			require.ErrorContains(t, err, "bad.tar.gz")
		}
	})

	t.Run("unsafe raw basenames rejected", func(t *testing.T) {
		for _, bad := range []string{"", ".", "..", "bin/tool", `bin\tool`, "C:tool", ".exe", "tool\n"} {
			a := makeRawArtifact(t, dir, "tool_linux_amd64", bad, "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
			_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/tool_linux_amd64"}})
			require.Error(t, err, "raw basename %q should fail", bad)
			require.ErrorContains(t, err, "tool_linux_amd64")
		}
	})

	t.Run("invalid download URLs rejected with asset name", func(t *testing.T) {
		a := valid("tool.tar.gz")
		for _, badURL := range []string{
			"",
			"http://example.com/tool.tar.gz",
			"ftp://example.com/tool.tar.gz",
			"file:///tmp/tool.tar.gz",
			"https:opaque/tool.tar.gz",
			"relative/tool.tar.gz",
			"https://user:secret-pass@example.com/tool.tar.gz",
			"https://secret-token@example.com/tool.tar.gz",
			"https://user:secret-pass@example.com/%zz",
			"https://user:secret-pass@example.com/tool.tar.gz\n",
			"https:///no-host.tar.gz",
			"https://:443/no-host.tar.gz",
			"https://example.com/tool.tar.gz#frag",
			"https://example.com/tool.tar.gz#",
			"https://example.com/tool name.tar.gz",
			`https://example.com/tool\name.tar.gz`,
			"https://example.com/%2G/tool.tar.gz",
			"https://example.com/tool.tar.gz?token=secret-query&bad=%ZZ",
		} {
			_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: badURL}})
			require.Error(t, err, "url %q should fail", badURL)
			require.ErrorContains(t, err, "tool.tar.gz")
			require.NotContains(t, err.Error(), "secret-pass")
			require.NotContains(t, err.Error(), "secret-token")
			require.NotContains(t, err.Error(), "secret-query")
		}
	})

	t.Run("preserves exact HTTPS download URL with query and escapes", func(t *testing.T) {
		a := valid("tool.tar.gz")
		wantURL := "https://mirror.example.com/v1.0%2Fsub/tool.tar.gz?sig=abc%2B123&v=1"
		prepared, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: wantURL}})
		require.NoError(t, err)
		stmt, err := BuildStatement(StatementMetadata{
			Project:      "github.com/acme/tools",
			Version:      "1.2.3",
			SourceRemote: "https://github.com/acme/tools",
			SourceCommit: "0123456789abcdef0123456789abcdef01234567",
			SourceTag:    "v1.2.3",
		}, prepared, upstream.Identity{
			Scheme: "sigstore-oidc",
			KeyID:  "https://github.com/acme/tools/.github/workflows/release.yml@refs/tags/v1.2.3",
			Issuer: "https://token.actions.githubusercontent.com",
		})
		require.NoError(t, err)
		require.Len(t, stmt.Predicate.Artifacts, 1)
		require.Equal(t, wantURL, stmt.Predicate.Artifacts[0].URL)
	})

	t.Run("duplicate download URL redacts query string", func(t *testing.T) {
		a1 := makeArchiveArtifact(t, dir, "a.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("a"))
		a2 := makeArchiveArtifact(t, dir, "b.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "arm64"}, []byte("b"))
		_, err := PrepareStatement([]StatementCandidate{
			{Artifact: a1, UploadName: a1.Name, DownloadURL: "https://mirror.example.com/same.tar.gz?token=super-secret"},
			{Artifact: a2, UploadName: a2.Name, DownloadURL: "https://mirror.example.com/same.tar.gz?token=super-secret"},
		})
		require.ErrorContains(t, err, "duplicate download URL")
		require.ErrorContains(t, err, "https://mirror.example.com/same.tar.gz?<redacted>")
		require.NotContains(t, err.Error(), "super-secret")
	})

	t.Run("missing and non-regular local files rejected with asset name", func(t *testing.T) {
		missing := valid("missing.tar.gz")
		missing.Path = filepath.Join(dir, "does-not-exist.tar.gz")
		_, err := PrepareStatement([]StatementCandidate{{Artifact: missing, UploadName: missing.Name, DownloadURL: "https://example.com/missing.tar.gz"}})
		require.ErrorIs(t, err, os.ErrNotExist)
		require.ErrorContains(t, err, "missing.tar.gz")

		dirArt := valid("dir.tar.gz")
		dirArt.Path = dir
		_, err = PrepareStatement([]StatementCandidate{{Artifact: dirArt, UploadName: dirArt.Name, DownloadURL: "https://example.com/dir.tar.gz"}})
		require.ErrorContains(t, err, "dir.tar.gz")
		require.ErrorContains(t, err, "not a regular file")
	})

	t.Run("duplicate name URL and selector rejected", func(t *testing.T) {
		a1 := valid("a.tar.gz")
		a2 := valid("b.tar.gz")

		_, err := PrepareStatement([]StatementCandidate{
			{Artifact: a1, UploadName: "same.tar.gz", DownloadURL: "https://example.com/1"},
			{Artifact: a2, UploadName: "same.tar.gz", DownloadURL: "https://example.com/2"},
		})
		require.ErrorContains(t, err, "duplicate artifact name")

		a3 := makeArchiveArtifact(t, dir, "c.tar.gz", "tar.gz", "tool", "darwin", artifact.GoTarget{GOARCH: "arm64"}, []byte("x"))
		_, err = PrepareStatement([]StatementCandidate{
			{Artifact: a1, UploadName: "a.tar.gz", DownloadURL: "https://example.com/same"},
			{Artifact: a3, UploadName: "c.tar.gz", DownloadURL: "https://example.com/same"},
		})
		require.ErrorContains(t, err, "duplicate download URL")

		_, err = PrepareStatement([]StatementCandidate{
			{Artifact: a1, UploadName: "a.tar.gz", DownloadURL: "https://example.com/1"},
			{Artifact: a2, UploadName: "b.tar.gz", DownloadURL: "https://example.com/2"},
		})
		require.ErrorContains(t, err, "duplicate install selector")
	})

	t.Run("different formats for same target allowed", func(t *testing.T) {
		aTar := makeArchiveArtifact(t, dir, "tool.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("tar"))
		aZip := makeArchiveArtifact(t, dir, "tool.zip", "zip", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("zip"))
		aRaw := makeRawArtifact(t, dir, "tool", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("raw"))
		prepared, err := PrepareStatement([]StatementCandidate{
			{Artifact: aTar, UploadName: aTar.Name, DownloadURL: "https://example.com/tool.tar.gz"},
			{Artifact: aZip, UploadName: aZip.Name, DownloadURL: "https://example.com/tool.zip"},
			{Artifact: aRaw, UploadName: aRaw.Name, DownloadURL: "https://example.com/tool"},
		})
		require.NoError(t, err)
		require.Len(t, prepared.inputs, 3)
	})
}

func TestBuildStatementVersionAndProvenance(t *testing.T) {
	dir := t.TempDir()
	a := makeArchiveArtifact(t, dir, "tool.tar.gz", "tar.gz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("payload"))
	prepared, err := PrepareStatement([]StatementCandidate{{
		Artifact:    a,
		UploadName:  a.Name,
		DownloadURL: "https://github.com/acme/tools/releases/download/v1.2/tool.tar.gz",
	}})
	require.NoError(t, err)

	fixed := func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) }

	t.Run("valid version spellings", func(t *testing.T) {
		for in, want := range map[string]string{
			"v1.2":               "1.2.0",
			"1.2":                "1.2.0",
			"v1.2-rc.1":          "1.2.0-rc.1",
			"v1.2.3":             "1.2.3",
			"1.2.3":              "1.2.3",
			"v1.2.3-rc.1+build5": "1.2.3-rc.1+build5",
		} {
			stmt, err := BuildStatement(StatementMetadata{
				Project:      "github.com/acme/tools",
				Version:      in,
				SourceRemote: "https://user:secret@github.com/acme/tools.git?foo=1#frag",
				SourceCommit: "0123456789abcdef0123456789abcdef01234567",
				SourceTag:    in,
				Now:          fixed,
			}, prepared, fixtureIdentity())
			require.NoError(t, err, in)
			require.Equal(t, want, stmt.Predicate.Version, in)
			require.Equal(t, &upstream.Source{
				Repo:   "https://github.com/acme/tools",
				Commit: "0123456789abcdef0123456789abcdef01234567",
				Tag:    in,
			}, stmt.Predicate.Source)
		}
	})

	t.Run("invalid version spellings rejected", func(t *testing.T) {
		for _, bad := range []string{"", "v1", "1", "01.2.3", "vv1.2.3", "1.2.3.4", "not-semver"} {
			_, err := BuildStatement(StatementMetadata{
				Project: "github.com/acme/tools",
				Version: bad,
				Now:     fixed,
			}, prepared, fixtureIdentity())
			require.ErrorContains(t, err, "invalid version", bad)
		}
	})

	t.Run("unknown source omitted and empty tag preserved", func(t *testing.T) {
		stmt, err := BuildStatement(StatementMetadata{
			Project:      "github.com/acme/tools",
			Version:      "1.2.3",
			SourceRemote: "/local/checkout",
			SourceCommit: "0123456789abcdef0123456789abcdef01234567",
			SourceTag:    "",
			Now:          fixed,
		}, prepared, fixtureIdentity())
		require.NoError(t, err)
		require.Nil(t, stmt.Predicate.Source)

		stmtWithRepoNoTag, err := BuildStatement(StatementMetadata{
			Project:      "github.com/acme/tools",
			Version:      "1.2.3",
			SourceRemote: "https://github.com/acme/tools.git",
			SourceCommit: "0123456789abcdef0123456789abcdef01234567",
			SourceTag:    "",
			Now:          fixed,
		}, prepared, fixtureIdentity())
		require.NoError(t, err)
		require.NotNil(t, stmtWithRepoNoTag.Predicate.Source)
		require.Empty(t, stmtWithRepoNoTag.Predicate.Source.Tag)
	})
}

func TestSourceRepo(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:acme/tool.git":                                   "https://github.com/acme/tool",
		"git@github.com:acme/tool.git?ref=main#top":                      "https://github.com/acme/tool",
		"https://github.com/acme/tool.git":                               "https://github.com/acme/tool",
		"https://github.com/acme/tool.git?token=secret#section":          "https://github.com/acme/tool",
		"ssh://git@github.com/acme/tool":                                 "https://github.com/acme/tool",
		"ssh://git@github.com:22/acme/tool":                              "https://github.com/acme/tool",
		"https://gitlab-ci-token:x@gitlab.com/a/b/tool.git":              "https://gitlab.com/a/b/tool",
		"http://user:pass@forge.example:8443/acme/tool.git?x=1#frag":     "http://forge.example:8443/acme/tool",
		"https://forge.example:9443/acme/tool.git":                       "https://forge.example:9443/acme/tool",
		"https://forge.example/acme/tool%23kit.git":                      "https://forge.example/acme/tool%23kit",
		"ssh://git@forge.example:22/acme/tool%23kit.git":                 "https://forge.example/acme/tool%23kit",
		"https://user:pass@forge.example/acme/tool%3Fkit.git?ref=1#frag": "https://forge.example/acme/tool%3Fkit",
		"":                  "",
		"/local/path":       "",
		"C:\\repo\\tool":    "",
		"file:///acme/tool": "",
	} {
		require.Equal(t, want, sourceRepo(in), in)
	}
}

func writeGoModule(t *testing.T, source string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/testmod\n\ngo 1.24\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644))
	return dir
}

func TestGoProducerToStatement(t *testing.T) {
	runPipeline := func(t *testing.T, src string, targetStr string, b config.Build) (PreparedStatement, error) {
		t.Helper()
		modDir := writeGoModule(t, src)
		dist := t.TempDir()
		b.ID = "tool"
		b.Dir = modDir
		b.Tool = "go"
		b.Command = "build"
		b.Main = "."

		target, err := golang.Default.Parse(targetStr)
		require.NoError(t, err)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist:   dist,
			Builds: []config.Build{b},
			Archives: []config.Archive{{
				ID:           "default",
				Formats:      []string{"tar.gz"},
				NameTemplate: "tool_1.0.0_{{ .Os }}_{{ .Arch }}",
			}},
		})

		outPath := filepath.Join(dist, targetStr, "tool")
		require.NoError(t, golang.Default.Build(ctx, b, build.Options{
			Target: target,
			Name:   "tool",
			Path:   outPath,
		}))
		require.NoError(t, archive.Pipe{}.Default(ctx))
		require.NoError(t, archive.Pipe{}.Run(ctx))

		archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
		require.Len(t, archives, 1)

		return PrepareStatement([]StatementCandidate{{
			Artifact:    archives[0],
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.0.0/" + archives[0].Name,
		}})
	}

	const mainSrc = "package main\n\nvar note string\n\nfunc main() { _ = note }\n"
	const nonMainSrc = "package lib\n\nfunc Exported() int { return 1 }\n"
	hostTarget := runtime.GOOS + "_" + runtime.GOARCH

	t.Run("default executable is described", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, "linux_amd64_v1", config.Build{
			Env: []string{"CGO_ENABLED=0"},
		})
		require.NoError(t, err)
		require.False(t, prepared.Empty())
	})

	t.Run("non-main package archive with no_main_check is rejected", func(t *testing.T) {
		_, err := runPipeline(t, nonMainSrc, "linux_amd64_v1", config.Build{
			NoMainCheck: true,
			Env:         []string{"CGO_ENABLED=0"},
		})
		require.ErrorContains(t, err, "output kind was not recorded")
	})

	t.Run("plugin buildmode is not advertised as a command", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("go -buildmode=plugin is not supported on windows")
		}
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Buildmode: "plugin",
			Env:       []string{"CGO_ENABLED=1"},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("GOFLAGS plugin buildmode is not advertised as a command", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("go -buildmode=plugin is not supported on windows")
		}
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Env: []string{"CGO_ENABLED=1", "GOFLAGS=-buildmode=plugin"},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("target override to c-archive is not advertised as a command", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Env: []string{"CGO_ENABLED=1"},
			BuildDetailsOverrides: []config.BuildDetailsOverride{{
				Goos:      runtime.GOOS,
				Goarch:    runtime.GOARCH,
				Buildmode: "c-archive",
			}},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("GOFLAGS c-archive buildmode is not advertised as a command", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Env: []string{"CGO_ENABLED=1", "GOFLAGS=-buildmode=c-archive"},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("quoted GOFLAGS c-archive buildmode is not advertised as a command", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Env: []string{"CGO_ENABLED=1", "GOFLAGS='-buildmode=c-archive'"},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("mid-field quote in GOFLAGS still recognizes c-archive buildmode", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Env: []string{"CGO_ENABLED=1", `GOFLAGS=-tags=release" -buildmode=c-archive`},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("adjacent quoted and unquoted GOFLAGS fields still recognize c-archive buildmode", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, hostTarget, config.Build{
			Env: []string{"CGO_ENABLED=1", "GOFLAGS='-tags=release'-buildmode=c-archive"},
		})
		require.NoError(t, err)
		require.True(t, prepared.Empty())
	})

	t.Run("quoted GOFLAGS ldflags containing -buildmode=c-archive still describes executable", func(t *testing.T) {
		prepared, err := runPipeline(t, mainSrc, "linux_amd64_v1", config.Build{
			Env: []string{"CGO_ENABLED=0", `GOFLAGS='-ldflags=-X "main.note=hello -buildmode=c-archive world"'`},
		})
		require.NoError(t, err)
		require.False(t, prepared.Empty())
	})
}

func TestSymlinkExecutableRejected(t *testing.T) {
	outsideTarget := filepath.Join(t.TempDir(), "outside-tool")
	require.NoError(t, os.WriteFile(outsideTarget, []byte("outside-binary"), 0o755))

	for _, format := range []string{"tar.gz", "zip"} {
		t.Run(format, func(t *testing.T) {
			dist := t.TempDir()
			linkPath := filepath.Join(dist, "tool")
			if err := os.Symlink(outsideTarget, linkPath); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("symlink creation unavailable on windows: %v", err)
				}
				require.NoError(t, err)
			}

			ctx := testctx.WrapWithCfg(t.Context(), config.Project{
				Dist: dist,
				Archives: []config.Archive{{
					ID:           "default",
					Formats:      []string{format},
					NameTemplate: "tool_1.0.0_linux_amd64",
				}},
			})
			ctx.Artifacts.Add(&artifact.Artifact{
				Type:    artifact.Binary,
				Name:    "tool",
				Path:    linkPath,
				Goos:    "linux",
				Goarch:  "amd64",
				Goamd64: "v1",
				GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
				Extra:   map[string]any{artifact.ExtraID: "default", artifact.ExtraBuilder: "go"},
			})

			require.NoError(t, archive.Pipe{}.Default(ctx))
			require.NoError(t, archive.Pipe{}.Run(ctx))

			archives := ctx.Artifacts.Filter(artifact.ByType(artifact.UploadableArchive)).List()
			require.Len(t, archives, 1)
			require.Equal(t, []string{"tool"}, testlib.LsArchive(t, archives[0].Path, format))

			_, err := PrepareStatement([]StatementCandidate{{
				Artifact:    archives[0],
				DownloadURL: "https://github.com/acme/tools/releases/download/v1.0.0/" + archives[0].Name,
			}})
			require.ErrorContains(t, err, "not a regular file")
		})
	}
}

func validateAgainstReleaseSchema(t *testing.T, stmt upstream.Statement) {
	t.Helper()
	canonical, err := stmt.CanonicalJSON()
	require.NoError(t, err)
	schemaBytes, err := os.ReadFile(filepath.Join("testdata", "release-v1.json"))
	require.NoError(t, err)
	schema, err := validator.CompileString("release-v1.json", string(schemaBytes))
	require.NoError(t, err)
	var doc any
	require.NoError(t, json.Unmarshal(canonical, &doc))
	require.NoError(t, schema.Validate(doc))
}

func makeMachO64Fixture(cpu macho.Cpu, subcpu uint32) []byte {
	buf := make([]byte, 64)
	binary.LittleEndian.PutUint32(buf[0:4], macho.Magic64)
	binary.LittleEndian.PutUint32(buf[4:8], uint32(cpu))
	binary.LittleEndian.PutUint32(buf[8:12], subcpu)
	binary.LittleEndian.PutUint32(buf[12:16], uint32(macho.TypeExec))
	return buf
}

func TestPrepareStatementUniversalBinary(t *testing.T) {
	amd64Bytes := makeMachO64Fixture(macho.CpuAmd64, 3)
	arm64Bytes := makeMachO64Fixture(macho.CpuArm64, 0)

	runUniversalPipeline := func(t *testing.T, replace bool, formats []string, reverseSlices bool) (upstream.Statement, []*artifact.Artifact) {
		t.Helper()
		dist := t.TempDir()
		amd64Dir := filepath.Join(dist, "amd64")
		arm64Dir := filepath.Join(dist, "arm64")
		require.NoError(t, os.MkdirAll(amd64Dir, 0o755))
		require.NoError(t, os.MkdirAll(arm64Dir, 0o755))
		amd64Path := writeTempFile(t, amd64Dir, "tool", amd64Bytes)
		arm64Path := writeTempFile(t, arm64Dir, "tool", arm64Bytes)

		ctx := testctx.WrapWithCfg(t.Context(), config.Project{
			Dist: dist,
			UniversalBinaries: []config.UniversalBinary{{
				ID:           "tool",
				IDs:          []string{"tool"},
				NameTemplate: "tool",
				Replace:      replace,
			}},
			Archives: []config.Archive{{
				ID:           "default",
				Formats:      formats,
				NameTemplate: "tool_1.2.3_{{ .Os }}_{{ .Arch }}",
			}},
		})

		s1 := &artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "tool",
			Path:    amd64Path,
			Goos:    "darwin",
			Goarch:  "amd64",
			Goamd64: "v1",
			GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
			Extra: map[string]any{
				artifact.ExtraID:      "tool",
				artifact.ExtraBinary:  "tool",
				artifact.ExtraBuilder: "go",
			},
		}
		s2 := &artifact.Artifact{
			Type:    artifact.Binary,
			Name:    "tool",
			Path:    arm64Path,
			Goos:    "darwin",
			Goarch:  "arm64",
			Goarm64: "v8.0",
			GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
			Extra: map[string]any{
				artifact.ExtraID:      "tool",
				artifact.ExtraBinary:  "tool",
				artifact.ExtraBuilder: "go",
			},
		}
		if reverseSlices {
			ctx.Artifacts.Add(s2)
			ctx.Artifacts.Add(s1)
		} else {
			ctx.Artifacts.Add(s1)
			ctx.Artifacts.Add(s2)
		}

		require.NoError(t, universalbinary.Pipe{}.Default(ctx))
		require.NoError(t, universalbinary.Pipe{}.Run(ctx))
		require.NoError(t, archive.Pipe{}.Default(ctx))
		require.NoError(t, archive.Pipe{}.Run(ctx))

		var candidates []StatementCandidate
		outs := ctx.Artifacts.Filter(artifact.Or(
			artifact.ByType(artifact.UploadableArchive),
			artifact.ByType(artifact.UploadableBinary),
		)).List()
		for _, out := range outs {
			candidates = append(candidates, StatementCandidate{
				Artifact:    out,
				UploadName:  out.Name,
				DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/" + out.Name,
			})
		}

		prepared, err := PrepareStatement(candidates)
		require.NoError(t, err)
		stmt, err := BuildStatement(StatementMetadata{
			Project:      "github.com/acme/tools",
			Version:      "1.2.3",
			SourceRemote: "https://github.com/acme/tools.git",
			SourceCommit: "0123456789abcdef0123456789abcdef01234567",
			SourceTag:    "v1.2.3",
			Now:          func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) },
		}, prepared, fixtureIdentity())
		require.NoError(t, err)
		validateAgainstReleaseSchema(t, stmt)
		return stmt, outs
	}

	t.Run("replace true tar.gz emits darwin universal artifact", func(t *testing.T) {
		stmt, _ := runUniversalPipeline(t, true, []string{"tar.gz"}, false)
		require.Len(t, stmt.Predicate.Artifacts, 1)
		got := stmt.Predicate.Artifacts[0]
		require.Equal(t, "darwin", got.OS)
		require.Empty(t, got.Arch)
		require.Empty(t, got.Variant)
		require.Equal(t, "tar.gz", got.Format)
		require.Equal(t, []upstream.Bin{{Path: "tool", Name: "tool"}}, got.Bin)
	})

	t.Run("replace true raw binary emits darwin universal raw artifact", func(t *testing.T) {
		stmt, _ := runUniversalPipeline(t, true, []string{"binary"}, true)
		require.Len(t, stmt.Predicate.Artifacts, 1)
		got := stmt.Predicate.Artifacts[0]
		require.Equal(t, "darwin", got.OS)
		require.Empty(t, got.Arch)
		require.Empty(t, got.Variant)
		require.Equal(t, "raw", got.Format)
		require.Equal(t, []upstream.Bin{{Path: "tool_1.2.3_darwin_all", Name: "tool"}}, got.Bin)
	})

	t.Run("replace false emits universal alongside per-arch artifacts", func(t *testing.T) {
		stmt, _ := runUniversalPipeline(t, false, []string{"tar.gz"}, false)
		require.Len(t, stmt.Predicate.Artifacts, 3)
		var selectors [][3]string
		for _, a := range stmt.Predicate.Artifacts {
			selectors = append(selectors, [3]string{a.OS, a.Arch, a.Variant})
		}
		require.ElementsMatch(t, [][3]string{
			{"darwin", "", ""},
			{"darwin", "x86_64", ""},
			{"darwin", "aarch64", ""},
		}, selectors)
	})

	t.Run("invalid universal slice metadata rejected", func(t *testing.T) {
		dir := t.TempDir()
		amd64Slice := artifact.UniversalSlice{
			Name:   "tool",
			CPU:    uint32(macho.CpuAmd64),
			SubCPU: 3,
			GOOS:   "darwin",
			Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
		}
		arm64Slice := artifact.UniversalSlice{
			Name:   "tool",
			CPU:    uint32(macho.CpuArm64),
			SubCPU: 0,
			GOOS:   "darwin",
			Target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"},
		}

		cases := map[string]struct {
			slices  []artifact.UniversalSlice
			wantErr string
		}{
			"only one slice": {
				slices:  []artifact.UniversalSlice{amd64Slice},
				wantErr: "must contain exactly 2 baseline darwin slices",
			},
			"goamd64 v3 slice": {
				slices: []artifact.UniversalSlice{
					{Name: "tool", CPU: uint32(macho.CpuAmd64), SubCPU: 3, GOOS: "darwin", Target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}},
					arm64Slice,
				},
				wantErr: "non-baseline GOAMD64",
			},
			"goarm64 v8.2 slice": {
				slices: []artifact.UniversalSlice{
					amd64Slice,
					{Name: "tool", CPU: uint32(macho.CpuArm64), SubCPU: 0, GOOS: "darwin", Target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.2"}},
				},
				wantErr: "non-baseline GOARM64",
			},
			"specialized arm64e subtype": {
				slices: []artifact.UniversalSlice{
					amd64Slice,
					{Name: "tool", CPU: uint32(macho.CpuArm64), SubCPU: 2, GOOS: "darwin", Target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"}},
				},
				wantErr: "unsupported Mach-O header",
			},
			"slice unsupported reason": {
				slices: []artifact.UniversalSlice{
					{Name: "tool", UnsupportedReason: "universal binary slice is not a Go executable"},
					arm64Slice,
				},
				wantErr: "not a Go executable",
			},
			"duplicate amd64 slices": {
				slices:  []artifact.UniversalSlice{amd64Slice, amd64Slice},
				wantErr: "duplicate darwin/amd64 slice",
			},
		}

		for name, tc := range cases {
			t.Run(name, func(t *testing.T) {
				a := makeArchiveArtifact(t, dir, "univ.tar.gz", "tar.gz", "tool", "darwin", artifact.GoTarget{GOARCH: "all"}, []byte("univ"))
				a.ArchiveOutput.Members[0].UniversalSlices = tc.slices
				_, err := PrepareStatement([]StatementCandidate{{
					Artifact:    a,
					UploadName:  a.Name,
					DownloadURL: "https://example.com/univ.tar.gz",
				}})
				require.ErrorContains(t, err, tc.wantErr)
			})
		}
	})
}

func TestBuildStatementFromRealLayer4Formats(t *testing.T) {
	dist := t.TempDir()
	b1Dir := filepath.Join(dist, "b1")
	b2Dir := filepath.Join(dist, "b2")
	b1BaseDir := filepath.Join(dist, "b1-base")
	b2BaseDir := filepath.Join(dist, "b2-base")
	for _, d := range []string{b1Dir, b2Dir, b1BaseDir, b2BaseDir} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	bin1 := writeTempFile(t, b1Dir, "tool-a", []byte("binary-a-v3"))
	bin2 := writeTempFile(t, b2Dir, "tool-b", []byte("binary-b-v3"))
	bin1Base := writeTempFile(t, b1BaseDir, "tool-a", []byte("binary-a-v1"))
	bin2Base := writeTempFile(t, b2BaseDir, "tool-b", []byte("binary-b-v1"))
	readme := writeTempFile(t, dist, "README.md", []byte("hello"))

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		Dist: dist,
		Archives: []config.Archive{
			{
				ID:              "containers",
				Formats:         []string{"tar", "tgz", "txz", "tzst", "zip"},
				NameTemplate:    "suite_1.2.3_{{ .Os }}_{{ .Arch }}_{{ .Amd64 }}",
				WrapInDirectory: "true",
				Files: []config.File{
					{Source: filepath.ToSlash(readme), StripParent: true},
				},
			},
			{
				ID:           "bare",
				IDs:          []string{"a"},
				Formats:      []string{"gz", "xz", "binary"},
				NameTemplate: "tool-a_1.2.3_{{ .Os }}_{{ .Arch }}_{{ .Amd64 }}",
			},
		},
	})
	for _, spec := range []struct {
		id, name, path, amd64 string
	}{
		{"a", "tool-a", bin1, "v3"},
		{"b", "tool-b", bin2, "v3"},
		{"a", "tool-a", bin1Base, "v1"},
		{"b", "tool-b", bin2Base, "v1"},
	} {
		ctx.Artifacts.Add(&artifact.Artifact{
			Type:    artifact.Binary,
			Name:    spec.name,
			Path:    spec.path,
			Goos:    "linux",
			Goarch:  "amd64",
			Goamd64: spec.amd64,
			GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
			Extra: map[string]any{
				artifact.ExtraID:      spec.id,
				artifact.ExtraBinary:  spec.name,
				artifact.ExtraBuilder: "go",
			},
		})
	}

	require.NoError(t, archive.Pipe{}.Default(ctx))
	require.NoError(t, archive.Pipe{}.Run(ctx))

	var candidates []StatementCandidate
	for _, out := range ctx.Artifacts.Filter(artifact.Or(
		artifact.ByType(artifact.UploadableArchive),
		artifact.ByType(artifact.UploadableBinary),
	)).List() {
		candidates = append(candidates, StatementCandidate{
			Artifact:    out,
			UploadName:  out.Name,
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/" + out.Name,
		})
	}
	require.Len(t, candidates, 16)

	prepared, err := PrepareStatement(candidates)
	require.NoError(t, err)
	stmt, err := BuildStatement(StatementMetadata{
		Project:      "github.com/acme/tools",
		Version:      "1.2.3",
		SourceRemote: "https://github.com/acme/tools.git",
		SourceCommit: "0123456789abcdef0123456789abcdef01234567",
		SourceTag:    "v1.2.3",
		Now:          func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) },
	}, prepared, fixtureIdentity())
	require.NoError(t, err)
	validateAgainstReleaseSchema(t, stmt)

	byName := make(map[string]upstream.Artifact, len(stmt.Predicate.Artifacts))
	for _, a := range stmt.Predicate.Artifacts {
		byName[a.Name] = a
		require.Equal(t, "linux", a.OS)
		require.Equal(t, "x86_64", a.Arch)
		if strings.Contains(a.Name, "_v3") {
			require.Equal(t, "v3", a.Variant, a.Name)
		} else {
			require.Empty(t, a.Variant, a.Name)
		}
	}

	for _, suffix := range []string{"v1", "v3"} {
		prefix := "suite_1.2.3_linux_amd64_" + suffix
		require.Equal(t, "tar", byName[prefix+".tar"].Format)
		require.Equal(t, "tar.gz", byName[prefix+".tgz"].Format)
		require.Equal(t, "tar.xz", byName[prefix+".txz"].Format)
		require.Equal(t, "tar.zst", byName[prefix+".tzst"].Format)
		require.Equal(t, "zip", byName[prefix+".zip"].Format)
		for _, ext := range []string{".tar", ".tgz", ".txz", ".tzst", ".zip"} {
			name := prefix + ext
			require.Equal(t, []upstream.Bin{
				{Path: prefix + "/tool-a", Name: "tool-a"},
				{Path: prefix + "/tool-b", Name: "tool-b"},
			}, byName[name].Bin, name)
		}

		barePrefix := "tool-a_1.2.3_linux_amd64_" + suffix
		require.Equal(t, "gz", byName[barePrefix+".gz"].Format)
		require.Equal(t, []upstream.Bin{{Path: barePrefix, Name: "tool-a"}}, byName[barePrefix+".gz"].Bin)
		require.Equal(t, "xz", byName[barePrefix+".xz"].Format)
		require.Equal(t, []upstream.Bin{{Path: barePrefix, Name: "tool-a"}}, byName[barePrefix+".xz"].Bin)
		require.Equal(t, "raw", byName[barePrefix].Format)
		require.Equal(t, []upstream.Bin{{Path: barePrefix, Name: "tool-a"}}, byName[barePrefix].Bin)
	}
}

func testStatementMetadata() StatementMetadata {
	return StatementMetadata{
		Project:      "github.com/acme/tools",
		Version:      "1.2.3",
		SourceRemote: "https://github.com/acme/tools.git",
		SourceCommit: "0123456789abcdef0123456789abcdef01234567",
		SourceTag:    "v1.2.3",
		Now:          func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) },
	}
}

func marshalArtifactMap(t *testing.T, stmt upstream.Statement) map[string]map[string]any {
	t.Helper()
	raw, err := json.Marshal(stmt)
	require.NoError(t, err)
	var doc struct {
		Predicate struct {
			Artifacts []map[string]any `json:"artifacts"`
		} `json:"predicate"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	out := make(map[string]map[string]any, len(doc.Predicate.Artifacts))
	for _, a := range doc.Predicate.Artifacts {
		out[a["name"].(string)] = a
	}
	return out
}

func TestLinuxLinkageEmissionAndJSON(t *testing.T) {
	dir := t.TempDir()
	candidates := []StatementCandidate{
		{
			Artifact: &artifact.Artifact{
				Type: artifact.UploadableArchive,
				Name: "tool_1.2.3_linux_amd64_static.tar.gz",
				Path: writeTempFile(t, dir, "tool_1.2.3_linux_amd64_static.tar.gz", []byte("static")),
				Extra: map[string]any{
					artifact.ExtraFormat: "tar.gz",
				},
				ArchiveOutput: &artifact.ArchiveOutput{
					Members: []artifact.ArchiveMember{{
						EntryName: "tool",
						GOOS:      "linux",
						Target:    artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
						LinuxRuntime: artifact.LinuxRuntime{
							Executable: true,
							GOARCH:     "amd64",
							Linkage:    artifact.LinuxLinkageStatic,
						},
					}},
				},
			},
			UploadName:  "tool_1.2.3_linux_amd64_static.tar.gz",
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/tool_1.2.3_linux_amd64_static.tar.gz",
		},
		{
			Artifact: &artifact.Artifact{
				Type: artifact.UploadableArchive,
				Name: "tool_1.2.3_linux_amd64_gnu.tar.gz",
				Path: writeTempFile(t, dir, "tool_1.2.3_linux_amd64_gnu.tar.gz", []byte("gnu")),
				Extra: map[string]any{
					artifact.ExtraFormat: "tar.gz",
				},
				ArchiveOutput: &artifact.ArchiveOutput{
					Members: []artifact.ArchiveMember{{
						EntryName: "tool",
						GOOS:      "linux",
						Target:    artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
						LinuxRuntime: artifact.LinuxRuntime{
							Executable:  true,
							GOARCH:      "amd64",
							Linkage:     artifact.LinuxLinkageDynamicGNU,
							Interpreter: "/lib64/ld-linux-x86-64.so.2",
						},
					}},
				},
			},
			UploadName:  "tool_1.2.3_linux_amd64_gnu.tar.gz",
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/tool_1.2.3_linux_amd64_gnu.tar.gz",
		},
		{
			Artifact: &artifact.Artifact{
				Type: artifact.UploadableBinary,
				Name: "tool_1.2.3_linux_amd64_musl",
				Path: writeTempFile(t, dir, "tool_1.2.3_linux_amd64_musl", []byte("musl")),
				Extra: map[string]any{
					artifact.ExtraFormat: "binary",
				},
				ArchiveOutput: &artifact.ArchiveOutput{
					Members: []artifact.ArchiveMember{{
						RawBasename: "tool",
						GOOS:        "linux",
						Target:      artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
						LinuxRuntime: artifact.LinuxRuntime{
							Executable:  true,
							GOARCH:      "amd64",
							Linkage:     artifact.LinuxLinkageDynamicMusl,
							Interpreter: "/lib/ld-musl-x86_64.so.1",
						},
					}},
				},
			},
			UploadName:  "tool_1.2.3_linux_amd64_musl",
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/tool_1.2.3_linux_amd64_musl",
		},
		{
			Artifact: &artifact.Artifact{
				Type: artifact.UploadableArchive,
				Name: "tool_1.2.3_linux_arm64_opaque.zip",
				Path: writeTempFile(t, dir, "tool_1.2.3_linux_arm64_opaque.zip", []byte("opaque")),
				Extra: map[string]any{
					artifact.ExtraFormat: "zip",
				},
				ArchiveOutput: &artifact.ArchiveOutput{
					Members: []artifact.ArchiveMember{{
						EntryName: "tool",
						GOOS:      "linux",
						Target:    artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"},
						LinuxRuntime: artifact.LinuxRuntime{
							Linkage: artifact.LinuxLinkageUnknown,
						},
					}},
				},
			},
			UploadName:  "tool_1.2.3_linux_arm64_opaque.zip",
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/tool_1.2.3_linux_arm64_opaque.zip",
		},
	}

	prepared, err := PrepareStatement(candidates)
	require.NoError(t, err)
	stmt, err := BuildStatement(testStatementMetadata(), prepared, fixtureIdentity())
	require.NoError(t, err)
	validateAgainstReleaseSchema(t, stmt)

	// Coexistence: static, gnu, and musl linux/amd64 all succeeded in the same statement.
	rawMap := marshalArtifactMap(t, stmt)

	staticJSON := rawMap["tool_1.2.3_linux_amd64_static.tar.gz"]
	_, hasLibc := staticJSON["libc"]
	require.False(t, hasLibc, "static artifact must omit libc")
	reqObj, ok := staticJSON["requires"].(map[string]any)
	require.True(t, ok, "static artifact must emit requires")
	libs, ok := reqObj["libs"].([]any)
	require.True(t, ok, "static artifact must emit requires.libs array")
	require.Empty(t, libs)

	gnuJSON := rawMap["tool_1.2.3_linux_amd64_gnu.tar.gz"]
	require.Equal(t, "gnu", gnuJSON["libc"])
	_, hasReq := gnuJSON["requires"]
	require.False(t, hasReq, "gnu artifact must omit requires")

	muslJSON := rawMap["tool_1.2.3_linux_amd64_musl"]
	require.Equal(t, "musl", muslJSON["libc"])
	_, hasReq = muslJSON["requires"]
	require.False(t, hasReq, "musl artifact must omit requires")

	opaqueJSON := rawMap["tool_1.2.3_linux_arm64_opaque.zip"]
	_, hasLibc = opaqueJSON["libc"]
	_, hasReq = opaqueJSON["requires"]
	require.False(t, hasLibc, "opaque artifact must omit libc")
	require.False(t, hasReq, "opaque artifact must omit requires")
}

func TestLinuxConflictingMembersRejectedInBothOrders(t *testing.T) {
	staticRT := artifact.LinuxRuntime{Executable: true, GOARCH: "amd64", Linkage: artifact.LinuxLinkageStatic}
	gnuRT := artifact.LinuxRuntime{Executable: true, GOARCH: "amd64", Linkage: artifact.LinuxLinkageDynamicGNU, Interpreter: "/lib64/ld-linux-x86-64.so.2"}
	muslRT := artifact.LinuxRuntime{Executable: true, GOARCH: "amd64", Linkage: artifact.LinuxLinkageDynamicMusl, Interpreter: "/lib/ld-musl-x86_64.so.1"}
	unknownRT := artifact.LinuxRuntime{Linkage: artifact.LinuxLinkageUnknown}

	pairs := []struct {
		name string
		a, b artifact.LinuxRuntime
	}{
		{"static_vs_gnu", staticRT, gnuRT},
		{"static_vs_musl", staticRT, muslRT},
		{"gnu_vs_musl", gnuRT, muslRT},
		{"unknown_vs_static", unknownRT, staticRT},
		{"unknown_vs_gnu", unknownRT, gnuRT},
		{"unknown_vs_musl", unknownRT, muslRT},
	}

	dir := t.TempDir()
	for _, tc := range pairs {
		for _, reversed := range []bool{false, true} {
			first, second := tc.a, tc.b
			suffix := "forward"
			if reversed {
				first, second = tc.b, tc.a
				suffix = "reversed"
			}
			t.Run(tc.name+"_"+suffix, func(t *testing.T) {
				cand := StatementCandidate{
					Artifact: &artifact.Artifact{
						Type:  artifact.UploadableArchive,
						Name:  "mixed.tar.gz",
						Path:  writeTempFile(t, dir, tc.name+"_"+suffix+".tar.gz", []byte("mixed")),
						Extra: map[string]any{artifact.ExtraFormat: "tar.gz"},
						ArchiveOutput: &artifact.ArchiveOutput{
							Members: []artifact.ArchiveMember{
								{EntryName: "a", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64"}, LinuxRuntime: first},
								{EntryName: "b", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64"}, LinuxRuntime: second},
							},
						},
					},
					UploadName:  "mixed.tar.gz",
					DownloadURL: "https://example.com/mixed.tar.gz",
				}
				_, err := PrepareStatement([]StatementCandidate{cand})
				require.Error(t, err)
				require.Contains(t, err.Error(), "conflicting runtime requirements")
			})
		}
	}
}

func TestLinuxValidationRejections(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name      string
		member    artifact.ArchiveMember
		wantError string
	}{
		{
			name: "ELF GOARCH mismatch",
			member: artifact.ArchiveMember{
				EntryName: "tool",
				GOOS:      "linux",
				Target:    artifact.GoTarget{GOARCH: "amd64"},
				LinuxRuntime: artifact.LinuxRuntime{
					Executable: true,
					GOARCH:     "arm64",
					Linkage:    artifact.LinuxLinkageStatic,
				},
			},
			wantError: "ELF architecture",
		},
		{
			name: "unsupported dynamic loader",
			member: artifact.ArchiveMember{
				EntryName: "tool",
				GOOS:      "linux",
				Target:    artifact.GoTarget{GOARCH: "amd64"},
				LinuxRuntime: artifact.LinuxRuntime{
					Executable:  true,
					GOARCH:      "amd64",
					Linkage:     artifact.LinuxLinkageDynamicUnsupported,
					Interpreter: "/lib/ld-uClibc.so.0",
				},
			},
			wantError: "unsupported Linux dynamic loader",
		},
		{
			name: "ARM hardfloat target with softfloat loader",
			member: artifact.ArchiveMember{
				EntryName: "tool",
				GOOS:      "linux",
				Target:    artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "hardfloat"},
				LinuxRuntime: artifact.LinuxRuntime{
					Executable:  true,
					GOARCH:      "arm",
					Linkage:     artifact.LinuxLinkageDynamicGNU,
					Interpreter: "/lib/ld-linux.so.3",
					ARMFloatABI: "softfloat",
				},
			},
			wantError: "ARM float ABI",
		},
		{
			name: "ARM softfloat target with hardfloat loader",
			member: artifact.ArchiveMember{
				EntryName: "tool",
				GOOS:      "linux",
				Target:    artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "softfloat"},
				LinuxRuntime: artifact.LinuxRuntime{
					Executable:  true,
					GOARCH:      "arm",
					Linkage:     artifact.LinuxLinkageDynamicGNU,
					Interpreter: "/lib/ld-linux-armhf.so.3",
					ARMFloatABI: "hardfloat",
				},
			},
			wantError: "ARM float ABI",
		},
		{
			name: "expected gnu libc conflicts with musl ELF",
			member: artifact.ArchiveMember{
				EntryName:    "tool",
				GOOS:         "linux",
				Target:       artifact.GoTarget{GOARCH: "amd64"},
				ExpectedLibc: "gnu",
				LinuxRuntime: artifact.LinuxRuntime{
					Executable:  true,
					GOARCH:      "amd64",
					Linkage:     artifact.LinuxLinkageDynamicMusl,
					Interpreter: "/lib/ld-musl-x86_64.so.1",
				},
			},
			wantError: "conflicts with target libc",
		},
		{
			name: "expected musl libc conflicts with gnu ELF",
			member: artifact.ArchiveMember{
				EntryName:    "tool",
				GOOS:         "linux",
				Target:       artifact.GoTarget{GOARCH: "amd64"},
				ExpectedLibc: "musl",
				LinuxRuntime: artifact.LinuxRuntime{
					Executable:  true,
					GOARCH:      "amd64",
					Linkage:     artifact.LinuxLinkageDynamicGNU,
					Interpreter: "/lib64/ld-linux-x86-64.so.2",
				},
			},
			wantError: "conflicts with target libc",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cand := StatementCandidate{
				Artifact: &artifact.Artifact{
					Type:          artifact.UploadableArchive,
					Name:          "tool.tar.gz",
					Path:          writeTempFile(t, dir, tc.name+".tar.gz", []byte("x")),
					Extra:         map[string]any{artifact.ExtraFormat: "tar.gz"},
					ArchiveOutput: &artifact.ArchiveOutput{Members: []artifact.ArchiveMember{tc.member}},
				},
				UploadName:  "tool.tar.gz",
				DownloadURL: "https://example.com/tool.tar.gz",
			}
			_, err := PrepareStatement([]StatementCandidate{cand})
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.wantError)
		})
	}
}

func TestLinuxSelectorDuplicateIncludesLibc(t *testing.T) {
	dir := t.TempDir()
	gnuRT := artifact.LinuxRuntime{Executable: true, GOARCH: "amd64", Linkage: artifact.LinuxLinkageDynamicGNU, Interpreter: "/lib64/ld-linux-x86-64.so.2"}
	c1 := StatementCandidate{
		Artifact: &artifact.Artifact{
			Type:  artifact.UploadableArchive,
			Name:  "a.tar.gz",
			Path:  writeTempFile(t, dir, "a.tar.gz", []byte("a")),
			Extra: map[string]any{artifact.ExtraFormat: "tar.gz"},
			ArchiveOutput: &artifact.ArchiveOutput{
				Members: []artifact.ArchiveMember{{EntryName: "tool", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64"}, LinuxRuntime: gnuRT}},
			},
		},
		UploadName:  "a.tar.gz",
		DownloadURL: "https://example.com/a.tar.gz",
	}
	c2 := StatementCandidate{
		Artifact: &artifact.Artifact{
			Type:  artifact.UploadableArchive,
			Name:  "b.tar.gz",
			Path:  writeTempFile(t, dir, "b.tar.gz", []byte("b")),
			Extra: map[string]any{artifact.ExtraFormat: "tar.gz"},
			ArchiveOutput: &artifact.ArchiveOutput{
				Members: []artifact.ArchiveMember{{EntryName: "tool", GOOS: "linux", Target: artifact.GoTarget{GOARCH: "amd64"}, LinuxRuntime: gnuRT}},
			},
		},
		UploadName:  "b.tar.gz",
		DownloadURL: "https://example.com/b.tar.gz",
	}
	_, err := PrepareStatement([]StatementCandidate{c1, c2})
	require.Error(t, err)
	require.Contains(t, err.Error(), "linux/x86_64/gnu")
}

func TestLinuxEndToEndUPXArchivePackslipAndExtraFiles(t *testing.T) {
	origWD, err := os.Getwd()
	require.NoError(t, err)
	folder := testlib.Mktmp(t)
	dist := filepath.Join(folder, "dist")
	require.NoError(t, os.MkdirAll(dist, 0o755))

	// Create a fake UPX script that overwrites the binary with a UPX-marked ELF.
	packedFixture := filepath.Join(t.TempDir(), "upx-packed")
	testlib.WriteELF(t, packedFixture, testlib.ELFOptions{
		GOARCH:       "amd64",
		IncludeText:  true,
		TrailerBytes: []byte("UPX!"),
	})
	upxScript := filepath.Join(t.TempDir(), "fake-upx")
	if runtime.GOOS == "windows" {
		upxScript += ".cmd"
		require.NoError(t, os.WriteFile(upxScript, []byte("@echo off\r\nset \"LAST=\"\r\nfor %%A in (%*) do set \"LAST=%%~A\"\r\ncopy /Y \""+packedFixture+"\" \"%LAST%\" >nul\r\n"), 0o755))
	} else {
		require.NoError(t, os.WriteFile(upxScript, []byte("#!/bin/sh\nset -e\nfor last; do :; done\ncp \""+packedFixture+"\" \"$last\"\n"), 0o755))
	}

	// ExtraFile containing a GNU ELF must NOT taint a static binary's archive.
	extraELF := filepath.Join(folder, "helper.elf")
	testlib.WriteDynamicELF(t, extraELF, "amd64", "/lib64/ld-linux-x86-64.so.2")

	staticBin := filepath.Join(dist, "tool_static", "tool")
	gnuBin := filepath.Join(dist, "tool_gnu", "tool")
	muslStaticBin := filepath.Join(dist, "tool_rust_musl", "tool")
	for _, p := range []string{staticBin, gnuBin, muslStaticBin} {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	}
	testlib.WriteStaticELF(t, staticBin, "amd64")
	testlib.WriteDynamicELF(t, gnuBin, "amd64", "/lib64/ld-linux-x86-64.so.2")
	testlib.WriteStaticELF(t, muslStaticBin, "amd64")

	ctx := testctx.WrapWithCfg(t.Context(), config.Project{
		ProjectName: "tool",
		Dist:        dist,
		UPXs: []config.UPX{{
			Enabled: "true",
			Binary:  upxScript,
			IDs:     []string{"gnu"},
		}},
		Archives: []config.Archive{
			{
				ID:           "static",
				IDs:          []string{"static"},
				Formats:      []string{"tar.gz"},
				NameTemplate: "tool_static_{{ .Os }}_{{ .Arch }}",
				Files: []config.File{{
					Source: "helper.elf",
				}},
			},
			{
				ID:           "gnu",
				IDs:          []string{"gnu"},
				Formats:      []string{"tar.gz"},
				NameTemplate: "tool_gnu_{{ .Os }}_{{ .Arch }}",
			},
			{
				ID:           "rust-musl",
				IDs:          []string{"rust-musl"},
				Formats:      []string{"binary"},
				NameTemplate: "tool_rust_musl_{{ .Os }}_{{ .Arch }}",
			},
		},
	})

	aStatic := &artifact.Artifact{
		Type:    artifact.Binary,
		Name:    "tool",
		Path:    staticBin,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
		Extra:   artifact.Extras{artifact.ExtraID: "static", artifact.ExtraBuilder: "go"},
	}
	base.RecordLinuxExecutable(aStatic)
	ctx.Artifacts.Add(aStatic)

	aGNU := &artifact.Artifact{
		Type:    artifact.Binary,
		Name:    "tool",
		Path:    gnuBin,
		Goos:    "linux",
		Goarch:  "amd64",
		Goamd64: "v1",
		GoBuild: &artifact.GoBuildOutput{OutputKind: artifact.GoOutputExecutable},
		Extra:   artifact.Extras{artifact.ExtraID: "gnu", artifact.ExtraBuilder: "go"},
	}
	base.RecordLinuxExecutable(aGNU)
	ctx.Artifacts.Add(aGNU)

	aRustMuslStatic := &artifact.Artifact{
		Type:   artifact.Binary,
		Name:   "tool",
		Path:   muslStaticBin,
		Goos:   "linux",
		Goarch: "amd64",
		Target: "x86_64-unknown-linux-musl",
		Extra:  artifact.Extras{artifact.ExtraID: "rust-musl", artifact.ExtraBuilder: "rust", "Abi": "musl"},
	}
	base.RecordLinuxExecutable(aRustMuslStatic)
	ctx.Artifacts.Add(aRustMuslStatic)

	require.NoError(t, upx.Pipe{}.Run(ctx))
	require.NoError(t, archive.Pipe{}.Default(ctx))
	require.NoError(t, archive.Pipe{}.Run(ctx))

	// Ensure internal Linux metadata never leaks into artifacts.json.
	artifactsJSON, err := json.Marshal(ctx.Artifacts.List())
	require.NoError(t, err)
	for _, forbidden := range []string{"LinuxExecutable", "LinuxRuntime", "ExpectedLibc", "PackedSHA256", "PackedRuntime", "OpaquePacked"} {
		require.NotContains(t, string(artifactsJSON), forbidden)
	}

	var candidates []StatementCandidate
	for _, out := range ctx.Artifacts.Filter(artifact.Or(
		artifact.ByType(artifact.UploadableArchive),
		artifact.ByType(artifact.UploadableBinary),
	)).List() {
		candidates = append(candidates, StatementCandidate{
			Artifact:    out,
			UploadName:  out.Name,
			DownloadURL: "https://github.com/acme/tools/releases/download/v1.2.3/" + out.Name,
		})
	}
	require.Len(t, candidates, 3)

	prepared, err := PrepareStatement(candidates)
	require.NoError(t, err)
	stmt, err := BuildStatement(testStatementMetadata(), prepared, fixtureIdentity())
	require.NoError(t, err)
	t.Chdir(origWD)
	validateAgainstReleaseSchema(t, stmt)

	rawMap := marshalArtifactMap(t, stmt)

	// Static Go archive (with GNU ExtraFile ignored) emits requires.libs: [] and no libc.
	staticObj := rawMap["tool_static_linux_amd64.tar.gz"]
	_, hasLibc := staticObj["libc"]
	require.False(t, hasLibc)
	require.Equal(t, []any{}, staticObj["requires"].(map[string]any)["libs"])

	// UPX-packed GNU Go archive still emits libc: "gnu" via SHA-256 handoff.
	gnuObj := rawMap["tool_gnu_linux_amd64.tar.gz"]
	require.Equal(t, "gnu", gnuObj["libc"])
	_, hasReq := gnuObj["requires"]
	require.False(t, hasReq)

	// Static Rust x86_64-unknown-linux-musl binary emits requires.libs: [] and no libc.
	rustObj := rawMap["tool_rust_musl_linux_amd64"]
	_, hasLibc = rustObj["libc"]
	require.False(t, hasLibc)
	require.Equal(t, []any{}, rustObj["requires"].(map[string]any)["libs"])
}
