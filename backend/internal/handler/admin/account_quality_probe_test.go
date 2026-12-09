//go:build unit

package admin

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQualityProbeRejectsInvalidBodies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &AccountHandler{}
	r := gin.New()
	r.POST("/accounts/:id/quality-probe", handler.QualityProbe)
	for _, body := range []string{"", `{}`, `{"model_id":"gpt-6.1-sol","prompt":"x","reasoning_effort":"high","base_url":"https://example.com"}`, `{"model_id":"gpt-6.1-sol","prompt":"x","reasoning_effort":"high"} {}`, `{"model_id":"gpt-6.1-sol","prompt":"` + strings.Repeat("x", 25<<10) + `","reasoning_effort":"high"}`} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest("POST", "/accounts/42/quality-probe", strings.NewReader(body)))
		require.Equal(t, 400, rec.Code)
	}
}
