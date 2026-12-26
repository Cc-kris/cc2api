package service

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type updateServiceTestCache struct{}

func (updateServiceTestCache) GetUpdateInfo(context.Context) (string, error) {
	return "", context.Canceled
}

func (updateServiceTestCache) SetUpdateInfo(context.Context, string, time.Duration) error {
	return nil
}

type updateServiceTestGitHubClient struct {
	repo               string
	latestRelease      *GitHubRelease
	recentRepo         string
	recentReleases     []*GitHubRelease
	recentErr          error
	downloadCalls      int
	fetchChecksumCalls int
}

func (c *updateServiceTestGitHubClient) FetchLatestRelease(_ context.Context, repo string) (*GitHubRelease, error) {
	c.repo = repo
	if c.latestRelease != nil {
		return c.latestRelease, nil
	}
	return &GitHubRelease{TagName: "v1.2.3", Name: "test release"}, nil
}

func (c *updateServiceTestGitHubClient) FetchRecentReleases(_ context.Context, repo string, _ int) ([]*GitHubRelease, error) {
	c.recentRepo = repo
	return c.recentReleases, c.recentErr
}

func (c *updateServiceTestGitHubClient) DownloadFile(context.Context, string, string, int64) error {
	c.downloadCalls++
	return nil
}

func (c *updateServiceTestGitHubClient) FetchChecksumFile(context.Context, string) ([]byte, error) {
	c.fetchChecksumCalls++
	return nil, nil
}

func TestUpdateServiceUsesProductionReleaseRepository(t *testing.T) {
	client := &updateServiceTestGitHubClient{}
	service := NewUpdateService(updateServiceTestCache{}, client, "1.0.0", "release")

	info, err := service.CheckUpdate(context.Background(), true)

	require.NoError(t, err)
	require.True(t, info.HasUpdate)
	require.Equal(t, "Cc-kris/cc2api", client.repo)
}

func newRollbackTestService(current string, releases []*GitHubRelease) (*UpdateService, *updateServiceTestGitHubClient) {
	client := &updateServiceTestGitHubClient{recentReleases: releases}
	return NewUpdateService(updateServiceTestCache{}, client, current, "release"), client
}

func TestUpdateServiceListRollbackVersionsFiltersAndCaps(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.3.29", PublishedAt: "2026-07-09T00:00:00Z"},                       // newer: excluded
		{TagName: "v0.3.28", PublishedAt: "2026-07-08T00:00:00Z"},                       // current: excluded
		{TagName: "v0.3.27-rc1", PublishedAt: "2026-07-07T12:00:00Z", Prerelease: true}, // prerelease: excluded
		{TagName: "v0.3.27", PublishedAt: "2026-07-07T00:00:00Z", HTMLURL: "https://github.com/Cc-kris/cc2api/releases/tag/v0.3.27"},
		{TagName: "v0.3.26", PublishedAt: "2026-07-06T00:00:00Z", Draft: true}, // draft: excluded
		{TagName: "v0.3.25", PublishedAt: "2026-07-05T00:00:00Z"},
		{TagName: "v0.3.25", PublishedAt: "2026-07-05T00:00:00Z"}, // duplicate: excluded
		{TagName: "v0.3.24", PublishedAt: "2026-07-04T00:00:00Z"},
		{TagName: "v0.3.23", PublishedAt: "2026-07-03T00:00:00Z"}, // beyond cap of 3: excluded
	}
	svc, client := newRollbackTestService("0.3.28", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Equal(t, "Cc-kris/cc2api", client.recentRepo)
	require.Len(t, versions, 3)
	require.Equal(t, "0.3.27", versions[0].Version)
	require.Equal(t, "0.3.25", versions[1].Version)
	require.Equal(t, "0.3.24", versions[2].Version)
}

func TestUpdateServiceListRollbackVersionsSortsUnorderedInput(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.3.25"},
		{TagName: "v0.3.27"},
		{TagName: "v0.3.26"},
	}
	svc, _ := newRollbackTestService("0.3.28", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, "0.3.27", versions[0].Version)
	require.Equal(t, "0.3.26", versions[1].Version)
	require.Equal(t, "0.3.25", versions[2].Version)
}

func TestUpdateServiceListRollbackVersionsEmptyWhenNoneOlder(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.3.28"},
		{TagName: "v0.3.29"},
	}
	svc, _ := newRollbackTestService("0.3.28", releases)

	versions, err := svc.ListRollbackVersions(context.Background())

	require.NoError(t, err)
	require.Empty(t, versions)
}

func TestUpdateServiceListRollbackVersionsPropagatesFetchError(t *testing.T) {
	svc := NewUpdateService(
		updateServiceTestCache{},
		&updateServiceTestGitHubClient{recentErr: errors.New("github unavailable")},
		"0.3.28",
		"release",
	)

	_, err := svc.ListRollbackVersions(context.Background())

	require.Error(t, err)
	require.Contains(t, err.Error(), "github unavailable")
}

