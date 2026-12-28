/**
 * 工单详情页「接单 / 解决 / 关闭」由后端 state-v2 的 availableActions 驱动。
 *
 * P0b 回归锁：修复前详情页零引用 availableActions，动作按钮只按权限码收口，
 * 工单状态推进后流程实例仍悬挂；接口不可用时也不能凭权限码猜状态机。
 */
import React from 'react';
import { render, screen, waitFor, fireEvent } from '@testing-library/react';
import { App } from 'antd';
import { ApiRequestError } from '@/lib/api/http-client';
import TicketDetail from '../TicketDetail';

const mockSubmitApproval = jest.fn();
const mockUpdateStatus = jest.fn();
const mockGetTicket = jest.fn();
const mockTryGetWorkflowState = jest.fn();
const mockAcceptTicket = jest.fn();
const mockResolveTicketWorkflow = jest.fn();
const mockCloseTicketWorkflow = jest.fn();

jest.mock('next/navigation', () => ({
  useParams: () => ({ ticketId: '17' }),
  useRouter: () => ({ push: jest.fn(), replace: jest.fn(), back: jest.fn() }),
}));

jest.mock('next/link', () => {
  const Link = ({ children }: { children: React.ReactNode }) => <a>{children}</a>;
  return { __esModule: true, default: Link };
});

jest.mock('@/lib/api/ticket-api', () => ({
  TicketApi: {
    getTicket: (...args: unknown[]) => mockGetTicket(...args),
    getTicketSLA: jest.fn().mockResolvedValue(null),
    getTicketConfigurationItems: jest.fn().mockResolvedValue([]),
    getTicketHistory: jest.fn().mockResolvedValue([]),
    assignTicket: jest.fn().mockResolvedValue(undefined),
    ccTicket: jest.fn().mockResolvedValue(undefined),
    deleteTicket: jest.fn().mockResolvedValue(undefined),
    updateTicket: jest.fn().mockResolvedValue(undefined),
    updateTicketStatus: (...args: unknown[]) => mockUpdateStatus(...args),
    acceptTicket: (...args: unknown[]) => mockAcceptTicket(...args),
    resolveTicketWorkflow: (...args: unknown[]) => mockResolveTicketWorkflow(...args),
    closeTicketWorkflow: (...args: unknown[]) => mockCloseTicketWorkflow(...args),
  },
}));

jest.mock('@/lib/api/ticket-workflow-state-api', () => ({
  TicketWorkflowStateApi: {
    getStateV2: jest.fn().mockResolvedValue(null),
    tryGetStateV2: jest.fn().mockResolvedValue(null),
    tryGetWorkflowState: (...args: unknown[]) => mockTryGetWorkflowState(...args),
  },
}));

jest.mock('@/lib/api/ticket-approval-api', () => ({
  TicketApprovalApi: {
    submitApproval: (...args: unknown[]) => mockSubmitApproval(...args),
    getApprovalChain: jest.fn().mockResolvedValue([]),
    getApprovalRecords: jest.fn().mockResolvedValue({ items: [], total: 0 }),
    approve: jest.fn().mockResolvedValue(undefined),
    reject: jest.fn().mockResolvedValue(undefined),
  },
}));

jest.mock('@/lib/hooks/useUserListQuery', () => ({
  useUserListQuery: () => ({ isLoading: false, data: { items: [] } }),
}));

const session = { user: { id: 8, username: 'operator', name: '处理人', permissions: [] as string[] } };

jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => session,
}));

jest.mock('@/lib/hooks/useErrorHandler', () => ({
  useErrorHandler: () => ({ handleError: jest.fn() }),
}));

jest.mock('@/lib/i18n/useI18n', () => ({
  useI18n: () => ({ t: (key: string) => key, locale: 'zh-CN' }),
}));

jest.mock('@/components/common/SafeContent', () => ({
  SafeTextBlock: ({ text }: { text: string }) => <span>{text}</span>,
}));

jest.mock('@/components/business/AISuggestionPanel', () => ({
  AISuggestionPanel: () => null,
}));

jest.mock('@/components/business/WorkflowProgressCard', () => ({
  WorkflowProgressCard: () => null,
}));

jest.mock('@/components/business/detail-tabs', () => ({
  CommentPanel: () => null,
  AttachmentPanel: () => null,
  HistoryTimeline: () => null,
  ApprovalWorkflowPanel: () => null,
  RelationPanel: () => null,
  ticketCommentAdapter: {},
  ticketAttachmentAdapter: {},
  fetchAuditLogHistory: jest.fn().mockResolvedValue([]),
}));

jest.mock('@/components/ticket-relations/RelationPanel', () => ({
  RelationPanel: () => null,
}));

const ALL_PERMISSIONS = [
  'ticket:read', 'ticket:assign', 'ticket:update', 'ticket:resolve', 'ticket:close',
];

