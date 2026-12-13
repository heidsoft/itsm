-- 20261213_create_on_call_acknowledgements_down.sql
--
-- 回滚 20261213_create_on_call_acknowledgements.sql：删除回执表。
--
-- 这是破坏性回滚：表内数据（值班人的确认/拒绝责任凭证）会一并丢失。
-- 因此本文件只允许在"该能力尚未产生任何业务数据"时执行（例如首装演练后
-- 的环境重建）；一旦有真实派单回执，禁止回滚，应前滚修复或先导出数据。
--
-- 为防误用，本文件要求显式确认标记：执行前必须先在库中创建
-- on_call_ack_down_confirm 标记表并写入 confirm = 'DROP_ACKNOWLEDGEMENTS'。
-- 标记不存在或内容不符时直接 RAISE EXCEPTION 拒绝执行。

DO $$
BEGIN
    IF to_regclass('on_call_ack_down_confirm') IS NULL THEN
        RAISE EXCEPTION
            'refusing to drop on_call_acknowledgements: confirmation marker table on_call_ack_down_confirm does not exist';
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM on_call_ack_down_confirm WHERE confirm = 'DROP_ACKNOWLEDGEMENTS'
    ) THEN
        RAISE EXCEPTION
            'refusing to drop on_call_acknowledgements: confirmation row confirm = ''DROP_ACKNOWLEDGEMENTS'' not found';
    END IF;
END $$;

DROP TABLE IF EXISTS on_call_acknowledgements;
DROP TABLE IF EXISTS on_call_ack_down_confirm;
