-- 对齐 token 两张表的时间列类型：TIMESTAMP -> TIMESTAMPTZ
--
-- 用途：消除 003/004 与全库时间口径的不一致。
-- users（001）、audit_logs（005）、activity_logs（006）、locked_until（007）
-- 都用 TIMESTAMP WITH TIME ZONE，唯独 email_verification_tokens 与
-- password_reset_tokens 的 expires_at / created_at 是不带时区的 TIMESTAMP。
--
-- 危害：无时区列写入时按会话 TimeZone 解释、读出时也不带偏移，
-- 而 Go 侧 time.Time 是带 UTC 的，于是令牌的过期比较会整体偏移数小时；
-- 应用与数据库时区不一致（或跨夏令时）时，表现为邮件验证链接「刚发出就失效」
-- 或「过期后仍可用」，这类缺陷从接口现象很难倒推到列类型。
--
-- 存量数据处理：历史值都是按 UTC 写入的裸时间戳，因此 USING <col> AT TIME ZONE 'UTC'
-- 是把它标注为「UTC 时刻」，而不是按服务器本地时区重新解释，转换前后指向同一瞬间。
--
-- 可半途重放：逐列查 information_schema 的真实类型，已是目标类型则跳过，
-- 表/列不存在（尚未执行 003/004）也跳过，整体可反复执行而不报错。

DO $$
DECLARE
    tbl         TEXT;
    col         TEXT;
    actual_type TEXT;
BEGIN
    FOREACH tbl IN ARRAY ARRAY['email_verification_tokens', 'password_reset_tokens']
    LOOP
        FOREACH col IN ARRAY ARRAY['expires_at', 'created_at']
        LOOP
            SELECT data_type INTO actual_type
            FROM information_schema.columns
            WHERE table_schema = current_schema()
              AND table_name = tbl
              AND column_name = col;

            -- 表或列尚未创建（迁移 003/004 未跑），交由各自的建表语句负责
            IF actual_type IS NULL THEN
                CONTINUE;
            END IF;

            IF actual_type <> 'timestamp with time zone' THEN
                EXECUTE format(
                    'ALTER TABLE %I ALTER COLUMN %I TYPE TIMESTAMPTZ USING %I AT TIME ZONE %L',
                    tbl, col, col, 'UTC'
                );
            END IF;
        END LOOP;
    END LOOP;
END
$$;
