package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestModifyScanJobRejectsMalformedJSON(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/scan-jobs/", strings.NewReader("{"))
	rec := httptest.NewRecorder()

	modifyScanJob(rec, req, "insert")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}
