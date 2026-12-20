package retryx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caarlos0/log"
	"github.com/goreleaser/goreleaser/v2/internal/gio"
	"github.com/goreleaser/goreleaser/v2/internal/testctx"
	"github.com/goreleaser/goreleaser/v2/pkg/config"
	"github.com/stretchr/testify/require"
)

func retryConfig(attempts uint) config.Retry {
	return config.Retry{
		Attempts: attempts,
		Delay:    10 * time.Second,
		MaxDelay: 5 * time.Minute,
	}
}

func TestIsNetworkError(t *testing.T) {
	for _, s := range []string{
		"connection reset by peer",
		"network is unreachable",
		"connection closed unexpectedly",
		"connection refused",
		"tls handshake timeout",
		"i/o timeout",
		"CONNECTION RESET",
		"TLS Handshake Timeout",
		"write: broken pipe",
		"net/http: timeout awaiting response headers",
		"context deadline exceeded",
	} {
		t.Run(s, func(t *testing.T) {
			require.True(t, IsNetworkError(errors.New(s)))
		})
	}
	t.Run("io.EOF", func(t *testing.T) {
		require.True(t, IsNetworkError(io.EOF))
	})
	t.Run("wrapped io.EOF", func(t *testing.T) {
		require.True(t, IsNetworkError(fmt.Errorf("read: %w", io.EOF)))
	})
	t.Run("io.ErrUnexpectedEOF", func(t *testing.T) {
		require.True(t, IsNetworkError(io.ErrUnexpectedEOF))
	})
}

func TestIsNetworkErrorNil(t *testing.T) {
	require.False(t, IsNetworkError(nil))
}

func TestIsNetworkErrorNotNetwork(t *testing.T) {
	for _, s := range []string{
		"file not found",
		"permission denied",
		"dial tcp: lookup example.com: no such host",
		"",
	} {
		t.Run(s, func(t *testing.T) {
			require.False(t, IsNetworkError(errors.New(s)))
		})
	}
}

func TestDoSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := Do(testctx.Wrap(t.Context()), retryConfig(3), func() error {
			return nil
		}, nil)
		require.NoError(t, err)
	})
}

func TestDoRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		err := Do(testctx.Wrap(t.Context()), retryConfig(3), func() error {
			if calls.Add(1) < 3 {
				return errors.New("transient")
			}
			return nil
		}, nil)
		require.NoError(t, err)
		require.Equal(t, int32(3), calls.Load())
	})
}

func TestDoExhausted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		err := Do(testctx.Wrap(t.Context()), retryConfig(3), func() error {
			calls.Add(1)
			return errors.New("always fails")
		}, nil)
		require.ErrorContains(t, err, "always fails")
		require.Equal(t, int32(3), calls.Load())
	})
}

func TestDoRetryIf(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		retryable := errors.New("retryable")
		fatal := errors.New("fatal")

		var calls atomic.Int32
		err := Do(testctx.Wrap(t.Context()), retryConfig(5), func() error {
			if calls.Add(1) == 1 {
				return retryable
			}
			return fatal
		}, func(err error) bool {
			return errors.Is(err, retryable)
		})
		require.ErrorIs(t, err, fatal)
		require.Equal(t, int32(2), calls.Load())
	})
}

func TestDoWithDataSuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		val, err := DoWithData(testctx.Wrap(t.Context()), retryConfig(3), func() (string, error) {
			return "hello", nil
		}, nil)
		require.NoError(t, err)
		require.Equal(t, "hello", val)
	})
}

func TestDoWithDataRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		val, err := DoWithData(testctx.Wrap(t.Context()), retryConfig(3), func() (int, error) {
			if calls.Add(1) < 3 {
				return 0, errors.New("transient")
			}
			return 42, nil
		}, nil)
		require.NoError(t, err)
		require.Equal(t, 42, val)
		require.Equal(t, int32(3), calls.Load())
	})
}

func TestDoWithDataExhausted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		val, err := DoWithData(testctx.Wrap(t.Context()), retryConfig(2), func() (string, error) {
			return "", errors.New("always fails")
		}, nil)
		require.ErrorContains(t, err, "always fails")
		require.Empty(t, val)
	})
}

func TestDoWithDataRetryIf(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		retryable := errors.New("retryable")
		fatal := errors.New("fatal")

		var calls atomic.Int32
		val, err := DoWithData(testctx.Wrap(t.Context()), retryConfig(5), func() (string, error) {
			if calls.Add(1) == 1 {
				return "", retryable
			}
			return "", fatal
		}, func(err error) bool {
			return errors.Is(err, retryable)
		})
		require.ErrorIs(t, err, fatal)
		require.Empty(t, val)
		require.Equal(t, int32(2), calls.Load())
	})
}

