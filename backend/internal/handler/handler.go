package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
)

// AdminHandlers contains all admin-related HTTP handlers
type AdminHandlers struct {
	Dashboard               *admin.DashboardHandler
	User                    *admin.UserHandler
	Group                   *admin.GroupHandler
	Account                 *admin.AccountHandler
	Announcement            *admin.AnnouncementHandler
	DataManagement          *admin.DataManagementHandler
	Backup                  *admin.BackupHandler
	OAuth                   *admin.OAuthHandler
	OpenAIOAuth             *admin.OpenAIOAuthHandler
	GeminiOAuth             *admin.GeminiOAuthHandler
	AntigravityOAuth        *admin.AntigravityOAuthHandler
	GrokOAuth               *admin.GrokOAuthHandler
	Proxy                   *admin.ProxyHandler
	Redeem                  *admin.RedeemHandler
	Promo                   *admin.PromoHandler
	Setting                 *admin.SettingHandler
	Ops                     *admin.OpsHandler
	System                  *admin.SystemHandler
	Subscription            *admin.SubscriptionHandler
	Usage                   *admin.UsageHandler
	Finance                 *admin.FinanceHandler
	UserAttribute           *admin.UserAttributeHandler
	ErrorPassthrough        *admin.ErrorPassthroughHandler
	TLSFingerprintProfile   *admin.TLSFingerprintProfileHandler
	APIKey                  *admin.AdminAPIKeyHandler
	ScheduledTest           *admin.ScheduledTestHandler
	Channel                 *admin.ChannelHandler
	ChannelMonitor          *admin.ChannelMonitorHandler
	ChannelMonitorTemplate  *admin.ChannelMonitorRequestTemplateHandler
	ContentModeration       *admin.ContentModerationHandler
	PromptAudit             *securityaudit.PromptAdminHandler
	Payment                 *admin.PaymentHandler
	Affiliate               *admin.AffiliateHandler
	Upstream                *admin.UpstreamHandler
	UpstreamWallet          *admin.UpstreamWalletHandler
	UpstreamFinanceProtocol *admin.UpstreamFinanceProtocolHandler
	AuditLog                *admin.AuditLogHandler
}

// Handlers contains all HTTP handlers
type Handlers struct {
	Auth             *AuthHandler
	Passkey          *PasskeyHandler
	User             *UserHandler
	MCPOAuth         *MCPOAuthHandler
	APIKey           *APIKeyHandler
	Usage            *UsageHandler
	Redeem           *RedeemHandler
	Subscription     *SubscriptionHandler
	Announcement     *AnnouncementHandler
	ChannelMonitor   *ChannelMonitorUserHandler
	Admin            *AdminHandlers
	Gateway          *GatewayHandler
	OpenAIGateway    *OpenAIGatewayHandler
	SeedaceVideo     *SeedaceVideoHandler
	UserVideo        *UserVideoGenerationHandler
	Setting          *SettingHandler
	Totp             *TotpHandler
	Payment          *PaymentHandler
	PaymentWebhook   *PaymentWebhookHandler
	AvailableChannel *AvailableChannelHandler
	AsyncImage       *AsyncImageHandler
	ModelSquare      *ModelSquareHandler
}

// BuildInfo contains build-time information
type BuildInfo struct {
	Version   string
	BuildType string // "source" for manual builds, "release" for CI builds
}
