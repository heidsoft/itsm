import { App } from 'antd';
import { render, fireEvent, screen, waitFor, within } from '@testing-library/react';
import DepartmentManagement from '../page';

jest.mock('@/lib/services/department-service', () => ({
  departmentService: { getDepartmentTree: async () => [
    { id: 1, name: '集团', children: [
      { id: 2, name: '研发', parentId: 1, children: [{ id: 3, name: '研发一组' }] },
      { id: 4, name: '财务', parentId: 1 },
    ] },
  ] },
}));
jest.mock('@/lib/api/user-api', () => ({ UserApi: { getUsers: async () => ({ items: [] }) } }));

it('下级部门移动时排除自身和子树，保留兄弟部门', async () => {
  render(<App><DepartmentManagement /></App>);
  const row = (await screen.findByText('研发')).closest('tr')!;
  fireEvent.click(within(row).getByLabelText('编辑'));
  const input = await screen.findByLabelText('上级部门', { selector: 'input' });
  fireEvent.mouseDown(input);
  fireEvent.change(input, { target: { value: '研发' } });
  expect(document.querySelector('.ant-select-tree [title="研发"]')).toBeNull();
  expect(document.querySelector('.ant-select-tree [title="研发一组"]')).toBeNull();
  fireEvent.change(input, { target: { value: '财务' } });
  await waitFor(() => {
    expect(document.querySelector('.ant-select-tree [title="财务"]')).toBeInTheDocument();
  });
});
