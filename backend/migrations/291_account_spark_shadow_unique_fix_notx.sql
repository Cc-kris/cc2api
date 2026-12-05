-- 291_account_spark_shadow_unique_fix_notx.sql
-- 284 的 uq_accounts_spark_shadow_per_parent 把 deleted_at 放入唯一索引键，而谓词要求
-- deleted_at IS NULL；PostgreSQL 唯一索引默认把 NULL 视为互不相等，索引因此不阻止同一
-- parent 出现多条存活 spark shadow。这里按 (parent_account_id, quota_dimension) 重建。
-- 若目标库已存在重复的存活 shadow，本迁移会显式失败（V07 未上线，生产应无历史数据）。
DROP INDEX CONCURRENTLY IF EXISTS uq_accounts_spark_shadow_per_parent;
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_accounts_spark_shadow_per_parent
    ON accounts(parent_account_id, quota_dimension)
    WHERE parent_account_id IS NOT NULL AND quota_dimension='spark' AND deleted_at IS NULL;
