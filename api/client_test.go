package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteClientListReturnsServerErrorWhenRetrievalFails(t *testing.T) {
	rec := httptest.NewRecorder()

	writeClientList(rec, nil, errors.New("database unavailable"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if !strings.Contains(rec.Body.String(), "database unavailable") {
		t.Fatalf("response body = %q, want database error", rec.Body.String())
	}
}
