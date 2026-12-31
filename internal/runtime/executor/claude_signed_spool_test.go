package executor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func claudeSignedSpoolInput(t *testing.T, stream bool, textSize int) []byte {
	t.Helper()
	source := map[string]string{"type": "base64", "media_type": "image/png", "data": strings.Repeat("QUJD", 32<<10)}
	content := []any{map[string]any{"type": "image", "source": source}, map[string]string{"type": "text", "text": strings.Repeat("x", textSize)}}
	raw, err := json.Marshal(map[string]any{
		"model": "claude-sonnet-4-5", "max_tokens": 16, "stream": stream,
		"messages": []any{map[string]any{"role": "user", "content": content}},
	})
	if err != nil {
		t.Fatal("synthetic request construction failed")
	}
	return raw
}

// Read both byte streams independently. Never log the body or request headers.
func readClaudeSignedWire(t *testing.T, req *http.Request, compressed bool) []byte {
	t.Helper()
	read := func(r io.ReadCloser) []byte {
		data, err := io.ReadAll(r)
		if closeErr := r.Close(); err != nil || closeErr != nil || int64(len(data)) != req.ContentLength {
			t.Fatal("wire read or Content-Length mismatch")
		}
		return data
	}
	wire := read(req.Body)
	if req.GetBody == nil {
		t.Fatal("missing replay reader")
	}
	replay, err := req.GetBody()
	if err != nil || replay == nil {
		t.Fatal("opening replay failed")
	}
	again := read(replay)
	if !bytes.Equal(wire, again) {
		t.Fatal("wire and replay differ")
	}
	coding := req.Header.Get("Content-Encoding")
	if compressed {
		if coding != "gzip" {
			t.Fatal("eligible request not compressed")
		}
		wire = gunzipClaudeTestBody(t, wire)
		again = gunzipClaudeTestBody(t, again)
	} else if coding != "" {
		t.Fatal("unexpected request encoding")
	}
	if !bytes.Equal(wire, again) {
		t.Fatal("decoded replay differs")
	}
	if bytes.Contains(wire, []byte(bodyspool.MarkerPrefix)) {
		t.Error("unresolved spool reference on decoded wire")
	}
	return wire
}

func TestClaudeSignedSpoolSendBoundary(t *testing.T) {
	for _, tc := range []struct {
		name          string
		spool, enable bool
		size          int
	}{
		{"ordinary", false, true, 0}, {"ordinary-disabled", false, false, 0},
		{"below", true, true, 4095}, {"at", true, true, 4096}, {"above", true, true, 4097}, {"disabled", true, false, 4097},
	} {
		t.Run(tc.name, func(t *testing.T) {
			billing := generateBillingHeader(true, "2.1.220", "offline", "cli", "", false, "", "")
			raw, err := ensureClaudeBillingHeaderCCHPlaceholder(claudeSignedSpoolInput(t, false, 1), billing)
			if err != nil {
				t.Fatal("billing setup failed")
			}
			ctx, body := t.Context(), raw
			if tc.spool {
				ctx, body = spoolCtx(t, raw)
				// Match the helper's skeleton-size gate exactly without changing the media.
				if len(body) >= tc.size {
					t.Fatal("unexpected initial skeleton length")
				}
				pad := bytes.Repeat([]byte(" "), tc.size-len(body))
				body = append(body, pad...)
				raw = append(raw, pad...)
			}
			sp := bodyspool.SpoolFrom(ctx)
			if sp.Has(body) != tc.spool {
				t.Fatal("wrong spool state")
			}
			want, err := signAnthropicMessagesBody(raw)
			if _, ok := claudeBillingCCHDigitsOffset(raw); err != nil || !ok {
				t.Fatal("full-body signing failed")
			}
			signed, err := signAnthropicMessagesBodySpliced(sp, body)
			if err != nil || len(signed) != len(body) || (tc.spool && len(signed) != tc.size) {
				t.Fatal("splice signing failed")
			}
			req, err := bodyspool.NewHTTPRequest(withClaudeBodyCacheFinalized(ctx, true), http.MethodPost, "https://api.anthropic.com/v1/messages", signed)
			if err != nil || req.GetBody == nil || req.ContentLength != int64(len(want)) {
				t.Fatal("request construction failed")
			}
			defer func() {
				if errClose := req.Body.Close(); errClose != nil {
					t.Error("request close failed")
				}
			}()
			plain := req.Clone(req.Context())
			plain.Body, err = req.GetBody()
			if err != nil || plain.Body == nil || !bytes.Equal(readClaudeSignedWire(t, plain, false), want) {
				t.Fatal("signed request mismatched before compression")
			}
			calls := 0
			client := &http.Client{Transport: claudeFingerprintRoundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				decoded := readClaudeSignedWire(t, r, tc.enable && len(signed) >= 4096)
				if !bytes.Equal(decoded, want) {
					t.Error("decoded wire differs from signed full request")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header), Request: r}, nil
			})}
			cfg := &config.Config{Claude: config.ClaudeConfig{UpstreamRequestCompression: tc.enable}}
			resp, err := doClaudeUpstreamRequest(client, req, signed, cfg)
			if err != nil || resp == nil || calls != 1 {
				t.Fatal("unexpected send outcome")
			}
			if err := resp.Body.Close(); err != nil {
				t.Fatal("response close failed")
			}
		})
	}
}

