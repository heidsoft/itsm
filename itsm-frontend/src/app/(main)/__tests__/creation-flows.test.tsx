jest.unmock('dayjs');
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@/lib/test-utils';
import { ChangeApi } from '@/lib/api/change-api';
import { ProblemApi } from '@/lib/api/problem-api';
import CreateProblem from '../problems/new/page';
import CreateChange from '../changes/new/page';
import EditChange from '../changes/[id]/edit/page';

const mockRouter = { push: jest.fn(), back: jest.fn() };
const mockParams = new URLSearchParams();
jest.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
  useSearchParams: () => mockParams,
  useParams: () => ({ id: '42' }),
}));
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ currentTenant: { id: 7 }, user: { id: 2 } }),
}));
jest.mock('@/lib/api/cmdb-api', () => ({
  CMDBApi: { getCIs: jest.fn().mockResolvedValue({ items: [{ id: 12, name: 'VPN 网关' }] }) },
}));
jest.mock('@/lib/api/problem-api', () => ({ ProblemApi: { createProblem: jest.fn() } }));
jest.mock('@/lib/api/change-api', () => ({
  ChangeApi: { createChange: jest.fn(), getChange: jest.fn(), updateChange: jest.fn() },
}));

it('允许先登记问题，根因和影响待调查', async () => {
  render(<CreateProblem />);
  fireEvent.change(screen.getByLabelText('问题标题'), { target: { value: '间歇性掉线' } });
  fireEvent.change(screen.getByLabelText('详细描述'), {
    target: { value: '本周办公区每天上午多次断网' },
  });
  fireEvent.click(screen.getByRole('button', { name: '创建问题' }));
  await waitFor(() =>
    expect(ProblemApi.createProblem).toHaveBeenCalledWith(
      expect.objectContaining({ title: '间歇性掉线' })
    )
  );
});

it('新建变更保存草稿，搜索配置项后只提交所选 ID', async () => {
  render(<CreateChange />);
  for (const field of ['title', 'description', 'justification', 'implementation', 'rollback']) {
    fireEvent.change(screen.getByTestId(`change-${field}-input`), {
      target: { value: '升级网关固件' },
    });
  }
  fireEvent.change(screen.getByRole('combobox', { name: '受影响的配置项' }), {
    target: { value: 'VPN' },
  });
  fireEvent.click(await screen.findByText(/VPN 网关/, {}, { timeout: 3000 }));
  fireEvent.click(screen.getByRole('button', { name: '保存变更草稿' }));
  await waitFor(() =>
    expect(ChangeApi.createChange).toHaveBeenCalledWith(
      expect.objectContaining({ affectedCis: ['12'] })
    )
  );
});

it('只读变更仍能查看原始内容，禁止保存', async () => {
  jest.mocked(ChangeApi.getChange).mockResolvedValueOnce({
    title: '更换网关',
    status: 'approved',
    affectedCis: ['12'],
  } as Awaited<ReturnType<typeof ChangeApi.getChange>>);
  render(<EditChange />);
  expect(await screen.findByDisplayValue('更换网关')).toBeDisabled();
  expect(screen.getByText('CI #12')).toBeInTheDocument();
  expect(ChangeApi.updateChange).not.toHaveBeenCalled();
});

it('待审批变更只提交可编辑字段，不覆盖审批依据', async () => {
  jest.mocked(ChangeApi.getChange).mockResolvedValueOnce({
    title: '待审批升级',
    description: '更新生产网关',
    status: 'pending',
    affectedCis: ['12'],
  } as Awaited<ReturnType<typeof ChangeApi.getChange>>);
  render(<EditChange />);
  const title = await screen.findByDisplayValue('待审批升级');
  expect(screen.getByRole('combobox', { name: '受影响的配置项' })).toBeDisabled();
  fireEvent.change(title, { target: { value: '网关升级' } });
  fireEvent.click(screen.getByRole('button', { name: /保存修改/ }));
  await waitFor(() =>
    expect(ChangeApi.updateChange).toHaveBeenCalledWith(42, {
      title: '网关升级',
      description: '更新生产网关',
    })
  );
});
