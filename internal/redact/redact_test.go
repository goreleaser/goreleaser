package redact

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/caarlos0/log"
	"github.com/stretchr/testify/require"
)

func TestRedact(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  []string
		in   string
		want string
	}{
		{
			name: "key suffix TOKEN",
			env:  []string{"GITHUB_TOKEN=abc123secret"},
			in:   "using abc123secret to auth",
			want: "using $GITHUB_TOKEN to auth",
		},
		{
			name: "key suffix PAT",
			env:  []string{"GITHUB_PAT=synthetic-pat-value"},
			in:   "using synthetic-pat-value to auth",
			want: "using $GITHUB_PAT to auth",
		},
		{
			name: "key suffix PASS",
			env:  []string{"REGISTRY_PASS=synthetic-pass-value"},
			in:   "pass=synthetic-pass-value",
			want: "pass=$REGISTRY_PASS",
		},
		{
			name: "key suffix PASSWD",
			env:  []string{"GPG_PASSWD=synthetic-passwd-value"},
			in:   "passwd=synthetic-passwd-value",
			want: "passwd=$GPG_PASSWD",
		},
		{
			name: "key suffix APIKEY",
			env:  []string{"NUGET_APIKEY=synthetic-apikey-value"},
			in:   "key=synthetic-apikey-value",
			want: "key=$NUGET_APIKEY",
		},
		{
			name: "key suffix CREDENTIAL",
			env:  []string{"STORE_CREDENTIAL=synthetic-cred-value"},
			in:   "cred=synthetic-cred-value",
			want: "cred=$STORE_CREDENTIAL",
		},
		{
			name: "key suffix KEY",
			env:  []string{"API_KEY=myapikeyval"},
			in:   "key=myapikeyval",
			want: "key=$API_KEY",
		},
		{
			name: "key suffix SECRET",
			env:  []string{"AWS_SECRET=s3cr3tvalue"},
			in:   "secret: s3cr3tvalue",
			want: "secret: $AWS_SECRET",
		},
		{
			name: "key suffix PASSWORD",
			env:  []string{"DB_PASSWORD=hunter2hunter2"},
			in:   "pass=hunter2hunter2",
			want: "pass=$DB_PASSWORD",
		},
		{
			name: "key suffix WEBHOOK",
			env:  []string{"SLACK_WEBHOOK=https://hooks.slack.com/services/T000/B000/secret"},
			in:   `Post "https://hooks.slack.com/services/T000/B000/secret": connection reset`,
			want: `Post "$SLACK_WEBHOOK": connection reset`,
		},
		{
			name: "global nfpm passphrase",
			env:  []string{"NFPM_PASSPHRASE=synthetic-signing-passphrase"},
			in:   "signing with synthetic-signing-passphrase",
			want: "signing with $NFPM_PASSPHRASE",
		},
		{
			name: "nfpm id passphrase",
			env:  []string{"NFPM_APP_PASSPHRASE=synthetic-signing-passphrase"},
			in:   "signing with synthetic-signing-passphrase",
			want: "signing with $NFPM_APP_PASSPHRASE",
		},
		{
			name: "nfpm packager passphrase",
			env:  []string{"NFPM_APP_RPM_PASSPHRASE=synthetic-signing-passphrase"},
			in:   "signing with synthetic-signing-passphrase",
			want: "signing with $NFPM_APP_RPM_PASSPHRASE",
		},
		{
			name: "value prefix sk-",
			env:  []string{"OPENAI=sk-abcdef123456"},
			in:   "token sk-abcdef123456 used",
			want: "token $OPENAI used",
		},
		{
			name: "value prefix ghp_",
			env:  []string{"GH=ghp_xxxxxxxxxxxx"},
			in:   "ghp_xxxxxxxxxxxx",
			want: "$GH",
		},
		{
			name: "value prefix ghs_",
			env:  []string{"GH_APP=ghs_xxxxxxxxxxxx"},
			in:   "ghs_xxxxxxxxxxxx",
			want: "$GH_APP",
		},
		{
			name: "value prefix ghr_",
			env:  []string{"GH_REFRESH=ghr_1234567890abcdefghijklmnopqrstuvwxyz"},
			in:   "refresh ghr_1234567890abcdefghijklmnopqrstuvwxyz",
			want: "refresh $GH_REFRESH",
		},
		{
			name: "value prefix github_pat_",
			env:  []string{"MY_VAR=github_pat_11AAAAAA0123456789_abcdefghijklmnopqrstuvwxyz"},
			in:   "using github_pat_11AAAAAA0123456789_abcdefghijklmnopqrstuvwxyz to auth",
			want: "using $MY_VAR to auth",
		},
		{
			name: "value prefix dckr_pat_",
			env:  []string{"DOCKER=dckr_pat_abcdefgh"},
			in:   "dckr_pat_abcdefgh",
			want: "$DOCKER",
		},
		{
			name: "value prefix glpat-",
			env:  []string{"GITLAB=glpat-xxxxxxxxxxxx"},
			in:   "glpat-xxxxxxxxxxxx",
			want: "$GITLAB",
		},
		{
			name: "value prefix gldt-",
			env:  []string{"GITLAB_DEPLOY=gldt-xxxxxxxxxxxx"},
			in:   "gldt-xxxxxxxxxxxx",
			want: "$GITLAB_DEPLOY",
		},
		{
			name: "value prefix npm_",
			env:  []string{"NPM=npm_1234567890abcdef"},
			in:   "npm_1234567890abcdef",
			want: "$NPM",
		},
		{
			name: "value prefix pypi-",
			env:  []string{"PYPI=pypi-1234567890abcdef"},
			in:   "pypi-1234567890abcdef",
			want: "$PYPI",
		},
		{
			name: "value prefix rubygems_",
			env:  []string{"GEM=rubygems_1234567890abcdef"},
			in:   "rubygems_1234567890abcdef",
			want: "$GEM",
		},
		{
			name: "value prefix AIza",
			env:  []string{"GOOGLE=AIzaSySyntheticExample123456"},
			in:   "AIzaSySyntheticExample123456",
			want: "$GOOGLE",
		},
		{
			name: "no match leaves string unchanged",
			env:  []string{"HOME=/home/user", "GOPATH=/go"},
			in:   "home is /home/user",
			want: "home is /home/user",
		},
		{
			name: "empty value is not redacted",
			env:  []string{"MY_TOKEN="},
			in:   "nothing here",
			want: "nothing here",
		},
		{
			name: "short value is redacted when key looks secret",
			env:  []string{"MY_TOKEN=short"},
			in:   "short",
			want: "$MY_TOKEN",
		},
		{
			name: "minimum length value is redacted",
			env:  []string{"MY_TOKEN=longenough"},
			in:   "longenough",
			want: "$MY_TOKEN",
		},
		{
			name: "KEY mid-word does not match",
			env:  []string{"KEYBOARD_LAYOUT=us"},
			in:   "layout is us",
			want: "layout is us",
		},
		{
			name: "boolean AUTH switch does not match",
			env:  []string{"USE_REGISTRY_AUTH=true"},
			in:   "cache=true",
			want: "cache=true",
		},
		{
			name: "multiple secrets",
			env:  []string{"API_KEY=key123key123", "DB_SECRET=pass456pass456"},
			in:   "key123key123 and pass456pass456",
			want: "$API_KEY and $DB_SECRET",
		},
		{
			name: "longer secret replaced first",
			env:  []string{"SHORT_TOKEN=token12345", "LONG_TOKEN=token12345-extended"},
			in:   "value: token12345-extended",
			want: "value: $LONG_TOKEN",
		},
		{
			name: "multiple occurrences of same secret",
			env:  []string{"API_KEY=secretvalue"},
			in:   "secretvalue and secretvalue again",
			want: "$API_KEY and $API_KEY again",
		},
		{
			name: "empty input string",
			env:  []string{"API_KEY=secretvalue"},
			in:   "",
			want: "",
		},
		{
			name: "nil env",
			env:  nil,
			in:   "nothing",
			want: "nothing",
		},
		{
			name: "entry without equals sign is skipped",
			env:  []string{"NOTAVALIDENTRY"},
			in:   "NOTAVALIDENTRY",
			want: "NOTAVALIDENTRY",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redact(tt.env).Replace(tt.in)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestRedactWriter(t *testing.T) {
	t.Parallel()

	env := []string{
		"API_KEY=key123key123",
		"DB_SECRET=pass456pass456",
	}

	t.Run("redacts secrets", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		w := Writer(&buf, env)
		_, err := io.WriteString(w, "using key123key123 and pass456pass456\n")
		require.NoError(t, err)
		require.Equal(t, "using $API_KEY and $DB_SECRET\n", buf.String())
	})

	t.Run("returns original byte count", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		w := Writer(&buf, env)
		input := "key123key123\n"
		n, err := io.WriteString(w, input)
		require.NoError(t, err)
		require.Equal(t, len(input), n)
	})

	t.Run("no secrets passes through", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		w := Writer(&buf, env)
		_, err := io.WriteString(w, "nothing secret here\n")
		require.NoError(t, err)
		require.Equal(t, "nothing secret here\n", buf.String())
	})

	t.Run("redacts secrets split across every write boundary", func(t *testing.T) {
		t.Parallel()
		const secret = "key123key123"
		for i := 1; i < len(secret); i++ {
			t.Run(fmt.Sprintf("split at %d", i), func(t *testing.T) {
				t.Parallel()
				var buf bytes.Buffer
				w := Writer(&buf, env)
				n, err := io.WriteString(w, secret[:i])
				require.NoError(t, err)
				require.Equal(t, i, n)
				n, err = io.WriteString(w, secret[i:])
				require.NoError(t, err)
				require.Equal(t, len(secret)-i, n)
				require.Equal(t, "$API_KEY", buf.String())
			})
		}
	})

	t.Run("prefers longer overlapping secrets across writes", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		w := Writer(&buf, []string{
			"SHORT_TOKEN=redacted-test",
			"API_KEY=redacted-test-value",
		})
		_, err := io.WriteString(w, "redacted-test")
		require.NoError(t, err)
		_, err = io.WriteString(w, "-value")
		require.NoError(t, err)
		require.Equal(t, "$API_KEY", buf.String())
	})

	t.Run("flushes incomplete secret prefix on close", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		w := Writer(&buf, env)
		_, err := io.WriteString(w, "key123")
		require.NoError(t, err)
		require.Empty(t, buf.String())
		require.NoError(t, w.Close())
		require.Equal(t, "key123", buf.String())
	})

	t.Run("redacts github_pat_ and ghr_ split across writes", func(t *testing.T) {
		t.Parallel()
		const pat = "github_pat_11AAAAAA0123456789_abcdefghijklmnopqrstuvwxyz"
		const refresh = "ghr_1234567890abcdefghijklmnopqrstuvwxyz"
		tokenEnv := []string{
			"MY_VAR=" + pat,
			"GH_REFRESH=" + refresh,
			"PLAIN_VAR=keep-me",
		}
		var buf bytes.Buffer
		w := Writer(&buf, tokenEnv)
		for _, chunk := range []string{
			"pat=", pat[:15], pat[15:],
			" refresh=", refresh[:8], refresh[8:],
			" plain=keep-me",
		} {
			n, err := io.WriteString(w, chunk)
			require.NoError(t, err)
			require.Equal(t, len(chunk), n)
		}
		require.NoError(t, w.Close())
		require.Equal(t, "pat=$MY_VAR refresh=$GH_REFRESH plain=keep-me", buf.String())
	})

	t.Run("returns zero bytes on write error", func(t *testing.T) {
		t.Parallel()
		w := Writer(&errWriter{err: io.ErrShortWrite}, env)
		n, err := io.WriteString(w, "key123key123\n")
		require.ErrorIs(t, err, io.ErrShortWrite)
		require.Equal(t, 0, n)
	})
}

