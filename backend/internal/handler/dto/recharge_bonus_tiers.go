package dto

// RechargeBonusTier 充值优惠档位：余额充值支付金额 ≥ MinAmount 时，按 BonusPercent% 赠送或打折。
type RechargeBonusTier struct {
	MinAmount    float64 `json:"min_amount"`
	BonusPercent float64 `json:"bonus_percent"`
}
