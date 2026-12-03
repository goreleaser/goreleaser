// Package packslip builds unsigned Packslip release/v1 in-toto statements
// from GoReleaser archive and raw binary artifacts.
package packslip

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/goreleaser/goreleaser/v2/internal/artifact"
	upstream "github.com/jdx/packslip/go"
)

var (
	strictSemverPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-((?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(?:\.(?:0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*))?(?:\+([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)
	majorMinorPattern   = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)((?:-.+|\+.+)?)$`)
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

		format, err := resolveFormat(a)
		if err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: cannot describe %q: %w", uploadName, err)
		}

		if err := validateDownloadURL(c.DownloadURL); err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: artifact %q: %w", uploadName, err)
		}

		if err := validateRegularFile(a.Path); err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: artifact %q: %w", uploadName, err)
		}

		described, err := describe(a, out, uploadName, format, c.DownloadURL)
		if err != nil {
			return PreparedStatement{}, fmt.Errorf("packslip: cannot describe %q: %w", uploadName, err)
		}

		if _, dup := seenNames[uploadName]; dup {
			return PreparedStatement{}, fmt.Errorf("packslip: duplicate artifact name %q", uploadName)
		}
		seenNames[uploadName] = struct{}{}

		if prev, dup := seenURLs[c.DownloadURL]; dup {
			return PreparedStatement{}, fmt.Errorf("packslip: duplicate download URL %q for %q and %q", c.DownloadURL, prev, uploadName)
		}
		seenURLs[c.DownloadURL] = uploadName

		sel := selectorKey{
			os:      described.OS,
			arch:    described.Arch,
			variant: described.Variant,
			format:  described.Format,
		}
		if prev, dup := seenSelectors[sel]; dup {
			return PreparedStatement{}, fmt.Errorf(
				"packslip: duplicate install selector (%s/%s, format %s) for %q and %q",
				described.OS, described.Arch, described.Format, prev, uploadName,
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

func describe(a *artifact.Artifact, out *artifact.ArchiveOutput, uploadName, format, downloadURL string) (upstream.Artifact, error) {
	if !isSupportedOS(out.GOOS) {
		return upstream.Artifact{}, fmt.Errorf("unsupported GOOS %q", out.GOOS)
	}
	arch, variant, err := validateGoTarget(out.Target)
	if err != nil {
		return upstream.Artifact{}, err
	}

	var bin upstream.Bin
	switch a.Type {
	case artifact.UploadableBinary:
		if err := validateSingleFileName("raw binary basename", out.RawBasename); err != nil {
			return upstream.Artifact{}, err
		}
		bin = upstream.NewBareBin(uploadName, format, out.RawBasename)
		if bin.Name == "" {
			return upstream.Artifact{}, fmt.Errorf("raw binary basename %q has empty command name", out.RawBasename)
		}
	case artifact.UploadableArchive:
		if err := validateArchiveEntryPath(out.EntryName); err != nil {
			return upstream.Artifact{}, err
		}
		bin = upstream.NewBin(out.EntryName)
		if bin.Name == "" {
			return upstream.Artifact{}, fmt.Errorf("archive entry %q has empty command name", out.EntryName)
		}
	default:
		return upstream.Artifact{}, fmt.Errorf("unsupported artifact type %s", a.Type)
	}

	return upstream.Artifact{
		Name:    uploadName,
		OS:      out.GOOS,
		Arch:    arch,
		Variant: variant,
		URL:     downloadURL,
		Format:  format,
		Bin:     []upstream.Bin{bin},
	}, nil
}

func resolveFormat(a *artifact.Artifact) (string, error) {
	raw := artifact.ExtraOr(*a, artifact.ExtraFormat, "")
	switch a.Type {
	case artifact.UploadableBinary:
		if raw != "binary" {
			return "", fmt.Errorf("unsupported raw binary format %q", raw)
		}
		return "raw", nil
	case artifact.UploadableArchive:
		switch raw {
		case "tar.gz", "zip":
			return raw, nil
		default:
			return "", fmt.Errorf("unsupported archive format %q", raw)
		}
	default:
		return "", fmt.Errorf("unsupported artifact type %s", a.Type)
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

// validateGoTarget requires an explicit supported default-level Go target.
// It checks target fields directly instead of trusting an empty upstream
// Variant as proof that the build used the default level.
func validateGoTarget(t artifact.GoTarget) (arch, variant string, err error) {
	if err := checkUnsetTargetFields(t); err != nil {
		return "", "", err
	}

	switch t.GOARCH {
	case "amd64":
		if t.GOAMD64 != "" && t.GOAMD64 != "v1" {
			return "", "", fmt.Errorf("non-default GOAMD64 %q is not supported", t.GOAMD64)
		}
	case "arm64":
		if t.GOARM64 != "" && t.GOARM64 != "v8.0" {
			return "", "", fmt.Errorf("non-default GOARM64 %q is not supported", t.GOARM64)
		}
	case "386":
		if t.GO386 != "" && t.GO386 != "sse2" {
			return "", "", fmt.Errorf("non-default GO386 %q is not supported", t.GO386)
		}
	case "arm":
		if err := validateDefaultGoarm(t.GOARM, t.FloatABI); err != nil {
			return "", "", err
		}
	case "ppc64", "ppc64le":
		if t.GOPPC64 != "" && t.GOPPC64 != "power8" {
			return "", "", fmt.Errorf("non-default GOPPC64 %q is not supported", t.GOPPC64)
		}
	case "riscv64":
		if t.GORISCV64 != "" && t.GORISCV64 != "rva20u64" {
			return "", "", fmt.Errorf("non-default GORISCV64 %q is not supported", t.GORISCV64)
		}
	case "mips", "mipsle", "mips64", "mips64le":
		if t.GOMIPS != "" && t.GOMIPS != "hardfloat" {
			return "", "", fmt.Errorf("non-default GOMIPS %q is not supported", t.GOMIPS)
		}
	case "s390x", "loong64":
	default:
		return "", "", fmt.Errorf("unsupported GOARCH %q", t.GOARCH)
	}

	ut := goTarget(t)
	arch = ut.Arch()
	variant = ut.Variant()
	if arch == "" {
		return "", "", fmt.Errorf("unsupported GOARCH %q", t.GOARCH)
	}
	if variant != "" {
		return "", "", fmt.Errorf("non-default Go variant %q is not supported", variant)
	}
	return arch, variant, nil
}

func validateDefaultGoarm(goarm, floatABI string) error {
	if goarm == "" {
		return errors.New("GOARM must be set explicitly for arm targets")
	}
	ver, inlineABI, hasComma := strings.Cut(goarm, ",")
	if hasComma && inlineABI != "softfloat" && inlineABI != "hardfloat" {
		return fmt.Errorf("unsupported GOARM %q", goarm)
	}
	abi := inlineABI
	if floatABI != "" {
		if floatABI != "softfloat" && floatABI != "hardfloat" {
			return fmt.Errorf("unsupported ARM float ABI %q", floatABI)
		}
		if inlineABI != "" && inlineABI != floatABI {
			return fmt.Errorf("conflicting GOARM %q and float ABI %q", goarm, floatABI)
		}
		abi = floatABI
	}
	switch ver {
	case "5":
		if abi != "" && abi != "softfloat" {
			return fmt.Errorf("non-default GOARM %q with float ABI %q is not supported", ver, abi)
		}
	case "6", "7":
		if abi != "" && abi != "hardfloat" {
			return fmt.Errorf("non-default GOARM %q with float ABI %q is not supported", ver, abi)
		}
	default:
		return fmt.Errorf("unsupported GOARM %q", goarm)
	}
	return nil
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
	if hasControlChar(raw) || strings.TrimSpace(raw) != raw {
		return fmt.Errorf("invalid download URL %q", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid download URL %q: %w", raw, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return fmt.Errorf("download URL %q must use http or https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("download URL %q must have a host", raw)
	}
	if u.User != nil {
		return fmt.Errorf("download URL %q must not contain userinfo", raw)
	}
	return nil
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
