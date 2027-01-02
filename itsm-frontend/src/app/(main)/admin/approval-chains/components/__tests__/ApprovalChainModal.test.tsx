/**
 * D52 回归：审批链创建向导分步校验
 * - 「下一步」必须先通过步骤 1（基本信息）字段校验，空名称不得放行；
 * - 「创建」校验失败时，若错误落在隐藏的第一步容器内，必须自动跳回并给出可见提示，
 *   而不是把错误渲染在 display:none 容器里（修复前表现为「点了没反应」）。
 */

import React from 'react';
import { App } from 'antd';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { ApprovalChainModal } from '../ApprovalChainModal';
import { APPROVAL_CONDITION_PRIORITIES, PRIORITY_LABELS } from '@/types/approval-chain';

jest.mock('@/lib/api/user-api', () => ({
  UserApi: { getUsers: jest.fn().mockResolvedValue({ items: [], total: 0 }) },
}));

jest.mock('@/lib/api/role-api', () => ({
  RoleAPI: { getRoles: jest.fn().mockResolvedValue({ items: [], total: 0 }) },
}));

const renderModal = (onSubmit = jest.fn().mockResolvedValue(undefined)) => {
  const utils = render(
    <App>
      <ApprovalChainModal
        visible
        editingChain={null}
        onCancel={jest.fn()}
        onSubmit={onSubmit}
      />
    </App>
  );
  return { onSubmit, ...utils };
};

// 步骤 1 容器：Modal 渲染在 document.body portal 中，用 screen 查询（display 内联切换）
const getBasicStepContainer = () => screen.getByTestId('approval-chain-step-basic');

describe('ApprovalChainModal 分步校验（D52 回归）', () => {
  it('空名称点「下一步」：停留在步骤 1 并显示字段错误', async () => {
    renderModal();

    fireEvent.click(screen.getByRole('button', { name: '下一步' }));

    // 字段错误可见，且仍停留在第一步
    await screen.findByText('请输入审批链名称');
    expect(screen.getByText('基本信息').closest('.ant-steps-item')).toHaveClass(
      'ant-steps-item-process'
    );
    // 步骤 1 容器保持可见
    expect(getBasicStepContainer().style.display).toBe('block');
  });

  it('名称被清空后点「创建」：自动跳回第一步并给出可见提示，且不提交', async () => {
    const onSubmit = jest.fn().mockResolvedValue(undefined);
    renderModal(onSubmit);

    const nameInput = screen.getByPlaceholderText('请输入审批链名称');

    // 填入合法名称进入第二步
    fireEvent.change(nameInput, { target: { value: '测试审批链' } });
    fireEvent.click(screen.getByRole('button', { name: '下一步' }));
    await waitFor(() => {
      expect(getBasicStepContainer().style.display).toBe('none');
    });

    // 名称在隐藏状态下被清空（等价于用户回退改坏数据后直接创建）
    fireEvent.change(nameInput, { target: { value: '' } });

    fireEvent.click(screen.getByRole('button', { name: '添加步骤' }));
    // antd 对两个汉字的按钮自动插入空格（"创 建"），可访问名需用正则匹配
    fireEvent.click(screen.getByRole('button', { name: /创\s*建/ }));

    // 自动跳回第一步 + 可见错误 + 顶部提示，onSubmit 未被调用
    await screen.findByText('基本信息未通过校验，请检查后重试');
    await waitFor(() => {
      expect(getBasicStepContainer().style.display).toBe('block');
    });
    await screen.findByText('请输入审批链名称');
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it('名称合法时「下一步」正常进入步骤配置', async () => {
    renderModal();

    fireEvent.change(screen.getByPlaceholderText('请输入审批链名称'), {
      target: { value: '测试审批链' },
    });
    fireEvent.click(screen.getByRole('button', { name: '下一步' }));

    await waitFor(() => {
      expect(screen.getByText('步骤配置').closest('.ant-steps-item')).toHaveClass(
        'ant-steps-item-process'
      );
    });
    expect(getBasicStepContainer().style.display).toBe('none');
  });
  /**
   * K1.3 P1-A：条件审批层的优先级可选值必须覆盖后端全部五档
   * （low | medium | high | critical | urgent）。
   *
   * 此前 APPROVAL_CONDITION_PRIORITIES 只有 4 档（缺 urgent），管理员在审批链
   * 配置界面无法选择 urgent —— 而 urgent 正是服务请求优先级选择器里
   * 「加急 (urgent)」的值，也是带条件审批层最常用的触发词之一。
   * 词表缺失 = 该条件在配置界面不可达，等于条件审批层对 urgent 永远不生效。
   */
  it('条件优先级的可选值覆盖后端全部五档（含 urgent）', () => {
    // 词表是配置界面的唯一数据源：缺档 = 该条件在界面上不可达。
    // 后端口径：dto 的 oneof=low medium high critical urgent（工单/服务请求共用）。
    expect([...APPROVAL_CONDITION_PRIORITIES].sort()).toEqual([
      'critical',
      'high',
      'low',
      'medium',
      'urgent',
    ]);
    // 每档都要有唯一且可区分的中文标签（critical 与 urgent 语义相近，
    // 标签必须让管理员能分清，否则会配错条件层）。
    const labels = APPROVAL_CONDITION_PRIORITIES.map((v) => PRIORITY_LABELS[v]);
    expect(new Set(labels).size).toBe(labels.length);
    expect(PRIORITY_LABELS.urgent).not.toBe(PRIORITY_LABELS.critical);
  });
});
