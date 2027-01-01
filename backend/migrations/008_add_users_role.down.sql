-- 回滚授权角色列
--
-- PostgreSQL 会随列一并删掉它身上的 CHECK 约束与部分索引，所以严格来说只需要
-- 最后那条 DROP COLUMN。这里逐项显式写出是为了让脚本能安全重跑：up 只执行到一半
-- 失败时（列已加、约束未加，或索引已建、列状态不明），down 仍能把库收回干净，
-- 不必先人工判断上一次跑到哪一步。顺序上先摘依赖 role 的索引，再摘约束。
DROP INDEX IF EXISTS idx_users_admin;

ALTER TABLE users
    DROP CONSTRAINT IF EXISTS users_role_check;

ALTER TABLE users
    DROP COLUMN IF EXISTS role;