func TestHTTPError(t *testing.T) {
	t.Run("network error", func(t *testing.T) {
		err := HTTP(errors.New("connection reset"), nil)
		require.True(t, IsRetriable(err))
	})
	t.Run("500", func(t *testing.T) {
		err := HTTP(errors.New("internal server error"), &http.Response{StatusCode: 500})
		require.True(t, IsRetriable(err))
	})
	t.Run("502", func(t *testing.T) {
		err := HTTP(errors.New("bad gateway"), &http.Response{StatusCode: 502})
		require.True(t, IsRetriable(err))
	})
	t.Run("503", func(t *testing.T) {
		err := HTTP(errors.New("service unavailable"), &http.Response{StatusCode: 503})
		require.True(t, IsRetriable(err))
	})
	t.Run("429", func(t *testing.T) {
		err := HTTP(errors.New("rate limited"), &http.Response{StatusCode: 429})
		require.True(t, IsRetriable(err))
	})
	t.Run("404 not retriable", func(t *testing.T) {
		err := HTTP(errors.New("not found"), &http.Response{StatusCode: 404})
		require.False(t, IsRetriable(err))
	})
	t.Run("422 not retriable", func(t *testing.T) {
		err := HTTP(errors.New("unprocessable"), &http.Response{StatusCode: 422})
		require.False(t, IsRetriable(err))
	})
	t.Run("nil error", func(t *testing.T) {
		require.NoError(t, HTTP(nil, &http.Response{StatusCode: 500}))
	})
	t.Run("nil resp", func(t *testing.T) {
		err := HTTP(errors.New("dial failed"), nil)
		require.Equal(t, 0, err.(HTTPError).Status)
	})
	t.Run("unwrap", func(t *testing.T) {
		inner := errors.New("inner")
		err := HTTP(inner, &http.Response{StatusCode: 503})
		require.ErrorIs(t, err, inner)
	})
	t.Run("plain error not retriable", func(t *testing.T) {
		require.False(t, IsRetriable(errors.New("something")))
	})
	t.Run("403 with RetryAfter is retriable", func(t *testing.T) {
		err := HTTPError{
			Err:        errors.New("secondary rate limit"),
			Status:     http.StatusForbidden,
			RetryAfter: 5 * time.Second,
		}
		require.True(t, IsRetriable(err))
	})
	t.Run("403 without RetryAfter not retriable", func(t *testing.T) {
		err := HTTP(errors.New("forbidden"), &http.Response{StatusCode: http.StatusForbidden})
		require.False(t, IsRetriable(err))
	})
}

func TestDoRedactsRetryLog(t *testing.T) {
	const secret = "retry-secret-value-123456"
	var logs bytes.Buffer
	previous := log.Log
	log.Log = log.New(&logs)
	t.Cleanup(func() { log.Log = previous })

	synctest.Test(t, func(t *testing.T) {
		ctx := testctx.Wrap(t.Context())
		ctx.Env["RETRY_API_KEY"] = secret
		var calls atomic.Int32
		err := Do(ctx, retryConfig(2), func() error {
			if calls.Add(1) == 1 {
				return errors.New("transient error with " + secret)
			}
			return nil
		}, nil)
		require.NoError(t, err)
	})
	require.NotContains(t, logs.String(), secret)
	require.Contains(t, logs.String(), "$RETRY_API_KEY")
}

func TestDoHonorsRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		start := time.Now()
		err := Do(testctx.Wrap(t.Context()), retryConfig(2), func() error {
			if calls.Add(1) == 1 {
				return HTTPError{
					Err:        errors.New("secondary rate limit"),
					Status:     http.StatusForbidden,
					RetryAfter: 30 * time.Second,
				}
			}
			return nil
		}, IsRetriable)
		require.NoError(t, err)
		require.Equal(t, int32(2), calls.Load())
		// Delay base in retryConfig is 10s; RetryAfter (30s) must take precedence.
		require.GreaterOrEqual(t, time.Since(start), 30*time.Second)
	})
}

func TestRetriable(t *testing.T) {
	t.Run("nil passthrough", func(t *testing.T) {
		require.NoError(t, Retriable(nil))
	})
	t.Run("is retriable", func(t *testing.T) {
		err := Retriable(errors.New("retry me"))
		require.True(t, IsRetriable(err))
	})
	t.Run("unwrap", func(t *testing.T) {
		inner := errors.New("inner")
		err := Retriable(inner)
		require.ErrorIs(t, err, inner)
	})
	t.Run("overrides 422", func(t *testing.T) {
		// A 422 wrapped in Retriable should still be retriable
		err := Retriable(HTTP(errors.New("exists"), &http.Response{StatusCode: 422}))
		require.True(t, IsRetriable(err))
	})
}

