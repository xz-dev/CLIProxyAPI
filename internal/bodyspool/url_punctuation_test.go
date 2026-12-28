package bodyspool_test

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
)

func TestParameterPunctuation342(t *testing.T) {
	const prefix = "data:image/png;"
	const literal = `+;label=!$'*;path=%2F`
	// Split the first Unicode escape at the raw value threshold. The same
	// decoded punctuation appears in distinct parameter values in all cases.
	params := "x=" + strings.Repeat("p", (64<<10)-len(prefix+`x=\u0`))
	media := strings.Repeat("QUJD", 16384)
	for _, tc := range []struct{ name, suffix string }{
		{"literal", literal},
		{"escaped", `\u002B;label=\u0021\u0024\u0027\u002A;path=%2F`},
		{"mixed", `\u002b;label=!\u0024'\u002a;path=\u00252F`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded string
			if err := json.Unmarshal([]byte(`"`+tc.suffix+`"`), &decoded); err != nil || decoded != literal {
				t.Fatal("parameter values must decode to identical URL text")
			}
			checkURLRanges(t, prefix, params+tc.suffix, media)
		})
	}
}

func TestParameterPunctuationThreshold342(t *testing.T) {
	const prefix = `data:image/png;name=a\u002bb;x=`
	const suffix = `;label=\u0021\u0024\u0027\u002a;base64,QUJD`
	const threshold = 64 << 10
	for _, n := range []int{threshold - 1, threshold, threshold + 1} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			pad := strings.Repeat("p", n-len(prefix+suffix))
			value := prefix + pad + suffix
			raw := `{"image_url":"` + value + `"}`
			sk, sp := ingest(t, raw)
			if n < threshold {
				if sp.Blobs() != 0 || string(sk) != raw {
					t.Fatal("premature spill")
				}
				return
			}
			if sp.Blobs() != 1 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 2 {
				t.Fatal("missing split URL")
			}
			// Force a decoded Doc write even when a translator copies the raw member.
			doc := ojson.NewDocString(`{}`)
			if err := doc.Set("image_url", ojson.GetBytesNoCopy(sk, "image_url").String()); err != nil {
				t.Fatal(err)
			}
			wire := doc.Bytes()
			want := `{"image_url":"data:image/png;name=a+b;x=` + pad + `;label=!$'*;base64,QUJD"}`
			if size, err := sp.Size(wire); err != nil || size != int64(len(want)) {
				t.Fatal("wrong decoded length")
			}
			for range 2 {
				r, size, err := sp.Reader(wire)
				if err != nil || size != int64(len(want)) {
					t.Fatal("wrong replay length")
				}
				got, err := io.ReadAll(r)
				if err != nil || string(got) != want {
					t.Fatal("decoded punctuation changed")
				}
			}
		})
	}
}

func TestParameterPunctuationFallback342(t *testing.T) {
	for _, tc := range []struct{ name, suffix string }{
		{"ampersand", `;label=a&b`}, {"escaped_ampersand", `;label=a\u0026b`},
		{"escaped_name", `;lab\u002bel=v`}, {"escaped_slash", `;label=a\u002fb`},
		{"nonhex_percent", `;label=\u0025\u002bF`}, {"false_start", `\u003bbase6X`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"image_url":"data:image/png;x=` + strings.Repeat("p", 65537) + tc.suffix + `;base64,QUJD"}`
			sk, sp := ingest(t, raw)
			if sp.Blobs() != 0 || string(sk) != raw {
				t.Fatal("changed inline fallback")
			}
		})
	}
}
