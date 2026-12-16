import { App } from 'antd';
import { render, fireEvent, screen, waitFor } from '@testing-library/react';
import Page from '../relationships/page';
import { useCIsQuery } from '@/lib/hooks/useCMDB';

jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: () => false }),
}));
jest.mock('@/lib/cmdb/use-relationship-vocabulary', () => ({
  useOntologyRelationshipVocabulary: jest.fn(),
}));
jest.mock('@/lib/hooks/useCMDB', () => ({
  useCIsQuery: jest.fn(),
  useRelationshipTypesV2Query: () => ({ data: [] }),
  useCIRelationshipsListQuery: () => ({ data: { outgoingRelations: [], incomingRelations: [] } }),
  useTopologyGraphQuery: () => ({}),
  useAvailableCIsQuery: () => ({}),
  useCreateRelationshipMutation: () => ({}),
  useDeleteRelationshipMutation: () => ({}),
}));

it('在 100 条以外搜索根 CI，选中后再切换关系视图，读者不显示新增动作', async () => {
  jest.mocked(useCIsQuery).mockImplementation(
    query =>
      ({
        data: query?.search
          ? { items: [{ id: 101, name: '后端机器' }], total: 1 }
          : { items: [{ id: 1, name: '原机器' }], total: 101 },
        isPending: false,
      }) as never
  );
  render(
    <App>
      <Page />
    </App>
  );
  await screen.findByText('(原机器)');
  const search = screen.getByRole('combobox');
  fireEvent.mouseDown(search);
  fireEvent.change(search, { target: { value: '后端' } });
  await waitFor(() =>
    expect(useCIsQuery).toHaveBeenCalledWith(expect.objectContaining({ search: '后端' }))
  );
  expect(screen.getByText('(原机器)')).toBeInTheDocument();
  fireEvent.click(await screen.findByText('后端机器 (#101)'));
  expect(await screen.findByText('(后端机器)')).toBeInTheDocument();
  expect(screen.queryByText('添加出向关系')).toBeNull();
});
