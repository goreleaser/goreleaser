// Package archive implements the pipe interface with the intent of
// archiving and compressing the binaries, readme, and other artifacts. It
// also provides an Archive interface which represents an archiving format.
package archive

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/archivefiles"
	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/internal/deprecate"
	"github.com/goreleaser/goreleaser/v2/internal/ids"
	"github.com/goreleaser/goreleaser/v2/internal/semerrgroup"
	"github.com/goreleaser/goreleaser/v2/internal/skips"
	"github.com/goreleaser/goreleaser/v2/internal/tmpl"
	"github.com/goreleaser/goreleaser/v2/pkg/archive"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

const (
	defaultNameTemplateSuffix = `{{ .Version }}_{{ .Os }}_{{ .Arch }}{{ with .Arm }}v{{ . }}{{ end }}{{ with .Mips }}_{{ . }}{{ end }}{{ if not (eq .Amd64 "v1") }}{{ .Amd64 }}{{ end }}`
	defaultNameTemplate       = "{{ .ProjectName }}_" + defaultNameTemplateSuffix
	defaultBinaryNameTemplate = "{{ .Binary }}_" + defaultNameTemplateSuffix
)

// ErrArchiveDifferentBinaryCount happens when an archive uses several builds which have different goos/goarch/etc sets,
// causing the archives for some platforms to have more binaries than others.
// GoReleaser breaks in these cases as it will only cause confusion to other users.
var ErrArchiveDifferentBinaryCount = errors.New("archive has different count of binaries for each platform, which may cause your users confusion.\nLearn more at https://goreleaser.com/errors/multiple-binaries-archive")

//nolint:gochecknoglobals
var lock sync.Mutex

// Pipe for archive.
type Pipe struct{}

func (Pipe) String() string {
	return "archives"
}

func (Pipe) Skip(ctx *context.Context) bool {
	return skips.Any(ctx, skips.Archive)
}

// Default sets the pipe defaults.
func (Pipe) Default(ctx *context.Context) error {
	ids := ids.New("archives")
	if len(ctx.Config.Archives) == 0 {
		ctx.Config.Archives = append(ctx.Config.Archives, config.Archive{})
	}
	for i := range ctx.Config.Archives {
		archive := &ctx.Config.Archives[i]
		if archive.Format != "" {
			deprecate.Notice(ctx, "archives.format")
			archive.Formats = append(archive.Formats, archive.Format)
		}
		if len(archive.Formats) == 0 {
			archive.Formats = []string{"tar.gz"}
		}
		for i := range archive.FormatOverrides {
			over := &archive.FormatOverrides[i]
			if over.Format != "" {
				deprecate.Notice(ctx, "archives.format_overrides.format")
				over.Formats = append(over.Formats, over.Format)
			}
		}
		if archive.ID == "" {
			archive.ID = "default"
		}
		if len(archive.Builds) > 0 {
			deprecate.Notice(ctx, "archives.builds")
			archive.IDs = append(archive.IDs, archive.Builds...)
		}
		if len(archive.Files) == 0 {
			archive.Files = []config.File{
				{Source: "license*", Default: true},
				{Source: "LICENSE*", Default: true},
				{Source: "readme*", Default: true},
				{Source: "README*", Default: true},
				{Source: "changelog*", Default: true},
				{Source: "CHANGELOG*", Default: true},
			}
		}
		if archive.NameTemplate == "" {
			archive.NameTemplate = defaultNameTemplate
			if slices.Contains(archive.Formats, "binary") {
				archive.NameTemplate = defaultBinaryNameTemplate
			}
		}
		archive.BuildsInfo.Mode = 0o755
		ids.Inc(archive.ID)
	}
	return ids.Validate()
}

// Run the pipe.
func (Pipe) Run(ctx *context.Context) error {
	g := semerrgroup.New(ctx.Parallelism)
	for i, archive := range ctx.Config.Archives {
		if archive.Meta {
			for _, format := range archive.Formats {
				g.Go(func() error {
					return createMeta(ctx, archive, format)
				})
			}
			continue
		}

		filter := []artifact.Filter{
			artifact.ByTypes(
				artifact.Binary,
				artifact.UniversalBinary,
				artifact.Header,
				artifact.CArchive,
				artifact.CShared,
			),
			artifact.ByIDs(archive.IDs...),
		}

		isBinary := slices.Contains(archive.Formats, "binary")
		artifacts := ctx.Artifacts.Filter(artifact.And(filter...)).GroupByPlatform()
		if err := checkArtifacts(artifacts); err != nil && !isBinary && !archive.AllowDifferentBinaryCount {
			return fmt.Errorf("invalid archive: %d: %w", i, ErrArchiveDifferentBinaryCount)
		}
		for group, artifacts := range artifacts {
			log.Debugf("group %s has %d binaries", group, len(artifacts))
			formats := packageFormats(archive, artifacts[0].Goos)
			for _, format := range formats {
				switch format {
				case "none":
					// do nothing
					log.WithField("goos", artifacts[0].Goos).Info("ignored due to format override to 'none'")
				case "binary":
					g.Go(func() error {
						return skip(ctx, archive, artifacts)
					})
				default:
					g.Go(func() error {
						return create(ctx, archive, artifacts, format)
					})
				}
			}
		}
	}
	return g.Wait()
}

