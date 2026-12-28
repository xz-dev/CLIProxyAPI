package bodyspool_test

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
)

func TestURLCanonicalFallback342(t *testing.T) {
	const threshold = 64 << 10
	for _, tc := range []struct {
		name, prefix, sep string
		legacy            bool
	}{
		{"literal", `data:image/png;x=`, `;base64,`, true},
		{"escaped-scheme", `d\u0061ta:image/png;x=`, `;base64,`, false},
		{"escaped-comma", `data:image/png;x=`, `;base64\u002c`, false},
	} {
		for _, end := range []int{len(tc.prefix) + 1 + len(tc.sep), 256, 257} {
			header := tc.prefix + strings.Repeat("1", end-len(tc.prefix)-len(tc.sep)) + tc.sep
			for _, c := range []string{"!", "A"} {
				t.Run(tc.name+"/"+strconv.Itoa(end)+"/"+c, func(t *testing.T) {
					raw := []byte(`{"image_url":"` + header + strings.Repeat(c, threshold) + `"}`)
					opt := bodyspool.Options{Dir: t.TempDir(), Threshold: threshold, Hop: "cpa"}
					sk, sp, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
					if err != nil {
						t.Fatal(err)
					}
					defer sp.Close()
					wantBlob := tc.legacy || c == "A"
					if wantBlob {
						if sp.Blobs() != 1 || !sp.Has(sk) {
							t.Fatal("expected placement")
						}
						got, err := sp.Materialize(sk, int64(len(raw)), "test")
						if err != nil || !bytes.Equal(got, raw) {
							t.Fatal("replay changed")
						}
					} else if sp.Blobs() != 0 || !bytes.Equal(sk, raw) {
						t.Fatal("unsupported payload hidden")
					}
					opt.InlineLimit = threshold
					_, limited, err := bodyspool.Ingest(bytes.NewReader(raw), opt)
					defer limited.Close()
					if wantBlob {
						if err != nil || limited.Blobs() != 1 {
							t.Fatal("unexpected refusal")
						}
						return
					}
					var refusal *bodyspool.Error
					if !errors.As(err, &refusal) || refusal.Status != 413 || refusal.Code != "request_too_large" || refusal.Limit != threshold {
						t.Fatal("missing inline limit refusal")
					}
				})
			}
		}
	}
}