func TestUnrecoverable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := Unrecoverable(errors.New("permanent"))
		var calls atomic.Int32
		result := Do(testctx.Wrap(t.Context()), retryConfig(5), func() error {
			calls.Add(1)
			return err
		}, nil)
		require.ErrorContains(t, result, "permanent")
		require.Equal(t, int32(1), calls.Load())
	})
}

func TestDoRespectsContextCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var calls atomic.Int32
		err := Do(testctx.Wrap(ctx), retryConfig(10), func() error {
			if calls.Add(1) == 2 {
				cancel()
			}
			return errors.New("keep failing")
		}, nil)
		require.Error(t, err)
		require.LessOrEqual(t, calls.Load(), int32(3))
	})
}

func TestDoRedactsSecretErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		envKey string
		envVal string
		rawURL string
		want   string
	}{
		"telegram bot token": {
			envKey: "TELEGRAM_TOKEN",
			envVal: "123456:secret-tg-token",
			rawURL: "https://api.telegram.org/bot123456:secret-tg-token/sendMessage",
			want:   "https://api.telegram.org/bot$TELEGRAM_TOKEN/sendMessage",
		},
		"discord webhook token": {
			envKey: "DISCORD_WEBHOOK_TOKEN",
			envVal: "secret-discord-token",
			rawURL: "https://discord.com/api/webhooks/111/secret-discord-token",
			want:   "https://discord.com/api/webhooks/111/$DISCORD_WEBHOOK_TOKEN",
		},
		"slack webhook": {
			envKey: "SLACK_WEBHOOK",
			envVal: "https://hooks.slack.com/services/T000/B000/secret-slack-token",
			rawURL: "https://hooks.slack.com/services/T000/B000/secret-slack-token",
			want:   "$SLACK_WEBHOOK",
		},
		"mattermost webhook": {
			envKey: "MATTERMOST_WEBHOOK",
			envVal: "https://chat.example.com/hooks/secret-mm-key",
			rawURL: "https://chat.example.com/hooks/secret-mm-key",
			want:   "$MATTERMOST_WEBHOOK",
		},
		"teams webhook": {
			envKey: "TEAMS_WEBHOOK",
			envVal: "https://outlook.office.com/webhook/secret-teams-token",
			rawURL: "https://outlook.office.com/webhook/secret-teams-token",
			want:   "$TEAMS_WEBHOOK",
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				prev := log.Log
				log.Log = log.New(gio.Safe(&logs))
				t.Cleanup(func() { log.Log = prev })

				ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
					tc.envKey: tc.envVal,
				}))

				var calls atomic.Int32
				err := Do(ctx, retryConfig(2), func() error {
					calls.Add(1)
					ue := &url.Error{
						Op:  "Post",
						URL: tc.rawURL,
						Err: errors.New("read: connection reset by peer"),
					}
					return HTTP(fmt.Errorf("failed to post webhook: %w", ue), nil)
				}, IsRetriable)

				require.Error(t, err)
				require.Equal(t, int32(2), calls.Load())
				require.True(t, IsRetriable(err))
				require.True(t, IsNetworkError(err))
				require.Contains(t, err.Error(), tc.want)
				require.Contains(t, err.Error(), "connection reset by peer")
				require.NotContains(t, err.Error(), tc.envVal)
				require.Contains(t, logs.String(), "retrying")
				require.Contains(t, logs.String(), tc.want)
				require.NotContains(t, logs.String(), tc.envVal)
			})
		})
	}
}

func TestDoWithDataRedactsSecretErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const secret = "secret-data-token"
		ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
			"API_TOKEN": secret,
		}))
		_, err := DoWithData(ctx, retryConfig(2), func() (string, error) {
			return "", HTTP(&url.Error{
				Op:  "Get",
				URL: "https://api.example.com/v1/resource?api_key=" + secret,
				Err: io.ErrUnexpectedEOF,
			}, nil)
		}, IsRetriable)
		require.Error(t, err)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.Contains(t, err.Error(), "$API_TOKEN")
		require.NotContains(t, err.Error(), secret)
	})
}

func TestDoRedactsUnrecoverableSecretError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const webhook = "https://hooks.slack.com/services/T/B/secret-unrecoverable-token"
		ctx := testctx.Wrap(t.Context(), testctx.WithEnv(map[string]string{
			"SLACK_WEBHOOK": webhook,
		}))
		var calls atomic.Int32
		err := Do(ctx, retryConfig(5), func() error {
			calls.Add(1)
			return Unrecoverable(&url.Error{
				Op:  "Post",
				URL: webhook,
				Err: errors.New("connection reset by peer"),
			})
		}, nil)
		require.Error(t, err)
		require.Equal(t, int32(1), calls.Load())
		require.Contains(t, err.Error(), "$SLACK_WEBHOOK")
		require.NotContains(t, err.Error(), webhook)
	})
}
