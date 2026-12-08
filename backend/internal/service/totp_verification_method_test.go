//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

// totpVMUserRepoStub 仅实现 TOTP 验证方式测试所需方法；未桩方法调用即 panic（嵌入 nil 接口）。
type totpVMUserRepoStub struct {
	UserRepository
	user          *User
	totpDisabled  bool
	disableCalled bool
}

func (s *totpVMUserRepoStub) GetByID(ctx context.Context, id int64) (*User, error) {
	if s.user == nil {
		return nil, errors.New("user not found")
	}
	return s.user, nil
}

func (s *totpVMUserRepoStub) DisableTotp(ctx context.Context, userID int64) error {
	s.disableCalled = true
	s.totpDisabled = true
	return nil
}

type totpVMSettingRepoStub struct {
	SettingRepository
	values map[string]string
}

func (s *totpVMSettingRepoStub) GetValue(ctx context.Context, key string) (string, error) {
	v, ok := s.values[key]
	if !ok {
		return "", errors.New("setting not found")
	}
	return v, nil
}

type totpVMCacheStub struct {
	TotpCache
	attempts    map[int64]int
	stepUpGrant map[string]time.Duration
	setGrantErr error
	hasGrantErr error
}

func (s *totpVMCacheStub) GetVerifyAttempts(_ context.Context, userID int64) (int, error) {
	return s.attempts[userID], nil
}

func (s *totpVMCacheStub) IncrementVerifyAttempts(_ context.Context, userID int64) (int, error) {
	if s.attempts == nil {
		s.attempts = map[int64]int{}
	}
	s.attempts[userID]++
	return s.attempts[userID], nil
}

func (s *totpVMCacheStub) ClearVerifyAttempts(_ context.Context, userID int64) error {
	delete(s.attempts, userID)
	return nil
}

func (s *totpVMCacheStub) SetStepUpGrant(_ context.Context, userID int64, sessionKey string, ttl time.Duration) error {
	if s.setGrantErr != nil {
		return s.setGrantErr
	}
	if s.stepUpGrant == nil {
		s.stepUpGrant = map[string]time.Duration{}
	}
	s.stepUpGrant[sessionKey] = ttl
	return nil
}

func (s *totpVMCacheStub) HasStepUpGrant(_ context.Context, userID int64, sessionKey string) (bool, error) {
	if s.hasGrantErr != nil {
		return false, s.hasGrantErr
	}
	_, ok := s.stepUpGrant[sessionKey]
	return ok, nil
}

type totpVMEncryptorStub struct{}

func (totpVMEncryptorStub) Encrypt(plaintext string) (string, error)  { return plaintext, nil }
func (totpVMEncryptorStub) Decrypt(ciphertext string) (string, error) { return ciphertext, nil }

func newTotpVMService(t *testing.T, user *User, emailVerifyEnabled bool) (*TotpService, *totpVMUserRepoStub) {
	t.Helper()
	userRepo := &totpVMUserRepoStub{user: user}
	values := map[string]string{}
	if emailVerifyEnabled {
		values[SettingKeyEmailVerifyEnabled] = "true"
	}
	settingSvc := NewSettingService(&totpVMSettingRepoStub{values: values}, nil)
	return NewTotpService(userRepo, nil, nil, settingSvc, nil, nil), userRepo
}

func TestGetVerificationMethodAdminAlwaysPassword(t *testing.T) {
	admin := &User{ID: 1, Email: "admin@example.com", Role: RoleAdmin}
	svc, _ := newTotpVMService(t, admin, true)

	method, err := svc.GetVerificationMethod(context.Background(), admin.ID)
	require.NoError(t, err)
	require.Equal(t, "password", method.Method)
}