func checkArtifacts(artifacts map[string][]*artifact.Artifact) error {
	lens := map[int]bool{}
	for _, v := range artifacts {
		lens[len(v)] = true
	}
	if len(lens) <= 1 {
		return nil
	}
	return ErrArchiveDifferentBinaryCount
}

func createMeta(ctx *context.Context, arch config.Archive, format string) error {
	return create(ctx, arch, nil, format)
}

func create(ctx *context.Context, arch config.Archive, binaries []*artifact.Artifact, format string) (err error) {
	template := tmpl.New(ctx)
	if len(binaries) > 0 {
		template = template.WithArtifact(binaries[0])
	}
	folder, err := template.Apply(arch.NameTemplate)
	if err != nil {
		return err
	}
	archivePath := filepath.Join(ctx.Config.Dist, folder+"."+format)
	lock.Lock()
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755|os.ModeDir); err != nil {
		lock.Unlock()
		return err
	}
	if _, err = os.Stat(archivePath); !errors.Is(err, fs.ErrNotExist) {
		lock.Unlock()
		return fmt.Errorf("archive named %s already exists. Check your archive name template", archivePath)
	}
	archiveFile, err := os.Create(archivePath)
	if err != nil {
		lock.Unlock()
		return fmt.Errorf("failed to create directory %s: %w", archivePath, err)
	}
	lock.Unlock()
	defer func() {
		if closeErr := archiveFile.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("failed to close archive file %s: %w", archivePath, closeErr)
		}
	}()

	log := log.WithField("name", archivePath)
	log.Info("archiving")

	wrap, err := template.Apply(wrapFolder(arch))
	if err != nil {
		return err
	}
	a, err := archive.New(archiveFile, format, arch)
	if err != nil {
		return err
	}
	a = NewEnhancedArchive(a, wrap)
	defer func() {
		if closeErr := a.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("failed to close archive %s: %w", archivePath, closeErr)
		}
	}()

	files, err := archivefiles.Eval(template, arch.Files)
	if err != nil {
		return fmt.Errorf("failed to find files to archive: %w", err)
	}
	if arch.Meta && len(files) == 0 {
		return errors.New("no files found")
	}
	for _, f := range files {
		if err = a.Add(f); err != nil {
			return fmt.Errorf("failed to add: '%s' -> '%s': %w", f.Source, f.Destination, err)
		}
	}
	buildsInfo := arch.BuildsInfo
	if len(binaries) > 0 {
		if err := archivefiles.EvalInfo(template, &buildsInfo); err != nil {
			return err
		}
	}
	bins := []string{}
	var execs []*artifact.Artifact
	var execEntryNames []string
	for _, binary := range binaries {
		dst := binary.Name
		if arch.StripBinaryDirectory {
			dst = filepath.Base(dst)
		}
		if err := a.Add(config.File{
			Source:      binary.Path,
			Destination: dst,
			Info:        buildsInfo,
		}); err != nil {
			return fmt.Errorf("failed to add: '%s' -> '%s': %w", binary.Path, dst, err)
		}
		bins = append(bins, dst)
		if isExecutableArtifact(binary) {
			execs = append(execs, binary)
			execEntryNames = append(execEntryNames, EntryName(wrap, dst))
		}
	}
	art := &artifact.Artifact{
		Type: artifact.UploadableArchive,
		Name: folder + "." + format,
		Path: archivePath,
		Extra: map[string]any{
			artifact.ExtraID:        arch.ID,
			artifact.ExtraFormat:    format,
			artifact.ExtraWrappedIn: wrap,
			artifact.ExtraBinaries:  bins,
			artifact.ExtraFiles:     listExtraFiles(files),
		},
		ArchiveOutput: buildArchiveOutput(binaries, execs, execEntryNames),
	}
	if len(binaries) > 0 {
		art.Goos = binaries[0].Goos
		art.Goarch = binaries[0].Goarch
		art.Goamd64 = binaries[0].Goamd64
		art.Go386 = binaries[0].Go386
		art.Goarm = binaries[0].Goarm
		art.Goarm64 = binaries[0].Goarm64
		art.Gomips = binaries[0].Gomips
		art.Goppc64 = binaries[0].Goppc64
		art.Goriscv64 = binaries[0].Goriscv64
		art.Target = binaries[0].Target
		if rep, ok := binaries[0].Extra[artifact.ExtraReplaces]; ok {
			art.Extra[artifact.ExtraReplaces] = rep
		}
		if slices.ContainsFunc(binaries, func(bin *artifact.Artifact) bool {
			return artifact.ExtraOr(*bin, artifact.ExtranDynLink, false)
		}) {
			art.Extra[artifact.ExtranDynLink] = true
		}
	}

	ctx.Artifacts.Add(art)
	return nil
}

