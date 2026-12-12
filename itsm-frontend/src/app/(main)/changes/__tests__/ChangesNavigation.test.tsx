jest.unmock('dayjs');
import React from 'react';
import { fireEvent, render, screen, waitFor } from '@/lib/test-utils';
import { ChangeApi } from '@/lib/api/change-api';
import ChangesPage from '../page';

const mockRouter = { push: jest.fn(), replace: jest.fn() };
jest.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
  useSearchParams: () => new URLSearchParams('search=vpn&risk=high&page=3'),
}));
jest.mock('@/lib/hooks/use-permissions', () => ({
  useOperationPermissions: () => ({ change: { canCreate: () => false } }),
}));
jest.mock('@/lib/api/change-api', () => ({
  ChangeApi: {
    getChanges: jest.fn().mockResolvedValue({ items: [], total: 0 }),
    getChangeStats: jest.fn().mockResolvedValue({ total: 0 }),
    getCalendar: jest.fn().mockResolvedValue({ items: [] }),
  },
}));

it('无匹配记录仍能切换日历，返回列表保留条件，查看全部回到首页', async () => {
  render(<ChangesPage />);
  await screen.findByText('没有符合当前条件的记录');
  fireEvent.click(screen.getByRole('tab', { name: /日历/ }));
  await waitFor(() => expect(ChangeApi.getCalendar).toHaveBeenCalled());
  expect(screen.queryByDisplayValue('vpn')).toBeNull();
  fireEvent.click(screen.getByRole('tab', { name: /列表/ }));
  expect(await screen.findByDisplayValue('vpn')).toBeInTheDocument();
  fireEvent.click(await screen.findByText('查看全部'));
  await waitFor(() => expect(ChangeApi.getChanges).toHaveBeenLastCalledWith(
    expect.objectContaining({ page: 1, search: '', riskLevel: undefined })
  ));
  expect(screen.queryByDisplayValue('vpn')).toBeNull();
  expect(screen.queryByText('清空条件')).toBeNull();
});