func TestRedactWriterWithLogger(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		chunks []string
		want   string
	}{
		{name: "empty write", chunks: []string{""}},
		{name: "incomplete prefix", chunks: []string{"abc"}, want: "abc"},
		{name: "split secret", chunks: []string{"ab", "c", "def"}, want: "$FOO_TOKEN"},
		{name: "prefix mismatch", chunks: []string{"abc", "xyz"}, want: "abcxyz"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			w := Writer(io.MultiWriter(log.New(io.Discard).Writer(), &buf), []string{"FOO_TOKEN=abcdef"})
			for _, chunk := range tt.chunks {
				n, err := io.WriteString(w, chunk)
				require.NoError(t, err)
				require.Equal(t, len(chunk), n)
			}
			require.NoError(t, w.Close())
			require.Equal(t, tt.want, buf.String())
		})
	}
}

func TestRedactString(t *testing.T) {
	t.Parallel()

	t.Run("redacts secrets", func(t *testing.T) {
		t.Parallel()
		env := []string{"API_KEY=key123key123"}
		got := String("using key123key123 to auth", env)
		require.Equal(t, "using $API_KEY to auth", got)
	})

	t.Run("no secrets passes through", func(t *testing.T) {
		t.Parallel()
		env := []string{"API_KEY=key123key123"}
		got := String("nothing secret here", env)
		require.Equal(t, "nothing secret here", got)
	})

	t.Run("redacts credentials suffix", func(t *testing.T) {
		t.Parallel()
		env := []string{"SNAPCRAFT_STORE_CREDENTIALS=macaroon-export-value-123456"}
		got := String("using macaroon-export-value-123456", env)
		require.Equal(t, "using $SNAPCRAFT_STORE_CREDENTIALS", got)
	})
}

