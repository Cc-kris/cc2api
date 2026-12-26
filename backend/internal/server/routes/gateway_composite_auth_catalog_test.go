package routes

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	_ "modernc.org/sqlite"
)

func TestCompositeRegisteredCatalogUsesAuthenticatedGroupAllowlist(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", "file:composite-auth-catalog?mode=memory&cache=shared&_pragma=foreign_keys(1)")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	repo := repository.NewAPIKeyRepository(client, db)
	owner := client.User.Create().SetEmail("catalog@example.test").SetPasswordHash("test").SaveX(ctx)

	for _, tc := range []struct {
		name       string
		allowlist  map[string][]string
		wantModels string
	}{
		{name: "restricted", allowlist: map[string][]string{"patterns": {"alpha"}}, wantModels: `["alpha"]`},
		{name: "unrestricted", wantModels: `["alpha","theta"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builder := client.Group.Create().SetName(tc.name).SetPlatform(service.PlatformComposite)
			if tc.allowlist != nil {
				builder.SetModelAllowlist(tc.allowlist)
			}
			group := builder.SaveX(ctx)
			key := &service.APIKey{Key: "test-composite-catalog-" + tc.name, UserID: owner.ID, GroupID: &group.ID, Name: tc.name, Status: service.StatusActive}
			require.NoError(t, repo.Create(ctx, key))

			rows := []service.CompositeModelRoute{
				compositeRouteRow(1, "alpha", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
				compositeRouteRow(2, "theta", service.CompositeRouteMatchExact, service.PlatformOpenAI, ""),
			}
			for i := range rows {
				rows[i].GroupID = group.ID
			}
			router, upstream, _ := compositeRouteRouterWithAuth(t, &compositeRouteFixture{routes: rows}, &compositeAccounts{}, nil, repo, nil)
			get := func(path, etag string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Authorization", "Bearer "+key.Key)
				if etag != "" {
					req.Header.Set("If-None-Match", etag)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}

			listing := get("/v1/models", "")
			require.Equal(t, http.StatusOK, listing.Code, listing.Body.String())
			require.JSONEq(t, tc.wantModels, gjson.GetBytes(listing.Body.Bytes(), "data.#.id").Raw)

			const versionedPath = "/v1/models?client_version=1.0.0"
			manifest := get(versionedPath, "")
			require.Equal(t, http.StatusOK, manifest.Code, manifest.Body.String())
			require.JSONEq(t, tc.wantModels, gjson.GetBytes(manifest.Body.Bytes(), "models.#.slug").Raw)
			etag := manifest.Header().Get("ETag")
			require.NotEmpty(t, etag)

			notModified := get(versionedPath, etag)
			require.Equal(t, http.StatusNotModified, notModified.Code, notModified.Body.String())
			require.Empty(t, notModified.Body.String())
			require.Equal(t, etag, notModified.Header().Get("ETag"))
			require.Zero(t, upstream.calls.Load())
		})
	}
}
