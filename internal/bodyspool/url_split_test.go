package bodyspool_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	sess "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type splitChunks struct {
	r *bytes.Reader
	n int
}

func (c splitChunks) Read(p []byte) (int, error) { return c.r.Read(p[:min(len(p), c.n)]) }

func TestFirstSemicolon241(t *testing.T) {
	const literal = "data:image/png;"
	for _, tc := range []struct{ name, prefix string }{
		{"literal", literal},
		{"lower", `data:image/png\u003b`},
		{"upper", `data:image/png\u003B`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded string
			if json.Unmarshal([]byte(`"`+tc.prefix+`"`), &decoded) != nil || decoded != literal {
				t.Fatal("not the same decoded prefix")
			}
			for name, end := range map[string]string{"canonical": "QUJD", "mixed": `QUJ\u0044`} {
				t.Run(name, func(t *testing.T) {
					checkURLRanges(t, tc.prefix, "x="+strings.Repeat("p", 65537), strings.Repeat("QUJD", 16384)+end)
				})
			}
		})
	}
}

func checkURLRanges(t *testing.T, prefix, params, media string) {
	checkRawURLRanges(t, prefix, params, ";base64,", media)
}

func checkRawURLRanges(t *testing.T, prefix, params, sep, media string) {
	url := prefix + params + sep + media
	for _, tc := range []struct {
		name    string
		from    tr.Format
		pattern string
	}{
		{"chat", tr.FormatOpenAI, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"#"}}]}]}`},
		{"responses", tr.FormatOpenAIResponse, `{"model":"m","input":[{"role":"user","type":"message","content":[{"type":"input_image","image_url":"#"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(strings.Replace(tc.pattern, "#", url, 1))
			if !json.Valid(raw) {
				t.Fatal("invalid fixture")
			}
			opt := bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, InlineLimit: 64 << 10, Hop: "cpa"}
			for _, size := range []int{1, 7, 65536} {
				sk, sp, err := bodyspool.Ingest(splitChunks{bytes.NewReader(raw), size}, opt)
				if err != nil {
					t.Fatal(err)
				}
				defer sp.Close()
				if !json.Valid(sk) || sp.Blobs() != 1 || sp.BlobBytes() != int64(len(params)+len(sep)+len(media)) || len(sk) > 512 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 2 {
					t.Fatal("expected two ranges in one blob")
				}
				if !bytes.Contains(sk, []byte(prefix+bodyspool.MarkerPrefix)) || !bytes.Contains(sk, []byte(sep+bodyspool.MarkerPrefix)) {
					t.Fatal("lost raw header")
				}
				if size == 1 {
					for _, limit := range []int{0, len(sk) - 1, len(sk), 16 << 20} {
						budget := opt
						budget.InlineLimit = int64(limit)
						other, spool, err := bodyspool.Ingest(bytes.NewReader(raw), budget)
						defer spool.Close()
						var e *bodyspool.Error
						if limit == len(sk)-1 {
							if !errors.As(err, &e) || e.Status != 413 || e.Code != "request_too_large" || e.Limit != int64(limit) {
								t.Fatal("limit")
							}
						} else if err != nil || spool.Blobs() != 1 || len(other) != len(sk) {
							t.Fatal("placement")
						}
					}
				}
				red := sp.Redact(sk)
				if bytes.Count(red, []byte(bodyspool.MarkerPrefix+strings.Repeat("x", 32))) != 2 || bytes.Contains(red, []byte(params[:30])) || bytes.Contains(red, []byte(media[:30])) || sp.Has(red) || len(red) != len(sk) {
					t.Fatal("redaction")
				}
				if a, b := sess.DeriveID(tc.from, raw, "trial"), sess.DeriveID(tc.from, sk, "trial"); a == "" || a != b || len(fingerprints(tc.from, raw)) == 0 || !reflect.DeepEqual(fingerprints(tc.from, raw), fingerprints(tc.from, sk)) {
					t.Fatal("identity")
				}
				for _, to := range []tr.Format{"", tr.FormatCodex, tr.FormatClaude, tr.FormatOpenAI} {
					want, wire := raw, sk
					if to != "" {
						want = tr.TranslateRequest(tc.from, to, "m", bytes.Clone(raw), true)
						wire = tr.TranslateRequest(tc.from, to, "m", bytes.Clone(sk), true)
					}
					if !sp.Has(wire) {
						t.Fatalf("no marker %s", to)
					}
					if n, err := sp.Size(wire); err != nil || n != int64(len(want)) {
						t.Fatalf("size %s", to)
					}
					sr := new(bodyspool.Request)
					sr.SetSpool(sp)
					req, err := bodyspool.NewHTTPRequest(bodyspool.WithRequest(t.Context(), sr), http.MethodPost, "https://example.invalid/", wire)
					if err != nil || req.ContentLength != int64(len(want)) || req.GetBody == nil {
						t.Fatalf("request %s: %v", to, err)
					}
					again, err := req.GetBody()
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range []io.ReadCloser{req.Body, again} {
						got, err := io.ReadAll(r)
						if closeErr := r.Close(); err != nil || closeErr != nil || !bytes.Equal(got, want) {
							t.Fatalf("bytes %s", to)
						}
					}
				}
				for _, start := range []int{bytes.Index(sk, []byte(bodyspool.MarkerPrefix)), bytes.LastIndex(sk, []byte(bodyspool.MarkerPrefix))} {
					bad := bytes.Clone(sk)
					bad[start+len(bodyspool.MarkerPrefix)+32+1] = 'x'
					var e *bodyspool.Error
					if r, _, err := sp.Reader(bad); r != nil || !errors.As(err, &e) || e.Code != "marker_unresolved" || e.Status != 500 {
						t.Fatal("bad reference accepted")
					}
				}
			}
		})
	}
}

