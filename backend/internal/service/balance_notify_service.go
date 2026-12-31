package service

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

const (
	emailSendTimeout = 30 * time.Second

	// Threshold type values
	thresholdTypeFixed      = "fixed"
	thresholdTypePercentage = "percentage"

	// Quota dimension labels
	quotaDimDaily  = "daily"
	quotaDimWeekly = "weekly"
	quotaDimTotal  = "total"

	defaultSiteName = "Sub2API"
)

// quotaDimLabels maps dimension names to display labels.
var quotaDimLabels = map[string]string{
	quotaDimDaily:  "日限额 / Daily",
	quotaDimWeekly: "周限额 / Weekly",
	quotaDimTotal:  "总限额 / Total",
}

// AccountQuotaReader provides read access to account quota data.
type AccountQuotaReader interface {
	GetByID(ctx context.Context, id int64) (*Account, error)
}

// BalanceLowNotifyUser is a user eligible for global low balance notification.
type BalanceLowNotifyUser struct {
	ID       int64
	Email    string
	Username string
	Balance  float64
}

// BalanceLowNotifyRepository provides persistence for global low balance notification scans.
type BalanceLowNotifyRepository interface {
	ListUsersBelowBalanceThreshold(ctx context.Context, threshold float64, excludedUserIDs []int64) ([]BalanceLowNotifyUser, error)
	ResetUsersAtOrAboveBalanceThreshold(ctx context.Context, threshold float64, excludedUserIDs []int64) (int64, error)
	MarkBalanceLowNotified(ctx context.Context, userID int64) (bool, error)
}

// BalanceLowScanStats describes one global balance low scan result.
type BalanceLowScanStats struct {
	Recovered int64
	Matched   int
	Marked    int
	Sent      int
}

// BalanceNotifyService handles balance and quota threshold notifications.
type BalanceNotifyService struct {
	emailService             *EmailService
	settingRepo              SettingRepository
	accountRepo              AccountQuotaReader
	balanceLowUserRepo       BalanceLowNotifyRepository
	notificationEmailService *NotificationEmailService
	usageNotifications       *usageNotificationWorker
}

// NewBalanceNotifyService creates a new BalanceNotifyService.
func NewBalanceNotifyService(emailService *EmailService, settingRepo SettingRepository, accountRepo AccountQuotaReader, balanceLowUserRepo BalanceLowNotifyRepository) *BalanceNotifyService {
	return &BalanceNotifyService{
		emailService:       emailService,
		settingRepo:        settingRepo,
		accountRepo:        accountRepo,
		balanceLowUserRepo: balanceLowUserRepo,
		usageNotifications: newUsageNotificationWorker(),
	}
}

func (s *BalanceNotifyService) SetNotificationEmailService(notificationEmailService *NotificationEmailService) {
	s.notificationEmailService = notificationEmailService
}

// CheckBalanceAfterDeduction is kept for compatibility with older callers.
// Balance low notifications are now driven by the global scanner so user-level
// notification preferences and verified extra emails no longer control sending.
func (s *BalanceNotifyService) CheckBalanceAfterDeduction(ctx context.Context, user *User, oldBalance, cost float64) {
	_ = ctx
	_ = user
	_ = oldBalance
	_ = cost
}

