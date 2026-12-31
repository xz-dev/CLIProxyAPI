//go:build linux

package bodyspool

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// Synthetic fills exercise storage, not compression. Both keys splice the same blob.
func derivedInputs(t *testing.T) (*Spool, []byte, []byte, []byte) {
	t.Helper()
	raw := []byte(`{"turn":1,"file_data":"` + strings.Repeat("QUJD", 32<<10) + `"}`)
	a, sp := ingest(t, raw)
	from, to := []byte(`"turn":1`), []byte(`"turn":2`)
	b := bytes.Replace(a, from, to, 1)
	if sp.Blobs() != 1 || bytes.Equal(a, b) || !sp.Has(a) || !sp.Has(b) {
		t.Fatal("expected two distinct spliced inputs")
	}
	if !bytes.Equal(mustMaterialize(t, a, sp), raw) || !bytes.Equal(mustMaterialize(t, b, sp), bytes.Replace(raw, from, to, 1)) {
		t.Fatal("splice reconstruction mismatch")
	}
	return sp, a, b, raw
}

func checkDerivedSize(t *testing.T, sp *Spool, want int64) {
	t.Helper()
	st, err := sp.f.Stat()
	if err != nil {
		t.Fatal("spool stat failed")
	}
	if st.Size() != want {
		t.Errorf("file length %d, want %d", st.Size(), want)
	}
}

func checkDerivedBytes(t *testing.T, r io.Reader, want []byte) {
	t.Helper()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("segment read mismatch")
	}
}

func deriveBytes(t *testing.T, sp *Spool, key []byte, reserve int64, data []byte) func() io.Reader {
	t.Helper()
	calls := 0
	n, open, err := sp.Derive(key, reserve, func(w io.Writer, _ io.Reader) error {
		calls++
		_, err := w.Write(data)
		return err
	})
	if err != nil || calls != 1 || n != int64(len(data)) || open == nil {
		t.Fatal("expected one successful fill")
	}
	checkDerivedBytes(t, open(), data)
	return open
}

func checkDerivedRefusal(t *testing.T, err error, limit int64) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Status != 507 || e.Code != "insufficient_storage" || e.Limit != limit || !e.IsRequestScoped() {
		t.Error("missing request-scoped storage refusal with expected limit")
	}
}

func TestDerivePartialFailureRollback(t *testing.T) {
	sp, a, b, raw := derivedInputs(t)
	reserve := int64(len(raw))
	first := bytes.Repeat([]byte{1}, 4096)
	open := deriveBytes(t, sp, a, reserve, first)
	live := open()
	checkDerivedBytes(t, io.LimitReader(live, 8), first[:8])
	before := sp.BlobBytes() + int64(len(first))
	checkDerivedSize(t, sp, before)
	failed := errors.New("injected fill failure")
	n, replay, err := sp.Derive(b, reserve, func(w io.Writer, _ io.Reader) error {
		const partial = 32 << 10
		if written, err := w.Write(make([]byte, partial)); err != nil || written != partial {
			t.Fatal("partial write did not complete")
		}
		checkDerivedSize(t, sp, before+partial)
		return failed
	})
	if !errors.Is(err, failed) || n != 0 || replay != nil || sp.tail != before || len(sp.derived) != 1 {
		t.Fatal("failed fill published or lost its error")
	}
	checkDerivedSize(t, sp, before)
	deriveBytes(t, sp, b, reserve, []byte{2, 3})
	checkDerivedSize(t, sp, before+2)
	if sp.tail != before+2 || len(sp.derived) != 2 {
		t.Error("short retry did not reuse the failed offset")
	}
	checkDerivedBytes(t, live, first[8:])
	checkDerivedBytes(t, open(), first)
	if !bytes.Equal(mustMaterialize(t, a, sp), raw) {
		t.Fatal("original blob changed")
	}
}

func TestDeriveCumulativeDiskLimit(t *testing.T) {
	for _, name := range []string{"exact-and-hit", "one-over"} {
		t.Run(name, func(t *testing.T) {
			sp, a, b, raw := derivedInputs(t)
			// N is original ingress length, not the skeleton, blobs, or reserve.
			n := int64(len(raw))
			limit := 2 * n
			first := bytes.Repeat([]byte{1}, len(raw)-1)
			deriveBytes(t, sp, a, n, first)
			before := sp.BlobBytes() + int64(len(first))
			checkDerivedSize(t, sp, before)
			remaining := limit - before
			if remaining <= 0 || remaining+1 >= n {
				t.Fatal("expected a cumulative, not per-fill, boundary")
			}
			// Vary the second reservation so twice the current reserve cannot mimic 2N.
			secondReserve := n - 1
			last := bytes.Repeat([]byte{2}, int(remaining))
			if name == "exact-and-hit" {
				deriveBytes(t, sp, b, secondReserve, last)
				checkDerivedSize(t, sp, limit)
				size, open, err := sp.Derive(a, n, func(io.Writer, io.Reader) error { t.Fatal("same key refilled"); return nil })
				if err != nil || size != int64(len(first)) || open == nil || len(sp.derived) != 2 || sp.tail != limit {
					t.Fatal("cache miss or growth at limit")
				}
				checkDerivedBytes(t, open(), first)
				checkDerivedSize(t, sp, limit)
				return
			}
			attempted := false
			size, open, err := sp.Derive(b, secondReserve, func(w io.Writer, _ io.Reader) error {
				if written, err := w.Write(last); err != nil || written != len(last) {
					t.Fatal("exact boundary refused")
				}
				checkDerivedSize(t, sp, limit)
				attempted = true
				written, err := w.Write([]byte{3})
				if written != 0 {
					t.Error("excess byte accepted")
				}
				checkDerivedRefusal(t, err, limit)
				// Observe the file before Derive can hide a transient overrun by truncating.
				checkDerivedSize(t, sp, limit)
				return err
			})
			checkDerivedRefusal(t, err, limit)
			if !attempted || size != 0 || open != nil || len(sp.derived) != 1 || sp.tail != before {
				t.Error("missing write-time refusal or failed segment published")
			}
			checkDerivedSize(t, sp, before)
		})
	}
}

func TestDeriveFreeFloorBeforeFill(t *testing.T) {
	sp, a, _, raw := derivedInputs(t)
	sp.reserve = 1 << 62
	n, open, err := sp.Derive(a, int64(len(raw)), func(io.Writer, io.Reader) error { t.Fatal("fill called below free floor"); return nil })
	checkDerivedRefusal(t, err, sp.reserve)
	if n != 0 || open != nil || len(sp.derived) != 0 {
		t.Error("floor refusal published a segment")
	}
	checkDerivedSize(t, sp, sp.BlobBytes())
}
