package packslip

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/golang"
	"github.com/goreleaser/goreleaser/v2/internal/pipe/archive"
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
			EntryName: entryName,
			GOOS:      goos,
			Target:    target,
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
			RawBasename: rawBasename,
			GOOS:        goos,
			Target:      target,
		},
	}
}

func TestArchiveOutputExcludedFromJSON(t *testing.T) {
	a := artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: "tool_1.0.0_linux_amd64.tar.gz",
		ArchiveOutput: &artifact.ArchiveOutput{
			EntryName: "tool",
			GOOS:      "linux",
			Target:    artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"},
		},
	}
	raw, err := json.Marshal(a)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "ArchiveOutput")
	require.NotContains(t, string(raw), "EntryName")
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
		goos     string
		target   artifact.GoTarget
		wantArch string
		wantErr  string
	}{
		"amd64 v1":         {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v1"}, wantArch: "x86_64"},
		"arm64 v8.0":       {goos: "darwin", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v8.0"}, wantArch: "aarch64"},
		"386 sse2":         {goos: "windows", target: artifact.GoTarget{GOARCH: "386", GO386: "sse2"}, wantArch: "i686"},
		"arm 7 hardfloat":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "hardfloat"}, wantArch: "armv7"},
		"arm 6 default":    {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "6"}, wantArch: "armv6"},
		"arm 5 softfloat":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5", FloatABI: "softfloat"}, wantArch: "armv5"},
		"ppc64le power8":   {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64le", GOPPC64: "power8"}, wantArch: "powerpc64le"},
		"riscv64 rva20u64": {goos: "linux", target: artifact.GoTarget{GOARCH: "riscv64", GORISCV64: "rva20u64"}, wantArch: "riscv64"},
		"mips hardfloat":   {goos: "linux", target: artifact.GoTarget{GOARCH: "mips", GOMIPS: "hardfloat"}, wantArch: "mips"},
		"s390x":            {goos: "linux", target: artifact.GoTarget{GOARCH: "s390x"}, wantArch: "s390x"},
		"loong64":          {goos: "linux", target: artifact.GoTarget{GOARCH: "loong64"}, wantArch: "loongarch64"},

		"unknown goos":            {goos: "bogus", target: artifact.GoTarget{GOARCH: "amd64"}, wantErr: "unsupported GOOS"},
		"universal goarch all":    {goos: "darwin", target: artifact.GoTarget{GOARCH: "all"}, wantErr: "unsupported GOARCH"},
		"unknown goarch":          {goos: "linux", target: artifact.GoTarget{GOARCH: "sparc64"}, wantErr: "unsupported GOARCH"},
		"non-default goamd64 v3":  {goos: "linux", target: artifact.GoTarget{GOARCH: "amd64", GOAMD64: "v3"}, wantErr: "non-default GOAMD64"},
		"non-default goarm64 v9":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOARM64: "v9.0"}, wantErr: "non-default GOARM64"},
		"non-default go386":       {goos: "linux", target: artifact.GoTarget{GOARCH: "386", GO386: "softfloat"}, wantErr: "non-default GO386"},
		"missing explicit goarm":  {goos: "linux", target: artifact.GoTarget{GOARCH: "arm"}, wantErr: "GOARM must be set explicitly"},
		"arm 7 softfloat":         {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "softfloat"}, wantErr: "non-default GOARM"},
		"arm 5 hardfloat":         {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "5,hardfloat"}, wantErr: "non-default GOARM"},
		"arm unknown abi":         {goos: "linux", target: artifact.GoTarget{GOARCH: "arm", GOARM: "7", FloatABI: "gnueabi"}, wantErr: "unsupported ARM float ABI"},
		"non-default goppc64":     {goos: "linux", target: artifact.GoTarget{GOARCH: "ppc64le", GOPPC64: "power9"}, wantErr: "non-default GOPPC64"},
		"non-default goriscv64":   {goos: "linux", target: artifact.GoTarget{GOARCH: "riscv64", GORISCV64: "rva22u64"}, wantErr: "non-default GORISCV64"},
		"non-default gomips":      {goos: "linux", target: artifact.GoTarget{GOARCH: "mipsle", GOMIPS: "softfloat"}, wantErr: "non-default GOMIPS"},
		"mismatched target field": {goos: "linux", target: artifact.GoTarget{GOARCH: "arm64", GOAMD64: "v1"}, wantErr: "unexpected GOAMD64"},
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
			require.Empty(t, prepared.inputs[0].Artifact.Variant)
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
		a.ArchiveOutput = &artifact.ArchiveOutput{UnsupportedReason: "archive contains 2 executables"}
		_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/multi.tar.gz"}})
		require.ErrorContains(t, err, "multi.tar.gz")
		require.ErrorContains(t, err, "2 executables")
	})

	t.Run("unsupported format rejected", func(t *testing.T) {
		a := makeArchiveArtifact(t, dir, "tool.tar.xz", "tar.xz", "tool", "linux", artifact.GoTarget{GOARCH: "amd64"}, []byte("x"))
		_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: "https://example.com/tool.tar.xz"}})
		require.ErrorContains(t, err, "tool.tar.xz")
		require.ErrorContains(t, err, "unsupported archive format")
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
			"ftp://example.com/tool.tar.gz",
			"file:///tmp/tool.tar.gz",
			"https://user:secret-pass@example.com/tool.tar.gz",
			"https://secret-token@example.com/tool.tar.gz",
			"https://user:secret-pass@example.com/%zz",
			"https://user:secret-pass@example.com/tool.tar.gz\n",
			"https:///no-host.tar.gz",
		} {
			_, err := PrepareStatement([]StatementCandidate{{Artifact: a, UploadName: a.Name, DownloadURL: badURL}})
			require.Error(t, err, "url %q should fail", badURL)
			require.ErrorContains(t, err, "tool.tar.gz")
			require.NotContains(t, err.Error(), "secret-pass")
			require.NotContains(t, err.Error(), "secret-token")
		}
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