// A synthetic 415 exposes the same finalized request as plain bytes; a second
// execution would generate independent billing fields and is not an oracle.
func TestClaudeSignedSpoolExecutorWire(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			ctx, sk := spoolCtx(t, claudeSignedSpoolInput(t, stream, 8192))
			cfg := &config.Config{Claude: config.ClaudeConfig{UpstreamRequestCompression: true}}
			auth := directClaudeOAuthAuth()
			key, base := claudeCreds(auth)
			if !isClaudeOAuthToken(key) || base != "" || cfg.ProxyURL != "" || auth.ProxyURL != "" {
				t.Fatal("expected synthetic signing policy and no origin or proxy overrides")
			}
			var attempts [][]byte
			transport := claudeFingerprintRoundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if len(attempts) >= 2 {
					t.Fatal("unexpected extra attempt")
				}
				attempts = append(attempts, readClaudeSignedWire(t, req, len(attempts) == 0))
				return &http.Response{StatusCode: http.StatusUnsupportedMediaType, Header: make(http.Header), Body: http.NoBody, Request: req}, nil
			})
			ctx = context.WithValue(ctx, "cliproxy.roundtripper", http.RoundTripper(transport))
			e := NewClaudeExecutor(cfg)
			req := cliproxyexecutor.Request{Model: "claude-sonnet-4-5", Payload: sk}
			opts := cliproxyexecutor.Options{Stream: stream, SourceFormat: sdktranslator.FormatClaude, ResponseFormat: sdktranslator.FormatClaude}
			var err error
			if stream {
				_, err = e.ExecuteStream(ctx, auth, req, opts)
			} else {
				_, err = e.Execute(ctx, auth, req, opts)
			}
			if err == nil || len(attempts) != 2 {
				t.Fatal("expected mock encoding rejection and one plain fallback")
			}
			plain := attempts[1]
			if _, ok := claudeBillingCCHDigitsOffset(plain); !ok || !bytes.Contains(plain, bytes.Repeat([]byte("QUJD"), 32<<10)) {
				t.Fatal("plain fallback lacks signed full media")
			}
			signed, err := signAnthropicMessagesBody(plain)
			if err != nil || !bytes.Equal(plain, signed) {
				t.Fatal("plain fallback signature mismatch")
			}
			if !bytes.Equal(attempts[0], signed) {
				t.Error("compressed attempt differs from reconstructed signed request")
			}
		})
	}
}
