package bodyspool

import (
	"bytes"
	"encoding/hex"
	"io"
)

const (
	base64Boundary   = ";base64,"
	parameterWitness = "header:~"
	// Keep the range tag distinct even after JSON decoding or a one-byte substitution.
	parameterRaw  = `par:\u0042<~`
	parameterDoc  = `par:B<~`
	parameterHTML = `par:B\u003c~`
	// JSON re-encoding turns the escaped A into a literal A. A translator
	// copying the raw value needs the original spelling of the payload.
	rawWitness  = `\u0041<~`
	docWitness  = `A<~`
	htmlWitness = `A\u003c~`
)

// schemeEnd returns the raw end of data:, zero on mismatch, or -1 for
// an incomplete prefix. At most six raw bytes per ASCII character.
func schemeEnd(raw []byte) int {
	if bytes.HasPrefix(raw, dataPrefix) {
		return len(dataPrefix)
	}
	i := 0
	for _, want := range dataPrefix {
		if i == len(raw) {
			return -1
		}
		if raw[i] == want {
			i++
			continue
		}
		if raw[i] != '\\' {
			return 0
		}
		if len(raw)-i < 6 {
			return -1
		}
		if got, ok := unicodeASCII(raw[i : i+6]); !ok || got != want {
			return 0
		}
		i += 6
	}
	return i
}

// Keep the MIME type and first delimiter visible. Translators split on
// either the first semicolon or ;base64, and must see both boundaries.
func parameterStart(header []byte, scheme int) int {
	for i := scheme; i < len(header); i++ {
		switch header[i] {
		case ',':
			return 0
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
	parameterSaved       int64
	bare                 bool
	inValue              bool
	percentDigits        uint8
	matched, boundaryLen int
	boundary             [6 * len(base64Boundary)]byte
	escape               urlEscape
}

func (s *urlSplit) accept(c byte) bool {
	if s.bare || s.payload != 0 {
		if c == '\\' || s.escape.n != 0 {
			// Keep short escapes inline outside an explicit base64 URL.
			if s.bare && s.escape.n == 1 && c != 'u' {
				return false
			}
			_, ok := s.escape.accept(c, false)
			if s.escape.n != 0 {
				s.saved++
			}
			return ok
		}
		return base64Byte(c)
	}
	s.seen++
	escaped := c == '\\' || s.escape.n != 0
	if escaped {
		var ok bool
		c, ok = s.escape.decode(c)
		if !ok || s.escape.n != 0 {
			return ok
		}
	}
	// Preserve %HH as URL text. Only the JSON escaping is removed on replay.
	if s.percentDigits != 0 {
		if bytes.IndexByte([]byte("0123456789abcdefABCDEF"), c) < 0 {
			return false
		}
		s.percentDigits--
	}
	if c == ';' {
		// An abandoned escaped delimiter cannot become a canonical parameter.
		if s.boundaryLen != s.matched {
			return false
		}
		s.inValue = false
		s.matched, s.boundaryLen = 0, 0
	}
	if c != base64Boundary[s.matched] {
		if s.boundaryLen != s.matched {
			return false
		}
		s.matched, s.boundaryLen = 0, 0
		if escaped {
			if !s.inValue || !parameterEscapeByte(c) {
				return false
			}
			if c == '%' {
				s.percentDigits = 2
			}
			s.parameterSaved += 5
			return true
		}
		if c == '=' {
			s.inValue = true
		}
		return canonicalByte(c) && c != ','
	}
	if escaped {
		s.boundaryLen += copy(s.boundary[s.boundaryLen:], s.escape.buf[:])
	} else {
		s.boundary[s.boundaryLen] = c
		s.boundaryLen++
	}
	s.matched++
	if s.matched == len(base64Boundary) {
		s.payload = s.seen
	}
	return true
}

func alphaNumeric(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9'
}

// MIME token punctuation shared with URL characters and stable under JSON
// re-encoding. Leave HTML-sensitive '&' inline; ingest checks '%' triplets.
func parameterEscapeByte(c byte) bool {
	return alphaNumeric(c) || bytes.IndexByte([]byte("-._~%!$'*+"), c) >= 0
}

func base64Byte(c byte) bool {
	return alphaNumeric(c) || c == '+' || c == '/' || c == '='
}

// A complete escape is decoded before checking the alphabet of its range.
type urlEscape struct {
	buf [6]byte
	n   int
}

func (e *urlEscape) accept(c byte, parameter bool) (byte, bool) {
	b, ok := e.decode(c)
	if !ok || e.n != 0 {
		return b, ok
	}
	if parameter {
		return b, parameterEscapeByte(b)
	}
	return b, base64Byte(b)
}

func (e *urlEscape) decode(c byte) (byte, bool) {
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
	return unicodeASCII(e.buf[:])
}

func unicodeASCII(raw []byte) (byte, bool) {
	if string(raw[:4]) != `\u00` {
		return 0, false
	}
	var decoded [1]byte
	_, err := hex.Decode(decoded[:], raw[4:])
	return decoded[0], err == nil && decoded[0] < 0x80
}

type decodedURLReader struct {
	src       *blobReader
	parameter bool
	escape    urlEscape
}

func (r *decodedURLReader) Read(p []byte) (int, error) {
	for {
		n, err := r.src.Read(p)
		out := 0
		for _, c := range p[:n] {
			if c == '\\' || r.escape.n != 0 {
				var ok bool
				c, ok = r.escape.accept(c, r.parameter)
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
