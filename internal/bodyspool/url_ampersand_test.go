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
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool/bodyspooltest"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sess "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestParameterAmpersand342(t *testing.T) {
	// An escaped payload byte exercises the raw/Doc witness independently of the header.
	media := strings.Repeat("QUJD", 16384) + `QUJ\u0044`
	for _, src := range []struct {
		name    string
		from    tr.Format
		pattern string
	}{
		{"chat", tr.FormatOpenAI, `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"#"}}]}]}`},
		{"responses", tr.FormatOpenAIResponse, `{"model":"m","input":[{"role":"user","type":"message","content":[{"type":"input_image","image_url":"#"}]}]}`},
	} {
		for _, head := range []struct {
			name string
			pad  int
		}{{"short", 1}, {"long", 65537}} {
			t.Run(src.name+"/"+head.name, func(t *testing.T) {
				var id string
				var fp []string
				literal := make(map[string][]byte)
				for _, amp := range []string{`&`, `\u0026`} {
					url := `data:image/png;x=` + strings.Repeat("p", head.pad) + `;label=a` + amp + `b;base64,` + media
					raw := []byte(strings.Replace(src.pattern, "#", url, 1))
					if !json.Valid(raw) {
						t.Fatal("invalid fixture")
					}
					sk, sp := ingest(t, string(raw))
					if head.name == "short" {
						if sp.Blobs() != 1 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 1 || !bytes.Contains(sk, []byte(`;label=a`+amp+`b;base64,`)) {
							t.Fatal("short header must stay visible")
						}
					} else if sp.Blobs() != 0 || !bytes.Equal(sk, raw) {
						t.Fatal("long header must stay inline")
					}
					opt := bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, InlineLimit: 64 << 10, Hop: bodyspool.Hop}
					_, limited, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
					defer limited.Close()
					var refusal *bodyspool.Error
					if head.name == "long" {
						if !errors.As(err, &refusal) || refusal.Status != 413 || refusal.Code != "request_too_large" || refusal.Limit != opt.InlineLimit {
							t.Fatalf("inline budget: %v", err)
						}
					} else if err != nil || limited.Blobs() != 1 {
						t.Fatalf("payload spill: %v", err)
					}
					gotID, gotFP := sess.DeriveID(src.from, raw, "trial"), fingerprints(src.from, raw)
					if gotID == "" || len(gotFP) == 0 || sess.DeriveID(src.from, sk, "trial") != gotID || !reflect.DeepEqual(fingerprints(src.from, sk), gotFP) {
						t.Fatal("identity changed on ingest")
					}
					if amp == "&" {
						id, fp = gotID, gotFP
					} else if gotID != id || reflect.DeepEqual(fp, gotFP) {
						t.Fatal("expected canonical ID but raw large-media fingerprints")
					}
					rt := &bodyspool.Runtime{Cfg: config.BodySpoolConfig{KPath: 9}, Charger: &bodyspool.Charger{CgroupDir: bodyspooltest.CgroupDir(t), Hop: bodyspool.Hop}}
					sr := rt.NewRequest("", true)
					sr.SetSpool(sp)
					defer sr.Close()
					for _, to := range []tr.Format{"", tr.FormatOpenAI, tr.FormatCodex, tr.FormatClaude} {
						for _, doc := range []bool{false, true} {
							if to == "" && doc {
								continue
							}
							route := "raw"
							if to != "" {
								route = to.String()
								if doc {
									route += "/doc"
								}
							}
							translate := func(b []byte) []byte {
								if to == "" {
									return b
								}
								req := tr.RequestEnvelope{Format: src.from, Model: "m", Stream: true, Body: bytes.Clone(b)}
								if doc {
									out := tr.TranslateRequestEnvelopeDoc(t.Context(), src.from, to, req)
									if out.Err != nil || out.Doc == nil {
										t.Fatalf("%s: %v", route, out.Err)
									}
									return out.Doc.Bytes()
								}
								out := tr.TranslateRequestEnvelope(t.Context(), src.from, to, req)
								if out.Err != nil {
									t.Fatalf("%s: %v", route, out.Err)
								}
								return out.Body
							}
							want, wire := translate(raw), translate(sk)
							if !json.Valid(want) || !bytes.Contains(want, []byte(strings.Repeat("QUJD", 16))) || sp.Has(wire) != (head.name == "short") {
								t.Fatalf("%s: missing media or wrong placement", route)
							}
							preserve := to == "" || src.from == tr.FormatOpenAI && to == tr.FormatOpenAI || src.from == tr.FormatOpenAIResponse && to == tr.FormatCodex
							drop := src.from == tr.FormatOpenAI && to == tr.FormatClaude
							token := "&"
							if preserve {
								token = amp
							}
							if drop {
								if bytes.Contains(want, []byte(";label=")) {
									t.Fatal("unexpected Claude Chat parameters")
								}
							} else if !bytes.Contains(want, []byte(`;label=a`+token+`b`)) {
								t.Fatalf("%s: unexpected parameter spelling", route)
							}
							if amp == "&" {
								literal[route] = bytes.Clone(want)
							} else {
								paired := literal[route]
								if preserve {
									paired = bytes.Replace(paired, []byte(`a&b`), []byte(`a\u0026b`), 1)
								}
								if !bytes.Equal(paired, want) {
									t.Fatalf("%s: unexpected legacy pair delta", route)
								}
							}
							t.Logf("route=%s input=%s legacy=%d literal=%d preserve=%t drop=%t", route, amp, len(want), len(literal[route]), preserve, drop)
							checkAmpersandReplay342(t, sr, wire, want, route)
						}
					}
				}
			})
		}
	}
}