func TestRedactAny(t *testing.T) {
	t.Parallel()

	env := []string{"API_KEY=key123key123"}
	require.Equal(t, "tok=$API_KEY", Any("tok=key123key123", env))
	require.Equal(t, []string{"$API_KEY", "ok"}, Any([]string{"key123key123", "ok"}, env))
	errVal, ok := Any(errors.New("boom key123key123"), env).(error)
	require.True(t, ok)
	require.Equal(t, "boom $API_KEY", errVal.Error())
	require.Equal(t, 42, Any(42, env))
}

func TestRedactStrings(t *testing.T) {
	t.Parallel()

	env := []string{"API_KEY=key123key123", "DB_TOKEN=tok456tok456"}

	t.Run("nil slice", func(t *testing.T) {
		t.Parallel()
		require.Nil(t, Strings(nil, env))
	})

	t.Run("redacts elements without mutating input", func(t *testing.T) {
		t.Parallel()
		in := []string{"--key=key123key123", "--token=tok456tok456", "plain"}
		got := Strings(in, env)
		require.Equal(t, []string{"--key=$API_KEY", "--token=$DB_TOKEN", "plain"}, got)
		require.Equal(t, []string{"--key=key123key123", "--token=tok456tok456", "plain"}, in)
	})
}

func TestRedactError(t *testing.T) {
	t.Parallel()

	env := []string{"API_KEY=key123key123"}

	t.Run("nil error", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, Error(nil, env))
	})

	t.Run("unchanged error returns original", func(t *testing.T) {
		t.Parallel()
		orig := errors.New("plain error")
		got := Error(orig, env)
		require.Same(t, orig, got)
	})

	t.Run("redacts message and preserves unwrap", func(t *testing.T) {
		t.Parallel()
		sentinel := errors.New("boom")
		orig := fmt.Errorf("failed with key123key123: %w", sentinel)
		got := Error(orig, env)
		require.Equal(t, "failed with $API_KEY: boom", got.Error())
		require.ErrorIs(t, got, sentinel)
	})

	t.Run("redacts github_pat_ and ghr_ in wrapped error", func(t *testing.T) {
		t.Parallel()
		const pat = "github_pat_11AAAAAA0123456789_abcdefghijklmnopqrstuvwxyz"
		const refresh = "ghr_1234567890abcdefghijklmnopqrstuvwxyz"
		tokenEnv := []string{
			"MY_VAR=" + pat,
			"GH_REFRESH=" + refresh,
			"PLAIN_VAR=keep-me",
		}
		sentinel := errors.New("auth failed")
		orig := fmt.Errorf("pat=%s refresh=%s plain=keep-me: %w", pat, refresh, sentinel)
		got := Error(orig, tokenEnv)
		require.Equal(t, "pat=$MY_VAR refresh=$GH_REFRESH plain=keep-me: auth failed", got.Error())
		require.ErrorIs(t, got, sentinel)
	})

	t.Run("bare exec.ExitError is unchanged", func(t *testing.T) {
		t.Parallel()
		exitErr := exec.CommandContext(t.Context(), "sh", "-c", "exit 1").Run()
		require.Error(t, exitErr)
		got := Error(exitErr, []string{"TEST_A_SECRET=x"})
		require.Equal(t, "exit status 1", got.Error())

		wrapped := fmt.Errorf("cmd with key123key123: %w", exitErr)
		gotWrapped := Error(wrapped, env)
		require.Equal(t, "cmd with $API_KEY: exit status 1", gotWrapped.Error())
		require.ErrorIs(t, gotWrapped, exitErr)
	})
}

