//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type fakeProxyExpiryRepo struct {
	expired      []Proxy
	nodes        map[int64]ProxyFallbackNode
	markResult   bool
	reboundCount int64
	calls        []ProxyExpireRequest
}

func (f *fakeProxyExpiryRepo) ListExpiredProxies(_ context.Context, _ time.Time, _ int) ([]Proxy, error) {
	return f.expired, nil
}

func (f *fakeProxyExpiryRepo) GetFallbackNode(_ context.Context, id int64) (ProxyFallbackNode, bool, error) {
	n, ok := f.nodes[id]
	return n, ok, nil
}

func (f *fakeProxyExpiryRepo) ExpireProxy(_ context.Context, req ProxyExpireRequest) (ProxyExpireResult, error) {
	f.calls = append(f.calls, req)
	if !f.markResult {
		return ProxyExpireResult{}, nil
	}
	return ProxyExpireResult{Marked: true, Rebound: f.reboundCount}, nil
}

func expiryTestClock() (time.Time, *time.Time, *time.Time) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	future := now.Add(time.Hour)
	return now, &past, &future
}

// TestProxyExpiryAC47ServiceDecisions checks what the expiry scan sends to the repository
// for each fallback_mode and backup state. The SQL side is covered in the repository tests.
func TestProxyExpiryAC47ServiceDecisions(t *testing.T) {
	now, past, future := expiryTestClock()
	backupOK := ProxyFallbackNode{ID: 2, Status: StatusActive, ExpiresAt: future}
	backupExpired := ProxyFallbackNode{ID: 2, Status: StatusActive, ExpiresAt: past}

	cases := []struct {
		name       string
		mode       string
		backupID   *int64
		nodes      map[int64]ProxyFallbackNode
		wantRebind bool
		wantTarget *int64
	}{
		{name: "none keeps binding", mode: ProxyFallbackModeNone, nodes: map[int64]ProxyFallbackNode{}},
		{name: "direct rebinds to direct", mode: ProxyFallbackModeDirect, wantRebind: true},
		{name: "proxy rebinds to backup", mode: ProxyFallbackModeProxy, backupID: fallbackPtr(2),
			nodes: map[int64]ProxyFallbackNode{2: backupOK}, wantRebind: true, wantTarget: fallbackPtr(2)},
		{name: "proxy with expired backup keeps binding", mode: ProxyFallbackModeProxy, backupID: fallbackPtr(2),
			nodes: map[int64]ProxyFallbackNode{2: backupExpired}},
		{name: "proxy with missing backup keeps binding", mode: ProxyFallbackModeProxy, backupID: fallbackPtr(2),
			nodes: map[int64]ProxyFallbackNode{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expiresAt := *past
			repo := &fakeProxyExpiryRepo{
				expired: []Proxy{{
					ID: 1, Status: StatusActive, ExpiresAt: &expiresAt,
					FallbackMode: tc.mode, BackupProxyID: tc.backupID,
				}},
				nodes:      tc.nodes,
				markResult: true,
			}
			svc := NewProxyExpiryService(repo, 0)
			svc.now = func() time.Time { return now }

			stats, err := svc.RunOnce(context.Background())
			require.NoError(t, err)
			require.Len(t, repo.calls, 1, "an expired proxy is always marked, whatever its mode")
			call := repo.calls[0]
			require.Equal(t, int64(1), call.ProxyID)
			require.True(t, call.ExpectedExpiresAt.Equal(expiresAt))
			require.Equal(t, tc.wantRebind, call.Rebind)
			require.Equal(t, tc.wantTarget, call.TargetProxyID)
			require.Equal(t, 1, stats.Marked)
		})
	}
}

// TestProxyExpiryAC223RenewalRaceNoChange: when the compare-and-set matches no row
// (an admin renewed the proxy after the scan read it), the scan reports no change.
func TestProxyExpiryAC223RenewalRaceNoChange(t *testing.T) {
	now, past, _ := expiryTestClock()
	expiresAt := *past
	repo := &fakeProxyExpiryRepo{
		expired:    []Proxy{{ID: 1, Status: StatusActive, ExpiresAt: &expiresAt, FallbackMode: ProxyFallbackModeDirect}},
		markResult: false,
	}
	svc := NewProxyExpiryService(repo, 0)
	svc.now = func() time.Time { return now }

	stats, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, stats.Marked)
	require.Equal(t, 1, stats.Unchanged)
	require.Equal(t, int64(0), stats.Rebound)
}

// TestProxyExpiryAC220OnlyExpiredProxiesAreTouched: the scan acts only on rows the
// repository reports as expired. A proxy that is still valid, whose probe fails,
// never reaches ExpireProxy because it is not in that list.
func TestProxyExpiryAC220OnlyExpiredProxiesAreTouched(t *testing.T) {
	now, _, _ := expiryTestClock()
	repo := &fakeProxyExpiryRepo{expired: nil, markResult: true}
	svc := NewProxyExpiryService(repo, 0)
	svc.now = func() time.Time { return now }

	stats, err := svc.RunOnce(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0, stats.Expired)
	require.Empty(t, repo.calls)
}

type proxyUpdateFakeRepo struct {
	ProxyRepository
	stored Proxy
	saved  *Proxy
}

func (f *proxyUpdateFakeRepo) GetByID(_ context.Context, _ int64) (*Proxy, error) {
	cp := f.stored
	return &cp, nil
}

func (f *proxyUpdateFakeRepo) Update(_ context.Context, p *Proxy) error {
	cp := *p
	f.saved = &cp
	return nil
}

// TestProxyUpdateKeepsExpiry (AC48): editing a proxy name keeps expiry and fallback fields.
func TestProxyUpdateKeepsExpiry(t *testing.T) {
	_, _, future := expiryTestClock()
	expiresAt := *future
	repo := &proxyUpdateFakeRepo{stored: Proxy{
		ID: 7, Name: "old", Protocol: "http", Host: "10.0.0.1", Port: 8080, Status: StatusActive,
		ExpiresAt: &expiresAt, FallbackMode: ProxyFallbackModeProxy, BackupProxyID: fallbackPtr(9),
		ExpiryWarnDays: 3,
	}}

	name := "renamed"
	svc := NewProxyService(repo)
	_, err := svc.Update(context.Background(), 7, UpdateProxyRequest{Name: &name})
	require.NoError(t, err)
	require.NotNil(t, repo.saved)
	require.Equal(t, "renamed", repo.saved.Name)
	require.NotNil(t, repo.saved.ExpiresAt)
	require.True(t, repo.saved.ExpiresAt.Equal(expiresAt))
	require.Equal(t, ProxyFallbackModeProxy, repo.saved.FallbackMode)
	require.NotNil(t, repo.saved.BackupProxyID)
	require.Equal(t, int64(9), *repo.saved.BackupProxyID)
	require.Equal(t, 3, repo.saved.ExpiryWarnDays)
}
