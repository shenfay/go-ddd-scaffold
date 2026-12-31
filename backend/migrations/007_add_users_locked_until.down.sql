-- 回滚账户锁定期限字段
DROP INDEX IF EXISTS idx_users_locked_until;

ALTER TABLE users
    DROP COLUMN IF EXISTS locked_until;

COMMENT ON COLUMN users.locked IS '账户是否被锁定';
