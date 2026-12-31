package bodyspool

import (
	"bytes"
	"compress/gzip"
	"errors"
	"github.com/klauspost/compress/zstd"
	"io"
	"testing"
)

func TestCombinedEncodings401(t *testing.T) {
	raw := sampleBody()
	gz := func(w io.Writer, r io.Reader) error {
		c := gzip.NewWriter(w)
		_, e := io.Copy(c, r)
		return errors.Join(e, c.Close())
	}
	zs := func(w io.Writer, r io.Reader) error {
		c, e := zstd.NewWriter(w, zstd.WithEncoderConcurrency(1))
		if e != nil {
			return e
		}
		_, e = io.Copy(c, r)
		return errors.Join(e, c.Close())
	}
	fills := []func(io.Writer, io.Reader) error{gz, zs}
	var out [2]bytes.Buffer
	base, control := ingest(t, raw)
	for i, f := range fills {
		r, _, err := control.Reader(base)
		if err != nil {
			t.Fatal(err)
		}
		var flat bytes.Buffer
		if err := f(&flat, bytes.NewReader(raw)); err != nil {
			t.Fatal(err)
		}
		if err := f(&out[i], r); err != nil {
			t.Fatal(err)
		}
		t.Logf("codec=%d flat=%d spliced=%d", i, flat.Len(), out[i].Len())
	}
	for _, first := range []int{0, 1} {
		for _, minus := range []int64{0, 1} {
			sk, sp := ingest(t, raw)
			sp.diskLimit = sp.BlobBytes() + int64(out[0].Len()+out[1].Len()) - minus
			derive := []func([]byte, int64, func(io.Writer, io.Reader) error) (int64, func() io.Reader, error){sp.DeriveGzip, sp.Derive}
			for n, i := range []int{first, 1 - first, first} {
				size, open, err := derive[i](sk, int64(len(raw)), fills[i])
				if n == 1 && minus == 1 {
					var e *Error
					if !errors.As(err, &e) || e.StatusCode() != 507 || open != nil || len(sp.derived) != 1 {
						t.Fatal("expected a storage refusal", err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				got, e := io.ReadAll(open())
				if e != nil || size != int64(out[i].Len()) || !bytes.Equal(got, out[i].Bytes()) {
					t.Fatal("wrong published encoding")
				}
			}
			want := sp.diskLimit
			if minus == 1 {
				want = sp.BlobBytes() + int64(out[first].Len())
			}
			f, e := sp.file()
			if e != nil {
				t.Fatal(e)
			}
			st, e := f.Stat()
			if e != nil || st.Size() != want || sp.tail != want {
				t.Fatal("uncommitted bytes")
			}
		}
	}
}
