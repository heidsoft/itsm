/**
 * WorkflowProperties 版本操作按钮的回归锁。
 *
 * 缺陷本体：版本管理里的「查看」与「切换到此版本」绑定同一个
 * onSwitchVersion 回调。「切换」会 setCurrentXML 改动画布；而「查看」
 * 期望的是**只读预览**。两者混同的后果：
 *   1) 点「查看」当前版本时 XML 相同 → 画布毫无变化 → 用户零反馈，
 *      不知道按钮是否生效；
 *   2) 点「查看」历史版本会**意外把画布换掉**——用户只是想看一眼，
 *      却改掉了正在编辑的内容。
 *
 * 判据：
 *   - 「查看」必须调 onPreviewVersion，且**不得**调 onSwitchVersion；
 *   - 「切换到此版本」必须调 onSwitchVersion，且**不得**调 onPreviewVersion。
 * 不能只断言「某个回调被调用了」——那不区分本缺陷。
 */

import React from 'react';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';

import WorkflowProperties from '../WorkflowProperties';
import type { WorkflowVersion } from '../WorkflowTypes';

jest.mock('@/lib/i18n/useI18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}));

const versions: WorkflowVersion[] = [
  {
    id: 'v2',
    version: '2',
    status: 'active',
    createdAt: '2026-11-01T10:00:00Z',
    createdBy: '张三',
    changeLog: '第二版',
    xml: '<definitions>version-2</definitions>',
  },
  {
    id: 'v1',
    version: '1',
    status: 'archived',
    createdAt: '2026-10-01T10:00:00Z',
    createdBy: '李四',
    changeLog: '第一版',
    xml: '<definitions>version-1</definitions>',
  },
];

const baseProps = {
  workflow: {
    id: 'wf1',
    name: '测试流程',
    code: 'wf1',
    description: '',
    type: 'ticket',
    version: 2,
    status: 'active',
    nodes: [],
    connections: [],
    variables: [],
    triggers: [],
    settings: {
      allowParallelInstances: true,
      enableVersionControl: true,
      enableAuditLog: true,
    },
    createdBy: 0,
    createdByName: '',
    createdAt: new Date('2026-10-01T10:00:00Z'),
    updatedAt: new Date('2026-11-01T10:00:00Z'),
  } as never,
  approvalConfig: {
    requireApproval: false,
    approvalType: 'single' as const,
    approvers: [],
    autoApproveRoles: [],
    escalationRules: [],
  },
  setApprovalConfig: jest.fn(),
  workflowVersions: versions,
  userList: [],
  roleList: [],
  loadingUsers: false,
  loadingRoles: false,
  mode: 'versions' as const,
};

describe('WorkflowProperties 版本「查看」与「切换到此版本」必须分离', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  it('点「查看」调只读预览，且不触发切换（不改动画布）', async () => {
    const onPreviewVersion = jest.fn();
    const onSwitchVersion = jest.fn();

    render(
      <WorkflowProperties
        {...baseProps}
        onPreviewVersion={onPreviewVersion}
        onSwitchVersion={onSwitchVersion}
      />
    );

    const viewButtons = screen.getAllByRole('button', { name: /查看/ });
    await userEvent.click(viewButtons[0]);

    expect(onPreviewVersion).toHaveBeenCalledTimes(1);
    expect(onPreviewVersion).toHaveBeenCalledWith(
      expect.objectContaining({ id: 'v2', version: '2' })
    );
    // 关键断言：查看不得改动画布。
    expect(onSwitchVersion).not.toHaveBeenCalled();
  });

  it('点「切换到此版本」调切换，且不触发只读预览', async () => {
    const onPreviewVersion = jest.fn();
    const onSwitchVersion = jest.fn();

    render(
      <WorkflowProperties
        {...baseProps}
        onPreviewVersion={onPreviewVersion}
        onSwitchVersion={onSwitchVersion}
      />
    );

    const switchButtons = screen.getAllByRole('button', { name: /切换到此版本/ });
    await userEvent.click(switchButtons[0]);

    expect(onSwitchVersion).toHaveBeenCalledTimes(1);
    expect(onSwitchVersion).toHaveBeenCalledWith('v1');
    expect(onPreviewVersion).not.toHaveBeenCalled();
  });

  it('未接入预览回调时「查看」回退到切换（向后兼容，不产生死按钮）', async () => {
    const onSwitchVersion = jest.fn();

    render(
      <WorkflowProperties
        {...baseProps}
        onSwitchVersion={onSwitchVersion}
      />
    );

    const viewButtons = screen.getAllByRole('button', { name: /查看/ });
    await userEvent.click(viewButtons[0]);

    expect(onSwitchVersion).toHaveBeenCalledWith('v2');
  });
});

it('清空 SLA 输入不写入默认值，提交的小时数为数字', async () => {
  const onUpdateSLA = jest.fn();
  const user = userEvent.setup();
  render(<WorkflowProperties {...baseProps} mode="config" onUpdateSLA={onUpdateSLA} />);
  const field = screen.getByLabelText('响应时间（小时）');
  await user.type(field, '6');
  expect(onUpdateSLA).toHaveBeenLastCalledWith({ responseTimeHours: 6 });
  await user.clear(field);
  expect(onUpdateSLA).toHaveBeenCalledTimes(1);
});

it('编辑历史版本时可以切回已启用的版本', async () => {
  const onSwitchVersion = jest.fn();
  render(
    <WorkflowProperties
      {...baseProps}
      workflow={{ id: 'wf1', version: '1' } as never}
      onSwitchVersion={onSwitchVersion}
    />
  );
  expect(screen.getByText('正在编辑').parentElement).toHaveTextContent('版本 1');
  expect(screen.getByText('已启用').parentElement).toHaveTextContent('版本 2');
  await userEvent.click(screen.getByRole('button', { name: /切换到此版本/ }));
  expect(onSwitchVersion).toHaveBeenCalledWith('v2');
});
