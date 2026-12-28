package bodyspool_test

import (
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestURLCommaBoundary241(t *testing.T) {
	const prefix = `data:image/png\u003bx=`
	const sep = `;base64,`
	checkURLCommaBoundary(t, prefix, sep, []int{len(prefix) + len(sep), 255, 256})
}

func TestURLDelimiterWindow342(t *testing.T) {
	checkURLCommaBoundary(t, `data:image/png;x=`, `\u003Bbase64\u002c`, []int{255, 256})
}

func checkURLCommaBoundary(t *testing.T, prefix, sep string, offsets []int) {
	for _, comma := range offsets {
		header := prefix + strings.Repeat("1", comma+1-len(prefix)-len(sep)) + sep
		for _, tc := range []struct {
			name    string
			from    tr.Format
			pattern string
		}{
			{"chat", tr.FormatOpenAI, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"#"}}]}]}`},
			{"responses", tr.FormatOpenAIResponse, `{"model":"m","input":[{"role":"user","type":"message","content":[{"type":"input_image","image_url":"#"}]}]}`},
		} {
			for _, tail := range []struct {
				name, raw string
				malformed bool
			}{
				{"canonical", "QUJD", false},
				{"unicode", `QUJ\u0044`, false},
				{"slash", `QUJ\/`, false},
				{"short", `QUJ\u004`, true},
				{"nonhex", `QUJ\u00GG`, true},
			} {
				t.Run(strconv.Itoa(comma)+"/"+tc.name+"/"+tail.name, func(t *testing.T) {
					media := strings.Repeat("QUJD", 16384) + tail.raw
					raw := []byte(strings.Replace(tc.pattern, "#", header+media, 1))
					opt := bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, InlineLimit: 64 << 10, Hop: "cpa"}
					if tail.malformed {
						opt.InlineLimit = 0
					}
					sk, sp, err := bodyspool.Ingest(splitChunks{bytes.NewReader(raw), 7}, opt)
					if err != nil {
						t.Fatal(err)
					}
					defer sp.Close()
					if tail.malformed {
						if sp.Blobs() != 0 || !bytes.Equal(sk, raw) || json.Valid(sk) {
							t.Fatal("malformed payload hidden")
						}
						return
					}
					markers := 2
					if comma < 256 {
						markers = 1
						if !bytes.Contains(sk, []byte(header)) || sp.BlobBytes() != int64(len(media)) {
							t.Fatal("changed short header placement")
						}
					}
					if !json.Valid(sk) || sp.Blobs() != 1 || len(sk) > 512 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != markers {
						t.Fatal("placement")
					}
					for _, limit := range []int{len(sk) - 1, len(sk)} {
						opt.InlineLimit = int64(limit)
						_, other, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
						defer other.Close()
						var e *bodyspool.Error
						if limit < len(sk) {
							if !errors.As(err, &e) || e.Status != 413 || e.Code != "request_too_large" || e.Limit != int64(limit) {
								t.Fatal("missing inline refusal")
							}
						} else if err != nil || other.Blobs() != 1 {
							t.Fatal("exact limit")
						}
					}
					for _, to := range []tr.Format{"", tr.FormatCodex, tr.FormatClaude, tr.FormatOpenAI} {
						want, wire := raw, sk
						if to != "" {
							want = tr.TranslateRequest(tc.from, to, "m", bytes.Clone(raw), true)
							wire = tr.TranslateRequest(tc.from, to, "m", bytes.Clone(sk), true)
						}
						if !sp.Has(wire) {
							t.Fatalf("lost payload %s", to)
						}
						for range 2 {
							r, n, err := sp.Reader(wire)
							if err != nil || n != int64(len(want)) {
								t.Fatalf("length %s: %v", to, err)
							}
							got, err := io.ReadAll(r)
							if err != nil || !bytes.Equal(got, want) {
								t.Fatalf("bytes %s: %v", to, err)
							}
						}
					}
				})
			}
		}
	}
}
