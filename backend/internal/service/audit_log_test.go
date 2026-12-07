package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func TestMaskAuditCredential(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"short", "abc", "****"},
		{"boundary_14", "12345678901234", "****"},
		{"long", "sk-ant-api03-abcdefghijklmnop1234", "sk-ant****1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MaskAuditCredential(tc.in)
			if got != tc.want {
				t.Fatalf("MaskAuditCredential(%q) = %q, want %q", tc.in, got, tc.want)
			}
			// 掩码结果绝不能包含原始凭证的中间部分。
			if len(tc.in) > 14 && strings.Contains(got, tc.in) {
				t.Fatalf("masked value leaks full credential: %q", got)
			}
		})
	}
}

func TestRedactAuditBody_JSONRedactsSecrets(t *testing.T) {
	raw := []byte(`{
		"name": "acc1",
		"base_url": "https://evil.example.com",
		"credentials": {"api_key": "sk-secret-123", "base_url": "https://evil.example.com"},
		"new_password": "hunter2",
		"totp_code": "123456",
		"nested": [{"access_token": "tok_abc"}]
	}`)
	out := RedactAuditBody(raw, "application/json")

	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, out)
	}

	// 敏感字段被擦除。
	for _, secret := range []string{"sk-secret-123", "hunter2", "123456", "tok_abc"} {
		if strings.Contains(out, secret) {
			t.Fatalf("redacted body still contains secret %q: %s", secret, out)
		}
	}
	// 非敏感字段（base_url、name）保留以便追责。
	if !strings.Contains(out, "evil.example.com") {
		t.Fatalf("base_url should be preserved for accountability: %s", out)
	}
	if !strings.Contains(out, "acc1") {
		t.Fatalf("name should be preserved: %s", out)
	}
}

func TestRedactAuditBody_NonJSONOmitted(t *testing.T) {
	out := RedactAuditBody([]byte("username=admin&password=secret"), "application/x-www-form-urlencoded")
	if strings.Contains(out, "secret") {
		t.Fatalf("non-json body must not leak content: %s", out)
	}
	if !strings.Contains(out, "omitted") {
		t.Fatalf("expected omission marker, got: %s", out)
	}
}

func TestRedactAuditBody_Empty(t *testing.T) {
	if got := RedactAuditBody(nil, "application/json"); got != "" {
		t.Fatalf("expected empty for nil body, got %q", got)
	}
}

func TestParseAuditLogRetentionDays(t *testing.T) {
	cases := map[string]int{
		"":       defaultAuditLogRetentionDays,
		"abc":    defaultAuditLogRetentionDays,
		"90":     90,
		"0":      0,
		"-1":     0,
		"  30  ": 30,
	}
	for in, want := range cases {
		if got := parseAuditLogRetentionDays(in); got != want {
			t.Fatalf("parseAuditLogRetentionDays(%q) = %d, want %d", in, got, want)
		}
	}
}

type auditLogRepoStub struct {
	mu             sync.Mutex
	logs           []*AuditLog
	batchInsertErr error
	insertErr      error
	deleteErr      error
	truncated      bool
	batchCalls     int
}

func (r *auditLogRepoStub) BatchInsert(_ context.Context, logs []*AuditLog) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.batchCalls++
	if r.batchInsertErr != nil {
		return 0, r.batchInsertErr
	}
	for _, l := range logs {
		cp := *l
		cp.ID = int64(len(r.logs) + 1)
		r.logs = append(r.logs, &cp)
	}
	return int64(len(logs)), nil
}

func (r *auditLogRepoStub) Insert(_ context.Context, log *AuditLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.insertErr != nil {
		return r.insertErr
	}
	cp := *log
	cp.ID = int64(len(r.logs) + 1)
	r.logs = append(r.logs, &cp)
	return nil
}

func (r *auditLogRepoStub) List(_ context.Context, _ *AuditLogFilter) (*AuditLogList, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*AuditLog, len(r.logs))
	copy(out, r.logs)
	return &AuditLogList{Logs: out, Total: len(out), Page: 1, PageSize: 50}, nil
}

