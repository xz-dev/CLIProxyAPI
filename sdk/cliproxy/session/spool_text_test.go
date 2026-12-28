package session

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestSpoolSessionText241(t *testing.T) {
	const header = `data:image/png\u003bx=`
	const chat = `{"messages":[{"role":"user","content":"#"}]}`
	const responses = `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"#"}]}]}`
	media := header + strings.Repeat("p", 65537) + `;base64,` + strings.Repeat(`QUJ\u0044`, 8192) + `\/w==`
	parameterLarge := `data:image/png;x=` + strings.Repeat("p", 65537) + `\u0071;base64,QUJ\u0044`
	parameterSmall := `data:image/png;x=` + strings.Repeat(`\u0071`, 12000) + `;base64,QUJ\u0044`
	masked := header + strings.Repeat("p", 32740) + `;2026-10-17T12:34:56.` + strings.Repeat("1", 65537) + `Z;123e4567-e89b-42d3-a456-426614174000;tail;base64,QUJD`
	for _, tc := range []struct {
		name           string
		format         tr.Format
		pattern, value string
	}{
		{"oversized_key", tr.FormatOpenAI, `{"prompt_cache_key":"#","messages":[{"role":"user","content":"hello"}]}`, media},
		{"trimmed_key", tr.FormatOpenAIResponse, `{"prompt_cache_key":"#","input":"hello"}`, "data:,ok" + strings.Repeat(" ", 65537)},
		{"exact_key", tr.FormatOpenAIResponse, `{"prompt_cache_key":"#","input":"hello"}`, "data:," + strings.Repeat("k", 250) + strings.Repeat(" ", 65537)},
		{"over_key", tr.FormatOpenAIResponse, `{"prompt_cache_key":"#","input":"hello"}`, "data:," + strings.Repeat("k", 251) + strings.Repeat(" ", 65537)},
		{"parameter_chat_large", tr.FormatOpenAI, chat, parameterLarge},
		{"parameter_responses_large", tr.FormatOpenAIResponse, responses, parameterLarge},
		{"parameter_chat_small", tr.FormatOpenAI, chat, parameterSmall},
		{"parameter_responses_small", tr.FormatOpenAIResponse, responses, parameterSmall},
		{"chat_string", tr.FormatOpenAI, chat, media},
		{"responses_text", tr.FormatOpenAIResponse, responses, media},
		{"system_masks", tr.FormatOpenAI, strings.Replace(chat, "user", "system", 1), masked},
		{"trimmed_sample", tr.FormatOpenAI, chat, "data:," + strings.Repeat("a", 65536) + strings.Repeat(" ", 40000)},
		{"trimmed_inline", tr.FormatOpenAIResponse, responses, "data:,ok" + strings.Repeat(" ", 65537)},
		{"decoded_inline", tr.FormatOpenAIResponse, responses, header + strings.Repeat("p", 300) + `;base64,` + strings.Repeat(`\u0041`, 12000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(strings.Replace(tc.pattern, "#", tc.value, 1))
			want, ok := ExtractSessionInfo(nil, raw, nil)
			turns := ExtractCanonicalTurns(tc.format, raw)
			if len(turns) != 1 || len(turns[0].Parts) != 1 {
				t.Fatal("missing reference turn")
			}
			if tc.name == "oversized_key" && ok {
				t.Fatal("oversized reference key accepted")
			}
			if tc.name == "trimmed_key" && !ok {
				t.Fatal("trimmed reference key rejected")
			}
			if tc.name == "system_masks" && !strings.Contains(turns[0].Parts[0].Value, "<timestamp>;<uuid>") {
				t.Fatal("missing reference masks")
			}
			var referenceID string
			if strings.HasPrefix(tc.name, "parameter_") {
				part := turns[0].Parts[0]
				small := strings.HasSuffix(tc.name, "_small")
				if part.Kind != "text" || part.OriginalSize == 0 || (part.OriginalSize < largePartThreshold) != small || part.Sampled == small {
					t.Fatal("wrong decoded text threshold control")
				}
				referenceID = DeriveID(tc.format, raw, "trial")
				if referenceID == "" {
					t.Fatal("missing reference ID")
				}
			}
			var previous []byte
			for range 2 {
				sk, sp, err := bodyspool.Ingest(bytes.NewReader(raw), bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, InlineLimit: 64 << 10, Hop: "cpa"})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if errClose := sp.Close(); errClose != nil {
						t.Error(errClose)
					}
				})
				if sp.Blobs() != 1 || !sp.Has(sk) || bytes.Equal(previous, sk) {
					t.Fatal("expected independent spooled skeletons")
				}
				if referenceID != "" && (bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 2 || DeriveID(tc.format, sk, "trial") != referenceID) {
					t.Fatal("missing split or changed derived ID")
				}
				previous = sk
				got, found := ExtractSessionInfo(nil, sk, nil)
				if found != ok || !reflect.DeepEqual(got, want) {
					t.Fatal("session selection differs from raw")
				}
				actual := ExtractCanonicalTurns(tc.format, sk)
				if !reflect.DeepEqual(actual, turns) || FastTurnFingerprint(actual[0]) != FastTurnFingerprint(turns[0]) {
					t.Fatal("text or turn fingerprint differs from raw")
				}
			}
		})
	}
}
