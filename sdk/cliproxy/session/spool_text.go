package session

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"io"
	"strings"

	"github.com/MoeForge/moego/regexp"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/bodyspool"
)

// A decoded marker selects decoded base64 replay. Only printable ASCII is
// externalized, so CR/LF and think tags can be normalized on the inline text.
func spooledText(text string) (io.Reader, bool) {
	if !strings.Contains(text, bodyspool.MarkerPrefix) {
		return nil, false
	}
	var reader io.Reader
	err := bodyspool.WriteSplicedFingerprint([]byte(text), func([]byte) {}, func(r io.Reader, _ int64) error { reader = r; return nil })
	return reader, err != nil || reader != nil
}

// System masks can cross a read boundary and fractional seconds are unbounded.
// Search one cursor and copy unmatched ranges from another, never buffering a match.
var systemMask = regexp.MustCompile("(" + iso8601Pattern.String() + ")|" + uuidPattern.String())

type maskSearch struct {
	*bufio.Reader
	ahead bytes.Reader
	read  int
	err   error
}

func (s *maskSearch) ReadRune() (rune, int, error) {
	var src io.RuneReader = s.Reader
	if s.ahead.Len() != 0 {
		src = &s.ahead
	}
	r, n, err := src.ReadRune()
	s.read += n
	if err != nil && err != io.EOF {
		s.err = err
	}
	return r, n, err
}

func writeMaskedText(text string, stream io.Reader, dst io.Writer) error {
	other, _ := spooledText(text)
	if other == nil {
		return io.ErrUnexpectedEOF
	}
	search := maskSearch{Reader: bufio.NewReader(other)}
	replay := bufio.NewReader(stream)
	buf := make([]byte, 32<<10)
	for {
		match := systemMask.FindReaderSubmatchIndex(&search)
		if search.err != nil {
			return search.err
		}
		if match == nil {
			_, err := io.CopyBuffer(dst, replay, buf)
			return err
		}
		if _, err := io.CopyBuffer(dst, io.LimitReader(replay, int64(match[0])), buf); err != nil {
			return err
		}
		if _, err := replay.Discard(match[1] - match[0]); err != nil {
			return err
		}
		replacement := "<uuid>"
		if match[2] >= 0 {
			replacement = "<timestamp>"
		}
		if _, err := io.WriteString(dst, replacement); err != nil {
			return err
		}
		// Both matches end on a word boundary. Replay the regex engine's lookahead.
		ahead, err := replay.Peek(search.read - match[1])
		if err != nil {
			return err
		}
		search.ahead.Reset(ahead)
		search.read = 0
	}
}

// Replay after measuring the normalized length: the middle and tail offsets
// depend on masking and trimming. The externalized suffix is printable ASCII.
type textFingerprint struct {
	pos, size int
	sample    []byte
	digest    hash.Hash
}

func (f *textFingerprint) Write(p []byte) (int, error) {
	n := len(p)
	if f.sample == nil {
		if end := len(bytes.TrimRight(p, " ")); end > 0 {
			f.size = f.pos + end
		}
	} else if f.pos < f.size {
		p = p[:min(n, f.size-f.pos)]
		if f.digest == nil {
			copy(f.sample[f.pos:], p)
		} else {
			_, _ = f.digest.Write(p)
			const width = sparseFingerprintBytes / 3
			for i, start := range [...]int{0, (f.size - width) / 2, f.size - width} {
				lo, hi := max(f.pos, start), min(f.pos+len(p), start+width)
				if lo < hi {
					copy(f.sample[i*width+lo-start:], p[lo-f.pos:hi-f.pos])
				}
			}
		}
	}
	f.pos += n
	return n, nil
}

func spooledTextPart(text string, mask bool) (CanonicalPart, bool) {
	if !strings.Contains(text, bodyspool.MarkerPrefix) {
		return CanonicalPart{}, false
	}
	text = normalizeText(text, false)
	if !mask {
		if d, ok := bodyspool.FingerprintPart(text, sparseFingerprintBytes, largePartThreshold); ok && !strings.HasSuffix(d.Sample, " ") {
			return CanonicalPart{Kind: "text", OriginalSize: d.Size, Value: d.Sample, Digest: d.Digest, Sampled: d.Size > largePartThreshold}, true
		}
	}
	var f textFingerprint
	for pass := 0; pass < 2; pass++ {
		r, live := spooledText(text)
		if r == nil {
			return CanonicalPart{}, live
		}
		if pass == 1 {
			f.pos = 0
			if f.size > largePartThreshold {
				f.digest = sha256.New()
				f.sample = make([]byte, sparseFingerprintBytes)
			} else {
				f.sample = make([]byte, f.size)
			}
		}
		var err error
		if mask {
			err = writeMaskedText(text, r, &f)
		} else {
			_, err = io.Copy(&f, r)
		}
		if err != nil {
			return CanonicalPart{}, true
		}
	}
	part := CanonicalPart{Kind: "text", OriginalSize: f.size, Value: string(f.sample)}
	if f.digest != nil {
		part.Sampled = true
		part.Digest = hex.EncodeToString(f.digest.Sum(nil))
	}
	return part, true
}