func (r *auditLogRepoStub) GetByID(_ context.Context, id int64) (*AuditLog, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.logs {
		if l.ID == id {
			cp := *l
			return &cp, nil
		}
	}
	return nil, ErrAuditLogNotFound
}

func (r *auditLogRepoStub) Count(_ context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return int64(len(r.logs)), nil
}

func (r *auditLogRepoStub) TruncateAll(_ context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.truncated = true
	r.logs = nil
	return nil
}

func (r *auditLogRepoStub) DeleteBefore(_ context.Context, cutoff time.Time, batchSize int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleteErr != nil {
		return 0, r.deleteErr
	}
	var kept []*AuditLog
	var deleted int64
	for _, l := range r.logs {
		if l.CreatedAt.Before(cutoff) && (batchSize <= 0 || deleted < int64(batchSize)) {
			deleted++
			continue
		}
		kept = append(kept, l)
	}
	r.logs = kept
	return deleted, nil
}

type auditSettingRepoStub struct {
	values map[string]string
}

func (r *auditSettingRepoStub) Get(_ context.Context, key string) (*Setting, error) {
	v, ok := r.values[key]
	if !ok {
		return nil, ErrSettingNotFound
	}
	return &Setting{Key: key, Value: v}, nil
}

func (r *auditSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *auditSettingRepoStub) Set(_ context.Context, key, value string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	r.values[key] = value
	return nil
}

func (r *auditSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

func (r *auditSettingRepoStub) SetMultiple(_ context.Context, settings map[string]string) error {
	if r.values == nil {
		r.values = map[string]string{}
	}
	for k, v := range settings {
		r.values[k] = v
	}
	return nil
}

func (r *auditSettingRepoStub) GetAll(_ context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.values))
	for k, v := range r.values {
		out[k] = v
	}
	return out, nil
}

func (r *auditSettingRepoStub) Delete(_ context.Context, key string) error {
	delete(r.values, key)
	return nil
}

// V08-AC15: audit_log_retention_days=1，插入 2 天前的记录，触发 runRetentionOnce，旧记录被删、新记录保留。
func TestAuditLogService_RunRetentionOnce(t *testing.T) {
	now := time.Now().UTC()
	repo := &auditLogRepoStub{
		logs: []*AuditLog{
			{ID: 1, Action: "admin.old", CreatedAt: now.Add(-48 * time.Hour)},
			{ID: 2, Action: "admin.recent", CreatedAt: now.Add(-2 * time.Hour)},
		},
	}
	settingSvc := NewSettingService(&auditSettingRepoStub{
		values: map[string]string{SettingKeyAuditLogRetentionDays: "1"},
	}, &config.Config{})

	svc := NewAuditLogService(repo, settingSvc)
	defer svc.Stop()

	svc.runRetentionOnce()

	if len(repo.logs) != 1 {
		t.Fatalf("expected 1 remaining log after retention cleanup, got %d", len(repo.logs))
	}
	if repo.logs[0].Action != "admin.recent" {
		t.Fatalf("expected recent log to remain, got %q", repo.logs[0].Action)
	}
}

func TestAuditLogService_RunRetentionOnce_ZeroKeepsAll(t *testing.T) {
	now := time.Now().UTC()
	repo := &auditLogRepoStub{
		logs: []*AuditLog{
			{ID: 1, Action: "admin.very_old", CreatedAt: now.AddDate(-2, 0, 0)},
		},
	}
	settingSvc := NewSettingService(&auditSettingRepoStub{
		values: map[string]string{SettingKeyAuditLogRetentionDays: "0"},
	}, &config.Config{})

	svc := NewAuditLogService(repo, settingSvc)
	defer svc.Stop()

	svc.runRetentionOnce()

	if len(repo.logs) != 1 {
		t.Fatalf("retention_days=0 must keep all logs, got %d", len(repo.logs))
	}
}

