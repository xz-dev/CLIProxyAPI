package session

import (
	"bytes"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
	tr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestSpoolInstructionPrefix342(t *testing.T) {
	const header = `d\u0061ta:image/png\u003bx=`
	const decoded = "data:image/png;x="
	for _, tc := range []struct {
		name       string
		format     tr.Format
		pattern    string
		priorRunes int
	}{
		{"chat_system", tr.FormatOpenAI, `{"messages":[{"role":"system","content":"#"},{"role":"user","content":"hello"}]}`, 0},
		{"chat_developer", tr.FormatOpenAI, `{"messages":[{"role":"developer","content":[{"type":"text","text":"\ud83d\udc08é"},{"type":"text","text":"#"}]},{"role":"user","content":"hello"}]}`, 3},
		{"responses_instructions", tr.FormatOpenAIResponse, `{"instructions":"#","input":"hello"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := func(value string) []byte { return []byte(strings.Replace(tc.pattern, "#", value, 1)) }
			// The developer's first two runes and the inter-part newline share the limit.
			n := 49 - tc.priorRunes - len(decoded)
			prefix := decoded + strings.Repeat("q", n)
			raw := body(header + strings.Repeat(`\u0071`, n) + `\u0041` + strings.Repeat("p", 65537) + `\u003Bbase64\u002CQUJD`)
			want := DeriveID(tc.format, raw, "trial")
			if want == "" || want != DeriveID(tc.format, body(prefix+"A"), "trial") || want == DeriveID(tc.format, body(prefix+"B"), "trial") {
				t.Fatal("reference must include rune 50 and exclude rune 51")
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
					t.Fatal("expected independent spooled instructions")
				}
				previous = sk
				if DeriveID(tc.format, sk, "trial") != want {
					t.Fatal("spooled instruction changed session identity")
				}
				bad := bytes.Replace(sk, []byte(`par:\u0042<~`), []byte("invalid~"), 1)
				if bytes.Equal(bad, sk) || DeriveID(tc.format, bad, "trial") != "" {
					t.Fatal("unresolved instruction produced an identity")
				}
			}
		})
	}
}