func listExtraFiles(files []config.File) []string {
	result := make([]string, 0, len(files))
	for _, f := range files {
		result = append(result, f.Destination)
	}
	return result
}

func wrapFolder(a config.Archive) string {
	switch a.WrapInDirectory {
	case "true":
		return a.NameTemplate
	case "false":
		return ""
	default:
		return a.WrapInDirectory
	}
}

func skip(ctx *context.Context, archive config.Archive, binaries []*artifact.Artifact) error {
	for _, binary := range binaries {
		name, err := tmpl.New(ctx).WithArtifact(binary).Apply(archive.NameTemplate)
		if err != nil {
			return err
		}
		finalName := name + binary.Ext()
		log.WithField("binary", binary.Name).
			WithField("name", finalName).
			Info("archiving")

		rawBasename := filepath.Base(binary.Name)
		art := &artifact.Artifact{
			Type:      artifact.UploadableBinary,
			Name:      finalName,
			Path:      binary.Path,
			Goos:      binary.Goos,
			Goarch:    binary.Goarch,
			Goamd64:   binary.Goamd64,
			Go386:     binary.Go386,
			Goarm:     binary.Goarm,
			Goarm64:   binary.Goarm64,
			Gomips:    binary.Gomips,
			Goppc64:   binary.Goppc64,
			Goriscv64: binary.Goriscv64,
			Target:    binary.Target,
			Extra: map[string]any{
				artifact.ExtraID:     archive.ID,
				artifact.ExtraFormat: "binary",
				// binary.Name keeps the directory of a build "binary" such
				// as "bin/foo"; publishers install this file by this name.
				artifact.ExtraBinary: rawBasename,
			},
			ArchiveOutput: buildRawArchiveOutput(binary, commandBasename(binary.Name)),
		}
		if rep, ok := binary.Extra[artifact.ExtraReplaces]; ok {
			art.Extra[artifact.ExtraReplaces] = rep
		}
		if artifact.ExtraOr(*binary, artifact.ExtranDynLink, false) {
			art.Extra[artifact.ExtranDynLink] = true
		}
		ctx.Artifacts.Add(art)
	}
	return nil
}

func packageFormats(archive config.Archive, platform string) []string {
	for _, override := range archive.FormatOverrides {
		if override.Goos == "" {
			log.Warn("override has no goos, ignoring")
			continue
		}
		if len(override.Formats) == 0 {
			log.WithField("goos", override.Goos).
				Warn("override has no formats, ignoring")
			continue
		}
		if strings.HasPrefix(platform, override.Goos) {
			return override.Formats
		}
	}
	return archive.Formats
}

// NewEnhancedArchive enhances a pre-existing archive.Archive instance
// with this pipe specifics.
func NewEnhancedArchive(a archive.Archive, wrap string) archive.Archive {
	return EnhancedArchive{
		a:    a,
		wrap: wrap,
	}
}

// EnhancedArchive is an archive.Archive implementation which decorates an
// archive.Archive adding wrap directory support, logging and windows
// backslash fixes.
type EnhancedArchive struct {
	a    archive.Archive
	wrap string
}

// EntryName returns the name a file added with the given destination has
// inside an archive wrapped in the wrap directory.
func EntryName(wrap, destination string) string {
	return filepath.ToSlash(filepath.Join(wrap, destination))
}

// Add adds a file.
func (d EnhancedArchive) Add(f config.File) error {
	name := EntryName(d.wrap, f.Destination)
	log.Debugf("adding file: %s as %s", f.Source, name)
	ff := config.File{
		Source:      f.Source,
		Destination: name,
		Info:        f.Info,
	}
	return d.a.Add(ff)
}

// Close closes the underlying archive.
func (d EnhancedArchive) Close() error {
	return d.a.Close()
}

