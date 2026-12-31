//go:build linux

package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool/bodyspooltest"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/clienterror"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
	"golang.org/x/sys/unix"
)

func codexSpoolFree(t *testing.T, dir string) int64 {
	t.Helper()
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		t.Fatal("cannot sample spool free space")
	}
	return int64(st.Bavail) * int64(st.Frsize)
}

func codexDispatchSpool(t *testing.T, deny bool) (context.Context, []byte, int64) {
	t.Helper()
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("cannot secure spool directory")
	}
	const reserve int64 = 1
	rt, err := bodyspool.NewRuntime(config.BodySpoolConfig{Enabled: true, CgroupDir: bodyspooltest.CgroupDir(t), Dir: dir, DiskReserveBytes: reserve}, nil)
	if err != nil {
		t.Fatal("spool runtime setup failed")
	}
	if deny {
		// Keep the runtime directory and anonymous file on disk. Only the
		// private path used for the spool's free-space probe will change.
		alias := filepath.Join(t.TempDir(), "probe")
		if err := os.Symlink(dir, alias); err != nil {
			t.Fatal("cannot create private spool alias")
		}
		dir = alias
	}
	raw := io.MultiReader(
		strings.NewReader(`{"model":"gpt-5","input":[{"role":"user","content":[{"type":"input_text","text":"offline"},{"type":"input_image","image_url":"data:image/png;base64,`),
		strings.NewReader(strings.Repeat("QUJD", (6<<20)/4)),
		strings.NewReader(`"}]}]}`))
	sk, sp, err := bodyspool.Ingest(raw, bodyspool.Options{Dir: dir, Threshold: rt.Cfg.ThresholdBytes, Reserve: reserve, Hop: bodyspool.Hop})
	if err != nil {
		t.Fatal("ingest failed before executor")
	}
	sr := rt.NewRequest("", true)
	sr.SetSpool(sp)
	t.Cleanup(sr.Close)
	if sp.Blobs() != 1 || !sp.Has(sk) || sp.BlobBytes() != 6<<20 {
		t.Fatal("missing expected spool blob")
	}
	if deny {
		// Before any executor starts, atomically point statfs at zero-space procfs.
		// The open O_TMPFILE descriptor still refers to the original disk file.
		if err := os.Symlink("/proc", dir+".next"); err != nil {
			t.Fatal("cannot prepare zero-space probe")
		}
		if err := os.Rename(dir+".next", dir); err != nil {
			t.Fatal("cannot install zero-space probe")
		}
		if codexSpoolFree(t, dir) != 0 {
			t.Fatal("expected zero available bytes on procfs")
		}
	}
	return bodyspool.WithRequest(t.Context(), sr), sk, reserve
}

func runCodexSpoolAttempt(t *testing.T, ctx context.Context, sk []byte, model string, stream bool, rt http.RoundTripper) (bool, error) {
	t.Helper()
	cfg, auth := codexCompressionConfig(), codexCompressionAuth()
	if cfg.ProxyURL != "" || auth.ProxyURL != "" || cliproxyexecutor.RequestProxyURL(ctx) != "" {
		t.Fatal("proxy would bypass mock transport")
	}
	ctx = cliproxyexecutor.WithUpstreamAttemptTracker(context.WithValue(ctx, "cliproxy.roundtripper", rt))
	e := NewCodexExecutor(cfg)
	req := cliproxyexecutor.Request{Model: model, Payload: bytes.Clone(sk)}
	opts := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream}
	var err error
	if stream {
		result, streamErr := e.ExecuteStream(ctx, auth, req, opts)
		err = streamErr
		if err == nil {
			for chunk := range result.Chunks {
				if chunk.Err != nil {
					err = errors.New("unexpected asynchronous stream failure")
				}
			}
		} else if result != nil {
			t.Fatal("failed preparation returned a stream")
		}
	} else {
		resp, execErr := e.Execute(ctx, auth, req, opts)
		err = execErr
		if err != nil && len(resp.Payload) != 0 {
			t.Fatal("failed attempt returned a payload")
		}
	}
	return cliproxyexecutor.UpstreamAttempted(ctx), err
}