// ScanBalanceLowUsers scans active users and sends one low-balance email per low-balance episode.
func (s *BalanceNotifyService) ScanBalanceLowUsers(ctx context.Context) (BalanceLowScanStats, error) {
	var stats BalanceLowScanStats
	if s == nil || s.balanceLowUserRepo == nil {
		return stats, nil
	}
	enabled, threshold, rechargeURL := s.getBalanceNotifyConfig(ctx)
	if !enabled || threshold <= 0 {
		return stats, nil
	}
	excludedUserIDs := s.getBalanceLowNotifyExcludedUserIDs(ctx)
	recovered, err := s.balanceLowUserRepo.ResetUsersAtOrAboveBalanceThreshold(ctx, threshold, excludedUserIDs)
	if err != nil {
		return stats, fmt.Errorf("reset balance low notification states: %w", err)
	}
	stats.Recovered = recovered

	users, err := s.balanceLowUserRepo.ListUsersBelowBalanceThreshold(ctx, threshold, excludedUserIDs)
	if err != nil {
		return stats, fmt.Errorf("list low balance users: %w", err)
	}
	stats.Matched = len(users)
	if len(users) == 0 {
		return stats, nil
	}
	siteName := s.getSiteName(ctx)
	for _, user := range users {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		marked, err := s.balanceLowUserRepo.MarkBalanceLowNotified(ctx, user.ID)
		if err != nil {
			slog.Error("mark balance low notified failed", "user_id", user.ID, "error", err)
			continue
		}
		if !marked {
			continue
		}
		stats.Marked++
		email := strings.TrimSpace(user.Email)
		if email == "" {
			continue
		}
		s.sendBalanceLowEmails(ctx, []string{email}, user.ID, user.Username, email, user.Balance, threshold, siteName, rechargeURL)
		stats.Sent++
	}
	return stats, nil
}

// quotaDim describes one quota dimension for notification checking.
type quotaDim struct {
	name          string
	enabled       bool
	threshold     float64
	thresholdType string // "fixed" (default) or "percentage"
	currentUsed   float64
	limit         float64
}

// resolvedThreshold converts the user-facing "remaining" threshold into a usage-based trigger point.
// The threshold represents how much quota REMAINS when the alert fires:
//   - Fixed ($): threshold=400, limit=1000 → fires when usage reaches 600 (remaining drops to 400)
//   - Percentage (%): threshold=30, limit=1000 → fires when usage reaches 700 (remaining drops to 30%)
func (d quotaDim) resolvedThreshold() float64 {
	if d.limit <= 0 {
		return 0
	}
	if d.thresholdType == thresholdTypePercentage {
		return d.limit * (1 - d.threshold/100)
	}
	return d.limit - d.threshold
}

// buildQuotaDims returns the three quota dimensions for notification checking.
func buildQuotaDims(account *Account) []quotaDim {
	return []quotaDim{
		{quotaDimDaily, account.GetQuotaNotifyDailyEnabled(), account.GetQuotaNotifyDailyThreshold(), account.GetQuotaNotifyDailyThresholdType(), account.GetQuotaDailyUsed(), account.GetQuotaDailyLimit()},
		{quotaDimWeekly, account.GetQuotaNotifyWeeklyEnabled(), account.GetQuotaNotifyWeeklyThreshold(), account.GetQuotaNotifyWeeklyThresholdType(), account.GetQuotaWeeklyUsed(), account.GetQuotaWeeklyLimit()},
		{quotaDimTotal, account.GetQuotaNotifyTotalEnabled(), account.GetQuotaNotifyTotalThreshold(), account.GetQuotaNotifyTotalThresholdType(), account.GetQuotaUsed(), account.GetQuotaLimit()},
	}
}

// buildQuotaDimsFromState builds quota dimensions using DB transaction state instead of account snapshot.
// Notification settings (enabled, threshold, thresholdType) come from the account; usage values from quotaState.
func buildQuotaDimsFromState(account *Account, state *AccountQuotaState) []quotaDim {
	return []quotaDim{
		{quotaDimDaily, account.GetQuotaNotifyDailyEnabled(), account.GetQuotaNotifyDailyThreshold(), account.GetQuotaNotifyDailyThresholdType(), state.DailyUsed, state.DailyLimit},
		{quotaDimWeekly, account.GetQuotaNotifyWeeklyEnabled(), account.GetQuotaNotifyWeeklyThreshold(), account.GetQuotaNotifyWeeklyThresholdType(), state.WeeklyUsed, state.WeeklyLimit},
		{quotaDimTotal, account.GetQuotaNotifyTotalEnabled(), account.GetQuotaNotifyTotalThreshold(), account.GetQuotaNotifyTotalThresholdType(), state.TotalUsed, state.TotalLimit},
	}
}