func isExecutableArtifact(a *artifact.Artifact) bool {
	switch a.Type {
	case artifact.Header, artifact.CArchive, artifact.CShared:
		return false
	}
	if a.GoBuild != nil && a.GoBuild.OutputKind != artifact.GoOutputExecutable {
		return false
	}
	return true
}

func commandBasename(name string) string {
	return path.Base(strings.ReplaceAll(name, `\`, "/"))
}

func archiveMemberFromExecutable(a *artifact.Artifact, entryName, rawBasename string) (artifact.ArchiveMember, string) {
	info, err := os.Lstat(a.Path)
	if err != nil {
		return artifact.ArchiveMember{}, fmt.Sprintf("executable source %q cannot be inspected: %v", a.Path, err)
	}
	if !info.Mode().IsRegular() {
		return artifact.ArchiveMember{}, fmt.Sprintf("executable source %q is not a regular file", a.Path)
	}

	switch a.Type {
	case artifact.UniversalBinary:
		if a.UniversalOutput == nil || len(a.UniversalOutput.Slices) == 0 {
			return artifact.ArchiveMember{}, fmt.Sprintf("universal binary %q has no recorded slice metadata", a.Name)
		}
		return artifact.ArchiveMember{
			EntryName:       entryName,
			RawBasename:     rawBasename,
			GOOS:            a.Goos,
			Target:          artifact.GoTargetFrom(a),
			UniversalSlices: slices.Clone(a.UniversalOutput.Slices),
		}, ""
	case artifact.Binary:
		builder := artifact.ExtraOr(*a, artifact.ExtraBuilder, "")
		switch builder {
		case "go":
			if a.GoBuild == nil {
				return artifact.ArchiveMember{}, "Go builder output kind was not recorded"
			}
			if a.GoBuild.OutputKind != artifact.GoOutputExecutable {
				return artifact.ArchiveMember{}, fmt.Sprintf("Go buildmode %q does not produce an executable", a.GoBuild.Buildmode)
			}
			member := artifact.ArchiveMember{
				EntryName:   entryName,
				RawBasename: rawBasename,
				GOOS:        a.Goos,
				Target:      artifact.GoTargetFrom(a),
			}
			if a.Goos == "linux" {
				member.LinuxRuntime = resolveLinuxRuntime(a)
			}
			return member, ""
		case "node", "rust", "zig", "bun", "deno":
			if a.Goos != "linux" {
				return artifact.ArchiveMember{}, fmt.Sprintf("builder %q is not supported for GOOS %q", builder, a.Goos)
			}
			target, expectedLibc, reason := resolveNonGoLinuxTarget(builder, a)
			if reason != "" {
				return artifact.ArchiveMember{}, reason
			}
			rt := resolveLinuxRuntime(a)
			if !rt.Executable {
				return artifact.ArchiveMember{}, fmt.Sprintf("builder %q Linux output %q does not have verified ELF executable proof", builder, a.Name)
			}
			return artifact.ArchiveMember{
				EntryName:    entryName,
				RawBasename:  rawBasename,
				GOOS:         a.Goos,
				Target:       target,
				LinuxRuntime: rt,
				ExpectedLibc: expectedLibc,
			}, ""
		case "":
			return artifact.ArchiveMember{}, "executable was not built by a supported builder"
		default:
			return artifact.ArchiveMember{}, fmt.Sprintf("builder %q is not supported", builder)
		}
	default:
		return artifact.ArchiveMember{}, fmt.Sprintf("artifact type %s is not supported", a.Type)
	}
}

func resolveLinuxRuntime(a *artifact.Artifact) artifact.LinuxRuntime {
	if le := a.LinuxExecutable; le != nil {
		if le.OpaquePacked {
			return artifact.LinuxRuntime{}
		}
		if le.HasPackedProof && le.PackedSHA256 != "" {
			if digest, err := base.FileSHA256(a.Path); err == nil && digest == le.PackedSHA256 {
				return le.PackedRuntime
			}
		}
	}
	return base.InspectLinuxRuntime(a.Path)
}

func resolveNonGoLinuxTarget(builder string, a *artifact.Artifact) (artifact.GoTarget, string, string) {
	linuxArch := path.Join("linux", a.Goarch)
	switch builder {
	case "node":
		if a.Goarch != "amd64" && a.Goarch != "arm64" {
			return artifact.GoTarget{}, "", fmt.Sprintf("builder %q does not support %s", builder, linuxArch)
		}
		return artifact.GoTarget{GOARCH: a.Goarch}, "", ""
	case "rust":
		rawAbi := artifact.ExtraOr(*a, "Abi", "")
		baseAbi, _, _ := strings.Cut(rawAbi, ".")
		switch a.Goarch {
		case "amd64", "arm64":
			return artifact.GoTarget{GOARCH: a.Goarch}, expectedLibcFromABI(baseAbi), ""
		case "arm":
			if a.Goarm != "5" && a.Goarm != "6" && a.Goarm != "7" {
				return artifact.GoTarget{}, "", fmt.Sprintf("rust linux/arm requires supported GOARM (5, 6, or 7), got %q", a.Goarm)
			}
			floatABI, expectedLibc, ok := normalizeRustARMABI(baseAbi)
			if !ok {
				return artifact.GoTarget{}, "", fmt.Sprintf("rust linux/arm ABI %q is not supported", rawAbi)
			}
			if a.Goarm == "5" && floatABI == "hardfloat" {
				return artifact.GoTarget{}, "", "rust linux/arm v5 hardfloat is not supported"
			}
			return artifact.GoTarget{
				GOARCH:   "arm",
				GOARM:    a.Goarm,
				FloatABI: floatABI,
			}, expectedLibc, ""
		default:
			return artifact.GoTarget{}, "", fmt.Sprintf("builder %q does not support %s", builder, linuxArch)
		}
	case "zig", "deno":
		if a.Goarch != "amd64" && a.Goarch != "arm64" {
			return artifact.GoTarget{}, "", fmt.Sprintf("builder %q does not support %s", builder, linuxArch)
		}
		baseAbi, _, _ := strings.Cut(artifact.ExtraOr(*a, "Abi", ""), ".")
		return artifact.GoTarget{GOARCH: a.Goarch}, expectedLibcFromABI(baseAbi), ""
	case "bun":
		if a.Goarch != "amd64" && a.Goarch != "arm64" {
			return artifact.GoTarget{}, "", fmt.Sprintf("builder %q does not support %s", builder, linuxArch)
		}
		if hasTargetToken(a.Target, "modern") {
			return artifact.GoTarget{}, "", fmt.Sprintf("bun target %q requires modern CPU features that are not supported", a.Target)
		}
		if a.Goarch == "amd64" && !hasTargetToken(a.Target, "baseline") {
			return artifact.GoTarget{}, "", fmt.Sprintf("bun target %q defaults to modern CPU features; use a baseline target for Packslip", a.Target)
		}
		var expectedLibc string
		if hasTargetToken(a.Target, "musl") {
			expectedLibc = "musl"
		}
		return artifact.GoTarget{GOARCH: a.Goarch}, expectedLibc, ""
	default:
		return artifact.GoTarget{}, "", fmt.Sprintf("builder %q is not supported", builder)
	}
}

func normalizeRustARMABI(baseAbi string) (floatABI, expectedLibc string, ok bool) {
	switch baseAbi {
	case "gnueabi":
		return "softfloat", "gnu", true
	case "gnueabihf":
		return "hardfloat", "gnu", true
	case "musleabi":
		return "softfloat", "musl", true
	case "musleabihf":
		return "hardfloat", "musl", true
	default:
		return "", "", false
	}
}

func expectedLibcFromABI(baseAbi string) string {
	switch baseAbi {
	case "gnu":
		return "gnu"
	case "musl":
		return "musl"
	default:
		return ""
	}
}

func hasTargetToken(target, token string) bool {
	return slices.Contains(strings.Split(target, "-"), token)
}

func buildArchiveOutput(members, execs []*artifact.Artifact, execEntryNames []string) *artifact.ArchiveOutput {
	if len(execs) == 0 {
		return nil
	}
	if len(members) != len(execs) {
		return &artifact.ArchiveOutput{
			UnsupportedReason: "archive mixes executable and non-executable build artifacts",
		}
	}
	outMembers := make([]artifact.ArchiveMember, 0, len(execs))
	for i, exec := range execs {
		member, reason := archiveMemberFromExecutable(exec, execEntryNames[i], commandBasename(exec.Name))
		if reason != "" {
			return &artifact.ArchiveOutput{
				UnsupportedReason: reason,
			}
		}
		outMembers = append(outMembers, member)
	}
	return &artifact.ArchiveOutput{
		Members: outMembers,
	}
}

func buildRawArchiveOutput(binary *artifact.Artifact, rawBasename string) *artifact.ArchiveOutput {
	if !isExecutableArtifact(binary) {
		return nil
	}
	member, reason := archiveMemberFromExecutable(binary, "", rawBasename)
	if reason != "" {
		return &artifact.ArchiveOutput{
			UnsupportedReason: reason,
		}
	}
	return &artifact.ArchiveOutput{
		Members: []artifact.ArchiveMember{member},
	}
}
