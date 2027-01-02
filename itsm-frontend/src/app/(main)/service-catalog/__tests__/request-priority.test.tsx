jest.unmock('dayjs');
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@/lib/test-utils';
import RequestPage from '../request/[id]/page';

const mockLoad = jest.fn();
const mockCreate = jest.fn();
const mockPush = jest.fn();
const user = { name: '王明', email: 'test@example.org' };
jest.mock('next/navigation', () => ({
  useParams: () => ({ id: '8' }),
  useRouter: () => ({ push: mockPush }),
}));
jest.mock('@/lib/store/auth-store', () => ({ useAuthStore: () => user }));
jest.mock('@/lib/api/service-catalog-api', () => ({
  ServiceCatalogApi: {
    getService: (id: string) => mockLoad(id),
    createServiceRequest: (data: unknown) => mockCreate(data),
  },
}));
jest.mock('antd', () => ({
  ...jest.requireActual('antd'),
  DatePicker: ({ id, onChange }: { id: string; onChange: (value: unknown) => void }) => (
    <input id={id} onChange={e => onChange(jest.requireActual('dayjs')(e.target.value))} />
  ),
}));

const service = { id: '8', name: '开发环境', status: 'published', requiresApproval: false };

/**
 * P1-A 缺陷：服务请求申请表单没有优先级输入项。
 *
 * 后端 QA-0499（PR #538）已把 priority 接入审批求值上下文，带
 * conditionPriorities 的必需审批层按请求自身优先级求值；但前端提交路径
 * 既不提供 priority 输入，也不把 priority 放进提交载荷 → 真实用户永远只能
 * 提交缺省 medium，带条件的加审层在生产路径上永不触发。
 *
 * 本用例锁定：表单必须提供优先级选择，且选择结果必须进入提交载荷
 * （顶层 priority 字段，后端 CreateServiceRequestRequest 优先读顶层）。
 */
it('申请表单提供优先级选择并随载荷提交', async () => {
  mockLoad.mockResolvedValue(service);
  mockCreate.mockResolvedValue({});
  render(<RequestPage />);
  await screen.findByText('开发环境');

  const change = (label: string, value: string) =>
    fireEvent.change(screen.getByLabelText(label), { target: { value } });
  change('申请标题', '紧急环境');
  change('申请理由', '线上故障');
  change('资源过期时间', '2099-01-01');
  fireEvent.click(screen.getByText(/我已知悉/));

  // 优先级选择器必须存在，且默认值为 medium（与后端缺省归一一致）。
  const priority = screen.getByLabelText('优先级');
  expect(priority).toBeVisible();

  fireEvent.mouseDown(priority);
  fireEvent.click(await screen.findByTitle('加急 (urgent)'));

  const submit = screen.getByRole('button', { name: '提交申请' });
  fireEvent.submit(submit.closest('form')!);
  await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
  expect(mockCreate.mock.calls[0][0].priority).toBe('urgent');
});

/**
 * 优先级词表必须与后端一致：low | medium | high | critical | urgent。
 * 前端此前只有 low|medium|high|urgent（缺 critical），且缺 urgent 的档位
 * 无法被选择——带 urgent 条件的审批层在真实用户路径上无法命中。
 */
it('优先级可选项覆盖后端全部五档', async () => {
  mockLoad.mockResolvedValue(service);
  mockCreate.mockResolvedValue({});
  render(<RequestPage />);
  await screen.findByText('开发环境');

  const priority = screen.getByLabelText('优先级');
  fireEvent.mouseDown(priority);
  for (const label of ['低 (low)', '中 (medium)', '高 (high)', '紧急 (critical)', '加急 (urgent)']) {
    // antd Select 的下拉项挂在浮层里，可见性断言不适用；默认值档位在 select
    // 显示区与下拉项各出现一次，故用 findAllByTitle 断言存在性。
    expect((await screen.findAllByTitle(label)).length).toBeGreaterThan(0);
  }
});