type accountQuotaNotifyIdentity struct {
	id             int64
	name, platform string
}

// accountQuotaNotifySnapshot is the async job's entire request-derived input.
// No Account, Extra, credentials, billing result or context crosses that boundary.
type accountQuotaNotifySnapshot struct {
	identity accountQuotaNotifyIdentity
	cost     float64
	dims     [3]quotaDim
	useFresh bool
}

func snapshotAccountQuotaNotify(account *Account, cost float64, state *AccountQuotaState) accountQuotaNotifySnapshot {
	snapshot := accountQuotaNotifySnapshot{
		identity: accountQuotaNotifyIdentity{account.ID, strings.Clone(account.Name), strings.Clone(account.Platform)},
		cost:     cost,
		useFresh: state == nil,
	}
	if state != nil {
		copy(snapshot.dims[:], buildQuotaDimsFromState(account, state))
	} else {
		copy(snapshot.dims[:], buildQuotaDims(account))
	}
	// Only the percentage sentinel affects threshold calculation and email text.
	// Use constants rather than retaining arbitrary strings from Extra.
	for i := range snapshot.dims {
		if snapshot.dims[i].thresholdType == thresholdTypePercentage {
			snapshot.dims[i].thresholdType = thresholdTypePercentage
		} else {
			snapshot.dims[i].thresholdType = thresholdTypeFixed
		}
	}
	return snapshot
}

type quotaAlertSender func(adminEmails []string, accountID int64, accountName, platform string, dim quotaDim, newUsed, effectiveThreshold float64, siteName string)

// CheckAccountQuotaAfterIncrement checks if any quota dimension crossed above its notify threshold.
// When quotaState is non-nil (from DB transaction RETURNING), it is used directly for threshold
// checking, avoiding a separate DB read. Otherwise it falls back to fetching fresh account data.
func (s *BalanceNotifyService) CheckAccountQuotaAfterIncrement(ctx context.Context, account *Account, cost float64, quotaState *AccountQuotaState) {
	if account == nil || cost <= 0 {
		return
	}
	s.checkAccountQuotaNotification(ctx, snapshotAccountQuotaNotify(account, cost, quotaState), s.quotaAlertSenderForContext(ctx))
}

func (s *BalanceNotifyService) checkAccountQuotaNotification(ctx context.Context, snapshot accountQuotaNotifySnapshot, send quotaAlertSender) {
	if s.emailService == nil || s.settingRepo == nil || snapshot.cost <= 0 || !s.isAccountQuotaNotifyEnabled(ctx) {
		return
	}
	adminEmails := s.getAccountQuotaNotifyEmails(ctx)
	if len(adminEmails) == 0 {
		return
	}

	siteName := s.getSiteName(ctx)
	if snapshot.useFresh && s.accountRepo != nil {
		fresh, err := s.accountRepo.GetByID(ctx, snapshot.identity.id)
		if err != nil {
			slog.Warn("failed to fetch fresh account for quota notify, using snapshot",
				"account_id", snapshot.identity.id, "error", err)
		} else {
			snapshot = snapshotAccountQuotaNotify(fresh, snapshot.cost, nil)
		}
	}
	checkQuotaDimCrossings(snapshot.identity, snapshot.dims[:], snapshot.cost, adminEmails, siteName, send)
}

// checkQuotaDimCrossings iterates pre-built quota dimensions and sends alerts for threshold crossings.
// Pre-increment value is reconstructed as currentUsed - cost to detect the crossing moment.
func checkQuotaDimCrossings(account accountQuotaNotifyIdentity, dims []quotaDim, cost float64, adminEmails []string, siteName string, send quotaAlertSender) {
	for _, dim := range dims {
		if !dim.enabled || dim.threshold <= 0 {
			continue
		}
		effectiveThreshold := dim.resolvedThreshold()
		if effectiveThreshold <= 0 {
			continue
		}
		newUsed := dim.currentUsed
		oldUsed := dim.currentUsed - cost
		if oldUsed < effectiveThreshold && newUsed >= effectiveThreshold {
			send(adminEmails, account.id, account.name, account.platform, dim, newUsed, effectiveThreshold, siteName)
		}
	}
}