func TestFirstSemicolonFallback241(t *testing.T) {
	opt := bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, Hop: "cpa"}
	for _, tc := range []struct {
		name, sep, tail string
		valid           bool
	}{
		{"nonhex", `\u003G`, `QUJD`, false},
		{"short", `\u003`, `QUJD`, false},
		{"quoted-backslash", `\\u003b`, `QUJD`, true},
		{"not-semicolon", `\u003a`, `QUJD`, true},
		{"payload-short", `\u003b`, `QUJ\u004`, false},
		{"payload-nonhex", `;`, `QUJ\u00GG`, false},
		{"payload-not-base64", `;`, `QUJ\u003c`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"image_url":"data:image/png` + tc.sep + `x=` + strings.Repeat("p", 65537) + `;base64,` + tc.tail + `"}`)
			got, sp, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
			if err != nil {
				t.Fatal(err)
			}
			defer sp.Close()
			if sp.Blobs() != 0 || !bytes.Equal(got, raw) || json.Valid(got) != tc.valid {
				t.Fatal("fallback must preserve input for JSON validation")
			}
		})
	}
}

func TestLongCanonicalURLWithoutBase64(t *testing.T) {
	body := `{"image_url":"data:text/plain;x=` + strings.Repeat("p", 65537) + `,plain"}`
	sk, sp := ingest(t, body)
	if sp.Blobs() != 1 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 1 || bytes.Contains(sk, []byte("data:")) {
		t.Fatal("changed legacy placement")
	}
	if got, err := sp.Materialize(sk, int64(len(body)), "test"); err != nil || string(got) != body {
		t.Fatal("changed legacy bytes")
	}
}

func TestSplitWitnessCompatibility342(t *testing.T) {
	for param, value := range map[string]string{"plain": "q", "escaped": `\u0071`} {
		for payload, block := range map[string]string{"plain": "QUJD", "escaped": `QUJ\u0044`} {
			t.Run(param+"/"+payload, func(t *testing.T) {
				checkURLRanges(t, "data:image/png;", "x="+strings.Repeat("p", 65537)+value, strings.Repeat("QUJD", 16384)+block)
			})
		}
	}
}
