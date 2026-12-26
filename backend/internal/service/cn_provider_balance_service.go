package service

import (
	"context"
	"errors"
	"net/http"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// CNProviderBalanceService exposes a balance-oriented view over the shared
// quota resolver. It keeps balance and usage derivation separate while using
// one cache, one negative-cache policy and one persistence contract.
type CNProviderBalanceService struct {
	quota *CNProviderQuotaService
}

func NewCNProviderBalanceService(quota *CNProviderQuotaService) *CNProviderBalanceService {
	return &CNProviderBalanceService{quota: quota}
}

type CNProviderBalanceEntry struct {
	Currency string  `json:"currency"`
	Balance  float64 `json:"balance"`
}

// Don't sum unlike currencies. The scheduler's existing cutoff is zero:
// any funded currency suffices unless the provider explicitly disables use.
func (s *CNProviderQuotaSnapshot) balanceLow() bool {
	if s.Available != nil && !*s.Available {
		return true
	}
	if len(s.Balances) == 0 {
		return s.Remaining != nil && *s.Remaining <= 0
	}
	for _, entry := range s.Balances {
		if entry.Balance > 0 {
			return false
		}
	}
	return true
}

func (s *CNProviderQuotaSnapshot) parseBalances(raw map[string]any) error {
	if available, ok := raw["is_available"].(bool); ok {
		s.Available = &available
	}
	if data, ok := raw["data"].(map[string]any); ok {
		if amount := numberPointer(data, "available_balance"); amount != nil {
			s.Remaining, s.Unit = amount, "CNY"
		}
	}
	entries, _ := raw["balance_infos"].([]any)
	for _, item := range entries {
		entry, _ := item.(map[string]any)
		amount := numberPointer(entry, "total_balance")
		if amount == nil {
			return errors.New("invalid currency balance")
		}
		currency, _ := entry["currency"].(string)
		s.Balances = append(s.Balances, CNProviderBalanceEntry{Currency: currency, Balance: *amount})
	}
	if len(s.Balances) > 0 {
		// The scalar is for display only, not the health decision.
		s.Remaining, s.Unit = &s.Balances[0].Balance, s.Balances[0].Currency
	}
	return nil
}

// QueryBalanceForAccount is the read-only PayG monitor path.
func (s *CNProviderBalanceService) QueryBalanceForAccount(ctx context.Context, account *Account) (*CNProviderQuotaSnapshot, error) {
	if account == nil || account.ID <= 0 || account.Type != AccountTypeAPIKey || account.GetAccountMode() != AccountModePayG ||
		!account.IsCNProvider() || monitorAccountQuotaCapability(account) != nil {
		return nil, ErrChannelMonitorAccountNotSupportable
	}
	if s == nil || s.quota == nil {
		return nil, errors.New("balance resolver unavailable")
	}
	snapshot, err := s.quota.monitorSnapshot(ctx, account)
	return snapshot, balanceProbeError(err)
}

func balanceProbeError(err error) error {
	if infraerrors.Reason(err) == cnQuotaURLRejected {
		return infraerrors.New(http.StatusForbidden, cnBalanceURLRejected, errCNProbeURLRejected.Error())
	}
	return err
}

func (s *CNProviderBalanceService) GetBalance(ctx context.Context, account *Account, force bool) (*float64, *CNProviderQuotaSnapshot, error) {
	if s == nil || s.quota == nil {
		return nil, nil, errors.New("balance resolver unavailable")
	}
	snapshot, err := s.quota.GetSnapshot(ctx, account, force)
	err = balanceProbeError(err)
	if snapshot == nil {
		return nil, nil, err
	}
	if snapshot.Remaining == nil {
		return nil, snapshot, err
	}
	value := *snapshot.Remaining
	return &value, snapshot, err
}