// quotaAlertSenderForContext binds the notification task context and sends inline
// within the bounded worker without spawning unbounded goroutines.
func (s *BalanceNotifyService) quotaAlertSenderForContext(ctx context.Context) quotaAlertSender {
	return func(adminEmails []string, accountID int64, accountName, platform string, dim quotaDim, newUsed, _ float64, siteName string) {
		s.sendQuotaAlertEmails(ctx, adminEmails, accountID, accountName, platform, dim, newUsed, siteName)
	}
}

// getBalanceNotifyConfig reads global balance notification settings.
func (s *BalanceNotifyService) getBalanceNotifyConfig(ctx context.Context) (enabled bool, threshold float64, rechargeURL string) {
	keys := []string{SettingKeyBalanceLowNotifyEnabled, SettingKeyBalanceLowNotifyThreshold, SettingKeyBalanceLowNotifyRechargeURL}
	settings, err := s.settingRepo.GetMultiple(ctx, keys)
	if err != nil {
		return false, 0, ""
	}
	enabled = settings[SettingKeyBalanceLowNotifyEnabled] == "true"
	if v := settings[SettingKeyBalanceLowNotifyThreshold]; v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			threshold = f
		}
	}
	rechargeURL = settings[SettingKeyBalanceLowNotifyRechargeURL]
	return
}

func (s *BalanceNotifyService) getBalanceLowNotifyExcludedUserIDs(ctx context.Context) []int64 {
	if s == nil || s.settingRepo == nil {
		return nil
	}
	setting, err := s.settingRepo.Get(ctx, SettingKeyBalanceLowNotifyExcludedUserIDs)
	if err != nil {
		if err != ErrSettingNotFound {
			slog.Warn("[BalanceNotify] Failed to load balance low notify excluded users", "error", err)
		}
		return nil
	}
	if setting == nil {
		return nil
	}
	return ParseBalanceLowNotifyExcludedUserIDs(setting.Value)
}

// isAccountQuotaNotifyEnabled checks the global account quota notification toggle.
func (s *BalanceNotifyService) isAccountQuotaNotifyEnabled(ctx context.Context) bool {
	val, err := s.settingRepo.GetValue(ctx, SettingKeyAccountQuotaNotifyEnabled)
	if err != nil {
		return false
	}
	return val == "true"
}

// getAccountQuotaNotifyEmails reads admin notification emails from settings,
// filtering out disabled and unverified entries.
func (s *BalanceNotifyService) getAccountQuotaNotifyEmails(ctx context.Context) []string {
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyAccountQuotaNotifyEmails)
	if err != nil || strings.TrimSpace(raw) == "" || raw == "[]" {
		return nil
	}

	entries := ParseNotifyEmails(raw)
	if len(entries) == 0 {
		return nil
	}

	return filterVerifiedEmails(entries)
}

// getSiteName reads site name from settings with fallback.
func (s *BalanceNotifyService) getSiteName(ctx context.Context) string {
	name, err := s.settingRepo.GetValue(ctx, SettingKeySiteName)
	if err != nil || name == "" {
		return defaultSiteName
	}
	return name
}

// filterVerifiedEmails returns deduplicated, non-disabled, verified emails.
func filterVerifiedEmails(entries []NotifyEmailEntry) []string {
	var recipients []string
	seen := make(map[string]bool)
	for _, entry := range entries {
		if entry.Disabled || !entry.Verified {
			continue
		}
		email := strings.TrimSpace(entry.Email)
		if email == "" {
			continue
		}
		lower := strings.ToLower(email)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		recipients = append(recipients, email)
	}
	return recipients
}