func TestGetVerificationMethodRegularUserFollowsEmailVerifySetting(t *testing.T) {
	user := &User{ID: 2, Email: "user@example.com", Role: RoleUser}

	svcEmailOn, _ := newTotpVMService(t, user, true)
	method, err := svcEmailOn.GetVerificationMethod(context.Background(), user.ID)
	require.NoError(t, err)
	require.Equal(t, "email", method.Method)

	svcEmailOff, _ := newTotpVMService(t, user, false)
	method, err = svcEmailOff.GetVerificationMethod(context.Background(), user.ID)
	require.NoError(t, err)
	require.Equal(t, "password", method.Method)
}

func TestTotpDisableAdminUsesPasswordEvenWithEmailVerifyEnabled(t *testing.T) {
	admin := &User{ID: 1, Email: "admin@example.com", Role: RoleAdmin, TotpEnabled: true}
	require.NoError(t, admin.SetPassword("correct-password"))
	svc, userRepo := newTotpVMService(t, admin, true)

	// 缺密码 → 要求密码（而非邮箱验证码）。
	err := svc.Disable(context.Background(), admin.ID, "", "")
	require.ErrorIs(t, err, ErrPasswordRequired)

	// 密码错误 → 拒绝。
	err = svc.Disable(context.Background(), admin.ID, "", "wrong-password")
	require.ErrorIs(t, err, ErrPasswordIncorrect)

	// 密码正确 → 成功停用；全程不需要邮箱验证码（emailService 为 nil，走到邮箱分支会 panic）。
	err = svc.Disable(context.Background(), admin.ID, "", "correct-password")
	require.NoError(t, err)
	require.True(t, userRepo.disableCalled)
}

func TestTotpDisableRegularUserStillRequiresEmailCode(t *testing.T) {
	user := &User{ID: 2, Email: "user@example.com", Role: RoleUser, TotpEnabled: true}
	require.NoError(t, user.SetPassword("whatever"))
	svc, _ := newTotpVMService(t, user, true)

	err := svc.Disable(context.Background(), user.ID, "", "whatever")
	require.ErrorIs(t, err, ErrVerifyCodeRequired)
}

func TestVerifyStepUpGrantsSessionAndHasStepUpGrantReadsIt(t *testing.T) {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Sub2API", AccountName: "admin@example.com"})
	require.NoError(t, err)
	secret := key.Secret()
	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)

	admin := &User{
		ID:                  1,
		Email:               "admin@example.com",
		Role:                RoleAdmin,
		TotpEnabled:         true,
		TotpSecretEncrypted: &secret,
	}
	cache := &totpVMCacheStub{}
	svc := NewTotpService(&totpVMUserRepoStub{user: admin}, totpVMEncryptorStub{}, cache, nil, nil, nil)

	// Invalid code does not grant step-up.
	_, err = svc.VerifyStepUp(context.Background(), admin.ID, "sid-1", "000000")
	require.ErrorIs(t, err, ErrTotpInvalidCode)
	granted, err := svc.HasStepUpGrant(context.Background(), admin.ID, "sid-1")
	require.NoError(t, err)
	require.False(t, granted)

	// Valid code grants step-up for StepUpGrantTTL scoped to sid-1.
	ttl, err := svc.VerifyStepUp(context.Background(), admin.ID, "sid-1", code)
	require.NoError(t, err)
	require.Equal(t, StepUpGrantTTL, ttl)

	granted, err = svc.HasStepUpGrant(context.Background(), admin.ID, "sid-1")
	require.NoError(t, err)
	require.True(t, granted)

	grantedOther, err := svc.HasStepUpGrant(context.Background(), admin.ID, "sid-2")
	require.NoError(t, err)
	require.False(t, grantedOther)
}

func TestSettingServiceIsStepUpEnabledDefaultsFalse(t *testing.T) {
	repo := &totpVMSettingRepoStub{values: map[string]string{}}
	svc := NewSettingService(repo, nil)
	require.False(t, svc.IsStepUpEnabled(context.Background()))

	repo.values[SettingKeyStepUpEnabled] = "true"
	require.True(t, svc.IsStepUpEnabled(context.Background()))

	repo.values[SettingKeyStepUpEnabled] = "false"
	require.False(t, svc.IsStepUpEnabled(context.Background()))
}
