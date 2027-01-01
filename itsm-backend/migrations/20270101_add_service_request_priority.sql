-- 20270101_add_service_request_priority.sql
--
-- service_requests 补 priority 列：审批链求值上下文缺少可信优先级，导致带
-- ConditionPriorities 的必需审批层在服务请求上永远按「不匹配」被跳过
-- （等于绕过该层审批）。
--
-- 列语义：low | medium | high | critical | urgent，取值口径与工单一致
-- （handlers/ticket 的 ticketPriorityOrder、dto/ticket_dto.go 的 oneof 约束）。
-- 审批链步骤的条件白名单是跨聚合通用语义，服务请求与变更/工单必须共用同一套
-- 优先级取值，否则同一份审批链在不同聚合上命中结果不一致。
--
-- 取 NOT NULL + 默认值 'medium'：
--   - 与 ent schema 侧声明一致（Default("medium")），两侧不会漂移；
--   - 存量行回填为 medium，语义等价于「未指定优先级」，不产生 NULL/空串歧义；
--   - 非空约束保证读面拿到的永远是合法优先级，不给「空值=不匹配」留歧义。
--
-- 存量重复检测与修复方案：本列不参与任何唯一约束，不存在唯一性冲突面，
-- 无需去重迁移。存量非法值（理论上不存在：该列此前不存在）由
-- UPDATE ... WHERE priority NOT IN (...) 兜底收敛为 medium。
--
-- 执行顺序说明：bootstrap 先跑 ent 的 client.Schema.Create（它会按新 schema
-- 建好该列），再跑本文件；本文件只对「跳过 auto-migrate、只跑版本化迁移」的库生效。
-- 幂等：ADD COLUMN IF NOT EXISTS + 受约束的 UPDATE，可重复执行。

ALTER TABLE service_requests
    ADD COLUMN IF NOT EXISTS priority TEXT NOT NULL DEFAULT 'medium';

-- 兜底收敛：任何不在合法词表内的历史值一律归一到 medium，
-- 保证读面永远拿到合法优先级（写入侧另有校验，失败关闭）。
UPDATE service_requests
   SET priority = 'medium'
 WHERE priority IS NULL
    OR priority NOT IN ('low', 'medium', 'high', 'critical', 'urgent');

-- 支撑按优先级筛选/统计的读路径（与工单 priority 索引口径一致）。
CREATE INDEX IF NOT EXISTS idx_service_requests_tenant_priority
    ON service_requests (tenant_id, priority);
