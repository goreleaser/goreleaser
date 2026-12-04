// Package packslip builds unsigned Packslip release/v1 in-toto statements
// from GoReleaser archive and raw binary artifacts.
package packslip

import (
	"cmp"
	"debug/macho"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	upstream "github.com/jdx/packslip/go"
)

const (
	machoSubCPUAmd64All = 3
	machoSubCPUArm64All = 0
)

var (
	strictSemverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-((?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*))?(?:\+([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)
	majorMinorPattern   = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)((?:-.+|\+.+)?)$`)
	goarm64BasePattern  = regexp.MustCompile(`^(v8\.[0-9]|v9\.[0-5])$`)
)

// StatementCandidate binds a GoReleaser artifact to its final upload name and
// destination download URL.
type StatementCandidate struct {
	Artifact    *artifact.Artifact
	UploadName  string
	DownloadURL string
}

// PreparedStatement holds validated, deterministically ordered artifact inputs
// ready to be hashed into an unsigned Packslip statement.
type PreparedStatement struct {
	inputs []upstream.ArtifactInput
}

// Empty reports whether no supported artifacts were prepared.
func (p PreparedStatement) Empty() bool {
	return len(p.inputs) == 0
}

// StatementMetadata supplies explicit release and provenance metadata for a
// Packslip statement.
type StatementMetadata struct {
	Project      string
	Version      string
	SourceRemote string
	SourceCommit string
	SourceTag    string
	Now          func() time.Time
}

type selectorKey struct {
	os      string
	arch    string
	libc    string
	variant string
	format  string
}

// PrepareStatement validates and orders release artifact candidates without
// requiring OIDC tokens, signers, or mutating the artifact inventory.
func PrepareStatement(candidates []StatementCandidate) (PreparedStatement, error) {
	inputs := make([]upstream.ArtifactInput, 0, len(candidates))
	seenNames := make(map[string]struct{}, len(candidates))
	seenURLs := make(map[string]string, len(candidates))
	seenSelectors := make(map[selectorKey]string, len(candidates))

	for _, c := range candidates {
		if c.Artifact == nil {
			return PreparedStatement{}, errors.New("packslip: candidate has nil artifact")
		}
		a := c.Artifact
		uploadName := c.UploadName
		if uploadName == "" {
			uploadName = a.Name
		}
		if err := validateSingleFileName("upload name", uploadName); err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: %w", err)
		}

		switch a.Type {
		case artifact.UploadableArchive, artifact.UploadableBinary:
		default:
			return PreparedStatement{}, fmt.Errorf("packslip: cannot describe %q: unsupported artifact type %s", uploadName, a.Type)
		}

		out := a.ArchiveOutput
		if out == nil {
			// Meta and library-only outputs have no executable to describe.
			continue
		}
		if out.UnsupportedReason != "" {
			return PreparedStatement{}, fmt.Errorf("packslip: cannot describe %q: %s", uploadName, out.UnsupportedReason)
		}

		format, bare, err := resolveFormat(a)
		if err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: cannot describe %q: %w", uploadName, err)
		}

		if err := validateDownloadURL(c.DownloadURL); err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: artifact %q: %w", uploadName, err)
		}

		if err := validateRegularFile(a.Path); err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: artifact %q: %w", uploadName, err)
		}

		described, err := describe(out, uploadName, format, bare, c.DownloadURL)
		if err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: cannot describe %q: %w", uploadName, err)
		}

		if _, dup := seenNames[uploadName]; dup {
			return PreparedStatement{}, fmt.Errorf("packslip: duplicate artifact name %q", uploadName)
		}
		seenNames[uploadName] = struct{}{}

		if prev, dup := seenURLs[c.DownloadURL]; dup {
			return PreparedStatement{}, fmt.Errorf("packslip: duplicate download URL %q for %q and %q", redactURLQuery(c.DownloadURL), prev, uploadName)
		}
		seenURLs[c.DownloadURL] = uploadName

		sel := selectorKey{
			os:      described.OS,
			arch:    described.Arch,
			libc:    described.Libc,
			variant: described.Variant,
			format:  described.Format,
		}
		if prev, dup := seenSelectors[sel]; dup {
			return PreparedStatement{}, fmt.Errorf(
				"packslip: duplicate install selector (%s, format %s) for %q and %q",
				formatTarget(described.OS, described.Arch, described.Libc, described.Variant), described.Format, prev, uploadName,
			)
		}
		seenSelectors[sel] = uploadName

		inputs = append(inputs, upstream.ArtifactInput{
			Path:     a.Path,
			Artifact: described,
		})
	}

	slices.SortFunc(inputs, func(a, b upstream.ArtifactInput) int {
		return cmp.Compare(a.Artifact.Name, b.Artifact.Name)
	})

	return PreparedStatement{inputs: inputs}, nil
}

// BuildStatement hashes the prepared local files and builds a validated
// unsigned Packslip release/v1 statement.
func BuildStatement(meta StatementMetadata, prepared PreparedStatement, identity upstream.Identity) (upstream.Statement, error) {
	if prepared.Empty() {
		return upstream.Statement{}, errors.New("packslip: cannot build statement with no artifacts")
	}

	version, err := normalizeVersion(meta.Version)
	if err != nil {
		return upstream.Statement{}, fmt.Errorf("packslip: %w", err)
	}

	now := meta.Now
	if now == nil {
		now = time.Now
	}

	predicate := upstream.Predicate{
		Project:     meta.Project,
		Version:     version,
		PublishedAt: now().UTC(),
		Identity:    identity,
	}
	if repo := sourceRepo(meta.SourceRemote); repo != "" {
		predicate.Source = &upstream.Source{
			Repo:   repo,
			Commit: meta.SourceCommit,
			Tag:    meta.SourceTag,
		}
	}

	inputs := slices.Clone(prepared.inputs)
	for _, in := range inputs {
		if err := validateRegularFile(in.Path); err != nil {
			return upstream.Statement{}, fmt.Errorf("packslip: artifact %q: %w", in.Artifact.Name, err)
		}
	}

	statement, err := upstream.Build(predicate, inputs)
	if err != nil {
		return upstream.Statement{}, fmt.Errorf("packslip: could not build statement for %q: %w", meta.Project, err)
	}
	return statement, nil
}

type resolvedTarget struct {
	os        string
	arch      string
	variant   string
	universal bool
}

func (r resolvedTarget) String() string {
	if r.universal {
		return path.Join(r.os, "universal")
	}
	return formatTarget(r.os, r.arch, "", r.variant)
}

func formatTarget(osName, arch, libc, variant string) string {
	parts := []string{osName}
	if arch != "" {
		parts = append(parts, arch)
	}
	if libc != "" {
		parts = append(parts, libc)
	}
	if variant != "" {
		parts = append(parts, variant)
	}
	return path.Join(parts...)
}

func memberLabel(m artifact.ArchiveMember) string {
	if m.EntryName != "" {
		return m.EntryName
	}
	if m.RawBasename != "" {
		return m.RawBasename
	}
	return "<unnamed>"
}

func describe(out *artifact.ArchiveOutput, uploadName, format string, bare bool, downloadURL string) (upstream.Artifact, error) {
	if len(out.Members) == 0 {
		return upstream.Artifact{}, errors.New("archive output has no executable members")
	}

	var firstTarget resolvedTarget
	for i, m := range out.Members {
		rt, err := resolveMemberTarget(m)
		if err != nil {
			return upstream.Artifact{}, err
		}
		if i == 0 {
			firstTarget = rt
			continue
		}
		if rt != firstTarget {
			return upstream.Artifact{}, fmt.Errorf(
				"archive contains executables for mismatched targets: %q (%s) and %q (%s)",
				memberLabel(out.Members[0]), firstTarget, memberLabel(m), rt,
			)
		}
	}

	var (
		libc     string
		requires *upstream.Requires
	)
	if firstTarget.os == "linux" {
		var err error
		libc, requires, err = resolveLinuxMembers(out.Members)
		if err != nil {
			return upstream.Artifact{}, err
		}
	}

	var bins []upstream.Bin
	if bare {
		if len(out.Members) != 1 {
			return upstream.Artifact{}, fmt.Errorf("bare format %q requires exactly 1 executable, got %d", format, len(out.Members))
		}
		m := out.Members[0]
		if err := validateSingleFileName("bare binary basename", m.RawBasename); err != nil {
			return upstream.Artifact{}, err
		}
		bin := upstream.NewBareBin(uploadName, format, m.RawBasename)
		if bin.Path == "" {
			return upstream.Artifact{}, fmt.Errorf("bare artifact %q has empty decompressed path", uploadName)
		}
		if bin.Name == "" {
			return upstream.Artifact{}, fmt.Errorf("bare binary basename %q has empty command name", m.RawBasename)
		}
		bins = []upstream.Bin{bin}
	} else {
		bins = make([]upstream.Bin, 0, len(out.Members))
		seenPaths := make(map[string]struct{}, len(out.Members))
		seenCommands := make(map[string]string, len(out.Members))
		for _, m := range out.Members {
			if err := validateArchiveEntryPath(m.EntryName); err != nil {
				return upstream.Artifact{}, err
			}
			if _, dup := seenPaths[m.EntryName]; dup {
				return upstream.Artifact{}, fmt.Errorf("duplicate archive entry %q", m.EntryName)
			}
			seenPaths[m.EntryName] = struct{}{}

			bin := upstream.NewBin(m.EntryName)
			if bin.Name == "" {
				return upstream.Artifact{}, fmt.Errorf("archive entry %q has empty command name", m.EntryName)
			}
			cmdKey := bin.Name
			if firstTarget.os == "windows" {
				cmdKey = strings.ToLower(cmdKey)
			}
			if prev, dup := seenCommands[cmdKey]; dup {
				return upstream.Artifact{}, fmt.Errorf("duplicate command name %q for archive entries %q and %q", bin.Name, prev, m.EntryName)
			}
			seenCommands[cmdKey] = m.EntryName
			bins = append(bins, bin)
		}
		slices.SortFunc(bins, func(a, b upstream.Bin) int {
			if c := cmp.Compare(a.Path, b.Path); c != 0 {
				return c
			}
			return cmp.Compare(a.Name, b.Name)
		})
	}

	return upstream.Artifact{
		Name:     uploadName,
		OS:       firstTarget.os,
		Arch:     firstTarget.arch,
		Libc:     libc,
		Variant:  firstTarget.variant,
		URL:      downloadURL,
		Format:   format,
		Bin:      bins,
		Requires: requires,
	}, nil
}

func resolveLinuxMembers(members []artifact.ArchiveMember) (string, *upstream.Requires, error) {
	var firstLinkage artifact.LinuxLinkage
	for i, m := range members {
		rt := m.LinuxRuntime
		if rt.GOARCH != "" && rt.GOARCH != m.Target.GOARCH {
			return "", nil, fmt.Errorf(
				"executable %q has ELF architecture %q, which does not match target GOARCH %q",
				memberLabel(m), rt.GOARCH, m.Target.GOARCH,
			)
		}
		if rt.Linkage == artifact.LinuxLinkageDynamicUnsupported {
			return "", nil, fmt.Errorf(
				"executable %q uses unsupported Linux dynamic loader %q",
				memberLabel(m), rt.Interpreter,
			)
		}
		if m.Target.GOARCH == "arm" && rt.ARMFloatABI != "" {
			if targetABI := expectedARMFloatABI(m.Target.GOARM, m.Target.FloatABI); targetABI != "" && rt.ARMFloatABI != targetABI {
				return "", nil, fmt.Errorf(
					"executable %q uses %s loader %q, which conflicts with target ARM float ABI %q",
					memberLabel(m), rt.ARMFloatABI, rt.Interpreter, targetABI,
				)
			}
		}
		if m.ExpectedLibc != "" && (rt.Linkage == artifact.LinuxLinkageDynamicGNU || rt.Linkage == artifact.LinuxLinkageDynamicMusl) {
			if rt.Linkage.String() != m.ExpectedLibc {
				return "", nil, fmt.Errorf(
					"executable %q uses %s loader %q, which conflicts with target libc %q",
					memberLabel(m), rt.Linkage, rt.Interpreter, m.ExpectedLibc,
				)
			}
		}
		if i == 0 {
			firstLinkage = rt.Linkage
			continue
		}
		if rt.Linkage != firstLinkage {
			return "", nil, fmt.Errorf(
				"archive contains Linux executables with conflicting runtime requirements: %q (%s) and %q (%s)",
				memberLabel(members[0]), firstLinkage, memberLabel(m), rt.Linkage,
			)
		}
	}

	switch firstLinkage {
	case artifact.LinuxLinkageDynamicGNU:
		return "gnu", nil, nil
	case artifact.LinuxLinkageDynamicMusl:
		return "musl", nil, nil
	case artifact.LinuxLinkageStatic:
		empty := []string{}
		return "", &upstream.Requires{Libs: &empty}, nil
	default:
		return "", nil, nil
	}
}

func expectedARMFloatABI(goarm, floatABI string) string {
	if floatABI != "" {
		return floatABI
	}
	ver, inlineABI, hasComma := strings.Cut(goarm, ",")
	if hasComma && inlineABI != "" {
		return inlineABI
	}
	switch ver {
	case "5":
		return "softfloat"
	case "6", "7":
		return "hardfloat"
	default:
		return ""
	}
}

func resolveMemberTarget(m artifact.ArchiveMember) (resolvedTarget, error) {
	if len(m.UniversalSlices) > 0 || m.Target.GOARCH == "all" {
		if err := validateUniversalMember(m); err != nil {
			return resolvedTarget{}, err
		}
		return resolvedTarget{
			os:        "darwin",
			universal: true,
		}, nil
	}
	if !isSupportedOS(m.GOOS) {
		return resolvedTarget{}, fmt.Errorf("unsupported GOOS %q", m.GOOS)
	}
	arch, variant, err := validateGoTarget(m.Target)
	if err != nil {
		return resolvedTarget{}, err
	}
	return resolvedTarget{
		os:      m.GOOS,
		arch:    arch,
		variant: variant,
	}, nil
}

func validateUniversalMember(m artifact.ArchiveMember) error {
	if m.GOOS != "darwin" {
		return fmt.Errorf("universal binary requires GOOS \"darwin\", got %q", m.GOOS)
	}
	if m.Target.GOARCH != "all" {
		return fmt.Errorf("universal binary requires GOARCH \"all\", got %q", m.Target.GOARCH)
	}
	if err := checkUnsetTargetFields(m.Target); err != nil {
		return fmt.Errorf("universal binary: %w", err)
	}
	if len(m.UniversalSlices) == 0 {
		return errors.New("universal binary has no recorded slice metadata")
	}
	if len(m.UniversalSlices) != 2 {
		return fmt.Errorf("universal binary must contain exactly 2 baseline darwin slices (amd64 and arm64), got %d", len(m.UniversalSlices))
	}

	var hasAMD64, hasARM64 bool
	for _, s := range m.UniversalSlices {
		label := s.Name
		if label == "" {
			label = fmt.Sprintf("cpu=0x%x/subcpu=%d", s.CPU, s.SubCPU)
		}
		if s.UnsupportedReason != "" {
			return fmt.Errorf("universal binary slice %q: %s", label, s.UnsupportedReason)
		}
		if s.GOOS != "darwin" {
			return fmt.Errorf("universal binary slice %q has unsupported GOOS %q (expected \"darwin\")", label, s.GOOS)
		}
		if err := checkUnsetTargetFields(s.Target); err != nil {
			return fmt.Errorf("universal binary slice %q: %w", label, err)
		}
		switch s.Target.GOARCH {
		case "amd64":
			if s.CPU != uint32(macho.CpuAmd64) || s.SubCPU != machoSubCPUAmd64All {
				return fmt.Errorf("universal binary slice %q has unsupported Mach-O header cpu=0x%x subcpu=%d for darwin/amd64", label, s.CPU, s.SubCPU)
			}
			if s.Target.GOAMD64 == "" {
				return fmt.Errorf("universal binary slice %q is missing explicit GOAMD64=\"v1\" baseline proof", label)
			}
			if s.Target.GOAMD64 != "v1" {
				return fmt.Errorf("universal binary slice %q has non-baseline GOAMD64 %q (expected \"v1\")", label, s.Target.GOAMD64)
			}
			if hasAMD64 {
				return fmt.Errorf("universal binary has duplicate darwin/amd64 slice %q", label)
			}
			hasAMD64 = true
		case "arm64":
			if s.CPU != uint32(macho.CpuArm64) || s.SubCPU != machoSubCPUArm64All {
				return fmt.Errorf("universal binary slice %q has unsupported Mach-O header cpu=0x%x subcpu=%d for darwin/arm64", label, s.CPU, s.SubCPU)
			}
			if s.Target.GOARM64 == "" {
				return fmt.Errorf("universal binary slice %q is missing explicit GOARM64=\"v8.0\" baseline proof", label)
			}
			if s.Target.GOARM64 != "v8.0" {
				return fmt.Errorf("universal binary slice %q has non-baseline GOARM64 %q (expected \"v8.0\")", label, s.Target.GOARM64)
			}
			if hasARM64 {
				return fmt.Errorf("universal binary has duplicate darwin/arm64 slice %q", label)
			}
			hasARM64 = true
		default:
			return fmt.Errorf("universal binary slice %q has unsupported GOARCH %q (expected \"amd64\" or \"arm64\")", label, s.Target.GOARCH)
		}
	}
	if !hasAMD64 || !hasARM64 {
		return errors.New("universal binary must contain both baseline darwin/amd64 and darwin/arm64 slices")
	}
	return nil
}

func resolveFormat(a *artifact.Artifact) (format string, bare bool, err error) {
	raw := artifact.ExtraOr(*a, artifact.ExtraFormat, "")
	switch a.Type {
	case artifact.UploadableBinary:
		if raw != "binary" {
			return "", false, fmt.Errorf("unsupported raw binary format %q", raw)
		}
		return "raw", true, nil
	case artifact.UploadableArchive:
		switch raw {
		case "tar", "zip":
			return raw, false, nil
		case "tar.gz", "tgz":
			return "tar.gz", false, nil
		case "tar.xz", "txz":
			return "tar.xz", false, nil
		case "tar.zst", "tzst":
			return "tar.zst", false, nil
		case "gz", "xz":
			return raw, true, nil
		default:
			return "", false, fmt.Errorf("unsupported archive format %q", raw)
		}
	default:
		return "", false, fmt.Errorf("unsupported artifact type %s", a.Type)
	}
}

func isSupportedOS(goos string) bool {
	switch goos {
	case "aix", "android", "darwin", "dragonfly", "freebsd", "illumos",
		"linux", "netbsd", "openbsd", "plan9", "solaris", "windows":
		return true
	default:
		return false
	}
}

// goTarget converts internal artifact target metadata into upstream GoTarget.
func goTarget(t artifact.GoTarget) upstream.GoTarget {
	return upstream.GoTarget{
		GOARCH:    t.GOARCH,
		GOARM:     t.GOARM,
		GOAMD64:   t.GOAMD64,
		GO386:     t.GO386,
		GOARM64:   t.GOARM64,
		GOMIPS:    t.GOMIPS,
		GOPPC64:   t.GOPPC64,
		GORISCV64: t.GORISCV64,
		FloatABI:  t.FloatABI,
	}
}

// validateGoTarget validates Go target settings and maps them to canonical
// Packslip architecture and variant tokens.
func validateGoTarget(t artifact.GoTarget) (arch, variant string, err error) {
	if err := checkUnsetTargetFields(t); err != nil {
		return "", "", err
	}

	normalized := t
	switch t.GOARCH {
	case "amd64":
		switch t.GOAMD64 {
		case "", "v1", "v2", "v3", "v4":
		default:
			return "", "", fmt.Errorf("unsupported GOAMD64 %q", t.GOAMD64)
		}
	case "arm64":
		canonical, err := canonicalizeGoarm64(t.GOARM64)
		if err != nil {
			return "", "", err
		}
		normalized.GOARM64 = canonical
	case "386":
		switch t.GO386 {
		case "", "sse2", "softfloat":
		default:
			return "", "", fmt.Errorf("unsupported GO386 %q", t.GO386)
		}
	case "arm":
		ver, abi, err := validateGoarm(t.GOARM, t.FloatABI)
		if err != nil {
			return "", "", err
		}
		normalized.GOARM = ver
		normalized.FloatABI = abi
	case "ppc64", "ppc64le":
		switch t.GOPPC64 {
		case "", "power8", "power9", "power10":
		default:
			return "", "", fmt.Errorf("unsupported GOPPC64 %q", t.GOPPC64)
		}
	case "riscv64":
		switch t.GORISCV64 {
		case "", "rva20u64", "rva22u64", "rva23u64":
		default:
			return "", "", fmt.Errorf("unsupported GORISCV64 %q", t.GORISCV64)
		}
	case "mips", "mipsle", "mips64", "mips64le":
		switch t.GOMIPS {
		case "", "hardfloat", "softfloat":
		default:
			return "", "", fmt.Errorf("unsupported GOMIPS %q", t.GOMIPS)
		}
	case "s390x", "loong64":
	default:
		return "", "", fmt.Errorf("unsupported GOARCH %q", t.GOARCH)
	}

	ut := goTarget(normalized)
	arch = ut.Arch()
	variant = ut.Variant()
	if arch == "" {
		return "", "", fmt.Errorf("unsupported GOARCH %q", t.GOARCH)
	}
	return arch, variant, nil
}

func canonicalizeGoarm64(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	parts := strings.Split(raw, ",")
	base := parts[0]
	if !goarm64BasePattern.MatchString(base) {
		return "", fmt.Errorf("unsupported GOARM64 %q", raw)
	}
	var hasLSE, hasCrypto bool
	for _, feat := range parts[1:] {
		switch feat {
		case "lse":
			if hasLSE {
				return "", fmt.Errorf("duplicate GOARM64 feature %q in %q", feat, raw)
			}
			hasLSE = true
		case "crypto":
			if hasCrypto {
				return "", fmt.Errorf("duplicate GOARM64 feature %q in %q", feat, raw)
			}
			hasCrypto = true
		default:
			return "", fmt.Errorf("unsupported GOARM64 %q", raw)
		}
	}
	out := []string{base}
	if hasLSE {
		out = append(out, "lse")
	}
	if hasCrypto {
		out = append(out, "crypto")
	}
	return strings.Join(out, ","), nil
}

func validateGoarm(goarm, floatABI string) (ver, abi string, err error) {
	if goarm == "" {
		return "", "", errors.New("GOARM must be set explicitly for arm targets")
	}
	ver, inlineABI, hasComma := strings.Cut(goarm, ",")
	if hasComma && inlineABI != "softfloat" && inlineABI != "hardfloat" {
		return "", "", fmt.Errorf("unsupported GOARM %q", goarm)
	}
	abi = inlineABI
	if floatABI != "" {
		if floatABI != "softfloat" && floatABI != "hardfloat" {
			return "", "", fmt.Errorf("unsupported ARM float ABI %q", floatABI)
		}
		if inlineABI != "" && inlineABI != floatABI {
			return "", "", fmt.Errorf("conflicting GOARM %q and float ABI %q", goarm, floatABI)
		}
		abi = floatABI
	}
	switch ver {
	case "5":
		if abi == "hardfloat" {
			return "", "", fmt.Errorf("unsupported GOARM %q with float ABI %q", ver, abi)
		}
	case "6", "7":
	default:
		return "", "", fmt.Errorf("unsupported GOARM %q", goarm)
	}
	return ver, abi, nil
}

func checkUnsetTargetFields(t artifact.GoTarget) error {
	fields := []struct {
		name  string
		value string
		allow bool
	}{
		{"GOAMD64", t.GOAMD64, t.GOARCH == "amd64"},
		{"GOARM64", t.GOARM64, t.GOARCH == "arm64"},
		{"GO386", t.GO386, t.GOARCH == "386"},
		{"GOARM", t.GOARM, t.GOARCH == "arm"},
		{"FloatABI", t.FloatABI, t.GOARCH == "arm"},
		{"GOPPC64", t.GOPPC64, t.GOARCH == "ppc64" || t.GOARCH == "ppc64le"},
		{"GORISCV64", t.GORISCV64, t.GOARCH == "riscv64"},
		{"GOMIPS", t.GOMIPS, t.GOARCH == "mips" || t.GOARCH == "mipsle" || t.GOARCH == "mips64" || t.GOARCH == "mips64le"},
	}
	for _, f := range fields {
		if f.value != "" && !f.allow {
			return fmt.Errorf("unexpected %s=%q for GOARCH %q", f.name, f.value, t.GOARCH)
		}
	}
	return nil
}

func validateSingleFileName(label, name string) error {
	if name == "" {
		return fmt.Errorf("%s must not be empty", label)
	}
	if hasControlChar(name) {
		return fmt.Errorf("%s %q contains control characters", label, name)
	}
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) || hasDrivePrefix(name) {
		return fmt.Errorf("%s %q must be a single file name", label, name)
	}
	return nil
}

func validateArchiveEntryPath(entry string) error {
	if entry == "" {
		return errors.New("archive entry path must not be empty")
	}
	if hasControlChar(entry) {
		return fmt.Errorf("archive entry %q contains control characters", entry)
	}
	if strings.Contains(entry, `\`) {
		return fmt.Errorf("archive entry %q cannot contain a backslash", entry)
	}
	if strings.HasPrefix(entry, "/") || hasDrivePrefix(entry) {
		return fmt.Errorf("archive entry %q must be relative", entry)
	}
	if strings.HasSuffix(entry, "/") {
		return fmt.Errorf("archive entry %q must name a file", entry)
	}
	for seg := range strings.SplitSeq(entry, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("archive entry %q contains invalid path segment %q", entry, seg)
		}
	}
	return nil
}

func validateDownloadURL(raw string) error {
	if raw == "" {
		return errors.New("download URL must not be empty")
	}
	if hasControlChar(raw) || hasASCIIWhitespace(raw) || strings.Contains(raw, `\`) {
		return errors.New("invalid download URL")
	}
	if strings.Contains(raw, "#") {
		return errors.New("download URL must not contain a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		if _, ok := errors.AsType[url.EscapeError](err); ok {
			return errors.New("download URL contains invalid percent-encoding")
		}
		return errors.New("invalid download URL")
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return errors.New("download URL must use https")
	}
	if u.Hostname() == "" {
		return errors.New("download URL must have a host")
	}
	if u.User != nil {
		return errors.New("download URL must not contain userinfo")
	}
	rest := raw[len("https://"):]
	authorityEnd := strings.IndexAny(rest, "/?")
	var authority, pathAndQuery string
	if authorityEnd < 0 {
		authority = rest
	} else {
		authority = rest[:authorityEnd]
		pathAndQuery = rest[authorityEnd:]
	}
	if strings.Contains(authority, "@") {
		return errors.New("download URL must not contain userinfo")
	}
	if !hasValidPercentEncoding(pathAndQuery) {
		return errors.New("download URL contains invalid percent-encoding")
	}
	return nil
}

func redactURLQuery(raw string) string {
	if base, _, hasQuery := strings.Cut(raw, "?"); hasQuery {
		return base + "?<redacted>"
	}
	return raw
}

func hasASCIIWhitespace(s string) bool {
	for i := range len(s) {
		switch s[i] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			return true
		}
	}
	return false
}

func hasValidPercentEncoding(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '%' {
			if i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2]) {
				return false
			}
			i += 2
		}
	}
	return true
}

func isHexDigit(b byte) bool {
	return ('0' <= b && b <= '9') || ('a' <= b && b <= 'f') || ('A' <= b && b <= 'F')
}

func validateRegularFile(path string) error {
	if path == "" {
		return errors.New("local file path must not be empty")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%q is not a regular file", path)
	}
	return nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func hasDrivePrefix(s string) bool {
	if len(s) < 2 || s[1] != ':' {
		return false
	}
	return (s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')
}

// normalizeVersion strips an optional single leading "v" and fills a missing
// patch segment (e.g. "v1.2" -> "1.2.0"), then requires strict SemVer 2.0.0.
func normalizeVersion(raw string) (string, error) {
	v := strings.TrimPrefix(raw, "v")
	if m := majorMinorPattern.FindStringSubmatch(v); m != nil {
		v = m[1] + "." + m[2] + ".0" + m[3]
	}
	if !strictSemverPattern.MatchString(v) {
		return "", fmt.Errorf("invalid version %q: must be strict semver", raw)
	}
	return v, nil
}

// sourceRepo normalizes a git remote URL, such as git@github.com:acme/tool.git,
// to https://github.com/acme/tool, stripping any userinfo, query, and fragment.
// It returns "" when the remote is not a recognized HTTP(S), SSH, or SCP URL.
func sourceRepo(remote string) string {
	s := strings.TrimSpace(remote)
	if s == "" || hasControlChar(s) {
		return ""
	}
	var scheme, host, repoPath string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		repoPath = u.EscapedPath()
		switch strings.ToLower(u.Scheme) {
		case "http", "https":
			host = u.Host
			scheme = strings.ToLower(u.Scheme)
		case "ssh":
			host = u.Hostname()
			scheme = "https"
		default:
			return ""
		}
	} else {
		// scp-like syntax: [user@]host:owner/name
		var ok bool
		host, repoPath, ok = strings.Cut(s, ":")
		if !ok {
			return ""
		}
		if _, h, ok := strings.Cut(host, "@"); ok {
			host = h
		}
		if strings.ContainsAny(host, `/\ `) || hasDrivePrefix(s) {
			return ""
		}
		if idx := strings.IndexAny(repoPath, "?#"); idx >= 0 {
			repoPath = repoPath[:idx]
		}
		scheme = "https"
	}
	repoPath = strings.TrimRight(repoPath, "/")
	repoPath = strings.TrimSuffix(repoPath, ".git")
	repoPath = strings.Trim(repoPath, "/")
	if host == "" || !strings.Contains(repoPath, "/") {
		return ""
	}
	return scheme + "://" + host + "/" + repoPath
}
