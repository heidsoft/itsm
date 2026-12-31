/**
 * 目录专属审批链绑定的组件与状态展示测试。
 *
 * 覆盖三态区分（未绑定 / 已绑定有效 / 绑定失效），因为这三态在运行时行为不同：
 * 未绑定回退租户激活链，绑定失效失败关闭。混为一谈会让管理员以为配置还在生效。
 */

import React from 'react';
import { render, screen } from '@testing-library/react';
import CatalogApprovalChainBindingTag from '@/components/service-catalog/CatalogApprovalChainBindingTag';

const mockHttpGet = jest.fn();

jest.mock('@/lib/api/http-client', () => ({
  httpClient: {
    get: (...args: unknown[]) => mockHttpGet(...args),
  },
}));

describe('CatalogApprovalChainBindingTag', () => {
  it('未绑定目录专属链时显示「租户默认」', () => {
    render(<CatalogApprovalChainBindingTag catalog={{ approvalChainId: 0 }} />);
    expect(screen.getByText('租户默认')).toBeInTheDocument();
  });

  it('未绑定且无状态字段时同样显示「租户默认」', () => {
    render(<CatalogApprovalChainBindingTag catalog={{}} />);
    expect(screen.getByText('租户默认')).toBeInTheDocument();
  });

  it('绑定有效时显示链名', () => {
    render(
      <CatalogApprovalChainBindingTag
        catalog={{ approvalChainId: 12, approvalChainStatus: 'ok', approvalChainName: '财务审批链' }}
      />
    );
    expect(screen.getByText('财务审批链')).toBeInTheDocument();
  });

  it('绑定有效但无链名时回退显示链 ID', () => {
    render(<CatalogApprovalChainBindingTag catalog={{ approvalChainId: 12, approvalChainStatus: 'ok' }} />);
    expect(screen.getByText('审批链 #12')).toBeInTheDocument();
  });

  it('链已删除时显示失效标记而不是「未绑定」', () => {
    render(
      <CatalogApprovalChainBindingTag
        catalog={{ approvalChainId: 12, approvalChainStatus: 'missing', approvalChainName: '旧链' }}
      />
    );
    expect(screen.getByText('审批链已不存在')).toBeInTheDocument();
    expect(screen.queryByText('租户默认')).not.toBeInTheDocument();
  });

  it('链已停用时显示失效标记', () => {
    render(
      <CatalogApprovalChainBindingTag
        catalog={{ approvalChainId: 12, approvalChainStatus: 'inactive' }}
      />
    );
    expect(screen.getByText('审批链已停用')).toBeInTheDocument();
  });

  it('链实体类型不符时显示失效标记', () => {
    render(
      <CatalogApprovalChainBindingTag
        catalog={{ approvalChainId: 12, approvalChainStatus: 'wrong_entity_type' }}
      />
    );
    expect(screen.getByText('审批链类型不匹配')).toBeInTheDocument();
  });

  it('跨租户链显示失效标记', () => {
    render(
      <CatalogApprovalChainBindingTag
        catalog={{ approvalChainId: 12, approvalChainStatus: 'cross_tenant' }}
      />
    );
    expect(screen.getByText('审批链跨租户')).toBeInTheDocument();
  });

  it('未知失效状态也不伪装成「未绑定」', () => {
    render(
      <CatalogApprovalChainBindingTag
        catalog={{ approvalChainId: 12, approvalChainStatus: 'some_new_state' }}
      />
    );
    expect(screen.getByText(/审批链绑定失效/)).toBeInTheDocument();
    expect(screen.queryByText('租户默认')).not.toBeInTheDocument();
  });
});
