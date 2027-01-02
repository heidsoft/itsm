'use client';

/**
 * 工作流实例详情视图
 *
 * 供以下两个入口共享：
 *   1. `/workflow/instances` 列表页中的"详情"弹窗
 *   2. `/workflow/instances/[id]` 深链接详情页
 *
 * 组件内部按 instanceId 主动拉取实例、节点任务、执行历史三个数据源，
 * 接受可选 `initialInstance` 用于列表场景下立即渲染基本信息。
 */

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import dynamic from 'next/dynamic';
import { App, Button, Descriptions, Space, Spin, Table, Tabs, Tag, Timeline, Badge, Typography } from 'antd';
import { ArrowLeft, Clock, ExternalLink, MessageSquare, RefreshCw, User } from 'lucide-react';

import { LoadingEmptyError } from '@/components/ui/LoadingEmptyError';
import { WorkflowApi } from '@/lib/api/workflow-api';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';
import type { ProcessTimelineEntry } from '@/lib/api/bpmn-monitoring-api';
import { formatDateTime } from '@/lib/formatters';
import { parseBusinessKey } from '@/lib/workflow/business-key';
import type { NodeInstance, WorkflowInstance } from '@/types/workflow';

/**
 * BPMN 预览按需加载。
 *
 * 两个理由都必须写在代码里，否则下一个人会顺手改回静态 import：
 * 1) bpmn-js 是 ESM-only 且体积大（含 diagram-js + bpmn-moddle）。详情页的
 *    基本信息/任务列表根本不需要它，静态 import 会让每个打开实例详情的人都
 *    下载整包；
 * 2) jest 的 transformIgnorePatterns 不转换 node_modules，静态 import 会把
 *    bpmn-js 的 `import inherits from 'inherits-browser'` 直接抛进测试运行时，
 *    让所有引用本组件的测试全部无法启动（不是断言失败，是测试套件加载失败）。
 * 用 dynamic 后本组件在测试里可正常渲染，预览面独立测。
 */
const BPMNDiagramPreview = dynamic(() => import('@/components/workflow/BPMNDiagramPreview'), {
  ssr: false,
  loading: () => <Spin />,
});

const formatDuration = (ms: number): string => {
  if (!Number.isFinite(ms) || ms < 0) return '-';
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60000) return `${(ms / 1000).toFixed(0)}s`;
  if (ms < 3600000) return `${(ms / 60000).toFixed(0)}m`;
  return `${(ms / 3600000).toFixed(1)}h`;
};

const statusColorMap: Record<string, string> = {
  running: 'green',
  completed: 'blue',
  suspended: 'orange',
  terminated: 'red',
  failed: 'red',
};

const statusTextMap: Record<string, string> = {
  running: '运行中',
  completed: '已完成',
  suspended: '已暂停',
  terminated: '已终止',
  failed: '失败',
};

/**
 * 实例是否已进入终态。
 *
 * 终态实例不再「进行中」——它已经结束了。终态实例仍可能保留历史
 * currentActivityName（后端不清理该字段），因此凡是根据「有没有
 * currentActivityName」推断运行状态的地方都会误判。
 */
function isTerminalStatus(status: string): boolean {
  return status === 'completed' || status === 'terminated' || status === 'failed';
}

const taskStatusColorMap: Record<string, string> = {
  created: 'default',
  assigned: 'cyan',
  pending: 'gold',
  inProgress: 'blue',
  in_progress: 'blue',
  completed: 'green',
  failed: 'red',
  cancelled: 'gray',
  skipped: 'gray',
};

const taskStatusTextMap: Record<string, string> = {
  created: '已创建',
  pending: '待处理',
  assigned: '已分配',
  claimed: '已领取',
  inprogress: '处理中',
  completed: '已完成',
  failed: '已失败',
  cancelled: '已取消',
  skipped: '已跳过',
};

// 节点类型在任务表里可能是 user_task（后端）或 userTask（BPMN），统一归一化后映射中文。
const nodeTypeTextMap: Record<string, string> = {
  startevent: '开始事件',
  endevent: '结束事件',
  usertask: '用户任务',
  servicetask: '服务任务',
  scripttask: '脚本任务',
  manualtask: '人工任务',
  exclusivegateway: '排他网关',
  parallelgateway: '并行网关',
  inclusivegateway: '包容网关',
  eventbasedgateway: '事件网关',
  subprocess: '子流程',
  callactivity: '调用活动',
};

