package golang

import (
	"regexp"
	"strings"

	"github.com/goreleaser/goreleaser/v2/internal/builders/base"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/goreleaser/goreleaser/v2/pkg/context"
)

var (
	proxyQuotedFetchRe = regexp.MustCompile(`(?:^|: )(?:read|Get) "https?://[^\s"]+/(?:@v/[^\s"]+|@latest|lookup/[^\s"]+|tile/[^\s"]+)": (.+)$`)
	modQuotedFetchRe   = regexp.MustCompile(`(?:^|: )[^\s":]+@v[^\s":]+: (?:read|Get) "https?://[^\s"]+": (.+)$`)
	proxyReadingRe     = regexp.MustCompile(`(?:^|: )reading https?://\S+/(?:@v/[^\s:]+|@latest|lookup/[^\s:]+|tile/[^\s:]+): (.+)$`)
	modReadingRe       = regexp.MustCompile(`(?:^|: )[^\s":]+@v[^\s":]+: reading https?://\S+: (.+)$`)
	httpStatusRe       = regexp.MustCompile(`^[1-5][0-9]{2}\b`)
	transientStatusRe  = regexp.MustCompile(`^(?:429|500|502|503|504)\b`)
)

func execBuild(ctx *context.Context, build config.Build, cmd, env []string) error {
	if isProxiedBuild(ctx, build) {
		return base.ExecWithRetry(ctx, cmd, env, build.Dir, isTransientGoModDownloadOutput)
	}
	return base.Exec(ctx, cmd, env, build.Dir)
}

func isProxiedBuild(ctx *context.Context, build config.Build) bool {
	return ctx.Config.GoMod.Proxy && !ctx.Snapshot && (build.UnproxiedDir != "" || build.UnproxiedMain != "")
}

func isTransientGoModDownloadOutput(output string) bool {
	inServerResponse := false
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "\tserver response:") {
			inServerResponse = true
			continue
		}
		if inServerResponse {
			if strings.HasPrefix(line, "\t") {
				continue
			}
			inServerResponse = false
		}
		if m := proxyQuotedFetchRe.FindStringSubmatch(line); len(m) == 2 {
			if isTransientProxyTransport(m[1]) {
				return true
			}
		}
		if m := modQuotedFetchRe.FindStringSubmatch(line); len(m) == 2 {
			if isTransientProxyTransport(m[1]) {
				return true
			}
		}
		if m := proxyReadingRe.FindStringSubmatch(line); len(m) == 2 {
			if isTransientReadingDetail(m[1]) {
				return true
			}
		}
		if m := modReadingRe.FindStringSubmatch(line); len(m) == 2 {
			if isTransientReadingDetail(m[1]) {
				return true
			}
		}
	}
	return false
}

func isTransientReadingDetail(detail string) bool {
	if httpStatusRe.MatchString(detail) {
		return transientStatusRe.MatchString(detail)
	}
	return isTransientProxyTransport(detail)
}

func isTransientProxyTransport(detail string) bool {
	if strings.Contains(detail, "stream error:") && strings.Contains(detail, "INTERNAL_ERROR") {
		return true
	}
	if strings.Contains(detail, "http2: server sent GOAWAY") ||
		strings.Contains(detail, "http2: client connection lost") {
		return true
	}
	if detail == "EOF" ||
		strings.HasSuffix(detail, ": EOF") ||
		strings.Contains(detail, "unexpected EOF") {
		return true
	}
	lower := strings.ToLower(detail)
	return strings.Contains(lower, "connection reset by peer") ||
		strings.Contains(lower, "wsarecv: an existing connection was forcibly closed") ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "i/o timeout") ||
		strings.Contains(lower, "tls handshake timeout") ||
		strings.Contains(lower, "timeout awaiting response headers") ||
		strings.Contains(lower, "client.timeout exceeded") ||
		strings.Contains(lower, "context deadline exceeded")
}
