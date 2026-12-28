package bodyspool_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
)

func TestParameterPercent342(t *testing.T) {
	const prefix = "data:image/png;"
	// Finish the escaped percent at the spill threshold, before its hex digits.
	params := "x=" + strings.Repeat("p", (64<<10)-len(prefix+`x=\u0025`))
	media := strings.Repeat("QUJD", 16384)
	for _, tc := range []struct{ name, token string }{
		{"literal", `%2F`},
		{"percent", `\u00252F`},
		{"escaped_digits", `\u0025\u0032\u0046`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded string
			if json.Unmarshal([]byte(`"`+tc.token+`"`), &decoded) != nil || decoded != "%2F" {
				t.Fatal("expected the same percent triplet, not a decoded slash")
			}
			checkURLRanges(t, prefix, params+tc.token, media)
		})
	}
}

func TestParameterPercentFallback342(t *testing.T) {
	for _, tc := range []struct{ name, token string }{
		{"bare", `\u0025`},
		{"short", `\u00252`},
		{"nonhex", `\u00252G`},
		{"escaped_nonhex", `\u0025\u00472`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"image_url":"data:image/png;x=` + strings.Repeat("p", 65537) + tc.token + `;base64,QUJD"}`
			sk, sp := ingest(t, raw)
			if sp.Blobs() != 0 || !bytes.Equal(sk, []byte(raw)) {
				t.Fatal("invalid percent triplet must stay inline")
			}
		})
	}
}
