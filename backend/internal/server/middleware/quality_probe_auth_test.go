//go:build unit

package middleware

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQualityProbeAdminAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &adminAuthKeyRepo{}
	settings := service.NewSettingService(nil, nil)
	settings.SetScopedAdminKeyRepository(repo)
	key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{Name: "probe", Enabled: true, ConfirmFullAccess: true, Policy: adminaccess.Policy{FullAccess: true}}, 9)
	require.NoError(t, err)
	role := service.RoleAdmin
	users := service.NewUserService(&stubUserRepo{getByID: func(context.Context, int64) (*service.User, error) {
		return &service.User{ID: 9, Role: role, Status: service.StatusActive}, nil
	}}, nil, nil, nil)
	r := gin.New()
	r.Use(gin.HandlerFunc(NewAdminAuthMiddleware(nil, users, settings, nil)))
	r.POST("/api/v1/admin/accounts/:id/quality-probe", func(c *gin.Context) { c.Status(204) })
	request := func(key string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/admin/accounts/42/quality-probe", nil)
		if key != "" {
			req.Header.Set("x-api-key", key)
		}
		r.ServeHTTP(w, req)
		return w.Code
	}
	require.Equal(t, 401, request(""))
	require.Equal(t, 401, request("adm_sc_invalid"))
	require.Equal(t, 204, request(key))
	repo.item.Policy = adminaccess.Policy{}
	require.Equal(t, 403, request(key))
	role = service.RoleUser
	require.Equal(t, 401, request(key))
}
