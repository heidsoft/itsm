import { translations } from '@/lib/i18n/translations';

// 2026-12-05 实测整改（I3）：问题详情「创建人ID/负责人ID」标签暴露实现细节
// （实际显示的是姓名）。标签不得再带 ID 后缀。
describe('问题详情字段标签', () => {
  it('创建人/负责人标签不含 ID 后缀', () => {
    const zh = (translations as Record<string, any>)['zh-CN']?.problem ?? {};
    expect(zh.reporterId).toBe('创建人');
    expect(zh.assigneeId).toBe('负责人');
  });
});
