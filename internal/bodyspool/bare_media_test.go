package bodyspool_test

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	sess "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestBareMediaUnicodeEscapes(t *testing.T) {
	value := strings.Repeat("A", 65533) + `\u0041\u002b\u002F\u003d`
	checkBareReplay(t, value)
}

func TestMixedUnicodeImage(t *testing.T) {
	checkBareReplay(t, strings.Repeat("A", 65536)+`\"\\\/\b\f\n\r\t\u0000\ud83d\ude80<>&`+"雪\u2028")
}

func checkBareReplay(t *testing.T, value string) {
	const from = tr.FormatOpenAIResponse
	body := `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + value + `"}]}]}`
	sk, sp := ingest(t, body)
	if sp.Blobs() != 1 || sp.BlobBytes() != int64(len(value)) || len(sk) > 512 {
		t.Fatal("expected one external value")
	}
	raw := []byte(body)
	if sess.DeriveID(from, raw, "trial") != sess.DeriveID(from, sk, "trial") || !reflect.DeepEqual(fingerprints(from, raw), fingerprints(from, sk)) {
		t.Fatal("identity changed")
	}
	check := func(wire, want []byte) {
		t.Helper()
		n, err := sp.Size(wire)
		got, readErr := sp.Materialize(wire, int64(len(want)), "test")
		if err != nil || readErr != nil || n != int64(len(want)) || !bytes.Equal(got, want) {
			t.Fatalf("replay mismatch: size=%d want=%d err=%v read=%v", n, len(want), err, readErr)
		}
	}
	check(sk, raw)
	compact := func(input []byte) []byte {
		out, err := json.Marshal(json.RawMessage(input))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if strings.Contains(value, "雪") {
		check(compact(sk), compact(raw))
	}
	for _, html := range []bool{false, true} {
		encode := func(b []byte) []byte {
			var doc any
			if err := json.Unmarshal(b, &doc); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			enc := json.NewEncoder(&out)
			enc.SetEscapeHTML(html)
			if err := enc.Encode(doc); err != nil {
				t.Fatal(err)
			}
			return out.Bytes()
		}
		check(encode(sk), encode(raw))
	}
	for _, to := range []tr.Format{tr.FormatCodex, tr.FormatClaude, tr.FormatOpenAI} {
		check(tr.TranslateRequest(from, to, "m", bytes.Clone(sk), true), tr.TranslateRequest(from, to, "m", bytes.Clone(raw), true))
	}
}

func TestContentImageInvalidEncoding(t *testing.T) {
	for _, tail := range []string{`\u00GG`, `\q`, `\ud800`, `\udc00`, "\x01", "\xff"} {
		body := `{"content":[{"image_url":"` + strings.Repeat("A", 65536) + tail + `"}]}`
		sk, sp := ingest(t, body)
		if sp.Blobs() != 0 || string(sk) != body {
			t.Fatal("invalid input hidden from parser")
		}
	}
}

func TestBareMediaInvalidEscape(t *testing.T) {
	for _, tail := range []string{`\u004`, `\u00GG`, `\u0041\q`, `\u0041\u003c`} {
		body := `{"image_url":"` + strings.Repeat("A", 65536) + tail + `"}`
		sk, sp := ingest(t, body)
		if sp.Blobs() != 0 || string(sk) != body {
			t.Fatal("fallback changed parser input")
		}
		_, limited, err := bodyspool.Ingest(strings.NewReader(body), bodyspool.Options{Dir: t.TempDir(), InlineLimit: 65536})
		var refusal *bodyspool.Error
		if limited != nil || !errors.As(err, &refusal) || refusal.Status != 413 || refusal.Code != "request_too_large" {
			t.Fatal("fallback bypassed inline limit")
		}
	}
}