func TestWriterMatchesStringAcrossChunks(t *testing.T) {
	t.Parallel()
	env := []string{
		"SHORT_TOKEN=aba",
		"LONG_TOKEN=abacus",
		"OTHER_TOKEN=bac",
		"UNICODE_TOKEN=\xc3\xa9_secret",
	}
	for _, input := range []string{
		"ordinary output\n",
		"abacus aba bac\n",
		"prefix abacus and a trailing ab",
		"aba",
		"abacus",
		"\xc3\xa9_secret and \xc3\xa9",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			for size := 1; size <= len(input); size++ {
				var out bytes.Buffer
				w := Writer(&out, env)
				for i := 0; i < len(input); i += size {
					_, err := io.WriteString(w, input[i:min(i+size, len(input))])
					require.NoError(t, err)
				}
				require.NoError(t, w.Close())
				require.Equal(t, String(input, env), out.String(), "chunk size %d", size)
			}
		})
	}
}

type errWriter struct{ err error }

func (e *errWriter) Write([]byte) (int, error) { return 0, e.err }

func BenchmarkWriter(b *testing.B) {
	data := []byte(strings.Repeat("building package example.com/project/internal/component\n", 600))
	for _, count := range []int{0, 1, 16, 64} {
		b.Run(fmt.Sprintf("secrets=%d", count), func(b *testing.B) {
			env := make([]string, count)
			for i := range env {
				env[i] = fmt.Sprintf("SERVICE_%d_TOKEN=secret-value-%032d", i, i)
			}
			w := Writer(io.Discard, env)
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if _, err := w.Write(data); err != nil {
					b.Fatal(err)
				}
			}
			require.NoError(b, w.Close())
		})
	}
}
