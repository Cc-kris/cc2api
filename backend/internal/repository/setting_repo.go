package repository

import (
	"context"
	"errors"
	"sort"
	"time"

	"entgo.io/ent/dialect"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/setting"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// SetContentModerationConfig holds live group rows until the setting is written.
// Deletion takes FOR UPDATE on the group before cleaning this setting, so both
// operations follow the same lock order: groups, then settings.
func (r *settingRepository) SetContentModerationConfig(ctx context.Context, value string, groupIDs []int64) error {
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, ent.ErrTxStarted) {
		return err
	}
	client := r.client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	if err := lockLiveGroups(ctx, client, groupIDs, client.Driver().Dialect()); err != nil {
		return err
	}
	now := time.Now()
	if err := client.Setting.Create().SetKey(service.SettingKeyContentModerationConfig).
		SetValue(value).SetUpdatedAt(now).OnConflictColumns(setting.FieldKey).
		UpdateNewValues().Exec(ctx); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

type settingRepository struct {
	client *ent.Client
}

func NewSettingRepository(client *ent.Client) service.SettingRepository {
	return &settingRepository{client: client}
}

func (r *settingRepository) Get(ctx context.Context, key string) (*service.Setting, error) {
	m, err := r.client.Setting.Query().Where(setting.KeyEQ(key)).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, service.ErrSettingNotFound
		}
		return nil, err
	}
	return &service.Setting{
		ID:        m.ID,
		Key:       m.Key,
		Value:     m.Value,
		UpdatedAt: m.UpdatedAt,
	}, nil
}

func (r *settingRepository) GetValue(ctx context.Context, key string) (string, error) {
	setting, err := r.Get(ctx, key)
	if err != nil {
		return "", err
	}
	return setting.Value, nil
}

func (r *settingRepository) Set(ctx context.Context, key, value string) error {
	now := time.Now()
	return r.client.Setting.
		Create().
		SetKey(key).
		SetValue(value).
		SetUpdatedAt(now).
		OnConflictColumns(setting.FieldKey).
		UpdateNewValues().
		Exec(ctx)
}

func (r *settingRepository) CompareAndSwapValue(ctx context.Context, key, oldValue, newValue string) (bool, error) {
	updated, err := r.client.Setting.Update().
		Where(setting.KeyEQ(key), setting.ValueEQ(oldValue)).
		SetValue(newValue).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	return updated == 1, err
}

func (r *settingRepository) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return map[string]string{}, nil
	}
	settings, err := r.client.Setting.Query().Where(setting.KeyIn(keys...)).All(ctx)
	if err != nil {
		return nil, err
	}

	result := make(map[string]string)
	for _, s := range settings {
		result[s.Key] = s.Value
	}
	return result, nil
}

func (r *settingRepository) SetMultiple(ctx context.Context, settings map[string]string) error {
	if len(settings) == 0 {
		return nil
	}

	now := time.Now()
	builders := make([]*ent.SettingCreate, 0, len(settings))
	for key, value := range settings {
		builders = append(builders, r.client.Setting.Create().SetKey(key).SetValue(value).SetUpdatedAt(now))
	}
	return r.client.Setting.
		CreateBulk(builders...).
		OnConflictColumns(setting.FieldKey).
		UpdateNewValues().
		Exec(ctx)
}

// RunSettingsUpdateTx runs a read-validate-write settings update atomically inside a
// database transaction. On PostgreSQL, it acquires a transaction-scoped advisory lock
// before reading keys so concurrent multi-instance updates serialize cleanly.
func (r *settingRepository) RunSettingsUpdateTx(
	ctx context.Context,
	lockKey string,
	keys []string,
	fn func(stored map[string]string) (map[string]string, error),
) error {
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, ent.ErrTxStarted) {
		return err
	}
	client := r.client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	if lockKey != "" && client.Driver().Dialect() == dialect.Postgres {
		if _, err := client.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
			return err
		}
	}
	stored := make(map[string]string, len(keys))
	if len(keys) > 0 {
		rows, err := client.Setting.Query().Where(setting.KeyIn(keys...)).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			stored[row.Key] = row.Value
		}
	}
	updates, err := fn(stored)
	if err != nil {
		return err
	}
	if len(updates) > 0 {
		sortedKeys := make([]string, 0, len(updates))
		for key := range updates {
			sortedKeys = append(sortedKeys, key)
		}
		sort.Strings(sortedKeys)

		now := time.Now()
		builders := make([]*ent.SettingCreate, 0, len(sortedKeys))
		for _, key := range sortedKeys {
			builders = append(builders, client.Setting.Create().SetKey(key).SetValue(updates[key]).SetUpdatedAt(now))
		}
		if err := client.Setting.
			CreateBulk(builders...).
			OnConflictColumns(setting.FieldKey).
			UpdateNewValues().
			Exec(ctx); err != nil {
			return err
		}
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}

func (r *settingRepository) GetAll(ctx context.Context) (map[string]string, error) {
	settings, err := r.client.Setting.Query().All(ctx)
	if err != nil {
		return nil, err
	}

	result := make(map[string]string)
	for _, s := range settings {
		result[s.Key] = s.Value
	}
	return result, nil
}

func (r *settingRepository) Delete(ctx context.Context, key string) error {
	_, err := r.client.Setting.Delete().Where(setting.KeyEQ(key)).Exec(ctx)
	return err
}
