package bodyspool

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"sync"
)

// registry maps a live spool's nonce to the spool, so content fingerprints computed without a
// request context (session affinity turns) can read the spliced value of a skeleton fragment.
// Only fingerprints use it; upstream sends resolve markers through the request context only.
var registry sync.Map // nonce -> *Spool

func register(s *Spool)   { registry.Store(s.nonce, s) }
func unregister(s *Spool) { registry.Delete(s.nonce) }

func lookup(fragment []byte) *Spool {
	// A literal prefix can precede the live marker in a mixed value.
	for {
		i := bytes.Index(fragment, []byte(MarkerPrefix))
		if i < 0 || i+len(MarkerPrefix)+nonceHex > len(fragment) {
			return nil
		}
		fragment = fragment[i+len(MarkerPrefix):]
		if v, ok := registry.Load(string(fragment[:nonceHex])); ok {
			return v.(*Spool)
		}
	}
}

// PartDigest is the fingerprint view of a large spliced value: its length, a sparse sample of
// head, middle and tail (limit bytes in total) and the SHA-256 of the whole spliced value.
type PartDigest struct {
	Size   int
	Sample string
	Digest string
}

// SplicedPartDigest computes the fingerprint view of a skeleton fragment as if it were the
// original bytes. ok is false when the fragment carries no live marker.
func SplicedPartDigest(fragment string, limit int) (PartDigest, bool) {
	return FingerprintPart(fragment, limit, 0)
}

// FingerprintPart returns the entire serialized part in Sample when a Doc
// rewrite shrinks it into the caller's bounded inline canonicalization path.
func FingerprintPart(fragment string, limit, inline int) (PartDigest, bool) {
	sp := lookup([]byte(fragment))
	if sp == nil || !sp.Has([]byte(fragment)) {
		return PartDigest{}, false
	}
	if limit < 0 {
		return PartDigest{}, false
	}
	key := struct {
		fragment string
		limit    int
	}{fragment, limit}
	if v, ok := sp.digests.Load(key); ok && v.(PartDigest).Size > inline {
		return v.(PartDigest), true
	}
	r, size, err := sp.Reader([]byte(fragment))
	if err != nil {
		return PartDigest{}, false
	}
	if inline > 0 && size <= int64(inline) {
		b := make([]byte, int(size))
		if _, err := io.ReadFull(r, b); err != nil {
			return PartDigest{}, false
		}
		return PartDigest{Size: len(b), Sample: string(b)}, true
	}
	// Hash and sample the same serialized stream, including Doc rewrites.
	h := sha256.New()
	reader := io.TeeReader(r, h)
	n := int(size)
	sample := make([]byte, min(n, limit))
	if n <= limit {
		if _, err := io.ReadFull(reader, sample); err != nil {
			return PartDigest{}, false
		}
	} else {
		head := limit / 3
		middle := (n - head) / 2
		if _, err := io.ReadFull(reader, sample[:head]); err != nil {
			return PartDigest{}, false
		}
		if _, err := io.CopyN(io.Discard, reader, int64(middle-head)); err != nil {
			return PartDigest{}, false
		}
		if _, err := io.ReadFull(reader, sample[head:2*head]); err != nil {
			return PartDigest{}, false
		}
		if _, err := io.CopyN(io.Discard, reader, int64(n-limit+head-middle)); err != nil {
			return PartDigest{}, false
		}
		if _, err := io.ReadFull(reader, sample[2*head:]); err != nil {
			return PartDigest{}, false
		}
	}
	d := PartDigest{Size: n, Sample: string(sample), Digest: hex.EncodeToString(h.Sum(nil))}
	sp.digests.Store(key, d)
	return d, true
}

// WriteSplicedFingerprint sends raw JSON spans through the identity decoder.
// A Doc-encoded span is not necessarily canonical for session identity.
func WriteSplicedFingerprint(encoded []byte, literal func([]byte), stream func(io.Reader, int64) error) error {
	sp := lookup(encoded)
	if !sp.Has(encoded) {
		literal(encoded)
		return nil
	}
	r, n, err := sp.Reader(encoded)
	if err != nil {
		return err
	}
	return stream(r, n)
}
