package bodyspool_test

import (
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
)

// Keep both ranges identical. Only the raw spelling of the delimiter changes.
func TestURLDelimiter342(t *testing.T) {
	const prefix = "data:image/png;"
	params := "x=" + strings.Repeat("p", 65537)
	media := strings.Repeat("QUJD", 16384)
	for _, tc := range []struct {
		name, sep   string
		headerBytes int
	}{
		{"literal", `;base64,`, 65562},
		{"semicolon", `\u003bbase64,`, 65567},
		{"comma", `;base64\u002C`, 65567},
		{"both", `\u003Bbase64\u002c`, 65572},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded string
			if len(prefix+params+tc.sep) != tc.headerBytes || json.Unmarshal([]byte(`"`+tc.sep+`"`), &decoded) != nil || decoded != ";base64," {
				t.Fatal("delimiter control")
			}
			checkRawURLRanges(t, prefix, params, tc.sep, media)
		})
	}
}

func TestURLScheme342(t *testing.T) {
	params := "x=" + strings.Repeat("p", 65537)
	media := strings.Repeat("QUJD", 16384)
	for name, prefix := range map[string]string{"single": `d\u0061ta:image/png;`, "all": `\u0064\u0061\u0074\u0061\u003Aimage/png;`} {
		t.Run(name, func(t *testing.T) {
			checkURLRanges(t, prefix, params, media)
			// The data: rule also applies outside the explicitly eligible keys.
			raw := []byte(`{"text":"` + prefix + params + `;base64,` + media + `"}`)
			sk, sp := ingest(t, string(raw))
			if sp.Blobs() != 1 || !sp.Has(sk) {
				t.Fatal("scheme missed in text")
			}
			got, err := sp.Materialize(sk, int64(len(raw)), "test")
			if err != nil || !bytes.Equal(got, raw) {
				t.Fatal("scheme replay")
			}
		})
	}
}

// The original mixed controls vary header size independently of the payload.
func TestEscapedHeader258(t *testing.T) {
	media := strings.Repeat("QUJD", 16384) + `QUJ\u0044`
	for _, tc := range []struct{ name, prefix, sep string }{
		{"scheme", `d\u0061ta:image/png;`, `;base64,`},
		{"comma", `data:image/png;`, `;base64\u002C`},
		{"semi", `data:image/png;`, `\u003bbase64,`},
		{"all", `\u0064\u0061\u0074\u0061\u003Aimage/png;`, `\u003B\u0062\u0061\u0073\u0065\u0036\u0034\u002C`},
		{"compound", `\u0064ata\u003aimage/png;`, `\u003Bba\u0073e64\u002c`},
	} {
		for _, n := range []int{65535, 65536, 65537} {
			t.Run(tc.name+"/"+strconv.Itoa(n), func(t *testing.T) {
				params := "x=" + strings.Repeat("p", n-len(tc.prefix+tc.sep)-2)
				checkRawURLRanges(t, tc.prefix, params, tc.sep, media)
			})
		}
	}
}