// sendEmails sends an email to all recipients with shared timeout and error logging.
func (s *BalanceNotifyService) sendEmails(parent context.Context, recipients []string, subject, body string, logAttrs ...any) {
	if len(recipients) == 0 {
		slog.Warn("sendEmails: no recipients", "subject", subject)
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	for _, to := range recipients {
		if parent.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(parent, emailSendTimeout)
		if err := s.emailService.SendEmail(ctx, to, subject, body); err != nil {
			attrs := append([]any{"to", to, "error", err}, logAttrs...)
			slog.Error("failed to send notification", attrs...)
		} else {
			slog.Info("notification email sent successfully", "to", to, "subject", subject)
		}
		cancel()
	}
}

// sendBalanceLowEmails sends balance low notification to all recipients.
func (s *BalanceNotifyService) sendBalanceLowEmails(parent context.Context, recipients []string, userID int64, userName, userEmail string, balance, threshold float64, siteName, rechargeURL string) {
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return
	}
	displayName := userName
	if displayName == "" {
		displayName = userEmail
	}
	if s.notificationEmailService != nil {
		fallbackRecipients := make([]string, 0, len(recipients))
		for _, to := range recipients {
			if parent.Err() != nil {
				return
			}
			ctx, cancel := context.WithTimeout(parent, emailSendTimeout)
			err := s.notificationEmailService.Send(ctx, NotificationEmailSendInput{
				Event:          NotificationEmailEventBalanceLow,
				RecipientEmail: to,
				RecipientName:  displayName,
				UserID:         userID,
				SourceType:     "balance_low",
				SourceID:       firstNonEmpty(strconv.FormatInt(userID, 10), userEmail),
				ReminderKey:    time.Now().UTC().Format("2006-01-02"),
				Variables: map[string]string{
					"current_balance": fmt.Sprintf("%.2f", balance),
					"threshold":       fmt.Sprintf("%.2f", threshold),
					"recharge_url":    rechargeURL,
				},
			})
			cancel()
			if err != nil {
				if shouldFallbackNotificationEmail(err) {
					slog.Warn("template balance low notification failed; falling back to built-in body", "to", to, "err", err.Error())
					fallbackRecipients = append(fallbackRecipients, to)
				} else {
					slog.Warn("template balance low notification delivery failed; not sending fallback to avoid duplicates", "to", to, "err", err.Error())
				}
			}
		}
		if len(fallbackRecipients) == 0 {
			return
		}
		recipients = fallbackRecipients
	}
	subject := fmt.Sprintf("[%s] 余额不足提醒 / Balance Low Alert", sanitizeEmailHeader(siteName))
	body := s.buildBalanceLowEmailBody(html.EscapeString(displayName), balance, threshold, html.EscapeString(siteName), rechargeURL)
	s.sendEmails(parent, recipients, subject, body, "user_email", userEmail, "balance", balance)
}

