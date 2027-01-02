/**
 * 审批与工单共用的优先级词表 —— 前端唯一事实源。
 *
 * 后端口径（唯一权威）：
 *   - `dto/ticket_dto.go`、`dto/service_dto.go` 的 `oneof=low medium high critical urgent`
 *   - `ent/schema/ticket.go` / `ent/schema/servicerequest.go` 的 priority 字段
 *   - `internal/services/approval_chain_evaluation.go::stepAppliesToContext`
 *     按不区分大小写比较，且以「白名单语义」判定条件层是否适用
 *
 * 此前前端散落三份互不一致的副本：
 *   - `types/approval-chain.ts` 的 `APPROVAL_CONDITION_PRIORITIES`：4 档（缺 urgent）
 *     → 管理员在审批链配置界面无法选择 urgent，条件层对 urgent 永不触发；
 *   - `types/service-catalog.ts` 的 priority 类型：4 档（缺 critical）
 *   - 各处内联字面量 `'low' | 'medium' | 'high' | 'urgent'`
 *
 * 统一到本文件后：词表变更只需改一处，所有消费点（审批链配置界面、
 * 服务请求优先级选择器、审批链编辑器）自动对齐后端。
 */

/** 后端 `oneof` 允许的全部优先级取值（升序展示，顺序即展示顺序）。 */
export const PRIORITY_VALUES = ['low', 'medium', 'high', 'critical', 'urgent'] as const;

export type Priority = (typeof PRIORITY_VALUES)[number];

/**
 * 优先级中文标签。
 *
 * `critical` 与 `urgent` 在业务上都是「高」，但语义不同：
 *   - critical：严重（严重故障、必须加急处理）—— 译「严重」；
 *   - urgent：紧急（需要立即响应）—— 译「紧急」。
 * 两者标签必须唯一且可区分，否则管理员无法判断该配哪个条件层。
 */
export const PRIORITY_LABELS: Record<Priority, string> = {
  low: '低',
  medium: '中',
  high: '高',
  critical: '严重',
  urgent: '紧急',
};

/** 判断是否为合法优先级取值（不区分大小写，与后端比较口径一致）。 */
export function isValidPriority(value: string): value is Priority {
  return (PRIORITY_VALUES as readonly string[]).some(v => v.toLowerCase() === value.trim().toLowerCase());
}

/** 取优先级中文标签；未知取值原样返回（不猜语义）。 */
export function priorityLabel(value?: string | null, fallback = '-'): string {
  if (!value) return fallback;
  const hit = PRIORITY_VALUES.find(v => v.toLowerCase() === value.trim().toLowerCase());
  return hit ? PRIORITY_LABELS[hit] : value;
}
