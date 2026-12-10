/**
 * r42 回归锁：工作流实例详情三路数据加载的「失败诚实性」。
 *
 * 缺陷形态：loadDetail 把 getInstance / getNodeInstances / getProcessTimeline
 * 三路错误全部吞成 null / []，于是：
 *   1) 摘要接口失败且没有 initialInstance → 基本信息 Tab 永久停在「正在加载…」；
 *   2) 任务接口失败 → 任务 Tab 显示「暂无任务数据」（把失败伪装成无数据）；
 *   3) 执行历史失败 → 错误态有「重试」按钮但没有 onAction，点了不发请求。
 *
 * 每个用例都先证明「接口失败」与「空数据」是可区分的，再证明重试真的会重发请求。
 */

import React from 'react';
import { render, screen, waitFor, fireEvent } from '@testing-library/react';

import WorkflowInstanceDetail from '@/components/workflow/WorkflowInstanceDetail';
import { WorkflowApi } from '@/lib/api/workflow-api';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';

jest.mock('@/lib/api/workflow-api', () => ({
  WorkflowApi: {
    getInstance: jest.fn(),
    getNodeInstances: jest.fn(),
  },
}));

jest.mock('@/lib/api/bpmn-dashboard-api', () => ({
  __esModule: true,
  default: {
    getProcessTimeline: jest.fn(),
  },
}));

jest.mock('next/navigation', () => ({
  useRouter: jest.fn(),
}));

const mockGetInstance = WorkflowApi.getInstance as jest.MockedFunction<typeof WorkflowApi.getInstance>;
const mockGetNodeInstances = WorkflowApi.getNodeInstances as jest.MockedFunction<typeof WorkflowApi.getNodeInstances>;
const mockGetProcessTimeline = BPMNDashboardApi.getProcessTimeline as jest.MockedFunction<
  typeof BPMNDashboardApi.getProcessTimeline
>;

const initialInstance = {
  id: 'inst-err',
  processDefinitionKey: 'proc-err',
  businessKey: 'biz-err',
  status: 'running',
  startTime: '2026-01-01T00:00:00Z',
};

describe('WorkflowInstanceDetail error honesty', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockGetInstance.mockResolvedValue({} as never);
    mockGetNodeInstances.mockResolvedValue([] as never);
    mockGetProcessTimeline.mockResolvedValue([] as never);
  });

  it('shows an error (not a permanent spinner) when the summary request fails', async () => {
    mockGetInstance.mockRejectedValueOnce(new Error('instance api down'));

    render(<WorkflowInstanceDetail instanceId="inst-summary-fail" />);

    // 三路请求都结束后 loading 必然为 false —— 此时若仍在「正在加载」即为缺陷。
    await waitFor(() => {
      expect(mockGetProcessTimeline).toHaveBeenCalledWith('inst-summary-fail');
    });
    expect(await screen.findByText('实例信息加载失败')).toBeInTheDocument();
    expect(screen.queryByText('正在加载基本信息...')).not.toBeInTheDocument();

    // 重试必须真的重发请求，并能在恢复后渲染真实摘要。
    mockGetInstance.mockResolvedValueOnce({
      id: 'inst-summary-fail',
      workflowId: 'proc-recovered',
      status: 'running',
      startTime: new Date('2026-01-01T00:00:00Z'),
    } as never);
    fireEvent.click(screen.getByText('重新加载实例信息'));
    await waitFor(() => {
      expect(mockGetInstance).toHaveBeenCalledTimes(2);
    });
    expect(await screen.findByText('proc-recovered')).toBeInTheDocument();
  });

  it('shows an error (not false empty state) when the node-instances request fails', async () => {
    mockGetNodeInstances.mockRejectedValueOnce(new Error('tasks api down'));

    render(<WorkflowInstanceDetail instanceId="inst-tasks-fail" initialInstance={initialInstance} />);

    await waitFor(() => {
      expect(mockGetNodeInstances).toHaveBeenCalledWith('inst-tasks-fail');
    });
    fireEvent.click(screen.getByText(/任务列表/));
    expect(await screen.findByText('任务列表加载失败')).toBeInTheDocument();
    expect(screen.queryByText('暂无任务数据')).not.toBeInTheDocument();

    mockGetNodeInstances.mockResolvedValueOnce([
      {
        id: 't-recovered',
        nodeName: '修复后任务',
        nodeType: 'userTask',
        status: 'pending',
        assigneeName: '李四',
      },
    ] as never);
    fireEvent.click(screen.getByText('重新加载任务列表'));
    await waitFor(() => {
      expect(mockGetNodeInstances).toHaveBeenCalledTimes(2);
    });
    expect(await screen.findByText('修复后任务')).toBeInTheDocument();
  });

  it('makes the history error retry button actually re-request the timeline', async () => {
    mockGetProcessTimeline.mockRejectedValueOnce(new Error('timeline api down'));

    render(<WorkflowInstanceDetail instanceId="inst-history-fail" initialInstance={initialInstance} />);

    await waitFor(() => {
      expect(mockGetProcessTimeline).toHaveBeenCalledWith('inst-history-fail');
    });
    fireEvent.click(screen.getByText(/执行历史/));
    expect(await screen.findByText('执行历史加载失败')).toBeInTheDocument();

    mockGetProcessTimeline.mockResolvedValueOnce([
      {
        id: 'log-recovered',
        eventType: 'PROCESS_STARTED',
        activityName: '恢复后的记录',
        userName: 'system',
        timestamp: '2026-01-01T00:00:00Z',
      },
    ] as never);
    fireEvent.click(screen.getByText('重新加载执行历史'));
    await waitFor(() => {
      expect(mockGetProcessTimeline).toHaveBeenCalledTimes(2);
    });
    expect(await screen.findByText('流程已启动')).toBeInTheDocument();
  });
});