// sendQuotaAlertEmails sends quota alert notification to admin emails.
func (s *BalanceNotifyService) sendQuotaAlertEmails(parent context.Context, adminEmails []string, accountID int64, accountName, platform string, dim quotaDim, used float64, siteName string) {
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return
	}
	dimLabel := quotaDimLabels[dim.name]
	if dimLabel == "" {
		dimLabel = dim.name
	}

	// Format the remaining-based threshold for display
	thresholdDisplay := fmt.Sprintf("$%.2f", dim.threshold)
	if dim.thresholdType == thresholdTypePercentage {
		thresholdDisplay = fmt.Sprintf("%.0f%%", dim.threshold)
	}
	remaining := dim.limit - used
	if remaining < 0 {
		remaining = 0
	}

	if s.notificationEmailService != nil {
		fallbackRecipients := make([]string, 0, len(adminEmails))
		for _, to := range adminEmails {
			if parent.Err() != nil {
				return
			}
			ctx, cancel := context.WithTimeout(parent, emailSendTimeout)
			err := s.notificationEmailService.Send(ctx, NotificationEmailSendInput{
				Event:          NotificationEmailEventAccountQuotaAlert,
				RecipientEmail: to,
				RecipientName:  emailRecipientName(to),
				SourceType:     "account_quota",
				SourceID:       fmt.Sprintf("%d-%s", accountID, dim.name),
				ReminderKey:    time.Now().UTC().Format("2006-01-02"),
				Variables: map[string]string{
					"account_id":      strconv.FormatInt(accountID, 10),
					"account_name":    accountName,
					"platform":        platform,
					"quota_dimension": dimLabel,
					"quota_used":      fmt.Sprintf("%.2f", used),
					"quota_limit":     fmt.Sprintf("%.2f", dim.limit),
					"quota_remaining": fmt.Sprintf("%.2f", remaining),
					"quota_threshold": thresholdDisplay,
				},
			})
			cancel()
			if err != nil {
				if shouldFallbackNotificationEmail(err) {
					slog.Warn("template account quota alert failed; falling back to built-in body", "to", to, "account_id", accountID, "dimension", dim.name, "err", err.Error())
					fallbackRecipients = append(fallbackRecipients, to)
				} else {
					slog.Warn("template account quota alert delivery failed; not sending fallback to avoid duplicates", "to", to, "account_id", accountID, "dimension", dim.name, "err", err.Error())
				}
			}
		}
		if len(fallbackRecipients) == 0 {
			return
		}
		adminEmails = fallbackRecipients
	}

	subject := fmt.Sprintf("[%s] 账号限额告警 / Account Quota Alert - %s", sanitizeEmailHeader(siteName), sanitizeEmailHeader(accountName))
	body := s.buildQuotaAlertEmailBody(accountID, html.EscapeString(accountName), html.EscapeString(platform), html.EscapeString(dimLabel), used, dim.limit, remaining, thresholdDisplay, html.EscapeString(siteName))
	s.sendEmails(parent, adminEmails, subject, body, "account", accountName, "dimension", dim.name)
}