const normalizeType = (type?: string | null) => (type || '').replace(/[_-]/g, '').toLowerCase();

const getNodeTypeText = (type?: string | null) => {
  const normalized = normalizeType(type);
  return nodeTypeTextMap[normalized] ?? (type || '-');
};

// 审计动作来自后端枚举（PROCESS_STARTED 等），直接 replace 下划线仍是英文，
// 运维面板需要中文；未收录的动作保留原文（下划线转空格）作为确定性兜底。
const auditActionTextMap: Record<string, string> = {
  PROCESS_STARTED: '流程已启动',
  PROCESS_COMPLETED: '流程已完成',
  PROCESS_SUSPENDED: '流程已挂起',
  PROCESS_RESUMED: '流程已恢复',
  PROCESS_TERMINATED: '流程已终止',
  TASK_CREATED: '任务已创建',
  TASK_ASSIGNED: '任务已分配',
  TASK_COMPLETED: '任务已完成',
  TASK_FAILED: '任务失败',
  TASK_SKIPPED: '任务已跳过',
  VARIABLE_UPDATED: '变量已更新',
  GATEWAY_PASSED: '网关已通过',
  SEQUENCE_FLOW_TAKEN: '顺序流已执行',
};

const getAuditActionText = (action?: string | null) => {
  if (!action) return '-';
  return auditActionTextMap[action.toUpperCase()] ?? action.replace(/_/g, ' ');
};

const auditActionColorMap: Record<string, string> = {
  PROCESS_STARTED: 'green',
  PROCESS_COMPLETED: 'blue',
  PROCESS_SUSPENDED: 'orange',
  PROCESS_RESUMED: 'green',
  PROCESS_TERMINATED: 'red',
  TASK_CREATED: 'blue',
  TASK_ASSIGNED: 'cyan',
  TASK_COMPLETED: 'green',
  TASK_FAILED: 'red',
  TASK_SKIPPED: 'gray',
  VARIABLE_UPDATED: 'purple',
  GATEWAY_PASSED: 'orange',
  SEQUENCE_FLOW_TAKEN: 'cyan',
};

interface InstanceSummary {
  id: string;
  processDefinitionKey: string;
  /** 流程定义显示名（后端回填中文名）；缺失时展示层回退 Key */
  processDefinitionName?: string;
  processDefinitionVersion?: string;
  businessKey: string;
  status: string;
  startTime?: string;
  endTime?: string;
  /**
   * 当前停留节点。
   *
   * 这两个字段是「我的单子走到哪了」唯一的权威来源（后端 ProcessInstance 的
   * currentActivityId / currentActivityName）。此前 toSummary 把它们丢弃，
   * 于是详情页只能靠任务表反推当前节点——任务表是历史，不是现状。
   */
  currentActivityId?: string;
  currentActivityName?: string;
}

export interface WorkflowInstanceDetailProps {
  instanceId: string;
  /**
   * 列表页可传入已渲染好的实例行，避免重复请求；详情路由场景可不传，由组件自行 fetch。
   */
  initialInstance?: InstanceSummary;
  /**
   * 深链接详情页用：点击"返回列表"时调用。
   * 不传则不渲染返回按钮（Modal 场景）。
   */
  onBack?: () => void;
  /**
   * 是否允许在内部刷新（用于 Modal 场景的"打开即拉一次"）。
   */
  autoRefresh?: boolean;
}

const toSummary = (instance: WorkflowInstance): InstanceSummary => ({
  id: instance.id,
  processDefinitionKey: instance.workflowId || '-',
  processDefinitionName: instance.workflowName || undefined,
  processDefinitionVersion: instance.processDefinitionVersion,
  businessKey: (instance as unknown as { businessKey?: string }).businessKey || '-',
  status: String(instance.status),
  startTime: instance.startTime ? new Date(instance.startTime).toISOString() : undefined,
  endTime: instance.endTime ? new Date(instance.endTime).toISOString() : undefined,
  currentActivityId: instance.currentActivityId,
  currentActivityName: instance.currentActivityName,
});