func TestCodexSpoolFloorRefusesBeforeDispatch(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			ctx, sk, reserve := codexDispatchSpool(t, true)
			calls := 0
			rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				_ = r.Body.Close()
				return nil, errors.New("unexpected dispatch")
			})
			attempted, err := runCodexSpoolAttempt(t, ctx, sk, "gpt-5", stream, rt)
			if attempted || calls != 0 {
				t.Error("storage denial reached the transport boundary")
			}
			var scoped cliproxyexecutor.RequestScopedError
			if !errors.As(err, &scoped) || !scoped.IsRequestScoped() || clienterror.HTTPStatusFromError(err) != http.StatusInsufficientStorage {
				t.Fatal("expected synchronous request-scoped 507")
			}
			var refusal *bodyspool.Error
			if !errors.As(err, &refusal) || refusal.Code != "insufficient_storage" || refusal.Limit != reserve || refusal.Hop != bodyspool.Hop {
				t.Fatal("unexpected storage refusal")
			}
			detail := ojson.GetBytes([]byte(err.Error()), "error")
			if detail.Get("code").String() != refusal.Code || detail.Get("hop").String() != refusal.Hop || detail.Get("limit_bytes").Int() != reserve {
				t.Fatal("missing externally visible refusal fields")
			}
		})
	}
}

func TestCodexSpoolChangedModelReplay(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			ctx, sk, _ := codexDispatchSpool(t, false)
			dec, err := zstd.NewReader(nil)
			if err != nil {
				t.Fatal("decoder setup failed")
			}
			defer dec.Close()
			var held io.ReadCloser
			var first []byte
			// Model selection is driven here, not by the conductor. A 503 does not
			// trigger the executor's plain encoding fallback.
			for i, model := range []string{"gpt-5", "gpt-5-mini"} {
				calls := 0
				rt := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					wire := readCodexCompressionBody(t, r.Body)
					if r.Header.Get("Content-Encoding") != "zstd" || r.ContentLength != int64(len(wire)) || r.GetBody == nil {
						t.Fatal("expected replayable compressed dispatch")
					}
					decoded, err := dec.DecodeAll(wire, nil)
					if err != nil || ojson.GetBytes(decoded, "model").String() != model || !bytes.Contains(decoded, bytes.Repeat([]byte("QUJD"), (6<<20)/4)) {
						t.Fatal("wrong model or missing reconstructed media")
					}
					// StreamRequestClient clears the factory when Do returns. Open it here.
					replay, err := r.GetBody()
					if err != nil || replay == nil {
						t.Fatal("cannot open transport replay")
					}
					if i == 0 {
						held, first = replay, wire
						t.Cleanup(func() { _ = held.Close() })
						prefix := make([]byte, 8)
						if _, err := io.ReadFull(held, prefix); err != nil || len(first) <= len(prefix) || !bytes.Equal(prefix, first[:8]) {
							t.Fatal("first replay prefix mismatch")
						}
						return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: http.NoBody, Request: r}, nil
					}
					if bytes.Equal(first, wire) || !bytes.Equal(readCodexCompressionBody(t, replay), wire) {
						t.Fatal("changed model replay mismatch")
					}
					rest, err := io.ReadAll(held)
					if err != nil || !bytes.Equal(rest, first[8:]) {
						t.Fatal("earlier live replay changed during second dispatch")
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + codexCompletedEventBody + "\n\n")), Request: r}, nil
				})
				attempted, err := runCodexSpoolAttempt(t, ctx, sk, model, stream, rt)
				if !attempted || calls != 1 {
					t.Fatal("expected one tracked dispatch per model")
				}
				if (i == 0 && clienterror.HTTPStatusFromError(err) != http.StatusServiceUnavailable) || (i == 1 && err != nil) {
					t.Fatal("unexpected executor outcome")
				}
			}
		})
	}
}
