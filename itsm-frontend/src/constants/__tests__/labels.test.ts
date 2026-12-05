import { INCIDENT_SOURCE_LABELS, ASSOCIATED_STATUS_LABELS } from '@/constants/labels';

// 2026-12-05 实测整改（I6）：事件来源与关联对象状态此前直接渲染后端英文枚举
// （manual / in_progress）。标签表必须覆盖后端词表，缺项会退回英文原值。
describe('展示标签表覆盖后端词表', () => {
  it('事件来源覆盖 dto.CreateIncidentRequest.Source 的 oneof 全部取值', () => {
    for (const source of ['manual', 'monitoring', 'system', 'user', 'email']) {
      expect(INCIDENT_SOURCE_LABELS[source]).toBeTruthy();
    }
  });

  it('关联对象状态覆盖工单/事件/变更三域常见状态', () => {
    for (const status of [
      'new', 'open', 'in_progress', 'acknowledged', 'assigned', 'triaged',
      'escalated', 'on_hold', 'investigating', 'pending', 'pending_approval',
      'approved', 'draft', 'resolved', 'closed', 'completed', 'cancelled', 'rejected',
    ]) {
      expect(ASSOCIATED_STATUS_LABELS[status]).toBeTruthy();
    }
  });

  it('标签为中文（不得是后端英文枚举本身）', () => {
    expect(INCIDENT_SOURCE_LABELS.manual).not.toBe('manual');
    expect(ASSOCIATED_STATUS_LABELS.in_progress).not.toBe('in_progress');
  });
});
