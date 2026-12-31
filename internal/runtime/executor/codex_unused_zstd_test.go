//go:build linux

package executor

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexUnusedZstdSegment(t *testing.T) {
	// A real PNG, above the default spill threshold. Put the image discriminator
	// after the URL to avoid a compressible repeated field name before the blob.
	im := image.NewNRGBA(image.Rect(0, 0, 128, 128))
	_, _ = rand.New(rand.NewSource(399)).Read(im.Pix)
	for i := 3; i < len(im.Pix); i += 4 {
		im.Pix[i] = 255
	}
	var pngBytes bytes.Buffer
	if png.Encode(&pngBytes, im) != nil {
		t.Fatal("PNG setup failed")
	}
	raw := []byte(`{"model":"gpt-5","input":[{"role":"user","content":[{"image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(pngBytes.Bytes()) + `","type":"input_image"}]}]}`)
	withInstructions := func(b []byte) []byte {
		return bytes.Replace(b, []byte(`"input":`), []byte(`"instructions":"`+strings.Repeat("x", 4096)+`","input":`), 1)
	}
	for _, mode := range []string{"useful-alone", "after-plain"} {
		t.Run(mode, func(t *testing.T) {
			// Identical ingress in both arms: changing the second key must not resize 2N.
			ctx, sk := spoolCtx(t, raw)
			sp := bodyspool.SpoolFrom(ctx)
			if !sp.Has(sk) || sp.BlobBytes() < 64<<10 {
				t.Fatal("missing default-size media splice")
			}
			e := NewCodexExecutor(codexCompressionConfig())
			build := func(key []byte) (*http.Request, []byte, error) {
				return e.cacheHelper(ctx, sdktranslator.FormatOpenAIResponse, "https://chatgpt.com/backend-api/codex/responses", cliproxyexecutor.Request{Payload: key}, key, codexCompressionAuth())
			}
			if mode == "after-plain" {
				req, final, err := build(sk)
				if err != nil {
					t.Fatal("first request preparation failed")
				}
				wire := readCodexCompressionBody(t, req.Body)
				if !sp.Has(final) || req.Header.Get("Content-Encoding") != "" || !bytes.Equal(wire, raw) {
					t.Fatal("fixture did not produce an exact plain fallback")
				}
				src, plain, err := sp.Reader(final)
				var candidate bytes.Buffer
				if err != nil || codexZstdFill(&candidate, src) != nil || int64(candidate.Len()) < plain || sp.BlobBytes()+int64(candidate.Len()) > 2*int64(len(raw)) {
					t.Fatal("expected non-beneficial zstd output that fits before publication")
				}
				// Lookup only: on a miss, abort before writing or publishing anything.
				miss := errors.New("not cached")
				n, open, err := sp.Derive(final, plain, func(io.Writer, io.Reader) error { return miss })
				if err == nil && open != nil && n == int64(candidate.Len()) {
					t.Error("unused zstd segment was published")
				} else if err != miss || n != 0 || open != nil {
					t.Fatal("unexpected lookup outcome")
				}
			}
			second := withInstructions(sk)
			if bytes.Equal(sk, second) || !sp.Has(second) {
				t.Fatal("missing independent spliced key")
			}
			req, _, err := build(second)
			if err != nil {
				var refusal *bodyspool.Error
				if errors.As(err, &refusal) && refusal.Status == http.StatusInsufficientStorage && refusal.Code == "insufficient_storage" && refusal.IsRequestScoped() && refusal.Limit == 2*int64(len(raw)) {
					t.Fatal("second key refused by cumulative limit")
				}
				t.Fatal("unexpected second request preparation error")
			}
			wire := readCodexCompressionBody(t, req.Body)
			want := withInstructions(raw)
			if req.Header.Get("Content-Encoding") != "zstd" || req.ContentLength != int64(len(wire)) || len(wire) >= len(want) || sp.BlobBytes()+int64(len(wire)) > 2*int64(len(raw)) {
				t.Fatal("expected independently useful second key within 2N")
			}
			dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
			if err != nil {
				t.Fatal("decoder setup failed")
			}
			defer dec.Close()
			got, err := dec.DecodeAll(wire, nil)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatal("wrong second key content")
			}
		})
	}
}
