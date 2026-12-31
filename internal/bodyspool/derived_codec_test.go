//go:build linux

package bodyspool

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"
)

func TestDeriveCodecCache(t *testing.T) {
	for _, first := range []string{"zstd", "gzip"} {
		t.Run(first, func(t *testing.T) {
			raw := sampleBody()
			sk, sp := ingest(t, raw)
			if !sp.Has(sk) {
				t.Fatal("missing spool")
			}
			for i := range 4 {
				derive := sp.Derive
				want := []byte("zstd")
				if (first == "gzip") == (i%2 == 0) {
					derive = sp.DeriveGzip
					want = []byte("gzip")
				}
				n, open, err := derive(sk, int64(len(raw)), func(w io.Writer, _ io.Reader) error {
					if i >= 2 {
						t.Fatal("refilled cached codec")
					}
					_, err := w.Write(want)
					return err
				})
				if err != nil || n != int64(len(want)) || open == nil {
					t.Fatal("derive failed")
				}
				got, err := io.ReadAll(open())
				if err != nil || !bytes.Equal(got, want) {
					t.Fatal("wrong codec segment")
				}
			}
			if len(sp.derived) != 2 || sp.tail != sp.BlobBytes()+8 {
				t.Fatal("unexpected cache growth")
			}
		})
	}
}

func TestDeriveGzipRollbackIdentity(t *testing.T) {
	sk, sp := ingest(t, sampleBody())
	if !sp.Has(sk) {
		t.Fatal("missing spool")
	}
	sentinel := errors.New("no benefit")
	for _, closeFile := range []bool{false, true} {
		n, open, err := sp.DeriveGzip(sk, 1, func(w io.Writer, _ io.Reader) error {
			if _, err := w.Write([]byte{1}); err != nil {
				t.Fatal("write failed")
			}
			if closeFile {
				if err := sp.Close(); err != nil {
					t.Fatal("close failed")
				}
			}
			return sentinel
		})
		if open != nil || n != 0 || len(sp.derived) != 0 {
			t.Fatal("failed fill published")
		}
		if !closeFile {
			if st, statErr := sp.f.Stat(); statErr != nil || st.Size() != sp.BlobBytes() {
				t.Fatal("unpublished tail retained")
			}
			if err != sentinel {
				t.Fatal("clean rollback lost fill identity")
			}
			continue
		}
		if err == sentinel || !errors.Is(err, sentinel) || !errors.Is(err, os.ErrClosed) {
			t.Fatal("missing rollback error")
		}
		_, _, retryErr := sp.Derive(sk, 1, func(io.Writer, io.Reader) error { t.Fatal("retried after rollback failure"); return nil })
		if retryErr != err {
			t.Fatal("rollback failure not retained")
		}
	}
}
