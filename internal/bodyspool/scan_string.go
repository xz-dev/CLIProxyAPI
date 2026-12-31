package bodyspool

import (
	"bytes"
	"io"
)

// eligibleKey is the tier A allow-list (design D2): image_url (string or .url), file_data,
// Anthropic source.data. data: URLs at any position are eligible as well (see str).
func eligibleKey(key, parent string) bool {
	switch key {
	case "image_url", "file_data":
		return true
	case "url":
		return parent == "image_url"
	case "data":
		return parent == "source"
	}
	return false
}

var dataPrefix = []byte("data:")

// str consumes one string after its opening quote (already emitted).
func (s *scanner) str(top int) error {
	inObject := top >= 0 && s.stack[top].object
	isKey := inObject && s.stack[top].expectKey
	keyOK := false
	if isKey {
		s.lastKey = s.lastKey[:0]
	} else if inObject {
		keyOK = eligibleKey(string(s.lastKey), s.stack[top].key)
	}
	candidate := !isKey && !s.collision
	buf := s.buf[:0] // pending value bytes while deciding (bounded by Threshold), reused
	defer func() { s.buf = buf[:0] }()
	esc := false
	for {
		b, err := s.in.ReadByte()
		if err != nil {
			if errEmit := s.emitBytes(buf); errEmit != nil {
				return errEmit
			}
			if err == io.EOF {
				return nil // truncated JSON: the skeleton still equals the input
			}
			return err
		}
		s.note(b)
		end := !esc && b == '"'
		esc = !esc && b == '\\'
		if end {
			if errEmit := s.emitBytes(buf); errEmit != nil {
				return errEmit
			}
			return s.emit(b)
		}
		if isKey {
			if len(s.lastKey) < 64 {
				s.lastKey = append(s.lastKey, b)
			}
			if errEmit := s.emit(b); errEmit != nil {
				return errEmit
			}
			continue
		}
		if !candidate {
			if errEmit := s.emit(b); errEmit != nil {
				return errEmit
			}
			continue
		}
		buf = append(buf, b)
		if !keyOK && len(buf) >= len(dataPrefix) {
			scheme := schemeEnd(buf)
			if scheme == 0 {
				candidate = false
				if errEmit := s.emitBytes(buf); errEmit != nil {
					return errEmit
				}
				buf = buf[:0]
				continue
			}
			keyOK = scheme > 0
		}
		if len(buf) >= s.o.Threshold && !esc && !s.collision {
			contentImage := top >= 1 && inObject && !s.stack[top-1].object && s.stack[top-1].key == "content" && string(s.lastKey) == "image_url"
			return s.spill(buf, contentImage)
		}
	}
}

// canonicalByte reports whether b encodes as itself under every JSON encoder the hop uses
// (gjson/sjson raw, encoding/json with HTML escaping, serde): printable ASCII except '"', '\\',
// '<', '>' and '&'. Other bytes require an explicit replay codec or must stay inline.
func canonicalByte(b byte) bool {
	return b >= 0x20 && b < 0x7f && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&'
}