func TestUpdateServiceRollbackToRejectsDisallowedTargets(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.3.29"},
		{TagName: "v0.3.28"},
		{TagName: "v0.3.27"},
		{TagName: "v0.3.26"},
		{TagName: "v0.3.25"},
		{TagName: "v0.3.24"},
		{TagName: "v0.3.23"},
	}
	svc, client := newRollbackTestService("0.3.28", releases)

	for _, target := range []string{
		"",        // empty
		"0.3.28",  // current version
		"v0.3.28", // current with v prefix
		"0.3.29",  // newer than current
		"0.3.24",  // older than the 3 most recent
		"v9.9.9",  // nonexistent
	} {
		err := svc.RollbackTo(context.Background(), target)
		require.ErrorIs(t, err, ErrRollbackVersionNotAllowed, "target %q should be rejected", target)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Zero(t, client.downloadCalls)
	}
}

func TestUpdateServiceRollbackToRejectsUntrustedDownloadURL(t *testing.T) {
	archiveName := fmt.Sprintf("sub2api_0.3.27_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	for _, tc := range []struct {
		name   string
		assets []GitHubAsset
	}{
		{
			name: "untrusted archive host",
			assets: []GitHubAsset{
				{Name: archiveName, BrowserDownloadURL: "https://evil.example.com/" + archiveName},
			},
		},
		{
			name: "http archive url",
			assets: []GitHubAsset{
				{Name: archiveName, BrowserDownloadURL: "http://github.com/Cc-kris/cc2api/releases/download/v0.3.27/" + archiveName},
			},
		},
		{
			name: "untrusted checksum host",
			assets: []GitHubAsset{
				{Name: archiveName, BrowserDownloadURL: "https://github.com/Cc-kris/cc2api/releases/download/v0.3.27/" + archiveName},
				{Name: "checksums.txt", BrowserDownloadURL: "https://evil.example.com/checksums.txt"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			releases := []*GitHubRelease{
				{TagName: "v0.3.27", Assets: tc.assets},
			}
			svc, client := newRollbackTestService("0.3.28", releases)

			err := svc.RollbackTo(context.Background(), "v0.3.27")
			require.Error(t, err)
			require.Equal(t, 400, infraerrors.Code(err))
			require.Equal(t, "INVALID_DOWNLOAD_URL", infraerrors.Reason(err))
			require.Zero(t, client.downloadCalls, "untrusted download URL must never trigger download")
		})
	}
}

func TestUpdateServiceRollbackToAcceptsVPrefix(t *testing.T) {
	releases := []*GitHubRelease{
		{TagName: "v0.3.28"},
		{TagName: "v0.3.27"},
	}
	svc, _ := newRollbackTestService("0.3.28", releases)

	err := svc.RollbackTo(context.Background(), "v0.3.27")

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRollbackVersionNotAllowed)
	require.Contains(t, err.Error(), "no compatible release found")
}

func TestUpdateServiceRejectsMissingChecksumsWithoutDownloading(t *testing.T) {
	archiveName := fmt.Sprintf("sub2api_0.3.27_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
	validArchiveAsset := GitHubAsset{
		Name:               archiveName,
		BrowserDownloadURL: "https://github.com/Cc-kris/cc2api/releases/download/v0.3.27/" + archiveName,
	}

	t.Run("RollbackTo rejects missing checksums.txt", func(t *testing.T) {
		releases := []*GitHubRelease{
			{TagName: "v0.3.27", Assets: []GitHubAsset{validArchiveAsset}},
		}
		svc, client := newRollbackTestService("0.3.28", releases)

		err := svc.RollbackTo(context.Background(), "v0.3.27")
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "CHECKSUMS_NOT_FOUND", infraerrors.Reason(err))
		require.Contains(t, err.Error(), "checksums.txt")
		require.Zero(t, client.downloadCalls, "missing checksums.txt must never trigger archive download")
		require.Zero(t, client.fetchChecksumCalls)
	})

	t.Run("PerformUpdate rejects missing checksums.txt", func(t *testing.T) {
		latestArchive := fmt.Sprintf("sub2api_0.3.29_%s_%s.tar.gz", runtime.GOOS, runtime.GOARCH)
		client := &updateServiceTestGitHubClient{
			latestRelease: &GitHubRelease{
				TagName: "v0.3.29",
				Assets: []GitHubAsset{
					{
						Name:               latestArchive,
						BrowserDownloadURL: "https://github.com/Cc-kris/cc2api/releases/download/v0.3.29/" + latestArchive,
					},
				},
			},
		}
		svc := NewUpdateService(updateServiceTestCache{}, client, "0.3.28", "release")

		err := svc.PerformUpdate(context.Background())
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "CHECKSUMS_NOT_FOUND", infraerrors.Reason(err))
		require.Contains(t, err.Error(), "checksums.txt")
		require.Zero(t, client.downloadCalls, "missing checksums.txt must never trigger archive download")
		require.Zero(t, client.fetchChecksumCalls)
	})
}
