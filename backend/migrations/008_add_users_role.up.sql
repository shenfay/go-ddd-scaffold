-- 为 users 表增加授权角色列（最小 RBAC）
--
-- 取值域由 CHECK 约束限定，而不是只靠应用层枚举：
-- 一旦脏数据（如历史导入写进 'ADMIN ' 带空格）落库，
-- RequireAdmin 的判定会静默失效，管理员反而拿不到权限，这类缺陷极难从接口现象倒推。
ALTER TABLE users
    ADD COLUMN IF NOT EXISTS role VARCHAR(20) NOT NULL DEFAULT 'user';

ALTER TABLE users
    DROP CONSTRAINT IF EXISTS users_role_check;

ALTER TABLE users
    ADD CONSTRAINT users_role_check CHECK (role IN ('user', 'admin'));

COMMENT ON COLUMN users.role IS '授权角色：user=仅自持资源，admin=可跨用户检索与执行角色变更';

-- 部分索引：role 只有两个取值且 admin 占比极低，全表 B-tree 索引既不被
-- "列出所有管理员" 命中（基数太低优化器会放弃），又白白拖慢每一次注册写入。
CREATE INDEX IF NOT EXISTS idx_users_admin ON users (role) WHERE role = 'admin';
