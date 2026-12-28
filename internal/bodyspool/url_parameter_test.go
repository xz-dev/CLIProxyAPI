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

func TestEscapedParameter342(t *testing.T) {
	const prefix, escape = `data:image/png;`, `\u0071`
	media := strings.Repeat("QUJD", 16384) + `QUJ\u0044`
	for _, n := range []int{65535, 65536, 65537} {
		count := n - len(prefix+"x="+escape+";base64,")
		for name, pos := range map[string]int{"middle": count / 2, "late": count - 1} {
			t.Run(name+"/"+strconv.Itoa(n), func(t *testing.T) {
				params := "x=" + strings.Repeat("p", pos) + escape + strings.Repeat("p", count-pos)
				checkURLRanges(t, prefix, params, media)
			})
		}
	}
	t.Run("cross-chunk-and-after-T", func(t *testing.T) {
		params := "x=" + strings.Repeat("p", 32764) + escape + strings.Repeat("p", 32768) + escape
		checkURLRanges(t, prefix, params, media)
	})
	t.Run("combined-269", func(t *testing.T) {
		params := "x=" + strings.Repeat("p", 32764) + escape + strings.Repeat("p", 32768) + escape
		checkRawURLRanges(t, prefix, params, `\u003bbase64\u002c`, media)
	})
	t.Run("plain-payload", func(t *testing.T) {
		params := "x=" + strings.Repeat("p", 65537) + `\u0041\u0030\u002d\u002E\u005f\u007E`
		checkURLRanges(t, prefix, params, strings.Repeat("QUJD", 16384))
	})
}

func TestParameterThreshold342(t *testing.T) {
	const wrapper, prefix, tail = `{"image_url":"`, `data:image/png;x=`, `\u0070;base64,QUJD`
	const threshold = 64 << 10
	opt := bodyspool.Options{Dir: t.TempDir(), Threshold: threshold, Hop: "cpa"}
	// The reader counts the JSON wrapper; placement counts raw value bytes only.
	for _, boundary := range []int{threshold, threshold + len(wrapper)} {
		for cut := 1; cut <= 5; cut++ {
			pad := boundary - len(wrapper+prefix) - cut
			value := prefix + strings.Repeat("p", pad) + tail
			raw := []byte(wrapper + value + `"}`)
			t.Run(strconv.Itoa(len(value)), func(t *testing.T) {
				sk, sp, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
				if err != nil {
					t.Fatal(err)
				}
				defer sp.Close()
				if len(value) < threshold {
					if sp.Blobs() != 0 || !bytes.Equal(sk, raw) {
						t.Fatal("below threshold")
					}
					return
				}
				if sp.Blobs() != 1 || bytes.Count(sk, []byte(bodyspool.MarkerPrefix)) != 2 || !json.Valid(sk) {
					t.Fatal("missing split at threshold")
				}
				for range 2 {
					r, n, err := sp.Reader(sk)
					if err != nil || n != int64(len(raw)) {
						t.Fatal("length")
					}
					got, err := io.ReadAll(r)
					if err != nil || !bytes.Equal(got, raw) {
						t.Fatal("raw parameter replay")
					}
				}
				bad := bytes.Replace(sk, []byte(`par:\u0042<~`), []byte("invalid~"), 1)
				_, sizeErr := sp.Size(bad)
				r, _, readErr := sp.Reader(bad)
				for _, err := range []error{sizeErr, readErr} {
					var refusal *bodyspool.Error
					if r != nil || !errors.As(err, &refusal) || refusal.Code != "marker_unresolved" || refusal.Status != 500 {
						t.Fatal("damaged parameter marker")
					}
				}
			})
		}
	}
}

func TestParameterFallback342(t *testing.T) {
	opt := bodyspool.Options{Dir: t.TempDir(), Threshold: 64 << 10, Hop: "cpa"}
	for _, tc := range []struct {
		name, tail string
		valid      bool
	}{
		{"nonhex", `\u00GG`, false}, {"short", `\u007`, false}, {"unknown", `\q`, false},
		{"slash", `\/`, true}, {"reserved", `\u002f`, true}, {"nonascii", `\u00e9`, true},
		{"name", `;\u0071=v`, true}, {"false-start", `\u003bbase6X`, true}, {"restart", `\u003bbase`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"image_url":"data:image/png;x=` + strings.Repeat("p", 65537) + tc.tail + `;base64,QUJD"}`)
			sk, sp, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
			if err != nil {
				t.Fatal(err)
			}
			defer sp.Close()
			if sp.Blobs() != 0 || !bytes.Equal(sk, raw) || json.Valid(sk) != tc.valid {
				t.Fatal("changed fallback or JSON validity")
			}
		})
	}
}