export const WorkflowInstanceDetail: React.FC<WorkflowInstanceDetailProps> = ({
  instanceId,
  initialInstance,
  onBack,
  autoRefresh = true,
}) => {
  const { message } = App.useApp();
  const [activeTab, setActiveTab] = useState('basic');
  const [loading, setLoading] = useState(false);
  const [summary, setSummary] = useState<InstanceSummary | undefined>(initialInstance);
  const [tasks, setTasks] = useState<NodeInstance[]>([]);
  // 三路数据各自的成功/失败必须分开记录：把它们统一吞成 null/[] 会让
  // 「接口失败」显示成「正在加载」或「暂无数据」，用户无法判断该重试还是继续等待。
  const [instanceFailed, setInstanceFailed] = useState(false);
  const [tasksFailed, setTasksFailed] = useState(false);
  const [timelineFailed, setTimelineFailed] = useState(false);
  const [auditLogs, setAuditLogs] = useState<ProcessTimelineEntry[]>([]);
  // 流程定义 XML 只在「流程进度」Tab 首次打开时拉取：定义体量大（prod 实测
  // ticket_general_flow 11.2KB），进详情页就加载会拖慢基本信息与任务表的首屏。
  const [openedProgress, setOpenedProgress] = useState(false);
  const [diagram, setDiagram] = useState<{ key: string; version: string; xml: string }>();
  const [definitionLoading, setDefinitionLoading] = useState(false);
  const [definitionError, setDefinitionError] = useState<string | undefined>(undefined);
  const [definitionRetry, setDefinitionRetry] = useState(0);

  /**
   * 首次加载是否可以复用列表行传来的摘要，以及响应乱序守卫。
   *
   * 这两个 ref 修的是「刷新按钮点了没反应」这个真实缺陷：此前 loadDetail 用
   * `summary ? 跳过 : 拉实例` 判断，summary 一旦有值（首次加载或 initialInstance）
   * 就再也不会重新拉实例 —— 用户在运行中的实例上点刷新，状态、当前节点、结束时
   * 间永远是打开瞬间的快照。现在只有「首次 + initialInstance」这一条路径可跳过，
   * 显式刷新和 instanceId 切换都必须重新拉。
   *
   * requestSeqRef 处理 modal 复用/深链跳转时的乱序响应：旧请求的慢响应不能覆盖
   * 新实例的数据，否则会看到 A 实例的摘要配上 B 实例的任务。
   */
  const initialSummaryConsumedRef = useRef(false);
  const requestSeqRef = useRef(0);

  const loadDetail = async (options?: { refresh?: boolean }) => {
    if (!instanceId) return;
    const seq = ++requestSeqRef.current;
    // 只有首次、且本实例确实有列表摘要时跳过实例请求；其余一律重新拉。
    const reuseInitial =
      !options?.refresh && !initialSummaryConsumedRef.current && Boolean(initialInstance);
    initialSummaryConsumedRef.current = true;
    try {
      setLoading(true);
      // 每路请求单独标记失败，不再把异常吞成「没有数据」。
      // reuseInitial 是列表弹窗复用的正常分支，不算实例加载失败。
      let instanceRequestFailed = false;
      let tasksRequestFailed = false;
      let timelineRequestFailed = false;
      const [instance, fetchedTasks, timeline] = await Promise.all([
        reuseInitial
          ? Promise.resolve(null)
          : WorkflowApi.getInstance(instanceId).catch(() => {
              instanceRequestFailed = true;
              return null;
            }),
        WorkflowApi.getNodeInstances(instanceId).catch(() => {
          tasksRequestFailed = true;
          return [] as NodeInstance[];
        }),
        BPMNDashboardApi.getProcessTimeline(instanceId).catch(() => {
          timelineRequestFailed = true;
          return null;
        }),
      ]);
      // 乱序响应：更晚发起的请求已经接管，本次结果整体丢弃。
      if (seq !== requestSeqRef.current) return;
      if (instance) {
        setSummary(toSummary(instance));
      } else if (instanceRequestFailed) {
        // 摘要拉取失败时必须清掉旧快照，避免继续展示上一次的旧状态/旧节点。
        setSummary(undefined);
      }
      setInstanceFailed(instanceRequestFailed);
      setTasks(fetchedTasks || []);
      setTasksFailed(tasksRequestFailed);
      setTimelineFailed(timelineRequestFailed);
      setAuditLogs(timeline ?? []);
    } catch (error) {
      if (seq !== requestSeqRef.current) return;
      console.error('Failed to load instance detail:', error);
      message.error('加载实例详情失败');
      // 兜底异常同样不能伪装成「没有数据」：三路统一进入错误态。
      setSummary(undefined);
      setInstanceFailed(true);
      setTasks([]);
      setTasksFailed(true);
      setTimelineFailed(true);
      setAuditLogs([]);
    } finally {
      if (seq === requestSeqRef.current) setLoading(false);
    }
  };

  useEffect(() => {
    // instanceId 变化（深链 /instances/1 → /instances/2）：先把上一个实例的
    // 摘要/任务/历史/流程图全部清掉，否则在新数据回来前会看到 A 的摘要配 B 的图，
    // 甚至因为定义 Key 未变而一直停在 A 的画布上。
    setOpenedProgress(activeTab === 'progress');
    setSummary(initialInstance);
    setTasks([]);
    setInstanceFailed(false);
    setTasksFailed(false);
    setAuditLogs([]);
    setTimelineFailed(false);
    initialSummaryConsumedRef.current = false;
    if (autoRefresh) {
      void loadDetail();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [instanceId]);

  // 实例修订号与定义版本无关。换实例或重试时废弃旧响应，禁止回退到最新定义。
  const definitionKey = summary?.processDefinitionKey;
  const definitionVersion = summary?.processDefinitionVersion;
  const definitionXml =
    diagram && diagram.key === definitionKey && diagram.version === definitionVersion
      ? diagram.xml
      : undefined;
  useEffect(() => {
    setDiagram(undefined);
    setDefinitionError(undefined);
    setDefinitionLoading(false);
    if (!openedProgress) return;
    if (!definitionKey || definitionKey === '-') {
      setDefinitionError('缺少流程定义 Key，无法渲染流程图');
      return;
    }
    if (!definitionVersion?.trim()) {
      setDefinitionError('缺少流程定义版本，无法展示原始流程图，请刷新实例信息');
      return;
    }
    let cancelled = false;
    setDefinitionLoading(true);
    void WorkflowApi.getWorkflow(definitionKey, definitionVersion)
      .then(definition => {
        if (cancelled) return;
        if (definition.version !== definitionVersion) {
          setDefinitionError('返回的流程定义版本与实例不一致');
        } else if (!definition.bpmnXml?.trim()) {
          setDefinitionError('该流程定义没有可渲染的 BPMN 图形');
        } else {
          setDiagram({ key: definitionKey, version: definitionVersion, xml: definition.bpmnXml });
        }
      })
      .catch(() => {
        if (!cancelled) setDefinitionError('加载流程定义失败');
      })
      .finally(() => {
        if (!cancelled) setDefinitionLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [openedProgress, definitionKey, definitionVersion, definitionRetry]);

  // taskColumns 只引用模块级常量（taskStatusColorMap / formatDateTime 等），
  // 这些值在组件生命周期内稳定。刻意省略依赖列表以避免每次 loading 切换时
  // 重复构造数组引用，配合下方 tabItems 的 useMemo 依赖数组避免无效重算。
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const taskColumns = useMemo(
    () => [
      {
        title: '任务ID',
        dataIndex: 'id',
        key: 'id',
        width: 120,
        render: (value: string) => <span className="font-mono text-xs">{value}</span>,
      },
      {
        title: '节点名称',
        dataIndex: 'nodeName',
        key: 'nodeName',
        width: 150,
      },
      {
        title: '节点类型',
        dataIndex: 'nodeType',
        key: 'nodeType',
        width: 100,
        render: (value: string) => getNodeTypeText(value),
      },
      {
        title: '状态',
        dataIndex: 'status',
        key: 'status',
        width: 100,
        render: (value: string) => (
          <Tag color={taskStatusColorMap[value] || 'default'}>
            {taskStatusTextMap[normalizeType(value)] ?? value}
          </Tag>
        ),
      },
      {
        title: '处理人',
        dataIndex: 'assigneeName',
        key: 'assigneeName',
        width: 120,
        render: (value: string, record: NodeInstance) => value || record.assignee || '-',
      },
      {
        title: '创建时间',
        dataIndex: 'createdAt',
        key: 'createdAt',
        width: 180,
        render: (value: string) => formatDateTime(value) || '-',
      },
      {
        title: '截止时间',
        dataIndex: 'dueDate',
        key: 'dueDate',
        width: 180,
        render: (value: string) => formatDateTime(value) || '-',
      },
    ],
    []
  );

  const businessKeyParsed = useMemo(
    () => parseBusinessKey(summary?.businessKey),
    [summary?.businessKey]
  );

  /**
   * 已走过节点的 ID 列表（供 BPMN 图标出路径）。
   *
   * 来源是任务表而不是审计日志：任务表的 nodeId 才是 BPMN 元素 ID，审计日志的
   * activityName 是展示名，两者在 XML 里对不上。按 createdAt 升序保留时间顺序，
   * 让图上「从哪来」的方向可读。
   *
   * 去重保留首次出现：回退/重入会让同一节点出现多条任务，图上标一次即可。
   */
  const visitedActivityIds = useMemo(() => {
    const withTime = tasks
      .filter(task => Boolean(task.nodeId))
      .map(task => ({
        id: task.nodeId as string,
        // NodeInstance 的时间字段是 startTime（映射自后端的 createdTime），
        // 没有 createdAt —— 写错会得到一个恒 0 的时间戳，排序静默失效。
        at: task.startTime ? new Date(task.startTime).getTime() : 0,
      }))
      .sort((a, b) => a.at - b.at);
    const seen = new Set<string>();
    const result: string[] = [];
    for (const { id } of withTime) {
      if (seen.has(id)) continue;
      seen.add(id);
      result.push(id);
    }
    return result;
  }, [tasks]);

  const tabItems = useMemo(
    () => [
      {
        key: 'basic',
        label: '基本信息',
        children: summary ? (
          <Descriptions column={1} bordered size="small">
            <Descriptions.Item label="实例 ID">
              <span className="font-mono text-xs">{summary.id}</span>
            </Descriptions.Item>
            <Descriptions.Item label="流程">
              {/* 中文名优先、Key 兜底：直接展示工程标识用户看不懂 */}
              <span title={summary.processDefinitionKey}>
                {summary.processDefinitionName || summary.processDefinitionKey}
                {summary.processDefinitionVersion && <Tag>{summary.processDefinitionVersion}</Tag>}
              </span>
            </Descriptions.Item>
            <Descriptions.Item label="业务键">
              {/* 业务键是实例与业务单据之间唯一的关联锚点（后端写死 `type:id` 格式）。
                  只渲染文本的话，用户看完流程还得回列表页自己翻那张单，这里直接给一跳。 */}
              {businessKeyParsed.href ? (
                <a
                  href={businessKeyParsed.href}
                  className="inline-flex items-center gap-1"
                  data-testid="business-key-link"
                >
                  {businessKeyParsed.label}
                  <ExternalLink className="h-3 w-3" />
                </a>
              ) : (
                <span className={businessKeyParsed.rawType ? 'font-mono text-xs' : ''}>
                  {businessKeyParsed.label}
                </span>
              )}
            </Descriptions.Item>
            <Descriptions.Item label="状态">
              <Tag color={statusColorMap[summary.status] || 'default'}>
                {statusTextMap[summary.status] || summary.status}
              </Tag>
            </Descriptions.Item>
            {/* 当前节点排在状态之后：这两行合起来才完整回答「是否在跑 + 卡在哪」。
                终态实例后端不再下发该字段，此时显式显示 '-' 而不是留空。 */}
            <Descriptions.Item label="当前节点">
              {summary.currentActivityName || summary.currentActivityId ? (
                <Space size={4}>
                  {/* 「进行中」只在实例真的还在跑时打。终态实例仍保留历史
                      currentActivityName（后端不清理），若无条件打这个 Tag，
                      已终止实例会显示「已终止 + 进行中」自相矛盾。 */}
                  {!isTerminalStatus(summary.status) && <Tag color="orange">进行中</Tag>}
                  <span>{summary.currentActivityName || summary.currentActivityId}</span>
                  {summary.currentActivityName &&
                    summary.currentActivityId &&
                    summary.currentActivityName === summary.currentActivityId && (
                      // 后端在节点无 name 时回退成原始 ID。透出 ID 便于运维去 XML 里
                      // 定位配置缺失，但用等宽弱化样式区分「这是标识符不是业务名称」。
                      <Typography.Text type="secondary" className="font-mono text-xs">
                        无节点名称
                      </Typography.Text>
                    )}
                </Space>
              ) : (
                <Typography.Text type="secondary">-（已结束或未进入任何节点）</Typography.Text>
              )}
            </Descriptions.Item>
            <Descriptions.Item label="启动时间">{formatDateTime(summary.startTime) || '-'}</Descriptions.Item>
            <Descriptions.Item label="结束时间">{formatDateTime(summary.endTime) || '-'}</Descriptions.Item>
            {summary.startTime && (
              <Descriptions.Item label="持续时间">
                {summary.endTime
                  ? formatDuration(
                      new Date(summary.endTime).getTime() - new Date(summary.startTime).getTime()
                    )
                  : formatDuration(Date.now() - new Date(summary.startTime).getTime())}
              </Descriptions.Item>
            )}
          </Descriptions>
        ) : instanceFailed ? (
          <LoadingEmptyError
            state="error"
            error={{
              title: '实例信息加载失败',
              description: '无法读取实例摘要，请检查网络或服务后重试；此时不应视为实例不存在。',
              actionText: '重新加载实例信息',
              onAction: () => {
                void loadDetail({ refresh: true });
              },
            }}
          />
        ) : (
          <LoadingEmptyError
            state="loading"
            loadingText="正在加载基本信息..."
          />
        ),
      },
      {
        key: 'progress',
        label: '流程进度',
        children: (
          <div>
            <div className="mb-3 flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
              <span>
                <Typography.Text type="secondary">当前节点：</Typography.Text>
                <span className="font-medium">{summary?.currentActivityName || '-'}</span>
              </span>
              {tasks.length > 0 && (
                <span>
                  <Typography.Text type="secondary">已产生任务：</Typography.Text>
                  <span className="font-medium">{tasks.length}</span>
                </span>
              )}
              {auditLogs.length > 0 && (
                <span>
                  <Typography.Text type="secondary">执行记录：</Typography.Text>
                  <span className="font-medium">{auditLogs.length}</span>
                </span>
              )}
            </div>
            <LoadingEmptyError
              state={definitionLoading ? 'loading' : definitionError ? 'error' : 'success'}
              loadingText="正在加载流程定义..."
              error={{
                title: '流程图加载失败',
                description: definitionError || '未知错误',
                actionText: '重新加载',
                onAction: () => {
                  setDefinitionRetry(value => value + 1);
                },
              }}
            >
              {definitionXml ? (
                <BPMNDiagramPreview
                  xml={definitionXml}
                  height={420}
                  activeElementId={summary?.currentActivityId}
                  activeElementLabel={summary?.currentActivityName || summary?.currentActivityId}
                  visitedElementIds={visitedActivityIds}
                />
              ) : null}
            </LoadingEmptyError>
          </div>
        ),
      },
      {
        key: 'tasks',
        label: `任务列表 (${tasks.length})`,
        children: (
          <LoadingEmptyError
            state={
              loading ? 'loading' : tasksFailed ? 'error' : tasks.length === 0 ? 'empty' : 'success'
            }
            loadingText="正在加载任务列表..."
            error={{
              title: '任务列表加载失败',
              description: '无法确认该实例是否产生任务，请检查网络或服务后重试；此时不应视为没有任务。',
              actionText: '重新加载任务列表',
              onAction: () => {
                void loadDetail({ refresh: true });
              },
            }}
            empty={{
              title: '暂无任务数据',
              description: '该流程实例还没有产生任何任务',
            }}
          >
            <Table
              columns={taskColumns}
              dataSource={tasks}
              rowKey="id"
              pagination={{ pageSize: 10 }}
              size="small"
            />
          </LoadingEmptyError>
        ),
      },
      {
        key: 'history',
        label: `执行历史 (${auditLogs.length})`,
        children: (
          <LoadingEmptyError
            state={loading ? 'loading' : timelineFailed ? 'error' : auditLogs.length === 0 ? 'empty' : 'success'}
            loadingText="正在加载执行历史..."
            error={{
              title: '执行历史加载失败',
              description: '无法读取执行记录，请重试；此时不应视为实例没有执行历史。',
              actionText: '重新加载执行历史',
              onAction: () => {
                void loadDetail({ refresh: true });
              },
            }}
            empty={{
              title: '暂无执行历史',
              description: '该流程实例还没有执行记录',
            }}
          >
            <div className="max-h-[500px] overflow-y-auto pr-2">
              <Timeline
                items={auditLogs.map((log, index) => {
                  const actionColor = auditActionColorMap[(log.eventType || '').toUpperCase()] || 'gray';
                  return {
                    color: actionColor,
                    children: (
                      <div className="mb-3" key={log.id ?? index}>
                        <div className="flex justify-between items-center mb-1">
                          <Space>
                            <Badge color={actionColor} />
                            <span className="font-medium text-sm">
                              {getAuditActionText(log.eventType)}
                            </span>
                            {log.activityName && <Tag>{log.activityName}</Tag>}
                          </Space>
                          <span className="text-xs text-gray-500">
                            {formatDateTime(log.timestamp) || '-'}
                          </span>
                        </div>

                        <div className="text-xs text-gray-600 mb-1 pl-5">
                          {log.userName && (
                            <span className="mr-3">
                              <User className="w-3 h-3 inline mr-1" />
                              {log.userName}
                            </span>
                          )}
                          {log.assigneeName && (
                            <span className="mr-3">
                              <User className="w-3 h-3 inline mr-1" />
                              处理人: {log.assigneeName}
                            </span>
                          )}
                          {log.durationMs ? (
                            <span>
                              <Clock className="w-3 h-3 inline mr-1" />
                              耗时: {formatDuration(log.durationMs)}
                            </span>
                          ) : null}
                        </div>

                        {log.comment && (
                          <div className="text-xs bg-gray-50 p-2 rounded ml-5 mb-1">
                            <MessageSquare className="w-3 h-3 inline mr-1 text-gray-400" />
                            {log.comment}
                          </div>
                        )}

                        {log.variablesAfter && Object.keys(log.variablesAfter).length > 0 && (
                          <div className="text-xs ml-5 mt-1">
                            <details className="cursor-pointer">
                              <summary className="text-blue-500">变量变更</summary>
                              <pre className="mt-1 p-2 bg-gray-50 rounded overflow-x-auto text-[10px]">
                                {JSON.stringify(log.variablesAfter, null, 2)}
                              </pre>
                            </details>
                          </div>
                        )}
                      </div>
                    ),
                  };
                })}
              />
            </div>
          </LoadingEmptyError>
        ),
      },
    ],
    [
      loading,
      summary,
      instanceFailed,
      tasks,
      tasksFailed,
      auditLogs,
      timelineFailed,
      taskColumns,
      businessKeyParsed,
      definitionXml,
      definitionLoading,
      definitionError,
    ]
  );

  const header = onBack ? (
    <div className="mb-4 flex items-center justify-between">
      <Space>
        <Button icon={<ArrowLeft className="h-4 w-4" />} onClick={onBack}>
          返回列表
        </Button>
        <span className="text-base font-semibold">
          {summary ? `实例详情 · ${summary.id}` : `实例详情 · ${instanceId}`}
        </span>
      </Space>
      <Button
        icon={<RefreshCw className="h-4 w-4" />}
        onClick={() => void loadDetail({ refresh: true })}
        loading={loading}
      >
        刷新
      </Button>
    </div>
  ) : null;

  return (
    <div>
      {header}
      {/* 切到「流程进度」时才拉定义 XML（懒加载），避免进详情页就拖 11KB 定义体。 */}
      <Tabs
        activeKey={activeTab}
        onChange={next => {
          setActiveTab(next);
          if (next === 'progress') setOpenedProgress(true);
        }}
        items={tabItems}
      />
    </div>
  );
};

export default WorkflowInstanceDetail;