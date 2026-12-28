package bodyspool_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	sess "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestNestedToolURLs342(t *testing.T) {
	// Two distinct images in the same paired tool result. The first needs both
	// parameter and payload replay, the second uses the ordinary one-blob path.
	first := `d\u0061ta:image/png;x=` + strings.Repeat("p", 65537) + `\u0071\u003Bbase64\u002C` + strings.Repeat("QUJD", 16384) + `QUJ\u0044`
	second := `data:image/png;base64,` + strings.Repeat("REVG", 16384)
	for _, tc := range []struct {
		name string
		from tr.Format
		body string
	}{
		{"chat", tr.FormatOpenAI, `{"model":"m","messages":[{"role":"user","content":"inspect"},{"role":"assistant","tool_calls":[{"id":"call_img","type":"function","function":{"name":"inspect","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_img","content":[{"type":"image_url","image_url":{"url":"` + first + `"}},{"type":"text","text":"second"},{"type":"image_url","image_url":{"url":"` + second + `"}}]}]}`},
		{"responses", tr.FormatOpenAIResponse, `{"model":"m","input":[{"type":"message","role":"user","content":"inspect"},{"type":"function_call","call_id":"call_img","name":"inspect","arguments":"{}"},{"type":"function_call_output","call_id":"call_img","output":[{"type":"input_image","image_url":"` + first + `"},{"type":"input_text","text":"second"},{"type":"input_image","image_url":"` + second + `"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(tc.body)
			sk, sp := ingest(t, tc.body)
			if sp.Blobs() != 2 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 3 || len(sk) >= 1024 {
				t.Fatal("missing nested image ranges")
			}
			// DeriveID stops at the first user turn. Check separately that the tool
			// turn fingerprint actually depends on the nested media.
			wantID := sess.DeriveID(tc.from, raw, "trial")
			wantTurns := fingerprints(tc.from, raw)
			if wantID == "" || sess.DeriveID(tc.from, sk, "trial") != wantID || !slices.Equal(wantTurns, fingerprints(tc.from, sk)) {
				t.Fatal("nested turn identity differs from legacy")
			}
			for _, block := range []string{"QUJD", "REVG"} {
				changed := bytes.Replace(raw, []byte(block), []byte("R0hJ"), 1)
				if slices.Equal(wantTurns, fingerprints(tc.from, changed)) {
					t.Fatalf("fingerprints ignored the image containing %s", block)
				}
			}
			sr := new(bodyspool.Request)
			sr.SetSpool(sp)
			ctx := bodyspool.WithRequest(t.Context(), sr)
			for _, to := range []tr.Format{"", tr.FormatCodex, tr.FormatClaude, tr.FormatOpenAI} {
				if to == tc.from {
					continue
				}
				name := to.String()
				if to == "" {
					name = "raw"
				}
				t.Run(name, func(t *testing.T) {
					translate := func(b []byte) []byte {
						if to == "" {
							return b
						}
						if !tr.HasRequestTransformer(tc.from, to) {
							t.Fatal("missing request translation")
						}
						res := tr.TranslateRequestEnvelope(ctx, tc.from, to, tr.RequestEnvelope{Format: tc.from, Model: "m", Body: bytes.Clone(b), Stream: true})
						if res.Err != nil {
							t.Fatal(res.Err)
						}
						return res.Body
					}
					want, wire := translate(raw), translate(sk)
					if !json.Valid(wire) || !sp.Has(wire) || !bytes.Contains(want, []byte(strings.Repeat("QUJD", 16))) || !bytes.Contains(want, []byte(strings.Repeat("REVG", 16))) {
						t.Fatal("lost tool media")
					}
					if size, err := sp.Size(wire); err != nil || size != int64(len(want)) {
						t.Fatalf("spliced size=%d want=%d: %v", size, len(want), err)
					}
					const target = "https://example.invalid/"
					req, err := bodyspool.NewHTTPRequest(ctx, http.MethodPost, target, wire)
					if err != nil || req.ContentLength != int64(len(want)) || req.GetBody == nil {
						t.Fatalf("request length or replay: %v", err)
					}
					again, err := req.GetBody()
					if err != nil {
						t.Fatal(err)
					}
					for _, r := range []io.ReadCloser{req.Body, again} {
						got, err := io.ReadAll(r)
						if closeErr := r.Close(); err != nil || closeErr != nil || !bytes.Equal(got, want) {
							t.Fatal("nested replay differs from legacy")
						}
					}
					// A bad late reference must prevent even the first valid range from escaping.
					bad := bytes.Clone(wire)
					bad[bytes.LastIndex(bad, []byte(bodyspool.MarkerPrefix))+len(bodyspool.MarkerPrefix)+32+1] = 'x'
					invalid, buildErr := bodyspool.NewHTTPRequest(ctx, http.MethodPost, target, bad)
					var sent bytes.Buffer
					writeErr := bodyspool.WriteSpliced(ctx, &sent, bad)
					for _, err := range []error{buildErr, writeErr} {
						var e *bodyspool.Error
						if invalid != nil || sent.Len() != 0 || !errors.As(err, &e) || e.Status != 500 || e.Code != "marker_unresolved" || e.Hop != bodyspool.Hop {
							t.Fatal("late bad marker did not fail before send")
						}
					}
				})
			}
		})
	}
}
