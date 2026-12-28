package auth

import (
	"context"
	"net/http"
	"testing"
)

func TestAIStudioCanceledStreamIgnoresUnconfirmedFailures(t *testing.T) {
	for _, err := range []error{context.Canceled, context.DeadlineExceeded,
		&Error{HTTPStatus: http.StatusBadGateway, Code: ErrorCodeTransientTransport, Message: "MALFORMED_FUNCTION_CALL"},
	} {
		if shouldRecordCanceledUpstreamError("aistudio", err) {
			t.Errorf("unexpected canceled-stream accounting for %v", err)
		}
	}
}