func TestSchemeFallback342(t *testing.T) {
	for _, tc := range []struct {
		name, prefix string
		valid        bool
	}{
		{"nonhex", `d\u006Gta:`, false}, {"not-data", `d\u0062ta:`, true}, {"literal-backslash", `d\\u0061ta:`, true}, {"wrong-colon", `data\u003b`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"text":"` + tc.prefix + `image/png;x=` + strings.Repeat("p", 65537) + `;base64,QUJD"}`
			got, sp := ingest(t, raw)
			if sp.Blobs() != 0 || string(got) != raw || json.Valid(got) != tc.valid {
				t.Fatal("scheme fallback")
			}
		})
	}
}

func TestEscapedHeaderFallback281(t *testing.T) {
	const prefix = `{"image_url":"d\u0061ta:image/png;x=`
	const end = `QUJD"}`
	opt := bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, Hop: "cpa"}
	for _, tc := range []struct {
		name, tail string
		valid      bool
	}{
		{"nonhex", `;base64\u002G` + end, false},
		{"unknown_escape", `;base64\q` + end, false},
		{"short_before_quote", `;base64\u002"}`, false},
		{"bare_slash_eof", `;base64\`, false},
		{"partial_eof", `;base64\u002`, false},
		{"bad_semicolon", `\u00Zbbase64,` + end, false},
		{"escaped_parameter", `\u0070;base64,` + end, true},
		{"false_start", `\u003bbase6X;base64,` + end, true},
		{"restart", `\u003bbase;base64,` + end, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Split the escape at each interior byte, both at the reader refill and at the value threshold.
			for _, boundary := range []int{65536, 65536 + len(`{"image_url":"`)} {
				for cut := 1; cut <= min(5, len(tc.tail)-strings.IndexByte(tc.tail, '\\')); cut++ {
					pad := boundary - len(prefix) - strings.IndexByte(tc.tail, '\\') - cut
					raw := []byte(prefix + strings.Repeat("p", pad) + tc.tail)
					got, sp, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
					if err != nil {
						t.Fatalf("boundary=%d cut=%d: %v", boundary, cut, err)
					}
					blobs := sp.Blobs()
					if tc.name == "escaped_parameter" && len(raw)-len(`{"image_url":""}`) >= 65536 {
						// #269 promotes this valid unreserved character. The old raw view must still replay exactly.
						if blobs != 1 || bytes.Count(got, []byte(bodyspool.MarkerPrefix)) != 2 || !json.Valid(got) {
							sp.Close()
							t.Fatalf("boundary=%d cut=%d: expected one split blob", boundary, cut)
						}
						for range 2 {
							r, n, err := sp.Reader(got)
							if err != nil || n != int64(len(raw)) {
								sp.Close()
								t.Fatal("raw view length mismatch")
							}
							wire, err := io.ReadAll(r)
							if err != nil || !bytes.Equal(wire, raw) || !json.Valid(wire) {
								sp.Close()
								t.Fatal("replayed parameter changed")
							}
						}
						sp.Close()
						continue
					}
					sp.Close()
					if blobs != 0 || !bytes.Equal(got, raw) {
						t.Fatalf("boundary=%d cut=%d: fallback changed input (%d blobs)", boundary, cut, blobs)
					}
					// Ingest preserves malformed input; JSON validation, not spooling, rejects it.
					if json.Valid(got) != tc.valid {
						t.Fatalf("unexpected JSON validity, want %t", tc.valid)
					}
				}
			}
		})
	}
}

func TestEscapedHeaderDamagedMarkers281(t *testing.T) {
	raw := []byte(`{"image_url":"d\u0061ta:image/png;x=` + strings.Repeat("p", 65537) + `\u003bbase64\u002C` + strings.Repeat("QUJD", 16384) + `"}`)
	sk, sp, err := bodyspool.Ingest(bytes.NewReader(raw), bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, Hop: "cpa"})
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()
	prefix := []byte(bodyspool.MarkerPrefix)
	if sp.Blobs() != 1 || bytes.Count(sk, prefix) != 2 {
		t.Fatal("expected parameter and payload references to one blob")
	}
	if n, err := sp.Size(sk); err != nil || n != int64(len(raw)) {
		t.Fatalf("intact size=%d err=%v", n, err)
	}
	for _, start := range []int{bytes.Index(sk, prefix), bytes.LastIndex(sk, prefix)} {
		// Keep the nonce intact so the resolver still owns this reference.
		index := start + len(prefix) + 32 + 1
		bad := bytes.Clone(sk)
		bad[index] = 'x'
		for _, wire := range [][]byte{bad, sk[:index+3]} {
			_, sizeErr := sp.Size(wire)
			r, _, readErr := sp.Reader(wire)
			if r != nil {
				t.Fatalf("marker at %d: exposed reader", start)
			}
			for _, err := range []error{sizeErr, readErr} {
				var e *bodyspool.Error
				if !errors.As(err, &e) || e.Code != "marker_unresolved" || e.Status != 500 {
					t.Fatalf("marker at %d: expected marker_unresolved, got %v", start, err)
				}
			}
		}
	}
}
