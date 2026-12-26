//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type announcementScheduleRepo struct {
	service.AnnouncementRepository
	stored        service.Announcement
	reads, writes int
}

func (r *announcementScheduleRepo) GetByID(context.Context, int64) (*service.Announcement, error) {
	r.reads++
	copy := r.stored
	return &copy, nil
}

func (r *announcementScheduleRepo) Create(_ context.Context, a *service.Announcement) error {
	r.writes++
	r.stored = *a
	return nil
}

func (r *announcementScheduleRepo) Update(ctx context.Context, a *service.Announcement) error {
	return r.Create(ctx, a)
}

func TestAnnouncementScheduleUnixYearBounds(t *testing.T) {
	oldStart, oldEnd := time.Unix(10, 0).UTC(), time.Unix(20, 0).UTC()
	minTime := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)
	maxTime := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		var defaultStart, defaultEnd *time.Time
		if method == http.MethodPut {
			defaultStart, defaultEnd = &oldStart, &oldEnd
		}
		for _, tc := range []struct {
			name, fields string
			status       int
			start, end   *time.Time
		}{
			{"omitted", ``, 200, defaultStart, defaultEnd},
			{"null", `,"starts_at":null,"ends_at":null`, 200, defaultStart, defaultEnd},
			{"zero sentinel", `,"starts_at":0,"ends_at":0`, 200, nil, nil},
			{"0000 through 9999", `,"starts_at":-62167219200,"ends_at":253402300799`, 200, &minTime, &maxTime},
			{"start below", `,"starts_at":-62167219201`, 400, nil, nil},
			{"end below", `,"ends_at":-62167219201`, 400, nil, nil},
			{"start above", `,"starts_at":253402300800`, 400, nil, nil},
			{"end above", `,"ends_at":253402300800`, 400, nil, nil},
			{"reverse", `,"starts_at":20,"ends_at":10`, 400, nil, nil},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				repo := &announcementScheduleRepo{stored: service.Announcement{
					Title: "title", Content: "body", StartsAt: &oldStart, EndsAt: &oldEnd,
				}}
				h := NewAnnouncementHandler(service.NewAnnouncementService(repo, nil, nil, nil, nil, nil))
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
				c.Params = gin.Params{{Key: "id", Value: "1"}}
				body := `{"title":"title","content":"body"` + tc.fields + `}`
				c.Request = httptest.NewRequest(method, "/announcements", strings.NewReader(body))
				if method == http.MethodPost {
					h.Create(c)
				} else {
					h.Update(c)
				}
				require.Equal(t, tc.status, w.Code, w.Body.String())
				if tc.status == http.StatusBadRequest {
					require.Zero(t, repo.writes)
					if tc.name == "reverse" {
						require.Contains(t, w.Body.String(), "ANNOUNCEMENT_TIME_RANGE_INVALID")
					} else {
						require.Zero(t, repo.reads, "out-of-range years must fail before service lookup")
					}
					return
				}
				require.Equal(t, 1, repo.writes)
				require.Equal(t, tc.start, repo.stored.StartsAt)
				require.Equal(t, tc.end, repo.stored.EndsAt)
			})
		}
	}
}
