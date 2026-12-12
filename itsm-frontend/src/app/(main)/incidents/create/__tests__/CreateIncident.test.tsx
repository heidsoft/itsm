import React from 'react';
import { fireEvent, render, screen, waitFor } from '@/lib/test-utils';
import { IncidentAPI } from '@/lib/api/incident-api';
import { UserApi } from '@/lib/api/user-api';
import CreateIncidentPage from '../page';

const mockPush = jest.fn();
jest.mock('next/navigation', () => ({ useRouter: () => ({ push: mockPush, back: jest.fn() }) }));
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ currentTenant: { id: 7 }, user: { id: 2 } }),
}));
jest.mock('@/lib/api/incident-api', () => ({ IncidentAPI: { createIncident: jest.fn() } }));
jest.mock('@/lib/api/cmdb-api', () => ({
  CMDBApi: { getCIs: jest.fn().mockResolvedValue({ items: [{ id: 12, name: 'VPN 网关' }] }) },
}));
jest.mock('@/lib/api/user-api', () => ({
  UserApi: { getUsers: jest.fn().mockResolvedValue({ items: [] }) },
}));

it('从配置项查询结果补充描述，提交可保存的影响信息', async () => {
  const { container } = render(<CreateIncidentPage />);
  expect(container.querySelector('input[type=file]')).toBeNull();
  fireEvent.change(screen.getByTestId('incident-title-input'), { target: { value: '网关中断' } });
  fireEvent.change(screen.getByTestId('incident-description-input'), {
    target: { value: '无法登录' },
  });
  fireEvent.change(screen.getByRole('combobox', { name: '查找配置项' }), {
    target: { value: 'VPN' },
  });
  fireEvent.click(await screen.findByText('VPN 网关', {}, { timeout: 2500 }));
  expect(screen.getByTestId('incident-description-input')).toHaveValue(
    '无法登录\n受影响配置项：VPN 网关'
  );
  fireEvent.click(screen.getByTestId('incident-submit-button'));
  await waitFor(() =>
    expect(IncidentAPI.createIncident).toHaveBeenCalledWith(
      expect.objectContaining({
        description: '无法登录\n受影响配置项：VPN 网关',
        impact: 'medium',
        urgency: 'medium',
      })
    )
  );
  expect(mockPush).toHaveBeenCalledWith('/incidents');
});

it('人员目录不可用时说明仍可提交，空白标题无法提交', async () => {
  jest.mocked(UserApi.getUsers).mockRejectedValueOnce(new Error('unavailable'));
  render(<CreateIncidentPage />);
  fireEvent.mouseDown(screen.getByRole('combobox', { name: '负责人' }));
  expect(await screen.findByText(/负责人列表加载失败/)).toBeInTheDocument();
  fireEvent.change(screen.getByTestId('incident-title-input'), { target: { value: '   ' } });
  fireEvent.click(screen.getByTestId('incident-submit-button'));
  expect(await screen.findByText('请输入事件标题')).toBeInTheDocument();
  expect(IncidentAPI.createIncident).not.toHaveBeenCalled();
});