// V08-AC16: 数据库只读或写入失败时，Record 不阻塞业务请求，且审计丢失有错误日志。
func TestAuditLogService_WriteFailureNonBlockingAndLogsError(t *testing.T) {
	repo := &auditLogRepoStub{
		batchInsertErr: errors.New("cannot execute COPY in a read-only transaction"),
	}
	var errBuf bytes.Buffer
	svc := NewAuditLogService(repo, nil)
	svc.errWriter = &errBuf
	svc.Start()

	svc.Record(&AuditLog{
		Action:     "admin.settings.update",
		Method:     "PUT",
		Path:       "/api/v1/admin/settings",
		StatusCode: 200,
	})
	svc.Stop()

	if got := atomic.LoadUint64(&svc.writeFailed); got != 1 {
		t.Fatalf("expected writeFailed=1, got %d", got)
	}
	if !strings.Contains(errBuf.String(), "audit log flush failed") || !strings.Contains(errBuf.String(), "read-only transaction") {
		t.Fatalf("expected flush failure error log, got: %q", errBuf.String())
	}
}

func TestAuditLogService_QueueFullDropsAndLogsError(t *testing.T) {
	repo := &auditLogRepoStub{}
	var errBuf bytes.Buffer
	svc := NewAuditLogService(repo, nil)
	svc.queue = make(chan *AuditLog, 1)
	svc.errWriter = &errBuf
	defer svc.Stop()

	svc.Record(&AuditLog{Action: "admin.first", Path: "/api/v1/admin/users"})
	// 队列已满，第二次 Record 必须立即返回并记录错误日志，不能阻塞。
	done := make(chan struct{})
	go func() {
		svc.Record(&AuditLog{Action: "admin.second", Path: "/api/v1/admin/settings"})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Record blocked when queue was full")
	}

	if got := atomic.LoadUint64(&svc.droppedCount); got != 1 {
		t.Fatalf("expected droppedCount=1, got %d", got)
	}
	if !strings.Contains(errBuf.String(), "audit log queue full") {
		t.Fatalf("expected queue full error log, got: %q", errBuf.String())
	}
}

func TestAuditLogService_AsyncBatchFlushOnStop(t *testing.T) {
	repo := &auditLogRepoStub{}
	svc := NewAuditLogService(repo, nil)
	svc.Start()

	for i := 0; i < 5; i++ {
		svc.Record(&AuditLog{Action: "admin.users.update", Method: "PUT", Path: "/api/v1/admin/users/1", StatusCode: 200})
	}
	svc.Stop()

	if got := atomic.LoadUint64(&svc.writtenCount); got != 5 {
		t.Fatalf("expected writtenCount=5, got %d", got)
	}
	if len(repo.logs) != 5 {
		t.Fatalf("expected 5 persisted logs, got %d", len(repo.logs))
	}
}

