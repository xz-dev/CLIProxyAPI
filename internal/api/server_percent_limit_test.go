package api

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
)

// The stub dispatches only after ReadRequestBody succeeds. No provider is called.
func TestPercentSpoolDefaultAdmission342(t *testing.T) {
	ledger := t.TempDir()
	id := strings.Repeat("ab", 16)
	if err := os.WriteFile(filepath.Join(ledger, id+bodyspool.TicketSuffix), nil, 0600); err != nil {
		t.Fatal(err)
	}
	engine, seen := spoolEngine(t, ledger)
	cfg := bodySpoolRuntime.Load().Cfg
	if cfg.ThresholdBytes != 64<<10 || cfg.InlineLimitBytes != 16<<20 || cfg.TicketedInlineLimitBytes != 8<<20 {
		t.Fatal("unexpected body-spool defaults")
	}
	const prefix = `data:image/png;x=`
	const end = `"}]}]}`
	start := `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + prefix + strings.Repeat("p", cfg.ThresholdBytes-len(prefix+`\u0025`))
	const escaped = `\u00252F`
	for _, size := range []int64{128 << 10, 8<<20 - 1, 8 << 20, 8<<20 + 1, 16<<20 - 1, 16 << 20, 16<<20 + 1} {
		// Use identical base64 payloads; pad only trailing JSON whitespace to hit exact wire sizes.
		media := (size - int64(len(start+escaped+`;base64,`+end))) / 4 * 4
		for _, tc := range []struct{ name, token string }{{"literal", "%2F"}, {"escaped", escaped}} {
			head := start + tc.token + `;base64,`
			tail := end + strings.Repeat(" ", int(size-media)-len(head)-len(end))
			for _, ticket := range []string{"", id} {
				limit := cfg.InlineLimitBytes
				if ticket != "" {
					limit = cfg.TicketedInlineLimitBytes
				}
				t.Run(fmt.Sprintf("%s/%d/%d", tc.name, limit, size), func(t *testing.T) {
					*seen = spoolSeen{}
					defer func() { seen.skeleton = nil }()
					body := io.MultiReader(strings.NewReader(head), io.LimitReader(zeroReader{}, media), strings.NewReader(tail))
					w := post(engine, "/v1/responses", body, size, map[string]string{bodyspool.TicketHeader: ticket})
					t.Logf("status=%d dispatches=%d skeleton=%d blobs=%d", w.Code, seen.dispatches, len(seen.skeleton), seen.blobs)
					if w.Code != http.StatusOK || w.Body.String() != "ok" || seen.dispatches != 1 || seen.leaseHeld != (ticket != "") || seen.ticketHeader != "" {
						t.Fatal("wrong admission, dispatch count or ticket state")
					}
					if seen.blobs != 1 || len(seen.skeleton) >= cfg.ThresholdBytes || strings.Count(string(seen.skeleton), bodyspool.MarkerPrefix) != 2 {
						t.Fatal("expected one split blob")
					}
				})
			}
		}
	}
}

// Exercise both default inline budgets with a wire body one byte above each.
// Pad trailing JSON whitespace to keep each literal/escaped pair the same size.
func TestPunctuationSpoolDefaultAdmission342(t *testing.T) {
	ledger := t.TempDir()
	id := strings.Repeat("bc", 16)
	if err := os.WriteFile(filepath.Join(ledger, id+bodyspool.TicketSuffix), nil, 0600); err != nil {
		t.Fatal(err)
	}
	engine, seen := spoolEngine(t, ledger)
	cfg := bodySpoolRuntime.Load().Cfg
	if cfg.ThresholdBytes != 64<<10 || cfg.InlineLimitBytes != 16<<20 || cfg.TicketedInlineLimitBytes != 8<<20 {
		t.Fatal("unexpected body-spool defaults")
	}
	const prefix = `data:image/png;x=`
	const end = `"}]}]}`
	start := `{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + prefix + strings.Repeat("p", cfg.ThresholdBytes-len(prefix+`\u0`))
	const escaped = `\u002B;label=\u0021\u0024\u0027\u002A;path=%2F`
	for _, ticket := range []string{"", id} {
		limit := cfg.InlineLimitBytes
		if ticket != "" {
			limit = cfg.TicketedInlineLimitBytes
		}
		size := limit + 1
		media := (size - int64(len(start+escaped+`;base64,`+end))) / 4 * 4
		for _, tc := range []struct{ name, token string }{{"literal", `+;label=!$'*;path=%2F`}, {"escaped", escaped}} {
			t.Run(fmt.Sprintf("%s/%d/%d", tc.name, limit, size), func(t *testing.T) {
				*seen = spoolSeen{}
				head := start + tc.token + `;base64,`
				tail := end + strings.Repeat(" ", int(size-media)-len(head)-len(end))
				body := io.MultiReader(strings.NewReader(head), io.LimitReader(zeroReader{}, media), strings.NewReader(tail))
				w := post(engine, "/v1/responses", body, size, map[string]string{bodyspool.TicketHeader: ticket})
				markers := strings.Count(string(seen.skeleton), bodyspool.MarkerPrefix)
				t.Logf("status=%d dispatches=%d skeleton=%d blobs=%d markers=%d leased=%t", w.Code, seen.dispatches, len(seen.skeleton), seen.blobs, markers, seen.leaseHeld)
				if w.Code != http.StatusOK || w.Body.String() != "ok" || seen.dispatches != 1 || seen.leaseHeld != (ticket != "") || seen.ticketHeader != "" {
					t.Fatalf("wrong admission, dispatch count or ticket state: %s", w.Body.String())
				}
				if seen.blobs != 1 || len(seen.skeleton) >= cfg.ThresholdBytes || markers != 2 {
					t.Fatal("expected one split blob")
				}
			})
		}
	}
}
