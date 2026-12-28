package bodyspool

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

func TestParameterWitness342(t *testing.T) {
	checkSplitWitness(t, strings.Repeat(`\u0071`, 12000), strings.Repeat(`QUJ\u0044`, 1024))
}

func TestSplitWitness342(t *testing.T) {
	for param, value := range map[string]string{"plain": "q", "escaped": `\u0071`} {
		for payload, block := range map[string]string{"plain": "QUJD", "escaped": `QUJ\u0044`} {
			t.Run(param+"/"+payload, func(t *testing.T) {
				checkSplitWitness(t, strings.Repeat(value, 65537), strings.Repeat(block, 1024))
			})
		}
	}
}

func checkSplitWitness(t *testing.T, param, payload string) {
	raw := []byte(`{"image_url":"data:image/png;x=` + param + `;base64,` + payload + `"}`)
	sk, sp := ingest(t, raw)
	if sp.Blobs() != 1 || bytes.Count(sk, []byte(MarkerPrefix)) != 2 {
		t.Fatal("expected both ranges")
	}
	encode := func(b []byte) []byte {
		doc := ojson.NewDoc([]byte(`{"image_url":""}`))
		if err := doc.Set("image_url", ojson.GetBytesNoCopy(b, "image_url").String()); err != nil {
			t.Fatal(err)
		}
		return doc.Bytes()
	}
	for _, tc := range []struct {
		name       string
		wire, want []byte
	}{
		{"raw", sk, raw},
		{"reencoded", encode(sk), encode(raw)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mustMaterialize(t, tc.wire, sp); !bytes.Equal(got, tc.want) {
				t.Fatal("intact replay changed")
			}
			red := sp.Redact(tc.wire)
			if len(red) != len(tc.wire) || bytes.Contains(red, []byte(sp.nonce)) || bytes.Count(red, []byte(MarkerPrefix+strings.Repeat("x", nonceHex))) != 2 {
				t.Fatal("nonce redaction")
			}
			for _, sample := range []string{`\u0071`, `QUJ\u0044`, "qqqq", "QUJD"} {
				if bytes.Contains(red, []byte(sample)) {
					t.Fatal("media in redaction")
				}
			}
			for _, pos := range []struct {
				name  string
				start int
			}{
				{"parameter", bytes.Index(tc.wire, []byte(MarkerPrefix))},
				{"payload", bytes.LastIndex(tc.wire, []byte(MarkerPrefix))},
			} {
				t.Run(pos.name, func(t *testing.T) {
					// Test the actual emitted suffix, not a hardcoded copy of its tag.
					start := pos.start + markerHead
					end := start + bytes.IndexByte(tc.wire[start:], '~')
					if end <= start {
						t.Fatal("missing witness")
					}
					bad := bytes.Clone(tc.wire)
					for i := start; i <= end; i++ {
						for b := range 256 {
							if byte(b) == tc.wire[i] {
								continue
							}
							bad[i] = byte(b)
							_, sizeErr := sp.Size(bad)
							r, _, readErr := sp.Reader(bad)
							for _, err := range []error{sizeErr, readErr} {
								var e *Error
								if r != nil || !errors.As(err, &e) || e.Status != 500 || e.Code != "marker_unresolved" {
									t.Fatalf("accepted substitution offset=%d byte=%02x sizeErr=%v readErr=%v", i-start, b, sizeErr, readErr)
								}
							}
						}
						bad[i] = tc.wire[i]
					}
				})
			}
		})
	}
}
