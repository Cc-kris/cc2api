package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type opsMetricsCaptureDriver struct {
	mu          sync.Mutex
	lastQuery   string
	returnRow   []driver.Value
	returnCols  []string
}

func (d *opsMetricsCaptureDriver) Open(string) (driver.Conn, error) {
	return &opsMetricsCaptureConn{drv: d}, nil
}

type opsMetricsCaptureConn struct{ drv *opsMetricsCaptureDriver }

func (c *opsMetricsCaptureConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *opsMetricsCaptureConn) Close() error                        { return nil }
func (c *opsMetricsCaptureConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *opsMetricsCaptureConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.drv.mu.Lock()
	c.drv.lastQuery = query
	cols := c.drv.returnCols
	row := c.drv.returnRow
	c.drv.mu.Unlock()
	return &opsMetricsCaptureRows{cols: cols, row: row}, nil
}

type opsMetricsCaptureRows struct {
	cols []string
	row  []driver.Value
	done bool
}

func (r *opsMetricsCaptureRows) Columns() []string { return r.cols }
func (r *opsMetricsCaptureRows) Close() error      { return nil }
func (r *opsMetricsCaptureRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	copy(dest, r.row)
	return nil
}

var (
	opsMetricsCaptureOnce   sync.Once
	opsMetricsCaptureDrvRef = &opsMetricsCaptureDriver{}
)

func TestOpsMetricsCollector_QueryErrorCountsExcludesCountTokens(t *testing.T) {
	opsMetricsCaptureOnce.Do(func() {
		sql.Register("ops_metrics_capture_t39", opsMetricsCaptureDrvRef)
	})

	opsMetricsCaptureDrvRef.mu.Lock()
	opsMetricsCaptureDrvRef.lastQuery = ""
	opsMetricsCaptureDrvRef.returnCols = []string{
		"error_total", "business_limited", "error_sla",
		"upstream_excl", "upstream_429", "upstream_529",
	}
	opsMetricsCaptureDrvRef.returnRow = []driver.Value{int64(10), int64(3), int64(7), int64(4), int64(2), int64(1)}
	opsMetricsCaptureDrvRef.mu.Unlock()

	db, err := sql.Open("ops_metrics_capture_t39", "")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	collector := &OpsMetricsCollector{db: db}
	start := time.Now().Add(-time.Minute)
	end := time.Now()
	total, biz, sla, excl, u429, u529, err := collector.queryErrorCounts(context.Background(), start, end)
	require.NoError(t, err)
	require.Equal(t, int64(10), total)
	require.Equal(t, int64(3), biz)
	require.Equal(t, int64(7), sla)
	require.Equal(t, int64(4), excl)
	require.Equal(t, int64(2), u429)
	require.Equal(t, int64(1), u529)

	opsMetricsCaptureDrvRef.mu.Lock()
	q := opsMetricsCaptureDrvRef.lastQuery
	opsMetricsCaptureDrvRef.mu.Unlock()
	require.True(t, strings.Contains(q, "is_count_tokens = FALSE"), "queryErrorCounts must exclude count_tokens rows, got: %s", q)
}
