package bodyspool

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPlainMarkerIdentifier(t *testing.T) {
	rt := &Runtime{Charger: &Charger{Hop: Hop}}
	req := rt.NewRequest("", true)
	defer req.Close()
	ctx := WithRequest(context.Background(), req)
	prefix := MarkerPrefix + strings.Repeat("ab", 16)
	text := []byte(`{"input":"Technical documentation: ` + prefix + ` (illustration only)"}`)
	var out bytes.Buffer
	if err := WriteSpliced(ctx, &out, text); err != nil || !bytes.Equal(out.Bytes(), text) {
		t.Fatal("ordinary prose rejected or changed", err)
	}
	sk, sp := ingest(t, sampleBody())
	for _, body := range [][]byte{sk, []byte(prefix), []byte(prefix + ":"), []byte(prefix + ":00000000~"), []byte(prefix + " 00000000~ text"), []byte(prefix + " 00000000 text"), []byte(MarkerPrefix + sp.nonce + " (illustration only)"), append(bytes.Clone(text), sk...)} {
		out.Reset()
		err := WriteSpliced(ctx, &out, body)
		var e *Error
		if !errors.As(err, &e) || e.Status != 500 || e.Code != "marker_unresolved" || out.Len() != 0 {
			t.Fatal("unresolved marker not rejected before write")
		}
	}
}
