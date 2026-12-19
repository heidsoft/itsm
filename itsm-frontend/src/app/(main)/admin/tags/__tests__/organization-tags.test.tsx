import { fireEvent, render, screen } from '@testing-library/react';
import { App } from 'antd';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import TagsPage from '../page';
import { CommonApi } from '@/lib/api/common-api';

jest.mock('@/lib/store/auth-store', () => ({ useAuthStore: () => ({ user: { id: 1, tenantId: 3 } }) }));
jest.mock('@/lib/hooks/use-permissions', () => ({ usePermissions: () => ({ hasPermission: (code: string) => code === 'ticket_tag:read' }) }));
jest.mock('@/lib/api/common-api', () => ({ CommonApi: { getTags: jest.fn() } }));
jest.mock('@/lib/services/ticket-tag-service', () => ({
  ticketTagService: { listTags: jest.fn().mockResolvedValue({ items: [], total: 0 }) },
}));
jest.mock('@/lib/i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }));
jest.mock('@/app/components/PageContainer', () => ({
  PageContainer: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

it('组织标签独立读取，可搜索编码，不提供工单标签写操作', async () => {
  (CommonApi.getTags as jest.Mock).mockResolvedValue([
    { id: 1, name: '运维中心', code: 'OPS' }, { id: 2, name: '培训中心', code: 'TRAIN' },
  ]);
  render(<QueryClientProvider client={new QueryClient()}><App><TagsPage /></App></QueryClientProvider>);
  fireEvent.click(screen.getByText('组织标签'));
  expect(await screen.findByText('培训中心')).toBeInTheDocument();
  fireEvent.change(screen.getByPlaceholderText('搜索名称、编码或描述'), { target: { value: 'ops' } });
  expect(screen.queryByText('培训中心')).toBeNull();
  expect(screen.getByText('运维中心')).toBeInTheDocument();
  expect(screen.queryByText('删除')).toBeNull();
});