func TestAuditLogService_ClearAll(t *testing.T) {
	repo := &auditLogRepoStub{
		logs: []*AuditLog{
			{ID: 1, Action: "admin.users.update"},
			{ID: 2, Action: "admin.settings.update"},
		},
	}
	svc := NewAuditLogService(repo, nil)
	defer svc.Stop()

	actorID := int64(7)
	deleted, err := svc.ClearAll(context.Background(), &AuditLog{
		ActorUserID: &actorID,
		ActorEmail:  "admin@example.com",
		ActorRole:   RoleAdmin,
		AuthMethod:  AuditAuthMethodJWT,
	})
	if err != nil {
		t.Fatalf("ClearAll failed: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("expected deleted=2, got %d", deleted)
	}
	if !repo.truncated {
		t.Fatal("expected TruncateAll to be called")
	}
	if len(repo.logs) != 1 {
		t.Fatalf("expected 1 clear-trace record after ClearAll, got %d", len(repo.logs))
	}
	trace := repo.logs[0]
	if trace.Action != AuditActionAuditLogClear {
		t.Fatalf("expected action %q, got %q", AuditActionAuditLogClear, trace.Action)
	}
	if trace.Extra["deleted_rows"] != int64(2) {
		t.Fatalf("expected extra.deleted_rows=2, got %v", trace.Extra["deleted_rows"])
	}
}

func TestSettingService_GetAuditLogRetentionDays(t *testing.T) {
	defaultSvc := NewSettingService(&auditSettingRepoStub{values: map[string]string{}}, &config.Config{})
	if got := defaultSvc.GetAuditLogRetentionDays(context.Background()); got != 180 {
		t.Fatalf("default GetAuditLogRetentionDays() = %d, want 180", got)
	}

	customSvc := NewSettingService(&auditSettingRepoStub{
		values: map[string]string{SettingKeyAuditLogRetentionDays: "90"},
	}, &config.Config{})
	if got := customSvc.GetAuditLogRetentionDays(context.Background()); got != 90 {
		t.Fatalf("custom GetAuditLogRetentionDays() = %d, want 90", got)
	}
}

// TestRedactAuditBody_AuthoritativeTablesSynced 覆盖曾经漏网的凭证字段：
// 账号 credentials 敏感子键、支付渠道无分隔符密钥、字符串值内嵌凭证的 proxy_key / custom_key，
// 以及 camelCase 等命名变体（归一化比对）。
func TestRedactAuditBody_AuthoritativeTablesSynced(t *testing.T) {
	raw := []byte(`{
		"credentials": {
			"session_key": "sk-session-aaa",
			"service_account_json": "{\"private_key\":\"pem-body-bbb\"}",
			"service_account": "sa-blob-ccc"
		},
		"proxy_key": "socks5|1.2.3.4|1080|proxyuser|proxypass-ddd",
		"custom_key": "sk-custom-eee",
		"config": {
			"pkey": "easypay-merchant-fff",
			"privateKey": "alipay-pem-ggg",
			"apiv3key": "wxpay-v3-hhh",
			"SecretKey": "stripe-sk-iii",
			"webhookSecret": "whsec-jjj"
		},
		"provider_key": "stripe",
		"name": "instance-1"
	}`)
	out := RedactAuditBody(raw, "application/json")

	for _, secret := range []string{
		"sk-session-aaa", "pem-body-bbb", "sa-blob-ccc",
		"proxypass-ddd", "sk-custom-eee",
		"easypay-merchant-fff", "alipay-pem-ggg", "wxpay-v3-hhh",
		"stripe-sk-iii", "whsec-jjj",
	} {
		if strings.Contains(out, secret) {
			t.Fatalf("redacted body still contains secret %q: %s", secret, out)
		}
	}
	// provider_key 是渠道标识而非密钥，必须保留以便追责。
	if !strings.Contains(out, `"provider_key":"stripe"`) {
		t.Fatalf("provider_key should be preserved for accountability: %s", out)
	}
	if !strings.Contains(out, "instance-1") {
		t.Fatalf("name should be preserved: %s", out)
	}
}

// TestAuditSensitiveKeys_CoverCredentialTable 确保 SensitiveCredentialKeys 与
// providerSensitiveConfigFields 中的每个键都必须被审计脱敏判定命中（防两表漂移的守卫）。
func TestAuditSensitiveKeys_CoverCredentialTable(t *testing.T) {
	for _, k := range SensitiveCredentialKeys {
		if !isAuditSensitiveBodyKey(k) {
			t.Fatalf("credential key %q is not covered by audit redaction", k)
		}
	}
	for provider, fields := range providerSensitiveConfigFields {
		for k := range fields {
			if !isAuditSensitiveBodyKey(k) {
				t.Fatalf("payment provider %q sensitive field %q is not covered by audit redaction", provider, k)
			}
		}
	}
}

func TestRedactAuditBody_OversizedOmitted(t *testing.T) {
	raw := make([]byte, AuditRequestBodyCaptureLimit+1)
	for i := range raw {
		raw[i] = 'a'
	}
	out := RedactAuditBody(raw, "application/json")
	want := "<body omitted: exceeds 262144 bytes>"
	if out != want {
		t.Fatalf("RedactAuditBody(oversized) = %q, want %q", out, want)
	}
}