async function renderDetail(actions: string[], permissions = ALL_PERMISSIONS) {
  session.user.permissions = permissions;
  mockGetTicket.mockResolvedValue({
    id: 17,
    ticketNumber: 'TKT-202609-000017',
    title: '打印机无法联网',
    description: '报障',
    status: 'in_progress',
    priority: 'medium',
    type: 'incident',
    requesterId: 7,
    assigneeId: 8,
    tenantId: 1,
    version: 1,
    createdAt: '2026-09-11T22:50:50Z',
    updatedAt: '2026-09-11T22:50:50Z',
  });
  mockTryGetWorkflowState.mockResolvedValue({ ticketId: 17, availableActions: actions });
  mockAcceptTicket.mockResolvedValue({ message: 'ok' });
  mockResolveTicketWorkflow.mockResolvedValue({ message: 'ok' });
  mockCloseTicketWorkflow.mockResolvedValue({ message: 'ok' });
  const view = render(
    <App>
      <TicketDetail />
    </App>
  );
  await screen.findByText('TKT-202609-000017');
  await waitFor(() => expect(mockTryGetWorkflowState).toHaveBeenCalledWith(17));
  return view;
}

describe('TicketDetail 流程动作门控', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('只渲染后端 availableActions 与权限码同时命中的动作', async () => {
    await renderDetail(['resolve']);
    expect(screen.getByRole('button', { name: /解\s*决/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /接\s*单/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /关\s*闭/ })).toBeNull();
  });

  it('state-v2 不可用时按 fail-closed 隐藏流程动作，不按权限码猜状态机', async () => {
    mockGetTicket.mockResolvedValue({
      id: 17, ticketNumber: 'TKT-202609-000017', title: '打印机无法联网',
      description: '报障', status: 'in_progress', priority: 'medium', type: 'incident',
      requesterId: 7, assigneeId: 8, tenantId: 1, version: 1,
      createdAt: '2026-09-11T22:50:50Z', updatedAt: '2026-09-11T22:50:50Z',
    });
    session.user.permissions = ALL_PERMISSIONS;
    mockTryGetWorkflowState.mockResolvedValue(null);
    render(<App><TicketDetail /></App>);
    await screen.findByText('TKT-202609-000017');
    await waitFor(() => expect(mockTryGetWorkflowState).toHaveBeenCalledWith(17));
    expect(screen.queryByRole('button', { name: /接\s*单/ })).toBeNull();
    expect(screen.queryByRole('button', { name: /解\s*决/ })).toBeNull();
  });

  it('无 ticket:update/resolve 时不给出解决按钮（与后端 RequirePermission 对齐）', async () => {
    await renderDetail(['resolve'], ['ticket:read', 'ticket:assign']);
    expect(screen.queryByRole('button', { name: /解\s*决/ })).toBeNull();
  });

  it('只有编辑权限不能操作流程或审批', async () => {
    await renderDetail(['resolve', 'close', 'approve'], ['ticket:read', 'ticket:update']);
    expect(screen.queryByRole('button', { name: /解\s*决|关\s*闭/ })).toBeNull();
    expect(screen.queryByText('ticketDetail.approve')).toBeNull();
  });

  it('读取流转状态失败时可重试，恢复后才显示可执行动作', async () => {
    mockTryGetWorkflowState.mockResolvedValueOnce(null);
    await renderDetail(['accept']);
    fireEvent.click(await screen.findByText('ticketDetail.retryWorkflow'));
    expect(await screen.findByRole('button', { name: /接\s*单/ })).toBeVisible();
    expect(mockTryGetWorkflowState).toHaveBeenCalledTimes(2);
  });

  it('审批失败时保留审批意见，禁止回退到直接修改工单状态', async () => {
    mockTryGetWorkflowState.mockResolvedValueOnce({
      ticketId: 17, availableActions: ['approve', 'approve_reject'], canApprove: true, pendingApprovalId: 81,
    });
    mockSubmitApproval.mockRejectedValueOnce(new Error('审批已处理'));
    await renderDetail([], ['ticket:read', 'ticket:approve']);
    fireEvent.click(await screen.findByText('ticketDetail.approve'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(dialog.querySelector('textarea')!, { target: { value: '确认' } });
    fireEvent.click(screen.getByText('ticketDetail.confirmApprove'));
    await waitFor(() => expect(mockSubmitApproval).toHaveBeenCalledWith({
      ticketId: 17, approvalId: 81, action: 'approve', comment: '确认',
    }));
    expect(mockUpdateStatus).not.toHaveBeenCalled();
    expect(dialog).toBeInTheDocument();
    expect(dialog.querySelector('textarea')).toHaveValue('确认');
  });

  it('审批成功后重新读取待办，移除已完成的审批操作', async () => {
    mockTryGetWorkflowState.mockResolvedValueOnce({
      ticketId: 17, availableActions: ['approve'], canApprove: true, pendingApprovalId: 81,
    });
    mockSubmitApproval.mockResolvedValueOnce({ message: 'ok' });
    await renderDetail([], ['ticket:read', 'ticket:approve']);
    fireEvent.click(await screen.findByText('ticketDetail.approve'));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(dialog.querySelector('textarea')!, { target: { value: '确认' } });
    fireEvent.click(screen.getByText('ticketDetail.confirmApprove'));
    await waitFor(() => expect(mockTryGetWorkflowState).toHaveBeenCalledTimes(2));
    expect(mockSubmitApproval).toHaveBeenCalledTimes(1);
    expect(screen.queryByText('ticketDetail.approve')).toBeNull();
  });

  it('只读用户不能通过 Alt+E 打开编辑框', async () => {
    await renderDetail([], ['ticket:read']);
    fireEvent.keyDown(document.body, { altKey: true, key: 'e' });
    expect(screen.queryByText('ticketDetail.editTitle')).not.toBeInTheDocument();
  });

  it('切换到另一张工单时丢弃旧弹窗及草稿', async () => {
    const view = await renderDetail([]);
    fireEvent.keyDown(document.body, { altKey: true, key: 'e' });
    await screen.findByText('ticketDetail.editTitle');
    fireEvent.change(screen.getByDisplayValue('打印机无法联网'), { target: { value: '仅适用于旧工单' } });
    mockGetTicket.mockResolvedValueOnce({
      id: 18, ticketNumber: 'TKT-202609-000018', title: '新工单', status: 'new', priority: 'medium',
    });
    view.rerender(<App><TicketDetail id="18" /></App>);
    await screen.findByText('TKT-202609-000018');
    expect(screen.queryByText('ticketDetail.editTitle')).not.toBeInTheDocument();
    expect(screen.queryByDisplayValue('仅适用于旧工单')).toBeNull();
  });

  it.each(['Alt+R', '接单冲突'])('%s 后同步刷新详情与可用动作，不重复接单', async trigger => {
    await renderDetail(['accept']);
    mockTryGetWorkflowState.mockResolvedValueOnce({ ticketId: 17, availableActions: ['resolve'] });
    if (trigger === 'Alt+R') {
      fireEvent.keyDown(document.body, { altKey: true, key: 'r' });
    } else {
      mockAcceptTicket.mockRejectedValueOnce(new ApiRequestError('版本冲突', 200, 4090));
      fireEvent.click(screen.getByRole('button', { name: /接\s*单/ }));
    }
    await waitFor(() => expect(mockTryGetWorkflowState).toHaveBeenCalledTimes(2));
    expect(await screen.findByRole('button', { name: /解\s*决/ })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /接\s*单/ })).toBeNull();
    expect(mockGetTicket).toHaveBeenCalledTimes(2);
    expect(mockAcceptTicket).toHaveBeenCalledTimes(trigger === 'Alt+R' ? 0 : 1);
  });

  it('点接单调用 /tickets/workflow/accept 并重新拉取状态机', async () => {
    await renderDetail(['accept']);
    fireEvent.click(screen.getByRole('button', { name: /接\s*单/ }));
    await waitFor(() => expect(mockAcceptTicket).toHaveBeenCalledWith(17));
    await waitFor(() => expect(mockTryGetWorkflowState).toHaveBeenCalledTimes(2));
  });

  it('解决动作提交走 workflow 事务端点并带上解决方案', async () => {
    await renderDetail(['resolve']);
    fireEvent.click(screen.getByRole('button', { name: /解\s*决/ }));
    const dialog = await screen.findByRole('dialog');
    const textarea = dialog.querySelector('textarea');
    expect(textarea).not.toBeNull();
    fireEvent.change(textarea!, { target: { value: '更换网线后恢复' } });
    fireEvent.click(screen.getByRole('button', { name: /确\s*认/ }));
    await waitFor(() =>
      expect(mockResolveTicketWorkflow).toHaveBeenCalledWith(17, {
        resolution: '更换网线后恢复',
        workNotes: '更换网线后恢复',
      })
    );
  });
});

it('挂起时显示原因，刷新后按服务端动作恢复接单', async () => {
  mockTryGetWorkflowState.mockResolvedValueOnce({
    ticketId: 17,
    availableActions: [],
    bpmnProcessState: { bpmnStatus: 'suspended', suspendedReason: '等待维护窗口' },
  });
  await renderDetail(['accept']);
  expect(await screen.findByText(/等待维护窗口/)).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: /接\s*单/ })).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: '刷新流程状态' }));
  expect(await screen.findByRole('button', { name: /接\s*单/ })).toBeInTheDocument();
});
