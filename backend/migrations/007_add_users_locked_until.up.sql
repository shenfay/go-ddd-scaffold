-- 为账户锁定增加自动解锁期限
--
-- locked 保留为「管理员强制锁定」开关，locked_until 承载「连续失败导致的临时锁定」，
-- 否则一次误操作会让账户永久不可用（拒绝服务风险）。
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS locked_until TIMESTAMP WITH TIME ZONE;

COMMENT ON COLUMN users.locked IS '账户是否被锁定（管理员强制锁定）';
COMMENT ON COLUMN users.locked_until IS '临时锁定到期时间，为空表示未处于自动锁定';

-- 解锁巡检按到期时间扫描
CREATE INDEX IF NOT EXISTS idx_users_locked_until ON users(locked_until) WHERE locked_until IS NOT NULL;