func checkAmpersandReplay342(t *testing.T, sr *bodyspool.Request, wire, want []byte, route string) {
	t.Helper()
	n := int64(len(want))
	req, err := bodyspool.NewHTTPRequest(bodyspool.WithRequest(t.Context(), sr), http.MethodPost, "https://example.invalid/", wire)
	if err != nil || req.ContentLength != n || req.GetBody == nil {
		t.Fatalf("%s: HTTP length or replay: %v", route, err)
	}
	again, err := req.GetBody()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []io.ReadCloser{req.Body, again} {
		b, err := io.ReadAll(r)
		if closeErr := r.Close(); err != nil || closeErr != nil || !bytes.Equal(b, want) {
			t.Fatalf("%s: replay differs", route)
		}
	}
	sr.RT.Cfg.FallbackLimitBytes = n
	b, err := sr.Fallback(wire, route)
	if err != nil || !bytes.Equal(b, want) {
		t.Fatalf("%s: fallback at limit: %v", route, err)
	}
	sr.RT.Cfg.FallbackLimitBytes = n - 1
	b, err = sr.Fallback(wire, route)
	if sr.Spool().Has(wire) {
		var e *bodyspool.Error
		if b != nil || !errors.As(err, &e) || e.Status != 413 || e.Code != "request_too_large" || e.Limit != n-1 || !strings.Contains(e.Message, route) {
			t.Fatalf("%s: fallback limit: %v", route, err)
		}
	} else if err != nil || !bytes.Equal(b, want) {
		t.Fatalf("%s: inline passthrough", route)
	}
}

func TestParameterAmpersandEncoding342(t *testing.T) {
	for _, raw := range []string{`"a&b"`, `"a\u0026b"`} {
		var s string
		if json.Unmarshal([]byte(raw), &s) != nil || s != "a&b" {
			t.Fatal("not equivalent")
		}
		encoded, err := json.Marshal(s)
		if err != nil || string(encoded) != `"a\u0026b"` {
			t.Fatal("HTML marshal")
		}
		d := ojson.NewDocString(`{}`)
		if err := d.Set("x", s); err != nil || d.String() != `{"x":"a&b"}` {
			t.Fatal("printable Doc")
		}
		// A newline is an encoder control, not part of the URL fixtures.
		if err := d.Set("x", s+"\n"); err != nil || d.String() != `{"x":"a\u0026b\n"}` {
			t.Fatal("full Doc encoder")
		}
	}
}