// sanitizeEmailHeader removes CR/LF characters to prevent SMTP header injection.
func sanitizeEmailHeader(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// balanceLowEmailTemplate is the HTML template for balance low notifications.
// Format args: siteName, userName, userName, balance, threshold, threshold.
// The recharge button is appended dynamically when rechargeURL is set.
const balanceLowEmailTemplate = `<!DOCTYPE html>
<html>
<head>
    <meta charset="UTF-8">
    <style>
        body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background-color: #f5f5f5; margin: 0; padding: 20px; }
        .container { max-width: 600px; margin: 0 auto; background-color: #fff; border-radius: 8px; overflow: hidden; box-shadow: 0 2px 8px rgba(0,0,0,0.1); }
        .header { background: linear-gradient(135deg, #f59e0b 0%%, #d97706 100%%); color: white; padding: 30px; text-align: center; }
        .header h1 { margin: 0; font-size: 24px; }
        .content { padding: 40px 30px; text-align: center; }
        .balance { font-size: 36px; font-weight: bold; color: #dc2626; margin: 20px 0; }
        .info { color: #666; font-size: 14px; line-height: 1.6; margin-top: 20px; }
        .recharge-btn { display: inline-block; margin-top: 24px; padding: 12px 32px; background: linear-gradient(135deg, #f59e0b 0%%, #d97706 100%%); color: #fff; text-decoration: none; border-radius: 6px; font-size: 16px; font-weight: bold; }
        .footer { background-color: #f8f9fa; padding: 20px; text-align: center; color: #999; font-size: 12px; }
    </style>
</head>
<body>
    <div class="container">
        <div class="header"><h1>%s</h1></div>
        <div class="content">
            <p style="font-size: 18px; color: #333;">%s，您的余额不足</p>
            <p style="color: #666;">Dear %s, your balance is running low</p>
            <div class="balance">$%.2f</div>
            <div class="info">
                <p>您的账户余额已低于提醒阈值 <strong>$%.2f</strong>。</p>
                <p>Your account balance has fallen below the alert threshold of <strong>$%.2f</strong>.</p>
                <p>请及时充值以免服务中断。</p>
                <p>Please top up to avoid service interruption.</p>
            </div>
            %s
        </div>
        <div class="footer"><p>此邮件由系统自动发送，请勿回复。</p></div>
    </div>
</body>
</html>`

// quotaAlertEmailTemplate is the HTML template for account quota alert notifications.
// Format args: siteName, accountID, accountName, platform, dimLabel, used, limitStr, remaining, thresholdDisplay.
const quotaAlertEmailTemplate = `<!DOCTYPE html>
<html>
<head>
    <meta charset="UTF-8">
    <style>
        body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background-color: #f5f5f5; margin: 0; padding: 20px; }
        .container { max-width: 600px; margin: 0 auto; background-color: #fff; border-radius: 8px; overflow: hidden; box-shadow: 0 2px 8px rgba(0,0,0,0.1); }
        .header { background: linear-gradient(135deg, #ef4444 0%%, #dc2626 100%%); color: white; padding: 30px; text-align: center; }
        .header h1 { margin: 0; font-size: 24px; }
        .content { padding: 40px 30px; }
        .metric { display: flex; justify-content: space-between; padding: 12px 0; border-bottom: 1px solid #eee; }
        .metric-label { color: #666; }
        .metric-value { font-weight: bold; color: #333; }
        .info { color: #666; font-size: 14px; line-height: 1.6; margin-top: 20px; text-align: center; }
        .footer { background-color: #f8f9fa; padding: 20px; text-align: center; color: #999; font-size: 12px; }
    </style>
</head>
<body>
    <div class="container">
        <div class="header"><h1>%s</h1></div>
        <div class="content">
            <p style="font-size: 18px; color: #333; text-align: center;">账号限额告警 / Account Quota Alert</p>
            <div class="metric"><span class="metric-label">账号 ID / Account ID</span><span class="metric-value">#%d</span></div>
            <div class="metric"><span class="metric-label">账号 / Account</span><span class="metric-value">%s</span></div>
            <div class="metric"><span class="metric-label">平台 / Platform</span><span class="metric-value">%s</span></div>
            <div class="metric"><span class="metric-label">维度 / Dimension</span><span class="metric-value">%s</span></div>
            <div class="metric"><span class="metric-label">已使用 / Used</span><span class="metric-value">$%.2f</span></div>
            <div class="metric"><span class="metric-label">限额 / Limit</span><span class="metric-value">%s</span></div>
            <div class="metric"><span class="metric-label">剩余额度 / Remaining</span><span class="metric-value">$%.2f</span></div>
            <div class="metric"><span class="metric-label">提醒阈值 / Alert Threshold</span><span class="metric-value">%s</span></div>
            <div class="info">
                <p>账号剩余额度已低于提醒阈值，请及时关注。</p>
                <p>Account remaining quota has fallen below the alert threshold.</p>
            </div>
        </div>
        <div class="footer"><p>此邮件由系统自动发送，请勿回复。</p></div>
    </div>
</body>
</html>`

// buildBalanceLowEmailBody builds HTML email for balance low notification.
func (s *BalanceNotifyService) buildBalanceLowEmailBody(userName string, balance, threshold float64, siteName, rechargeURL string) string {
	rechargeBlock := ""
	if rechargeURL != "" {
		rechargeBlock = fmt.Sprintf(`<a href="%s" class="recharge-btn">立即充值 / Top Up Now</a>`, html.EscapeString(rechargeURL))
	}
	return fmt.Sprintf(balanceLowEmailTemplate, siteName, userName, userName, balance, threshold, threshold, rechargeBlock)
}

// buildQuotaAlertEmailBody builds HTML email for account quota alert.
func (s *BalanceNotifyService) buildQuotaAlertEmailBody(accountID int64, accountName, platform, dimLabel string, used, limit, remaining float64, thresholdDisplay, siteName string) string {
	limitStr := fmt.Sprintf("$%.2f", limit)
	if limit <= 0 {
		limitStr = "无限制 / Unlimited"
	}
	return fmt.Sprintf(quotaAlertEmailTemplate, siteName, accountID, accountName, platform, dimLabel, used, limitStr, remaining, thresholdDisplay)
}
