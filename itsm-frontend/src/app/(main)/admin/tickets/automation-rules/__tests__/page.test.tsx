import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { App } from 'antd';
import { ApiRequestError } from '@/lib/api/http-client';
import { TicketAutomationRuleApi } from '@/lib/api/ticket-automation-rule-api';
import AutomationRulesPage from '../page';

const mockHasPermission = jest.fn(() => true);
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: mockHasPermission }),
}));

jest.mock('@/lib/api/ticket-automation-rule-api', () => ({
  TicketAutomationRuleApi: {
    listRules: jest.fn(),
    createRule: jest.fn(),
    updateRule: jest.fn(),
    deleteRule: jest.fn(),
    testRule: jest.fn(),
  },
}));

const mockedApi = TicketAutomationRuleApi as jest.Mocked<typeof TicketAutomationRuleApi>;

describe('AdminAutomationRulesPage 加载失败语义', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockHasPermission.mockReturnValue(true);
  });

  // 403 曾被渲染成「暂无自动化规则，点击上方按钮创建」，把权限问题说成没有数据。
  it('无权限时说明权限不足，不渲染空状态', async () => {
    mockedApi.listRules.mockRejectedValue(new ApiRequestError('权限不足', 403, 2003));
    render(
      <App>
        <AutomationRulesPage />
      </App>,
    );

    expect(await screen.findByText('没有权限查看自动化规则')).toBeInTheDocument();
    expect(screen.getByText(/这里不是「系统里没有规则」/)).toBeInTheDocument();
    expect(screen.queryByText('暂无自动化规则，点击上方按钮创建')).not.toBeInTheDocument();
    expect(document.querySelector('.ant-table')).toBeNull();
  });

  it('只读空列表不显示创建入口或创建提示', async () => {
    mockHasPermission.mockReturnValue(false);
    mockedApi.listRules.mockResolvedValue({ items: [], total: 0 });
    render(<App><AutomationRulesPage /></App>);

    expect(await screen.findByText('暂无自动化规则')).toBeInTheDocument();
    expect(screen.queryByText('创建规则')).not.toBeInTheDocument();
  });

  it('保存现有规则时提交可执行的动作参数与数组条件，并防止连续提交', async () => {
    const rule = {
      id: 12, name: '分配高优先级工单', priority: 3, isActive: true,
      conditions: [{ field: 'priority', operator: 'in', value: ['high', 'urgent'] }],
      actions: [{ type: 'assign', user_id: 17 }],
      executionCount: 0, createdBy: 1, tenantId: 1, createdAt: '', updatedAt: '',
    };
    mockedApi.listRules.mockResolvedValue({ items: [rule], total: 1 });
    let finish!: (result: typeof rule) => void;
    mockedApi.updateRule.mockImplementation(() => new Promise(resolve => { finish = resolve; }));
    render(<App><AutomationRulesPage /></App>);

    await screen.findByText(rule.name);
    fireEvent.click(screen.getByRole('button', { name: '编辑' }));
    const dialog = await screen.findByRole('dialog');
    const save = within(dialog).getByRole('button', { name: /保\s*存/ });
    fireEvent.click(save);
    fireEvent.click(save);

    await waitFor(() => expect(mockedApi.updateRule).toHaveBeenCalledWith(12, expect.objectContaining({
      conditions: rule.conditions,
      actions: rule.actions,
    })));
    expect(mockedApi.updateRule).toHaveBeenCalledTimes(1);
    await act(async () => { finish(rule); });
    // 编辑弹窗含重 Form.List 条件/动作编辑器，jsdom 下实测约 11.5s，超过全局 10s testTimeout
  }, 30000);

  it('确实没有规则时才显示空状态', async () => {
    mockedApi.listRules.mockResolvedValue({ items: [], total: 0 });
    render(
      <App>
        <AutomationRulesPage />
      </App>,
    );

    expect(await screen.findByText('暂无自动化规则，点击上方按钮创建')).toBeInTheDocument();
    expect(screen.queryByText(/没有权限/)).not.toBeInTheDocument();
  });
});
