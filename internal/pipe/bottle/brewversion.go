package bottle

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

// brewDetectVersion returns the version Homebrew scans from a formula's
// source URL, or "" when it finds none. It ports Version.detect from
// Homebrew 7.0.0 (Library/Homebrew/version.rb and version/parser.rb):
// the parsers run in Homebrew's order and the first one that matches wins,
// so a date or another number earlier in the URL beats the release version.
func brewDetectVersion(sourceURL string) string {
	return detectVersion(sourceURL, true)
}

// brewDetectVersionLegacy is Version.detect from Homebrew 4.6.20, which
// lacks 7.0's GitHub release path parser. Every other parser is the same.
func brewDetectVersionLegacy(sourceURL string) string {
	return detectVersion(sourceURL, false)
}

func detectVersion(sourceURL string, releasePath bool) string {
	spec, err := url.QueryUnescape(sourceURL)
	if err != nil {
		return ""
	}
	for _, p := range brewVersionParsers {
		if p.releasePath && !releasePath {
			continue
		}
		s := spec
		if p.stem {
			s = brewStem(spec)
		}
		m := p.re.FindStringSubmatch(s)
		if len(m) < 2 || m[1] == "" {
			continue
		}
		if p.underscores {
			return strings.ReplaceAll(m[1], "_", ".")
		}
		return m[1]
	}
	return ""
}

type brewVersionParser struct {
	re *regexp.Regexp
	// stem matches against the file name without its extension, the way
	// Homebrew's StemParser does; otherwise the whole URL (UrlParser).
	stem bool
	// underscores turns a boost-style 1_39_0 into 1.39.0.
	underscores bool
	// releasePath marks the GitHub release path parser, which Homebrew
	// added in 7.0.0. Older Homebrew skips it.
	releasePath bool
}

const (
	brewNumericWithOptionalDots = `(?:\d+(?:\.\d+)*)`
	brewNumericWithDots         = `(?:\d+(?:\.\d+)+)`
	brewMinorOrPatch            = `(?:\d+(?:\.\d+){1,2})`
	brewContentSuffix           = `(?:[._-](?i:bin|dist|stable|src|sources?|final|full))`
	brewPrereleaseSuffix        = `(?:[._-]?(?i:alpha|beta|pre|rc)\.?\d{0,2})`
)

func stemParser(re string) brewVersionParser {
	return brewVersionParser{re: regexp.MustCompile(re), stem: true}
}

func urlParser(re string) brewVersionParser {
	return brewVersionParser{re: regexp.MustCompile(re)}
}

// brewVersionParsers is VERSION_PARSERS from Homebrew 7.0.0's version.rb,
// in order. Ruby's {,n} is written {0,n}.
var brewVersionParsers = []brewVersionParser{
	stemParser(`(?:^|[._-]?)v?(\d{4}-\d{2}-\d{2})`),
	urlParser(`github\.com/.+/(?:zip|tar)ball/(?:v|\w+-)?((?:\d+[._-])+\d*)$`),
	{re: regexp.MustCompile(`github\.com/.+/releases/download/(?:[rvV]_?)?(` + brewNumericWithDots + `)/`), releasePath: true},
	urlParser(`[_-]([Rr]\d+[AaBb]\d*(?:-\d+)?)`),
	{re: regexp.MustCompile(`((?:\d+_)+\d+)$`), stem: true, underscores: true},
	stemParser(`[_-](` + brewNumericWithDots + `-(?:p|P|rc|RC)?\d+)` + brewContentSuffix + `?$`),
	stemParser(`^v?(` + brewNumericWithDots + `(?:-` + brewNumericWithOptionalDots + `)+)`),
	urlParser(`[-v](` + brewNumericWithOptionalDots + `)$`),
	stemParser(`-(\d+-\d+)`),
	stemParser(`-(` + brewNumericWithOptionalDots + `)$`),
	stemParser(`-(` + brewNumericWithOptionalDots + `(?:.post\d+)?)$`),
	stemParser(`-(` + brewNumericWithOptionalDots + `(?:[abc]|rc|RC)\d*)$`),
	stemParser(`-(` + brewNumericWithOptionalDots + `-(?:alpha|beta|rc)\d*)$`),
	stemParser(`-(` + brewMinorOrPatch + `)-w(?:in)?(?:32|64)$`),
	stemParser(`\.(` + brewMinorOrPatch + `)\+opam$`),
	stemParser(`[_-](` + brewMinorOrPatch + `(?:-\d+)?)[._-](?:i[36]86|x86|x64(?:[_-](?:32|64))?)$`),
	stemParser(`[-.vV]?(` + brewNumericWithDots + brewPrereleaseSuffix + `)`),
	stemParser(`(` + brewNumericWithOptionalDots + `)$`),
	stemParser(`[-vV](` + brewNumericWithDots + `[abc]?)` + brewContentSuffix + `$`),
	stemParser(`-(` + brewNumericWithDots + `)-`),
	stemParser(`_(` + brewNumericWithOptionalDots + `[abc]?)\.orig$`),
	stemParser(`-v?(\d[^-]+)`),
	stemParser(`_v?(\d[^_]+)`),
	urlParser(`/(?:[rvV]_?)?(\d+\.\d+(?:\.\d+){0,2})`),
	stemParser(`\.v(\d+[a-z]?)`),
	urlParser(`[-.vV]?(` + brewNumericWithDots + brewPrereleaseSuffix + `?)`),
}

var (
	brewSourceforgeDownload = regexp.MustCompile(`(?:sourceforge\.net|sf\.net)/.*/download$`)
	brewNoFileExtension     = regexp.MustCompile(`\.[^a-zA-Z]+$`)
	brewBottleExt           = regexp.MustCompile(`\.([a-z0-9_]+)\.bottle\.(?:(\d+)\.)?tar\.gz$`)
	brewArchiveExt          = regexp.MustCompile(`(\.(?:tar|cpio|pax)\.(?:gz|bz2|lz|xz|zst|Z))$`)
	brewVersionLikeExt      = regexp.MustCompile(`\b\d+\.\d+[^.]*$`)
)

// brewStem is StemParser.process_spec: the file name without the extension
// Homebrew's Pathname#extname finds.
func brewStem(spec string) string {
	if brewSourceforgeDownload.MatchString(spec) {
		dir := path.Dir(spec)
		return strings.TrimSuffix(path.Base(dir), brewExtname(dir))
	}
	if brewNoFileExtension.MatchString(spec) {
		return path.Base(spec)
	}
	return strings.TrimSuffix(path.Base(spec), brewExtname(spec))
}

// brewExtname is Homebrew's Pathname#extname.
func brewExtname(p string) string {
	base := path.Base(p)
	if m := brewBottleExt.FindString(base); m != "" {
		return m
	}
	if m := brewArchiveExt.FindStringSubmatch(base); m != nil {
		return m[1]
	}
	if brewVersionLikeExt.MatchString(base) && !strings.HasSuffix(base, ".7z") {
		return ""
	}
	// Ruby's File.extname ignores leading dots.
	trimmed := strings.TrimLeft(base, ".")
	if i := strings.LastIndexByte(trimmed, '.'); i >= 0 {
		return trimmed[i:]
	}
	return ""
}
