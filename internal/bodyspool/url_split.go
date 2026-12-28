package bodyspool

import (
	"bytes"
	"encoding/hex"
	"io"
)

const (
	base64Boundary   = ";base64,"
	parameterWitness = "header:~"
	// JSON re-encoding turns the escaped A into a literal A. A translator
	// copying the raw value needs the original spelling of the payload.
	rawWitness = `\u0041<~`
	docWitness = `A<~`
)

// Keep the MIME type and first delimiter visible. Translators split on
// either the first semicolon or ;base64, and must see both boundaries.
func parameterStart(header []byte) int {
	for i := len(dataPrefix); i < len(header); i++ {
		switch header[i] {
		case ';':
			return i + 1
		case '\\':
			if bytes.HasPrefix(header[i:], []byte(`\u003b`)) || bytes.HasPrefix(header[i:], []byte(`\u003B`)) {
				return i + 6
			}
			return 0
		default:
			if !canonicalByte(header[i]) {
				return 0
			}
		}
	}
	return 0
}

type urlSplit struct {
	seen, payload, saved int64
	matched              int
	escape               base64Escape
}

func (s *urlSplit) accept(c byte) bool {
	if s.payload != 0 {
		if c == '\\' || s.escape.n != 0 {
			_, ok := s.escape.accept(c)
			if s.escape.n != 0 {
				s.saved++
			}
			return ok
		}
		return base64Byte(c)
	}
	s.seen++
	if c == ';' {
		s.matched = 0
	}
	if c != base64Boundary[s.matched] {
		s.matched = 0
		return canonicalByte(c) && c != ','
	}
	s.matched++
	if s.matched == len(base64Boundary) {
		s.payload = s.seen
	}
	return true
}

func base64Byte(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '='
}

// Decode only complete JSON escapes for base64 ASCII. All other spellings
// must stay inline for the original JSON parser, including malformed input.
type base64Escape struct {
	buf [6]byte
	n   int
}

func (e *base64Escape) accept(c byte) (byte, bool) {
	e.buf[e.n] = c
	e.n++
	if e.n == 2 && c == '/' {
		e.n = 0
		return '/', true
	}
	if e.n < len(e.buf) {
		return 0, true
	}
	e.n = 0
	if string(e.buf[:4]) != `\u00` {
		return 0, false
	}
	var decoded [1]byte
	_, err := hex.Decode(decoded[:], e.buf[4:])
	return decoded[0], err == nil && base64Byte(decoded[0])
}

type decodedBase64Reader struct {
	src    *blobReader
	escape base64Escape
}

func (r *decodedBase64Reader) Read(p []byte) (int, error) {
	for {
		n, err := r.src.Read(p)
		out := 0
		for _, c := range p[:n] {
			if c == '\\' || r.escape.n != 0 {
				var ok bool
				c, ok = r.escape.accept(c)
				if !ok {
					return out, io.ErrUnexpectedEOF
				}
				if r.escape.n != 0 {
					continue
				}
			}
			p[out] = c
			out++
		}
		if err == io.EOF && r.escape.n != 0 {
			return out, io.ErrUnexpectedEOF
		}
		if out != 0 || n == 0 || err != nil {
			return out, err
		}
	}
}
