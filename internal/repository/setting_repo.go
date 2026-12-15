package repository

import (
	"context"
	"errors"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/proxy"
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
	if err := lockLiveGroups(ctx, client, groupIDs); err != nil {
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

// ReplaceExistingAdminAPIKey 原子轮换仍存在的旧版管理员密钥。
// 受影响行数为零表示密钥已被删除或不存在，绝不能通过 upsert 重新创建。
func (r *settingRepository) ReplaceExistingAdminAPIKey(ctx context.Context, value string) (bool, error) {
	n, err := r.client.Setting.Update().
		Where(setting.KeyEQ(service.SettingKeyAdminAPIKey), setting.ValueNEQ("")).
		SetValue(value).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// CompareAndSetClaudeSupply never creates a record or overwrites a concurrent change.
func (r *settingRepository) CompareAndSetClaudeSupply(ctx context.Context, snapshot *service.Account, key, expected, next string) (bool, error) {
	return r.writeClaudeSupply(ctx, snapshot, key, &expected, next)
}

// CreateClaudeSupply checks the same account/proxy snapshot, but can only insert.
func (r *settingRepository) CreateClaudeSupply(ctx context.Context, snapshot *service.Account, key, next string) (bool, error) {
	return r.writeClaudeSupply(ctx, snapshot, key, nil, next)
}

func (r *settingRepository) writeClaudeSupply(ctx context.Context, snapshot *service.Account, key string, expected *string, next string) (bool, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	c := tx.Client()
	// Proxy updates and expiry sweeps acquire the proxy before its accounts.
	// Use the reviewed proxy ID first, then recheck the account under its lock.
	if snapshot.ProxyID != nil {
		if snapshot.Proxy == nil || snapshot.Proxy.ID != *snapshot.ProxyID {
			return false, nil
		}
		// Do not block the KEY SHARE lock taken by the account's foreign key
		// when a concurrent failover moves it back to this proxy.
		p, err := c.Proxy.Query().Where(proxy.IDEQ(*snapshot.ProxyID), proxy.DeletedAtIsNil()).ForUpdate(func(opts *entsql.LockOptions) {
			opts.Strength = entsql.LockNoKeyUpdate
		}).Only(ctx)
		if ent.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !p.UpdatedAt.Equal(snapshot.Proxy.UpdatedAt) {
			return false, nil
		}
	}
	row, err := c.Account.Query().Where(account.IDEQ(snapshot.ID), account.DeletedAtIsNil()).ForUpdate().Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !row.UpdatedAt.Equal(snapshot.UpdatedAt) || (row.ProxyID == nil) != (snapshot.ProxyID == nil) ||
		(row.ProxyID != nil && *row.ProxyID != *snapshot.ProxyID) {
		return false, nil
	}
	if expected == nil {
		err := c.Setting.Create().SetKey(key).SetValue(next).Exec(ctx)
		if ent.IsConstraintError(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return true, tx.Commit()
	}
	n, err := c.Setting.Update().Where(setting.KeyEQ(key), setting.ValueEQ(*expected)).
		SetValue(next).SetUpdatedAt(time.Now()).Save(ctx)
	if err != nil || n != 1 {
		return false, err
	}
	return true, tx.Commit()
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
