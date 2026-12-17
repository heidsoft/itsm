import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen } from '@testing-library/react';
import ReconciliationPage from '../page';

const mockHasPermission = jest.fn();

jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ user: { id: 9, tenantId: 7 } }),
}));
jest.mock('next/navigation', () => ({ useRouter: () => ({ push: jest.fn() }) }));
jest.mock('@/components/cmdb/CISearchSelect', () => () => null);
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: mockHasPermission }),
}));
jest.mock('@/lib/hooks/useCMDB', () => ({
  useReconciliationQuery: () => ({
    data: {
      retirementReviews: [
        {
          ciId: 31,
          ciName: '支付主机',
          sourceName: '华东发现',
          resourceId: 'vm-1',
          region: 'cn-hangzhou',
          missingCount: 3,
          staleThreshold: 2,
          lastSeenAt: '2026-10-01T00:00:00Z',
        },
      ],
      unboundResources: [{ id: 1, resourceName: '支付数据库' }],
    },
    isPending: false,
    isError: false,
  }),
  useCloudServicesQuery: () => ({ isPending: false }),
}));

it.each([false, true])('shows binding and creation actions only with cmdb:write (%s)', canWrite => {
  mockHasPermission.mockImplementation(
    code => code === 'cmdb:read' || (code === 'cmdb:write' && canWrite)
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ReconciliationPage />
    </QueryClientProvider>
  );

  expect(screen.getByText('支付数据库')).toBeInTheDocument();
  expect(screen.getByText('支付主机 #31')).toBeInTheDocument();
  expect(screen.getByText('3 / 2 次')).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: '退役' })).not.toBeInTheDocument();
  for (const name of ['新建CI', '绑定已有']) {
    const action = screen.queryByRole('button', { name });
    if (canWrite) expect(action).toBeInTheDocument();
    else expect(action).not.toBeInTheDocument();
  }
});

it('hides all reconciliation data without read permission', () => {
  mockHasPermission.mockReturnValue(false);
  render(<ReconciliationPage />);
  expect(screen.getByText('没有查看云资源核对的权限')).toBeInTheDocument();
  expect(screen.queryByText('支付主机 #31')).not.toBeInTheDocument();
});
