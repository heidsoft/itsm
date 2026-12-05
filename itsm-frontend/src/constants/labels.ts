/**
 * 跨域展示标签表（本地化后端英文枚举）。
 *
 * 词表来源：
 * - 事件来源：后端 dto.CreateIncidentRequest.Source 的 oneof（manual/monitoring/system/user/email）
 * - 关联对象状态：工单/事件/变更三域状态词表（snake_case 为主，历史 camelCase 兼容）
 */

export const INCIDENT_SOURCE_LABELS: Record<string, string> = {
  manual: '手动创建',
  monitoring: '监控告警',
  system: '系统',
  user: '用户报告',
  email: '邮件',
};

export const ASSOCIATED_STATUS_LABELS: Record<string, string> = {
  new: '新建',
  open: '打开',
  in_progress: '处理中',
  inProgress: '处理中',
  acknowledged: '已确认',
  assigned: '已分配',
  triaged: '已分类',
  escalated: '已升级',
  on_hold: '暂停',
  investigating: '调查中',
  pending: '待处理',
  pending_approval: '待审批',
  approved: '已批准',
  draft: '草稿',
  resolved: '已解决',
  closed: '已关闭',
  completed: '已完成',
  cancelled: '已取消',
  rejected: '已拒绝',
};
