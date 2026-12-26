//go:build unit

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestAdminUpdateProxyCredentialReadback(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	repo := NewProxyRepository(client, db)
	svc := service.NewAdminService(nil, nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.PUT("/proxies/:id", admin.NewProxyHandler(svc).Update)
	ctx := context.Background()
	for _, tc := range []struct {
		name, body, username, password string
	}{
		{"omitted", `{"name":"renamed"}`, "old-user", "old-pass"},
		{"null", `{"username":null,"password":null}`, "old-user", "old-pass"},
		{"clear both", `{"username":"","password":""}`, "", ""},
		{"clear username", `{"username":""}`, "", "old-pass"},
		{"clear password", `{"password":""}`, "old-user", ""},
		{"replace", `{"username":" new-user ","password":" new-pass "}`, "new-user", "new-pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &service.Proxy{Name: tc.name, Protocol: "http", Host: "proxy.invalid", Port: 8080,
				Status: service.StatusActive, Username: "old-user", Password: "old-pass"}
			require.NoError(t, repo.Create(ctx, p))
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/proxies/%d", p.ID), strings.NewReader(tc.body))
			router.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			got, err := repo.GetByID(ctx, p.ID)
			require.NoError(t, err)
			require.Equal(t, tc.username, got.Username)
			require.Equal(t, tc.password, got.Password)
			row, err := client.Proxy.Get(ctx, p.ID)
			require.NoError(t, err)
			require.Equal(t, tc.username == "", row.Username == nil)
			require.Equal(t, tc.password == "", row.Password == nil)
		})
	}
}
