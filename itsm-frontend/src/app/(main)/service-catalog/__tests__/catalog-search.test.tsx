import React from 'react';
import { fireEvent, render, screen } from '@/lib/test-utils';
import ServiceCatalogPage from '../page';

jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: () => false }),
}));
jest.mock('@/lib/api/cmdb-api', () => ({
  CMDBApi: { getCITypes: async () => [], getCloudServices: async () => ({ items: [] }) },
}));
jest.mock('../components/ServiceCatalogStats', () => ({ ServiceCatalogStats: () => null }));
jest.mock('../components/ServiceItemCard', () => ({ ServiceItemCard: () => null }));
jest.mock('../components/CreateServiceModal', () => ({ CreateServiceModal: () => null }));
jest.mock('../hooks/useServiceCatalogData', () => ({
  useServiceCatalogData() {
    const [searchText, setSearchText] = React.useState('');
    return {
      initialized: true,
      catalogs: searchText ? [] : [{ id: 5, category: '办公设备', name: '借用电脑' }],
      searchText,
      setSearchText,
      setCiTypeFilter: jest.fn(),
      setCloudServiceFilter: jest.fn(),
    };
  },
}));

it('搜索无匹配项时保留所选分类，清空条件后恢复全部', async () => {
  render(<ServiceCatalogPage />);
  fireEvent.click(await screen.findByRole('tab', { name: /办公设备/ }));
  const search = screen.getByLabelText('搜索服务目录');
  fireEvent.change(search, { target: { value: 'VPN' } });
  expect(screen.getByRole('tab', { selected: true })).toHaveTextContent('办公设备');
  fireEvent.click(screen.getByText('清空条件'));
  expect(search).toHaveValue('');
  expect(screen.getByRole('tab', { selected: true })).not.toHaveTextContent('办公设备');
});
