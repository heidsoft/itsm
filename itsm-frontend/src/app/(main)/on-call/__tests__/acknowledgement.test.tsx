import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { App } from 'antd';
import { emailIntakeService } from '@/lib/services/emailIntakeService';
import OnCallPage from '../page';

jest.mock('@/lib/services/emailIntakeService', () => ({
  emailIntakeService: {
    schedules: jest.fn(),
    shifts: jest.fn(),
    currentOnCall: jest.fn(),
    acknowledgements: jest.fn(),
    acknowledgeAcknowledgement: jest.fn(),
    declineAcknowledgement: jest.fn(),
    createSchedule: jest.fn(),
    createShift: jest.fn(),
    updateShift: jest.fn(),
    deleteShift: jest.fn(),
  },
}));

jest.mock('@/lib/api/group-api', () => ({
  GroupAPI: { getGroups: jest.fn().mockResolvedValue({ items: [] }) },
}));

jest.mock('@/lib/api/user-api', () => ({
  UserApi: { getUsers: jest.fn().mockResolvedValue({ items: [] }) },
}));

const mockedService = emailIntakeService as jest.Mocked<typeof emailIntakeService>;

function renderPage() {
  return render(
    <App>
      <OnCallPage />
    </App>
  );
}

const pendingAck = {
  id: 11,
  tenantId: 1,
  targetType: 'incident',
  targetId: 501,
  assigneeId: 7,
  status: 'pending' as const,
  version: 1,
  createdAt: '2026-12-13T00:00:00Z',
  updatedAt: '2026-12-13T00:00:00Z',
};

describe('值班确认回执（QA-0303）', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockedService.schedules.mockResolvedValue({ items: [] } as never);
    mockedService.shifts.mockResolvedValue({ items: [] } as never);
    mockedService.currentOnCall.mockResolvedValue(null as never);
    mockedService.acknowledgements.mockResolvedValue({ items: [pendingAck] } as never);
    mockedService.acknowledgeAcknowledgement.mockResolvedValue({
      ...pendingAck,
      status: 'acknowledged',
      version: 2,
    } as never);
    mockedService.declineAcknowledgement.mockResolvedValue({
      ...pendingAck,
      status: 'declined',
      version: 2,
    } as never);
  });

  it('渲染待确认回执并提供确认入口', async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByText('incident #501')).toBeInTheDocument();
    });
    expect(screen.getByText('待确认')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: '确认受理' })).toBeInTheDocument();
  });

  it('点击确认携带 expectedVersion 调用后端', async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByRole('button', { name: '确认受理' })).toBeInTheDocument();
    });

    await userEvent.click(screen.getByRole('button', { name: '确认受理' }));

    await waitFor(() => {
      expect(mockedService.acknowledgeAcknowledgement).toHaveBeenCalledWith(11, 1);
    });
  });

  it('拒绝必须填写原因——空原因被前端校验拦住，不发请求', async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /拒\s*绝/ })).toBeInTheDocument();
    });

    await userEvent.click(screen.getByRole('button', { name: /拒\s*绝/ }));
    await waitFor(() => {
      expect(screen.getByText('拒绝值班回执')).toBeInTheDocument();
    });

    // 不填原因直接点确定 → 前端校验失败，不得发出 decline 请求。
    const okButton = screen.getByRole('button', { name: 'OK' });
    await userEvent.click(okButton);
    await waitFor(() => {
      expect(screen.getAllByText('拒绝必须填写原因').length).toBeGreaterThan(0);
    });
    expect(mockedService.declineAcknowledgement).not.toHaveBeenCalled();
  }, 30000);

  it('填写原因后拒绝携带 expectedVersion 与 reason', async () => {
    renderPage();
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /拒\s*绝/ })).toBeInTheDocument();
    });

    await userEvent.click(screen.getByRole('button', { name: /拒\s*绝/ }));
    await waitFor(() => {
      expect(screen.getByText('拒绝值班回执')).toBeInTheDocument();
    });

    // 用 fireEvent.change 而非 userEvent.type：AntD TextArea 每次按键都会
    // 触发一次受控重渲染，逐字符输入会让这个用例耗时 >10s 并随机超时
    // （实测连跑三次有三次落在不同用例上失败）。本用例要验的是「携带
    // expectedVersion 与 reason 调用后端」，不需要逐字符输入的行为。
    fireEvent.change(
      screen.getByPlaceholderText('请说明拒绝原因（例如：不在值班时段 / 设备不可用）'),
      { target: { value: '设备正在检修' } }
    );
    await userEvent.click(screen.getByRole('button', { name: 'OK' }));

    await waitFor(() => {
      expect(mockedService.declineAcknowledgement).toHaveBeenCalledWith(11, 1, '设备正在检修');
    });
  }, 30000);

  it('回执加载失败必须显式报错，不得渲染成空列表假绿', async () => {
    mockedService.acknowledgements.mockRejectedValue(new Error('回执服务不可用'));
    renderPage();
    await waitFor(() => {
      expect(screen.getByText('值班确认回执加载失败')).toBeInTheDocument();
    });
    expect(screen.getByText('回执服务不可用')).toBeInTheDocument();
  });

  it('终态回执不再显示操作按钮', async () => {
    mockedService.acknowledgements.mockResolvedValue({
      items: [{ ...pendingAck, status: 'acknowledged' as const, version: 2 }],
    } as never);
    renderPage();
    await waitFor(() => {
      expect(screen.getByText('已确认')).toBeInTheDocument();
    });
    expect(screen.queryByRole('button', { name: '确认受理' })).not.toBeInTheDocument();
    expect(screen.getByText('已处理')).toBeInTheDocument();
  });
});
