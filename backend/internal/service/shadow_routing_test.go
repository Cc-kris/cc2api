package service

import (
	"testing"
	"time"
)

// TestSparkShadowAccountCreation 验证 Spark 影子账号的基本属性
func TestSparkShadowAccountCreation(t *testing.T) {
	// 母账号
	parent := &Account{
		ID:            100,
		Name:          "parent-openai",
		Platform:      PlatformOpenAI,
		Type:          AccountTypeOAuth,
		ParentAccountID: nil,
		QuotaDimension: QuotaDimensionGlobal,
	}

	if parent.IsShadow() {
		t.Fatal("parent account should not be a shadow")
	}
	if parent.IsCredentialShadow() {
		t.Fatal("parent account should not be a credential shadow")
	}

	// 影子账号
	parentID := int64(100)
	shadow := &Account{
		ID:            200,
		Name:          "shadow-spark",
		Platform:      PlatformOpenAI,
		Type:          AccountTypeOAuth,
		ParentAccountID: &parentID,
		QuotaDimension: QuotaDimensionSpark,
	}

	if !shadow.IsShadow() {
		t.Fatal("shadow account should be a shadow")
	}
	if !shadow.IsCredentialShadow() {
		t.Fatal("shadow account should be a credential shadow")
	}

	// 验证 quota_dimension 字段
	if parent.QuotaDimensionOrDefault() != QuotaDimensionGlobal {
		t.Fatal("parent quota dimension should be global")
	}
	if shadow.QuotaDimensionOrDefault() != QuotaDimensionSpark {
		t.Fatal("shadow quota dimension should be spark")
	}
}

// TestShadowAccountRateLimitIsolation 验证影子账号的限流追踪隔离
func TestShadowAccountRateLimitIsolation(t *testing.T) {
	parentID := int64(100)
	parent := &Account{
		ID:            100,
		ParentAccountID: nil,
		QuotaDimension: QuotaDimensionGlobal,
	}
	shadow := &Account{
		ID:            200,
		ParentAccountID: &parentID,
		QuotaDimension: QuotaDimensionSpark,
	}

	// 模拟母账号收到 429
	now := time.Now()
	parent.RateLimitResetAt = &now

	// 影子账号不应受影响
	if shadow.RateLimitResetAt != nil {
		t.Fatal("shadow account should not inherit parent's rate limit")
	}

	// 影子账号也收到 429
	shadowResetAt := now.Add(1 * time.Hour)
	shadow.RateLimitResetAt = &shadowResetAt

	// 两者的限流信息独立
	if parent.RateLimitResetAt.Equal(shadowResetAt) {
		t.Fatal("parent and shadow should have different rate limit times")
	}
}

// TestQuotaDimensionKey 验证配额维度键的生成
func TestQuotaDimensionKey(t *testing.T) {
	parent := &Account{
		ID: 100,
		QuotaDimension: QuotaDimensionGlobal,
	}
	key := QuotaDimensionKey(parent)
	if key != "account:100" {
		t.Fatalf("expected 'account:100', got '%s'", key)
	}

	parentID := int64(100)
	shadow := &Account{
		ID: 200,
		ParentAccountID: &parentID,
		QuotaDimension: QuotaDimensionSpark,
	}
	shadowKey := QuotaDimensionKey(shadow)
	expectedKey := "shadow:200:100"
	if shadowKey != expectedKey {
		t.Fatalf("expected '%s', got '%s'", expectedKey, shadowKey)
	}
}

// TestSelectAccountByShadowRoutingPolicy 验证影子路由策略
func TestSelectAccountByShadowRoutingPolicy(t *testing.T) {
	parentID := int64(100)
	shadow := &Account{
		ID: 200,
		ParentAccountID: &parentID,
		QuotaDimension: QuotaDimensionSpark,
	}

	// 影子账号应该直接返回（已验证的前提下）
	selected := SelectAccountByShadowRoutingPolicy(shadow)
	if selected.ID != 200 {
		t.Fatalf("expected shadow account 200, got %d", selected.ID)
	}

	parent := &Account{
		ID: 100,
		QuotaDimension: QuotaDimensionGlobal,
	}

	// 普通账号应该直接返回
	selected = SelectAccountByShadowRoutingPolicy(parent)
	if selected.ID != 100 {
		t.Fatalf("expected parent account 100, got %d", selected.ID)
	}

	// nil 应该安全返回 nil
	selected = SelectAccountByShadowRoutingPolicy(nil)
	if selected != nil {
		t.Fatal("nil input should return nil")
	}
}

// TestIsShadowRateLimitIsolated 验证影子账号限流隔离检查
func TestIsShadowRateLimitIsolated(t *testing.T) {
	parentID := int64(100)
	shadow := &Account{
		ID: 200,
		ParentAccountID: &parentID,
		QuotaDimension: QuotaDimensionSpark,
	}

	if !IsShadowRateLimitIsolated(shadow) {
		t.Fatal("shadow account should be rate limit isolated")
	}

	parent := &Account{
		ID: 100,
		QuotaDimension: QuotaDimensionGlobal,
	}

	if IsShadowRateLimitIsolated(parent) {
		t.Fatal("parent account should not be rate limit isolated")
	}

	if IsShadowRateLimitIsolated(nil) {
		t.Fatal("nil should not be rate limit isolated")
	}
}

// TestMapModelToShadowRateLimitDimension 验证模型映射
func TestMapModelToShadowRateLimitDimension(t *testing.T) {
	parentID := int64(100)
	shadow := &Account{
		ID: 200,
		ParentAccountID: &parentID,
		QuotaDimension: QuotaDimensionSpark,
	}

	model := "gpt-4"
	mappedModel := MapModelToShadowRateLimitDimension(shadow, model)
	if mappedModel != model {
		t.Fatalf("expected '%s', got '%s'", model, mappedModel)
	}

	parent := &Account{
		ID: 100,
		QuotaDimension: QuotaDimensionGlobal,
	}

	mappedModel = MapModelToShadowRateLimitDimension(parent, model)
	if mappedModel != model {
		t.Fatalf("expected '%s' for parent, got '%s'", model, mappedModel)
	}
}
