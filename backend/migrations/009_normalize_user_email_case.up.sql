-- 归一 users.email 的大小写（配合领域层 ValidateEmail 的整体小写规则）
--
-- 迁移前：只有域名部分被小写，本地部分保留原样，于是 New@x.com 与 new@x.com
-- 是两个能同时注册的账号。迁移后两者是同一个账号，因此存量行必须一起归一，
-- 否则刚建好的大写账号会突然登不进去。
--
-- 只归一"不会造成 unique 冲突"的行：同一小写写法已被其他行占用时跳过它，
-- 而不是强行更新——那会直接撞 users.email 的 UNIQUE 约束，让整个迁移失败。
-- 被跳过的行需要人工合并（先删冗余账号或改其邮箱，再重跑本迁移的上半段）。
UPDATE users
SET email = LOWER(email)
WHERE email <> LOWER(email)
  AND NOT EXISTS (
      SELECT 1 FROM users other
      WHERE other.id <> users.id
        AND LOWER(other.email) = LOWER(users.email)
  );

COMMENT ON COLUMN users.email IS '用户邮箱（登录凭据）；全小写归一，见迁移 009 与 ValidateEmail';
