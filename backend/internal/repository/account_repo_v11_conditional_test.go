//go:build unit

package repository

import (
	"context"
	"testing"
	"time"
)

// TestAccountRepositoryImplementsV11ConditionalCooldownInterfaces verifies at
// compile time that *accountRepository exposes the exact optional conditional
// cooldown / temp-unschedulable signatures consumed by service probes.
func TestAccountRepositoryImplementsV11ConditionalCooldownInterfaces(t *testing.T) {
	var repo any = (*accountRepository)(nil)

	if _, ok := repo.(interface {
		SetModelRateLimitWithReason(ctx context.Context, id int64, scope string, resetAt time.Time, reason string) error
	}); !ok {
		t.Fatal("accountRepository must implement SetModelRateLimitWithReason")
	}

	if _, ok := repo.(interface {
		SetModelRateLimitIfManageable(ctx context.Context, id int64, scope string, resetAt time.Time, reason string, manageablePrefixes []string, now time.Time) (bool, error)
		ClearModelRateLimitIfMatches(ctx context.Context, id int64, scope string, expectedReason string, expectedResetAt time.Time, clearAt time.Time) (bool, error)
	}); !ok {
		t.Fatal("accountRepository must implement conditional model rate limit methods")
	}

	if _, ok := repo.(interface {
		ClearTempUnschedulableIfMatches(ctx context.Context, id int64, expectedReason string, expectedUntil time.Time) (bool, error)
	}); !ok {
		t.Fatal("accountRepository must implement ClearTempUnschedulableIfMatches")
	}

	if _, ok := repo.(interface {
		SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error
	}); !ok {
		t.Fatal("accountRepository must implement SetRateLimitedIfLater")
	}
}
