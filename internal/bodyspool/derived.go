package bodyspool

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
)

// derived is a spool segment computed from a spliced view (for example codex zstd output),
// cached by codec and the SHA-256 of the skeleton.
type derived struct {
	codec string
	key   [32]byte
	seg   segment
}

// Derive appends fill's output for skel to the spool and returns its segment. The disk floor is
// checked for reserve bytes before anything is written (compression output is reserved, D2), and
// the output is written under the same fdatasync + DONTNEED rules. A repeated call for the same
// skeleton (a retry) reuses the segment.
func (s *Spool) Derive(skel []byte, reserve int64, fill func(w io.Writer, spliced io.Reader) error) (int64, func() io.Reader, error) {
	return s.derive("zstd", skel, reserve, fill)
}

// DeriveGzip uses the same disk budget as Derive but a separate cache key.
func (s *Spool) DeriveGzip(skel []byte, reserve int64, fill func(w io.Writer, spliced io.Reader) error) (int64, func() io.Reader, error) {
	return s.derive("gzip", skel, reserve, fill)
}

func (s *Spool) derive(codec string, skel []byte, reserve int64, fill func(io.Writer, io.Reader) error) (n int64, open func() io.Reader, err error) {
	key := sha256.Sum256(skel)
	s.deriveMu.Lock()
	defer s.deriveMu.Unlock()
	if s.rollbackErr != nil {
		return 0, nil, s.rollbackErr
	}
	for _, d := range s.derived {
		if d.codec == codec && d.key == key {
			return d.seg.n, s.segmentReader(d.seg), nil
		}
	}
	f, err := s.file()
	if err != nil {
		return 0, nil, err
	}
	s.tail = max(s.tail, s.size)
	if err := checkFloor(s.dir, reserve, s.reserve, s.hop); err != nil {
		return 0, nil, err
	}
	src, _, err := s.Reader(skel)
	if err != nil {
		return 0, nil, err
	}
	w := &spoolWriter{f: f, dir: s.dir, hop: s.hop, reserve: s.reserve, off: s.tail, synced: s.tail, checked: s.tail + reserve}
	start := s.tail
	// Roll back only the unpublished tail, before releasing deriveMu. Never
	// reuse a spool after a failed truncate, even for a no-benefit fill.
	defer func() {
		if s.tail == start && w.off > start {
			if rollback := f.Truncate(start); rollback != nil {
				s.rollbackErr = errors.Join(err, rollback)
				err = s.rollbackErr
			}
		}
	}()
	dst := &appendWriter{w: w, limit: s.diskLimit}
	if err := fill(dst, src); err != nil {
		return 0, nil, err
	}
	if dst.err != nil {
		return 0, nil, dst.err
	}
	if err := w.finish(); err != nil {
		return 0, nil, err
	}
	seg := segment{off: start, n: w.off - start}
	s.derived = append(s.derived, derived{codec: codec, key: key, seg: seg})
	s.tail = w.off
	return seg.n, s.segmentReader(seg), nil
}

func (s *Spool) segmentReader(seg segment) func() io.Reader {
	return func() io.Reader { return &blobReader{s: s, off: seg.off, end: seg.off + seg.n, dropped: seg.off} }
}

type appendWriter struct {
	w     *spoolWriter
	limit int64
	err   error
}

func (a *appendWriter) Write(p []byte) (int, error) {
	if a.err != nil {
		return 0, a.err
	}
	start := a.w.off
	if int64(len(p)) > a.limit-start {
		a.err = &Error{Status: http.StatusInsufficientStorage, Code: "insufficient_storage", Hop: a.w.hop, Limit: a.limit, Message: "request exceeds its reserved spool capacity"}
		return 0, a.err
	}
	a.err = a.w.write(p)
	return int(a.w.off - start), a.err
}

// NewDerivedHTTPRequest builds an upstream request whose body is a derived spool segment.
func NewDerivedHTTPRequest(ctx context.Context, method, url string, n int64, open func() io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, open())
	if err != nil {
		return nil, err
	}
	req.ContentLength = n
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(open()), nil }
	return req, nil
}
