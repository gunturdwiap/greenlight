package main

import (
	"net/http"
	"testing"

	"github.com/gunturdwiap/greenlight/internal/assert"
)

func TestHealthCheck(t *testing.T) {
	t.Parallel()
	app := newTestApplication(t)
	ts := newTestServer(t, app.routes())

	code, _, body := ts.get(t, "/v1/healthcheck", nil)

	assert.Equal(t, code, http.StatusOK)

	assert.StringContains(t, body, "available")
	assert.StringContains(t, body, "test")
}
