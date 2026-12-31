package executor

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

func TestClaudeGzipSpoolRefusesBeforeAttempt396(t *testing.T) {
	raw := []byte(`{"image_url":"data:image/png;base64,` + strings.Repeat("QUJD", 20<<10) + `","text":"` + strings.Repeat("x", 4096) + `"}`)
	for _, mode := range []string{"cumulative", "closed", "wrong-length"} {
		t.Run(mode, func(t *testing.T) {
			ctx, sk := spoolCtx(t, raw)
			ctx = cliproxyexecutor.WithUpstreamAttemptTracker(ctx)
			sp := bodyspool.SpoolFrom(ctx)
			req, err := bodyspool.NewHTTPRequest(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", sk)
			if err != nil {
				t.Fatal(err)
			}
			defer req.Body.Close()
			if len(sk) < 4096 || req.ContentLength != int64(len(raw)) || !sp.Has(sk) {
				t.Fatal("expected eligible spliced request")
			}
			limit := int64(2 * len(raw))
			switch mode {
			case "cumulative":
				// Fill the exact remaining logical budget at a different key, without exhausting disk.
				room := limit - sp.BlobBytes()
				n, open, err := sp.Derive(append(bytes.Clone(sk), ' '), room, func(dst io.Writer, _ io.Reader) error {
					_, err := dst.Write(make([]byte, room))
					return err
				})
				if err != nil || open == nil || n != room {
					t.Fatalf("prefill: got %d want %d, err=%v", n, room, err)
				}
			case "closed":
				if err := sp.Close(); err != nil {
					t.Fatal(err)
				}
			case "wrong-length":
				req.ContentLength++
			}
			calls := 0
			client := &http.Client{Transport: claudeFingerprintRoundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				_ = r.Body.Close()
				return nil, errors.New("unexpected send")
			})}
			resp, err := doClaudeUpstreamRequest(client, req, sk, claudeCompressionConfig(t))
			var refusal *bodyspool.Error
			if resp != nil || calls != 0 || cliproxyexecutor.UpstreamAttempted(ctx) || !errors.As(err, &refusal) || !refusal.IsRequestScoped() || refusal.Hop != bodyspool.Hop {
				t.Fatalf("expected local refusal: calls=%d response=%t", calls, resp != nil)
			}
			if mode == "cumulative" {
				if refusal.Status != http.StatusInsufficientStorage || refusal.Code != "insufficient_storage" || refusal.Limit != limit {
					t.Fatal("expected the cumulative 2N refusal")
				}
			} else if refusal.Status != http.StatusInternalServerError {
				t.Fatal("expected local spool error")
			}
		})
	}
}
