-- 回滚：把 token 两张表的时间列退回不带时区的 TIMESTAMP
--
-- 与迁移 010 的上半段对称：TIMESTAMPTZ -> TIMESTAMP 若直接强转，PostgreSQL 会按
-- 当前会话 TimeZone 渲染，回滚结果随环境而变。这里统一用 <col> AT TIME ZONE 'UTC'
-- 取 UTC 本地时间，与当初写入的裸时间戳保持一致。
--
-- 注意：一旦业务在 TIMESTAMPTZ 期间写入过非 UTC 的时刻，退回无时区列会丢失偏移信息，
-- 这是回滚本身固有的代价，需要时请在回滚前备份这两张表。
--
-- 可半途重放：逐列查真实类型，已是目标类型或表/列不存在则跳过。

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

            IF actual_type IS NULL THEN
                CONTINUE;
            END IF;

            IF actual_type <> 'timestamp without time zone' THEN
                EXECUTE format(
                    'ALTER TABLE %I ALTER COLUMN %I TYPE TIMESTAMP USING %I AT TIME ZONE %L',
                    tbl, col, col, 'UTC'
                );
            END IF;
        END LOOP;
    END LOOP;
END
$$;
