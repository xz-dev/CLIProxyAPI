package bodyspool_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestLongHeaderSerializations(t *testing.T) {
	for _, suffix := range []string{`a&b`, `a\u0026b`, `a+b`, `a\u002bb`} {
		t.Run(suffix, func(t *testing.T) {
			raw := `{"image_url":"data:image/png;x=` + strings.Repeat("p", 65537) + `;label=` + suffix + `;base64,QUJD"}`
			sk, sp := ingest(t, raw)
			serialize := func(s []byte, mode int) []byte {
				if mode == 0 {
					return s
				}
				var doc map[string]string
				if err := json.Unmarshal(s, &doc); err != nil {
					t.Fatal(err)
				}
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				enc.SetEscapeHTML(mode == 1)
				if err := enc.Encode(doc); err != nil {
					t.Fatal(err)
				}
				return buf.Bytes()
			}
			for mode := range 3 {
				want, got := serialize([]byte(raw), mode), serialize(sk, mode)
				if sp != nil {
					var err error
					got, err = sp.Materialize(got, int64(len(want)), "local")
					if err != nil {
						t.Fatal(err)
					}
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("serialization mismatch: %d", mode)
				}
			}
		})
	}
}
