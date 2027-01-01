package version

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	for _, v := range []string{
		"",
		"1.2.3",
		"1.2.3-rc.1+build.5",
		"1.2.3-SNAPSHOT-abc1234",
		"0.0.0_next",
	} {
		require.NoError(t, Check(v), v)
	}
	for _, v := range []string{
		`1.0.0"; system("id"); x = "`,
		`1.0.0#{system("id")}`,
		"1.0.0;id",
		"1.0.0$(id)",
		"1.0.0`id`",
		"1.0.0 ${builtins.currentTime}",
		"1.0.0\nid",
		"feature/foo",
		"0.2.0%(echo id)",
		"0.2.0%{lua:print(1)}",
	} {
		require.ErrorContains(t, Check(v), "invalid characters", v)
	}
}

func TestFromTag(t *testing.T) {
	for tag, want := range map[string]string{
		"v1.2.3":                  "1.2.3",
		"1.2.3":                   "1.2.3",
		"v1.2.3-SNAPSHOT-abc":     "1.2.3-SNAPSHOT-abc",
		"net/v1.0.0":              "1.0.0",
		"tools/cmd_x/v2.1.0-rc.1": "2.1.0-rc.1",
		"net/v2/v2.0.0+build.1":   "2.0.0+build.1",
		"a.b/c-d/_e/v0.1.0":       "0.1.0",
	} {
		got, err := FromTag(tag)
		require.NoError(t, err, tag)
		require.Equal(t, want, got, tag)
	}
	for _, tag := range []string{
		"../v1.0.0",
		"a/../b/v1.0.0",
		"./v1.0.0",
		"/v1.0.0",
		"a//v1.0.0",
		"a/./v1.0.0",
		".git/v1.0.0",
		"-a/v1.0.0",
		"v1.0.0/x",
		"net/1.0.0",
		"net/v1.0",
		"net/v01.0.0",
		"net/v1.0.0/",
		"a b/v1.0.0",
		"a$(id)/v1.0.0",
		"a`id`/v1.0.0",
		"a;id/v1.0.0",
		`a"/v1.0.0`,
		"{{.Env.X}}/v1.0.0",
		"net/v1.0.0;id",
		"net/v1.0.0$(id)",
		"net\n/v1.0.0",
		`a\b/v1.0.0`,
	} {
		_, err := FromTag(tag)
		require.ErrorContains(t, err, "invalid characters", tag)
	}
}
