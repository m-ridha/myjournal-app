package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWriteError(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		code        ErrorCode
		description string
		body        string
	}{
		{
			name:        "bad request",
			status:      http.StatusBadRequest,
			code:        ErrorCodeInvalidDate,
			description: "Invalid date.",
			body:        `{"error":"invalid_date","error_description":"Invalid date."}`,
		},
		{
			name:        "unauthorized",
			status:      http.StatusUnauthorized,
			code:        ErrorCodeUnauthorized,
			description: "Please sign in again.",
			body:        `{"error":"unauthorized","error_description":"Please sign in again."}`,
		},
		{
			name:        "escaped characters and Unicode",
			status:      http.StatusInternalServerError,
			code:        ErrorCodeInternalError,
			description: "Could not save \"中文\".\nPlease retry.",
			body:        `{"error":"internal_error","error_description":"Could not save \"中文\".\nPlease retry."}`,
		},
		{
			name:   "empty description",
			status: http.StatusServiceUnavailable,
			code:   ErrorCodeTemporarilyUnavailable,
			body:   `{"error":"temporarily_unavailable","error_description":""}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			recorder.Header().Set("Content-Type", "text/plain")

			WriteError(recorder, tt.status, tt.code, tt.description)

			response := recorder.Result()
			t.Cleanup(func() {
				assert.NoError(t, response.Body.Close())
			})
			assert.Equal(t, tt.status, response.StatusCode)
			assert.Equal(t, "application/json", response.Header.Get("Content-Type"))
			assert.JSONEq(t, tt.body, recorder.Body.String())
		})
	}
}