// spill retains visible URL delimiters and spools only ranges that can
// replay both verbatim and after JSON re-encoding. Otherwise restore the
// original bytes for inline accounting and parsing.
func (s *scanner) spill(buf []byte, contentImage bool) error {
	keep := 0
	var split *urlSplit
	scheme := schemeEnd(buf)
	if scheme > 0 {
		header := buf[:min(len(buf), dataURLKeep)]
		start := parameterStart(header, scheme)
		if start > 0 && bytes.IndexByte(header[start:], '\\') >= 0 {
			// Recognize the same raw separator on either side of the inline window.
			var probe urlSplit
			for _, c := range header[start:] {
				if !probe.accept(c) {
					break
				}
				if probe.payload != 0 {
					if probe.payload > int64(probe.boundaryLen) {
						keep = start + int(probe.payload)
						split = &urlSplit{payload: int64(keep)}
					}
					break
				}
			}
		}
		if keep == 0 {
			if i := bytes.IndexByte(header, ','); i >= 0 {
				keep = i + 1
				// Preserve the existing short-header path even for opaque parameters.
				if start > 0 && start < keep-len(base64Boundary) && bytes.HasSuffix(header[:keep], []byte(base64Boundary)) {
					split = &urlSplit{payload: int64(keep)}
				}
			} else if start > 0 {
				keep = start
				split = &urlSplit{}
			}
		}
	}
	for keep > 0 && (buf[keep-1] >= 0x80 || buf[keep-1] == '\\') { // never split a rune or an escape
		keep--
	}
	// Bare media has no URL delimiters. Reuse the streaming payload codec
	// only when the entire decoded value uses the base64 alphabet.
	if scheme == 0 {
		split = &urlSplit{bare: true}
	}
	inlineHeader := split == nil || split.bare || split.payload != 0
	if inlineHeader {
		if err := s.emitBytes(buf[:keep]); err != nil {
			return err
		}
	}
	if s.sp == nil {
		sp, err := newSpool(s.o.Dir, s.nonce, s.o.Reserve, s.o.Hop)
		if err != nil {
			return err
		}
		s.sp = sp
	}
	blob := s.sp.begin()
	// Only legacy prefixes may bypass the base64 check for printable payloads.
	canonical := keep == 0 || (scheme == len(dataPrefix) && (buf[keep-1] == ',' || buf[keep-1] == ';'))
	validBase64 := split != nil
	check := func(c byte) {
		canonical = canonical && canonicalByte(c)
		validBase64 = validBase64 && split.accept(c)
	}
	for _, c := range buf[keep:] {
		check(c)
	}
	if err := blob.write(buf[keep:]); err != nil {
		return err
	}
	closed, esc := false, false
	for {
		b, err := s.in.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		s.note(b)
		if !esc && b == '"' {
			closed = true
			break
		}
		esc = !esc && b == '\\'
		check(b)
		if err := blob.writeByte(b); err != nil {
			return err
		}
	}
	seg, err := blob.end()
	if err != nil {
		return err
	}
	validBase64 = validBase64 && split.escape.n == 0 && (inlineHeader || (split.payload > int64(split.boundaryLen) && split.payload < seg.n))
	canSplit := validBase64 && !inlineHeader
	entry := blobSegment{segment: seg}
	if !inlineHeader {
		if !canSplit && canonical && closed {
			// Not a base64 URL. Preserve the old single-marker representation.
			entry.prefix = string(buf[:keep])
		} else if err := s.emitBytes(buf[:keep]); err != nil {
			return err
		}
	}
	if closed && contentImage && scheme == 0 && !validBase64 && !canonical && seg.n > int64(markerHead+len(rawMedia)) {
		entry.views, err = measureMedia(s.sp, seg)
		if err != nil {
			return err
		}
	}
	if (validBase64 || canonical || entry.views != nil) && closed {
		if validBase64 {
			entry.saved = split.saved
		}
		if canSplit {
			entry.parameter = &urlParameter{
				segment: segment{off: seg.off, n: split.payload - int64(split.boundaryLen)},
				saved:   split.parameterSaved,
			}
			entry.off += split.payload
			entry.n -= split.payload
		}
		if entry.views != nil {
			entry.n = entry.views[original]
		}
		s.sp.blobs = append(s.sp.blobs, entry)
		marker := s.sp.marker(len(s.sp.blobs) - 1)
		if canSplit {
			suffix := parameterWitness
			if split.parameterSaved != 0 {
				suffix = parameterRaw
			}
			param := append(bytes.Clone(marker[:markerHead]), suffix...)
			if err := s.emitBytes(append(param, split.boundary[:split.boundaryLen]...)); err != nil {
				return err
			}
		}
		if err := s.emitBytes(marker); err != nil {
			return err
		}
		if entry.views != nil && entry.n < seg.n {
			if err := s.inline(segment{off: seg.off + entry.n, n: seg.n - entry.n}); err != nil {
				return err
			}
		}
		return s.emit('"')
	}
	if err := s.inline(seg); err != nil { // the spooled bytes stay as dead space in the anonymous file
		return err
	}
	if closed {
		return s.emit('"')
	}
	return nil
}

// inline copies a spooled segment back into the skeleton.
func (s *scanner) inline(seg segment) error {
	r := &blobReader{s: s.sp, off: seg.off, end: seg.off + seg.n, dropped: seg.off}
	chunk := make([]byte, 64<<10)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			if errEmit := s.emitBytes(chunk[:n]); errEmit != nil {
				return errEmit
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
