-- 用户平台额度白名单改由应用层的平台清单（internal/domain/platforms.go）统一校验。
-- admin 接口、repository 原生 SQL 写入前校验及 ent schema Validate 均使用
-- domain.IsQuotaPlatform；新增额度平台不再需要修改数据库 CHECK 约束。
--
-- 125 / 128 / 169 / 209 的 channel_monitors 与
-- channel_monitor_request_templates provider CHECK 表示渠道监控已实现的探测能力，
-- 不属于平台清单，全部保留不动。
--
-- DROP CONSTRAINT IF EXISTS 保证本迁移可重入。

ALTER TABLE user_platform_quotas
    DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check;
