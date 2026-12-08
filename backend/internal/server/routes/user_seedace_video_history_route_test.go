package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSeedaceVideoHistoryRoutesScopeWriteAndListToAuthenticatedUser(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	const (
		path       = "/api/v1/user/video-generations/history"
		sessionID  = "session-fixture"
		owner      = int64(71)
		other      = int64(72)
		messages   = `[{"id":"m1","role":"user","content":"make a video"},{"id":"m2","role":"assistant","content":"video ready","status":"completed","taskId":"task-fixture"}]`
		putBody    = `{"summary":"Video fixture","generationCount":1,"messages":` + messages + `}`
		wantRecord = `{"id":"session-fixture","summary":"Video fixture","generationCount":1,"updatedAt":"2026-06-28T12:00:00Z","messages":` + messages + `}`
	)
	const insertSQL = `^INSERT INTO seedace_video_session_histories \(user_id, session_id, summary, generation_count, messages, updated_at\) .* ON CONFLICT \(user_id, session_id\) .* RETURNING session_id, summary, generation_count, updated_at, messages$`
	const listSQL = `^SELECT session_id, summary, generation_count, updated_at, messages FROM seedace_video_session_histories WHERE user_id = \$1 ORDER BY updated_at DESC LIMIT \$2$`
	columns := []string{"session_id", "summary", "generation_count", "updated_at", "messages"}
	updatedAt := time.Date(2026, 6, 28, 12, 0, 0, 0, time.UTC)
	fixtureRows := func() *sqlmock.Rows {
		return sqlmock.NewRows(columns).AddRow(sessionID, "Video fixture", 1, updatedAt, []byte(messages))
	}
	mock.ExpectQuery(insertSQL).WithArgs(owner, sessionID, "Video fixture", 1, messages).WillReturnRows(fixtureRows())
	mock.ExpectQuery(listSQL).WithArgs(owner, 20).WillReturnRows(fixtureRows())
	mock.ExpectQuery(listSQL).WithArgs(other, 20).WillReturnRows(sqlmock.NewRows(columns))

	// Keep the registered user route and real handler/service. Only the auth
	// subject and the SQL driver's responses are synthetic.
	type subjectKey struct{}
	router := gin.New()
	history := service.NewSeedaceVideoHistoryService(client)
	RegisterUserRoutes(router.Group("/api/v1"), &handler.Handlers{
		UserVideo: handler.NewUserVideoGenerationHandler(nil, nil, history),
	}, func(c *gin.Context) {
		subject, ok := c.Request.Context().Value(subjectKey{}).(servermiddleware.AuthSubject)
		require.True(t, ok)
		c.Set(string(servermiddleware.ContextKeyUser), subject)
		c.Next()
	}, nil, nil, nil)

	serve := func(userID int64, method, url, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req = req.WithContext(context.WithValue(req.Context(), subjectKey{}, servermiddleware.AuthSubject{UserID: userID}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w
	}
	put := serve(owner, http.MethodPut, path+"/"+sessionID, putBody)
	require.JSONEq(t, `{"code":0,"message":"success","data":`+wantRecord+`}`, put.Body.String())
	ownList := serve(owner, http.MethodGet, path, "")
	require.JSONEq(t, `{"code":0,"message":"success","data":{"items":[`+wantRecord+`]}}`, ownList.Body.String())
	otherList := serve(other, http.MethodGet, path, "")
	require.JSONEq(t, `{"code":0,"message":"success","data":{"items":[]}}`, otherList.Body.String())
	require.NoError(t, mock.ExpectationsWereMet())
}
