package bottle

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The examples Homebrew 7.0.0's version.rb documents for its parsers, with
// the versions Homebrew detects for them.
func TestBrewDetectVersion(t *testing.T) {
	for url, want := range map[string]string{
		"https://x/2023-09-28.tar.gz":                                                  "2023-09-28",
		"https://x/ltopers-v2017-04-14.tar.gz":                                         "2017-04-14",
		"https://github.com/foo/bar/tarball/v1.2.3":                                    "1.2.3",
		"https://github.com/sam-github/libnet/tarball/libnet-1.1.4":                    "1.1.4",
		"https://github.com/foo/bar/releases/download/v1.2/foo-1.2.0.tar.gz":           "1.2",
		"https://github.com/erlang/otp/tarball/OTP_R15B01":                             "R15B01",
		"https://x/boost_1_39_0.tar.gz":                                                "1.39.0",
		"https://x/foobar-4.5.1-1.tar.gz":                                              "4.5.1-1",
		"https://x/ruby-1.9.1-p243.tar.gz":                                             "1.9.1-p243",
		"https://x/v0.0.8-12.tar.gz":                                                   "0.0.8-12",
		"https://waf.io/waf-1.8.12":                                                    "1.8.12",
		"https://x/lame-398-1.tar.gz":                                                  "398-1",
		"https://x/foobar-4.5.1.tar.gz":                                                "4.5.1",
		"https://x/foobar-4.5.1b.tar.gz":                                               "4.5.1b",
		"https://x/foobar-4.5.0-beta1.tar.gz":                                          "4.5.0-beta1",
		"https://ftpmirror.gnu.org/libidn/libidn-1.29-win64.zip":                       "1.29",
		"https://opam.ocaml.org/archives/lablgtk.2.18.3+opam.tar.gz":                   "2.18.3",
		"https://ftpmirror.gnu.org/libtasn1/libtasn1-2.8-x86.zip":                      "2.8",
		"https://github.com/dlang/dmd/archive/v2.074.0-rc1.tar.gz":                     "2.074.0-rc1",
		"https://x/foobar4.5.1.tar.gz":                                                 "4.5.1",
		"https://x/foobar-4.5.0-bin.tar.gz":                                            "4.5.0",
		"http://www.antlr.org/download/antlr-3.4-complete.jar":                         "3.4",
		"https://x/dash_0.5.5.1.orig.tar.gz":                                           "0.5.5.1",
		"https://www.openssl.org/source/openssl-0.9.8s.tar.gz":                         "0.9.8s",
		"https://x/astyle_1.23_macosx.tar.gz":                                          "1.23",
		"http://mirrors.jenkins-ci.org/war/1.486/jenkins.war":                          "1.486",
		"https://github.com/clojure/clojurescript/releases/download/r1.9.293/cljs.jar": "1.9.293",
		"https://www.ijg.org/files/jpegsrc.v8d.tar.gz":                                 "8d",
		"https://secure.php.net/get/php-7.1.10.tar.bz2/from/this/mirror":               "7.1.10",
		"https://x/foo.tar.gz":                                                         "",
	} {
		require.Equal(t, want, brewDetectVersion(url), url)
	}
}

// Homebrew 4.6.20 has every parser 7.0 has except the GitHub release path.
func TestBrewDetectVersionLegacy(t *testing.T) {
	for url, want := range map[string][2]string{
		"https://github.com/foo/bar/releases/download/v1.2/foo-1.2.0.tar.gz":           {"1.2", "1.2.0"},
		"https://github.com/o/foo/releases/download/v1.2.3/foo-0.9.0.tar.gz":           {"1.2.3", "0.9.0"},
		"https://github.com/o/foo/releases/download/v1.2.3/foo-1.2.3.tar.gz":           {"1.2.3", "1.2.3"},
		"https://github.com/clojure/clojurescript/releases/download/r1.9.293/cljs.jar": {"1.9.293", "1.9.293"},
		"https://x/foobar-4.5.1.tar.gz":                                                {"4.5.1", "4.5.1"},
	} {
		require.Equal(t, want[0], brewDetectVersion(url), url)
		require.Equal(t, want[1], brewDetectVersionLegacy(url), url)
	}
}
