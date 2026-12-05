/**
 * WorkflowInstanceDetail 终态状态标识的回归锁（独立文件）。
 *
 * 缺陷本体：详情页「当前节点」行无条件打一个橙色「进行中」Tag，
 * 只要存在 currentActivityName/currentActivityId 就打。但终态实例
 * （completed / terminated / failed）后端并不清理 currentActivityName，
 * 于是已终止实例会同时显示「状态=已终止」和「当前节点=进行中」——
 * 自相矛盾，运维无法判断这条实例到底还在不在跑。
 *
 * 判据：终态实例下「进行中」必须不存在；运行中实例下必须存在。
 * 不能只断言「已终止」存在——那不区分本缺陷。
 */

import React from 'react';
import { render, screen } from '@testing-library/react';

import WorkflowInstanceDetail from '@/components/workflow/WorkflowInstanceDetail';
import { WorkflowApi } from '@/lib/api/workflow-api';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';

jest.mock('@/lib/api/workflow-api', () => ({
  WorkflowApi: {
    getInstance: jest.fn(),
    getNodeInstances: jest.fn(),
    getWorkflow: jest.fn(),
  },
}));

jest.mock('@/lib/api/bpmn-dashboard-api', () => ({
  __esModule: true,
  default: { getProcessTimeline: jest.fn() },
}));

jest.mock('next/navigation', () => ({ useRouter: jest.fn() }));

jest.mock('@/components/workflow/BPMNDiagramPreview', () => ({
  __esModule: true,
  default: ({ xml, activeElementId }: { xml: string; activeElementId?: string }) => (
    <div data-testid="bpmn-preview" data-xml-length={xml.length} data-active={activeElementId ?? ''} />
  ),
}));

const mockGetInstance = WorkflowApi.getInstance as jest.MockedFunction<typeof WorkflowApi.getInstance>;
const mockGetNodeInstances = WorkflowApi.getNodeInstances as jest.MockedFunction<
  typeof WorkflowApi.getNodeInstances
>;
const mockGetWorkflow = WorkflowApi.getWorkflow as jest.MockedFunction<typeof WorkflowApi.getWorkflow>;
const mockGetProcessTimeline = BPMNDashboardApi.getProcessTimeline as jest.MockedFunction<
  typeof BPMNDashboardApi.getProcessTimeline
>;

const baseInstance = {
  id: 'inst-term',
  processDefinitionKey: 'incident_emergency_flow',
  businessKey: 'incident:9',
  status: 'running',
  startTime: '2026-11-15T00:00:00Z',
} as never;

describe('WorkflowInstanceDetail 终态实例不显示「进行中」', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockGetInstance.mockResolvedValue({} as never);
    mockGetNodeInstances.mockResolvedValue([] as never);
    mockGetProcessTimeline.mockResolvedValue([] as never);
    mockGetWorkflow.mockResolvedValue({ bpmnXml: '<definitions />' } as never);
  });

  // 终态实例保留历史 currentActivityName（后端不清理）——这正是缺陷触发条件。
  it.each([
    ['completed', '已完成'],
    ['terminated', '已终止'],
    ['failed', '失败'],
  ])('状态 %s 的实例不显示「进行中」标签', async (status, statusLabel) => {
    render(
      <WorkflowInstanceDetail
        instanceId="inst-term"
        initialInstance={{
          ...(baseInstance as object),
          status,
          currentActivityId: 'Activity_AutoAssign',
          currentActivityName: '自动分配',
        } as never}
      />
    );

    expect(screen.getByText(statusLabel)).toBeInTheDocument();
    expect(screen.queryByText('进行中')).not.toBeInTheDocument();
    // 节点名仍要显示：用户需要知道它最后停在哪个节点，只是不该再标「进行中」。
    expect(screen.getByText('自动分配')).toBeInTheDocument();
  });

  it('运行中实例仍显示「进行中」标签', async () => {
    render(
      <WorkflowInstanceDetail
        instanceId="inst-run"
        initialInstance={{
          ...(baseInstance as object),
          status: 'running',
          currentActivityId: 'Activity_AutoAssign',
          currentActivityName: '自动分配',
        } as never}
      />
    );

    expect(screen.getByText('进行中')).toBeInTheDocument();
  });

  it('已暂停实例仍显示「进行中」标签（暂停不是终态，节点确实还占着）', async () => {
    render(
      <WorkflowInstanceDetail
        instanceId="inst-susp"
        initialInstance={{
          ...(baseInstance as object),
          status: 'suspended',
          currentActivityId: 'Activity_AutoAssign',
          currentActivityName: '自动分配',
        } as never}
      />
    );

    expect(screen.getByText('进行中')).toBeInTheDocument();
  });
});
