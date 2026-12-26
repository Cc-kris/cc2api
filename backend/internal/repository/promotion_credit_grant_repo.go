package repository

import (
	"context"
	"fmt"
	"math"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

type promotionCreditGrantRepository struct {
	client *dbent.Client
}

// NewPromotionCreditGrantRepository creates a repository for granting and clawing
// back recharge promotion credits on user_promotion_credit_balances.
func NewPromotionCreditGrantRepository(client *dbent.Client) service.PromotionCreditGrantRepository {
	return &promotionCreditGrantRepository{client: client}
}

func (r *promotionCreditGrantRepository) GrantPromotionCredit(ctx context.Context, userID int64, amount float64) error {
	if r == nil || r.client == nil || userID <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return nil
	}
	delta := decimal.NewFromFloat(amount).Round(10)
	if !delta.IsPositive() {
		return nil
	}
	client := clientFromContext(ctx, r.client)
	if r.isPostgres(client) {
		_, err := client.ExecContext(ctx, `
INSERT INTO user_promotion_credit_balances(user_id, remaining_amount, updated_at)
VALUES($1, GREATEST($2::numeric, 0), NOW())
ON CONFLICT(user_id) DO UPDATE
SET remaining_amount = user_promotion_credit_balances.remaining_amount + EXCLUDED.remaining_amount,
    updated_at = NOW()`, userID, delta.String())
		if err != nil {
			return fmt.Errorf("grant promotion credit: %w", err)
		}
		return nil
	}
	_, err := client.ExecContext(ctx, `
INSERT INTO user_promotion_credit_balances(user_id, remaining_amount, updated_at)
VALUES(?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(user_id) DO UPDATE
SET remaining_amount = user_promotion_credit_balances.remaining_amount + excluded.remaining_amount,
    updated_at = CURRENT_TIMESTAMP`, userID, delta.InexactFloat64())
	if err != nil {
		return fmt.Errorf("grant promotion credit: %w", err)
	}
	return nil
}

func (r *promotionCreditGrantRepository) ClawbackPromotionCredit(ctx context.Context, userID int64, amount float64) (float64, error) {
	if r == nil || r.client == nil || userID <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) || amount <= 0 {
		return 0, nil
	}
	requested := decimal.NewFromFloat(amount).Round(10)
	if !requested.IsPositive() {
		return 0, nil
	}
	client := clientFromContext(ctx, r.client)
	if r.isPostgres(client) {
		rows, err := client.QueryContext(ctx, `
WITH locked AS (
    SELECT user_id, LEAST(remaining_amount, $2::numeric) AS deducted
    FROM user_promotion_credit_balances
    WHERE user_id = $1
    FOR UPDATE
)
UPDATE user_promotion_credit_balances b
SET remaining_amount = b.remaining_amount - locked.deducted,
    updated_at = NOW()
FROM locked
WHERE b.user_id = locked.user_id
  AND locked.deducted > 0
RETURNING locked.deducted::text`, userID, requested.String())
		if err != nil {
			return 0, fmt.Errorf("clawback promotion credit: %w", err)
		}
		defer func() { _ = rows.Close() }()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return 0, fmt.Errorf("clawback promotion credit: %w", err)
			}
			return 0, nil
		}
		var deductedText string
		if err := rows.Scan(&deductedText); err != nil {
			return 0, fmt.Errorf("scan promotion credit clawback: %w", err)
		}
		deducted, err := decimal.NewFromString(deductedText)
		if err != nil {
			return 0, fmt.Errorf("parse promotion credit clawback %q: %w", deductedText, err)
		}
		return deducted.Round(10).InexactFloat64(), nil
	}

	// Non-Postgres fallback (SQLite unit tests).
	rows, err := client.QueryContext(ctx, `
SELECT remaining_amount
FROM user_promotion_credit_balances
WHERE user_id = ?`, userID)
	if err != nil {
		return 0, fmt.Errorf("query promotion credit balance: %w", err)
	}
	var remaining float64
	hasRow := rows.Next()
	if hasRow {
		if scanErr := rows.Scan(&remaining); scanErr != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan promotion credit balance: %w", scanErr)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("query promotion credit balance: %w", err)
	}
	_ = rows.Close()
	if !hasRow || remaining <= 0 {
		return 0, nil
	}
	remDec := decimal.NewFromFloat(remaining).Round(10)
	deducted := requested
	if remDec.LessThan(deducted) {
		deducted = remDec
	}
	if !deducted.IsPositive() {
		return 0, nil
	}
	nextRemaining := remDec.Sub(deducted).Round(10)
	if nextRemaining.IsNegative() {
		nextRemaining = decimal.Zero
	}
	if _, err := client.ExecContext(ctx, `
UPDATE user_promotion_credit_balances
SET remaining_amount = ?,
    updated_at = CURRENT_TIMESTAMP
WHERE user_id = ?`, nextRemaining.InexactFloat64(), userID); err != nil {
		return 0, fmt.Errorf("clawback promotion credit: %w", err)
	}
	return deducted.Round(10).InexactFloat64(), nil
}

func (r *promotionCreditGrantRepository) isPostgres(client *dbent.Client) bool {
	return client != nil && client.Driver() != nil && client.Driver().Dialect() == dialect.Postgres
}
