'use client';

/**
 * 审批中心首页
 * 以 BPMN 流程待办为权威审批入口（GET /bpmn/tasks + POST /bpmn/tasks/:id/decisions），
 * 旧的工单/变更/服务请求业务列表保留为只读参考视图。
 */

import React, { useEffect, useState, useCallback, useMemo } from 'react';
import {
  App,
  Alert,
  Card,
  Tabs,
  Table,
  Tag,
  Button,
  Space,
  Input,
  Modal,
  Row,
  Col,
  Typography,
  Tooltip,
  Badge,
  Skeleton,
  Select,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import {
  CheckCircle,
  Clock,
  RotateCcw,
  FileText,
  Wrench,
  Headphones,
  Check,
  X,
  Hand,
  GitBranch,
  ExternalLink,
  ArrowRightLeft,
  UserPlus,
  BookOpen,
  ShieldAlert,
} from 'lucide-react';
import Link from 'next/link';
import { httpClient } from '@/lib/api/http-client';
import { WorkflowApi, type BpmnMyTask } from '@/lib/api/workflow-api';
import { useBatchTaskDecision, type BatchDecisionResult } from '@/lib/hooks/useBatchTaskDecision';
import { useQuery } from '@tanstack/react-query';
import { useDebounce } from '@/lib/component-utils';
import { UserApi } from '@/lib/api/user-api';
import { useAuthStore } from '@/lib/store/auth-store';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { useI18n } from '@/lib/i18n/useI18n';
import {
  useApprovalOverviews,
  ApprovalOverviewTable,
  type ApprovalDomain,
} from '@/components/business/ApprovalOverviewList';
import dayjs from 'dayjs';
import relativeTime from 'dayjs/plugin/relativeTime';

dayjs.extend(relativeTime);

const { Title, Text } = Typography;
const { TextArea } = Input;

// ==================== BPMN 待办 ====================

// 与后端认领逻辑一致，历史值 "0" 表示未分配。姓名只用于展示。
const hasAssignee = (task: BpmnMyTask) => Boolean(task.assignee && task.assignee !== '0');

// 待处理任务状态（后端 status：created/assigned/started 均视为待办）
const PENDING_TASK_STATUSES = new Set(['created', 'assigned', 'started', 'pending']);

const taskStatusColorMap: Record<string, string> = {
  created: 'gold',
  assigned: 'blue',
  started: 'processing',
  pending: 'gold',
  completed: 'green',
  cancelled: 'default',
};

const taskStatusKeyMap: Record<string, string> = {
  created: 'statusCreated',
  assigned: 'statusAssigned',
  started: 'statusStarted',
  pending: 'statusPending',
  completed: 'statusCompleted',
  cancelled: 'statusCancelled',
};

const taskPurposeKeyMap: Record<string, string> = {
  approval: 'purposeApproval',
  work: 'purposeWork',
  rework: 'purposeRework',
};

// 业务类型 → i18n key + 详情路由
const businessTypeMap: Record<string, { labelKey: string; url: (id: number) => string }> = {
  ticket: { labelKey: 'bizTicket', url: (id) => `/tickets/${id}` },
  change: { labelKey: 'bizChange', url: (id) => `/changes/${id}` },
  incident: { labelKey: 'bizIncident', url: (id) => `/incidents/${id}` },
  problem: { labelKey: 'bizProblem', url: (id) => `/problems/${id}` },
  service_request: { labelKey: 'bizServiceRequest', url: (id) => `/service-requests/${id}` },
};

// 引擎按 taskPurpose 决定任务语义：未声明一律按 work 处理（P0-1 D2），
// 因此只有显式 approval 才使用「批准」文案，其余按「完成」呈现。
function isApprovalTask(task?: BpmnMyTask): boolean {
  return (task?.taskPurpose || '').toLowerCase() === 'approval';
}

// ==================== 旧业务参考视图（只读） ====================

interface LegacyPendingItem {
  id: number | string;
  type: 'ticket' | 'change' | 'service_request';
  title: string;
  status: string;
  priority?: string;
  createdAt: string;
  url: string;
  requester?: string;
}

interface RawListItem {
  id?: number | string;
  title?: string;
  status?: string;
  priority?: string;
  createdAt?: string;
  scheduledStart?: string;
  requesterName?: string;
}

/**
 * 业务待办（只读参考）状态列的中文映射。
 *
 * 2026-11-04 实测缺陷：本列此前直接渲染后端原始状态串，同页「流程待办」却走了
 * statusTag 中文映射——同一页面两套标准，业务待办里赫然显示 "pending" / "submitted"。
 *
 * 三种业务对象的状态词表互不相同（工单用 open/in_progress，变更用 pending/approved，
 * 服务请求用 submitted/manager_approved），所以必须按类型分派，不能用一张表硬套。
 * 词表以各域 constants 为准：服务请求见 constants/service-request.ts。
 */
const LEGACY_STATUS_LABELS: Record<LegacyPendingItem['type'], Record<string, string>> = {
  ticket: {
    open: '待处理',
    new: '新建',
    in_progress: '处理中',
    pending: '待处理',
    pending_approval: '待审批',
    on_hold: '已挂起',
    resolved: '已解决',
    closed: '已关闭',
    cancelled: '已取消',
  },
  change: {
    pending: '待审批',
    submitted: '已提交',
    approved: '已批准',
    rejected: '已拒绝',
    implementing: '实施中',
    implemented: '已实施',
    verified: '已验证',
    closed: '已关闭',
    failed: '失败',
    rolled_back: '已回滚',
  },
  service_request: {
    submitted: '已提交',
    manager_approved: '主管已批',
    it_approved: 'IT已批',
    security_approved: '安全已批',
    provisioning: '交付中',
    delivered: '已交付',
    failed: '交付失败',
    rejected: '已拒绝',
    cancelled: '已取消',
  },
};

const LEGACY_STATUS_COLORS: Record<LegacyPendingItem['type'], Record<string, string>> = {
  ticket: {
    open: 'gold',
    new: 'gold',
    in_progress: 'blue',
    pending: 'gold',
    pending_approval: 'gold',
    on_hold: 'orange',
    resolved: 'green',
    closed: 'default',
    cancelled: 'default',
  },
  change: {
    pending: 'gold',
    submitted: 'gold',
    approved: 'green',
    rejected: 'red',
    implementing: 'blue',
    implemented: 'cyan',
    verified: 'green',
    closed: 'default',
    failed: 'red',
    rolled_back: 'orange',
  },
  service_request: {
    submitted: 'gold',
    manager_approved: 'blue',
    it_approved: 'geekblue',
    security_approved: 'green',
    provisioning: 'cyan',
    delivered: 'green',
    failed: 'red',
    rejected: 'red',
    cancelled: 'default',
  },
};

const priorityColorMap: Record<string, string> = {
  critical: 'red',
  high: 'orange',
  medium: 'blue',
  low: 'green',
};

const legacyTypeMeta: Record<LegacyPendingItem['type'], { labelKey: string; icon: React.ReactNode }> = {
  ticket: { labelKey: 'bizTicket', icon: <FileText className="w-3 h-3 inline mr-1" /> },
  change: { labelKey: 'bizChange', icon: <Wrench className="w-3 h-3 inline mr-1" /> },
  service_request: { labelKey: 'bizServiceRequest', icon: <Headphones className="w-3 h-3 inline mr-1" /> },
};

function TaskRecipientSelect({ value, onChange, placeholder, disabled }: {
  value?: number;
  onChange: (id?: number) => void;
  placeholder: string;
  disabled: boolean;
}) {
  const { user, currentTenant } = useAuthStore();
  const { t } = useI18n();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  const [text, setText] = useState('');
  const term = useDebounce(text.trim(), 300);
  const ready = Boolean(tenantId && user?.id);
  const directory = useQuery({
    queryKey: ['approval-recipients', tenantId, user?.id, term],
    queryFn: () => UserApi.getUsers({ page: 1, pageSize: 50, status: 'active', search: term || undefined }),
    enabled: ready && text.trim() === term,
    retry: false,
  });
  const loading = directory.isFetching || text.trim() !== term;
  const failed = !ready || directory.isError;
  const candidates = loading || failed ? [] : directory.data?.items.filter(u => u.active && u.id !== user?.id);
  return (
    <Select
      className="mt-1 w-full"
      aria-label={placeholder}
      placeholder={placeholder}
      disabled={disabled}
      allowClear
      loading={loading}
      value={value}
      onChange={id => { onChange(id); setText(''); }}
      showSearch={{ onSearch: next => {
        if (value && next) onChange(undefined);
        setText(next);
      }, filterOption: false }}
      onOpenChange={open => { if (!open) setText(''); }}
      options={candidates?.map(u => ({ value: u.id, label: u.name ? `${u.name}（${u.username}）` : u.username }))}
      notFoundContent={loading ? t('approvalCenter.loading') : failed ? (
        <span role="alert">{t('approvalCenter.usersLoadFailed')}
          {ready && <Button type="link" onMouseDown={e => e.preventDefault()} onClick={() => void directory.refetch()}>{t('common.retry')}</Button>}
        </span>
      ) : t('approvalCenter.noUsers')}
    />
  );
}

export default function ApprovalsCenterPage() {
  const { message } = App.useApp();
  const { t } = useI18n();
  const { user } = useAuthStore();
  const { hasPermission } = usePermissions();

  // 按权限决定哪些审批域可见：无权限的域既不显示 Tab，也不发请求（fail-closed）。
  // 菜单门控码与各审批页一致：目录 service_request:read / 知识 knowledge:write / 工具 ai:read。
  const enabledDomains = useMemo<ApprovalDomain[]>(() => {
    const domains: ApprovalDomain[] = [];
    if (hasPermission(PERM.service_request.read)) domains.push('service');
    if (hasPermission(PERM.knowledge.write)) domains.push('knowledge');
    if (hasPermission(PERM.ai.read)) domains.push('aiTool');
    return domains;
  }, [hasPermission]);

  const { states: overviewStates, refresh: refreshOverviews } = useApprovalOverviews(enabledDomains);

  // 概览状态标签与表头文案集中在此，交给纯展示组件渲染。
  const overviewStatusLabel = useCallback(
    (status: string) => {
      const label = t(`approvalCenter.overviewStatus.${status}`);
      // t 找不到词条时返回完整 key；此时显示后端原始状态值，不把内部 key 暴露给用户。
      return label.includes('overviewStatus.') ? status : label;
    },
    [t]
  );
  const overviewLabels = useMemo(
    () => ({
      title: t('approvalCenter.overviewCol.title'),
      subtitle: t('approvalCenter.overviewCol.subtitle'),
      time: t('approvalCenter.overviewCol.time'),
      status: t('approvalCenter.overviewCol.status'),
      actions: t('approvalCenter.overviewCol.actions'),
      goHandle: t('approvalCenter.overviewGoHandle'),
      empty: t('approvalCenter.overviewEmpty'),
      loadFailed: t('approvalCenter.overviewLoadFailed'),
      retry: t('common.retry'),
    }),
    [t]
  );

  // BPMN 待办
  const [taskLoading, setTaskLoading] = useState(true);
  const [taskFailed, setTaskFailed] = useState(false);
  const taskRequest = React.useRef(0);
  const [tasks, setTasks] = useState<BpmnMyTask[]>([]);
  const [claiming, setClaiming] = useState<number | null>(null);
  const [decision, setDecision] = useState<{
    task: BpmnMyTask;
    action: 'approve' | 'reject';
  } | null>(null);
  const [decisionComment, setDecisionComment] = useState('');
  const [submitting, setSubmitting] = useState(false);

  // 批量审批
  const [selectedRowKeys, setSelectedRowKeys] = useState<number[]>([]);
  const selectedTasks = tasks.filter(task => selectedRowKeys.includes(task.id));
  const approvalCount = selectedTasks.filter(isApprovalTask).length;
  const mixedSelection = approvalCount > 0 && approvalCount < selectedTasks.length;
  const workOnly = selectedTasks.length > 0 && approvalCount === 0;
  const batchBlocked = mixedSelection || !selectedTasks.length || taskLoading ||
    selectedTasks.length !== selectedRowKeys.length;
  const [batchAction, setBatchAction] = useState<'approve' | 'reject' | null>(null);
  const [batchComment, setBatchComment] = useState('');
  const [batchResult, setBatchResult] = useState<BatchDecisionResult | null>(null);
  const { running: batchRunning, runBatch } = useBatchTaskDecision((id, payload) =>
    WorkflowApi.submitTaskDecision(id, payload)
  );

  // 委托
  const [delegation, setDelegation] = useState<{ task: BpmnMyTask } | null>(null);
  const [delegateToUserId, setDelegateToUserId] = useState<number | undefined>(undefined);

  // 加签
  const [addApprover, setAddApprover] = useState<{ task: BpmnMyTask } | null>(null);
  const [addApproverUserId, setAddApproverUserId] = useState<number | undefined>(undefined);

  // 旧业务参考视图
  const [legacyLoading, setLegacyLoading] = useState(false);
  const [legacyItems, setLegacyItems] = useState<LegacyPendingItem[]>([]);
  const [activeTab, setActiveTab] = useState('bpmn-tasks');

  const getBusinessLink = useCallback(
    (task: BpmnMyTask): { label: string; url: string } | null => {
      if (task.businessType && task.businessId) {
        const meta = businessTypeMap[task.businessType];
        if (meta) {
          return { label: `${t(`approvalCenter.${meta.labelKey}`)} #${task.businessId}`, url: meta.url(task.businessId) };
        }
      }
      // 流程实例统一以 PI-* 业务键寻址（processInstanceKey）；数字 Ent ID 不再是任何端点的寻址键。
      if (task.processInstanceKey) {
        return {
          label: t('approvalCenter.processInstanceRef', { key: task.processInstanceKey }),
          url: `/workflow/instances/${task.processInstanceKey}`,
        };
      }
      return null;
    },
    [t]
  );

  const statusTag = useCallback(
    (task: BpmnMyTask) => {
      const { status } = task;
      const state = (status || '').toLowerCase();
      // 引擎创建时可以直接指定负责人，原始状态仍是 created。
      const key = state === 'created' && hasAssignee(task) ? 'assigned' : state;
      const labelKey = taskStatusKeyMap[key];
      return (
        <Tag color={taskStatusColorMap[key] || 'default'}>
          {labelKey ? t(`approvalCenter.${labelKey}`) : status}
        </Tag>
      );
    },
    [t]
  );

  const loadTasks = useCallback(async () => {
    const request = ++taskRequest.current;
    setTaskLoading(true);
    try {
      const res = await WorkflowApi.listMyApprovalTasks({ page: 1, pageSize: 100 });
      if (request !== taskRequest.current) return;
      setTaskFailed(false);
      // 后端仅支持单状态过滤，这里客户端过滤出待处理任务
      const pending = res.items.filter(task => PENDING_TASK_STATUSES.has((task.status || '').toLowerCase()));
      setTasks(pending);
      setSelectedRowKeys(keys => keys.filter(id => pending.some(task => task.id === id)));
    } catch {
      if (request !== taskRequest.current) return;
      setTaskFailed(true);
      setTasks([]);
      setSelectedRowKeys([]);
    } finally {
      if (request === taskRequest.current) setTaskLoading(false);
    }
  }, [t]);

  const [legacyError, setLegacyError] = useState<string | null>(null);

  const loadLegacy = useCallback(async () => {
    setLegacyLoading(true);
    setLegacyError(null);
    try {
      // 查询参数统一 camelCase，与后端 DTO form tag 契约一致。
      // 三个列表接口都返回标准信封，集合只在 data.items 下。
      const [ticketsResp, changesResp, srResp] = await Promise.all([
        httpClient.get<{ items?: RawListItem[] }>('/api/v1/tickets', { status: 'pending', page: 1, pageSize: 20 }),
        httpClient.get<{ items?: RawListItem[] }>('/api/v1/changes', { status: 'pending', page: 1, pageSize: 20 }),
        httpClient.get<{ items?: RawListItem[] }>('/api/v1/service-requests', { status: 'pending', page: 1, pageSize: 20 }),
      ]);
      const items: LegacyPendingItem[] = [
        ...(ticketsResp.items ?? []).filter((it) => it.id != null).map((it) => ({
          id: it.id!,
          type: 'ticket' as const,
          title: it.title || `${t('approvalCenter.bizTicket')} #${it.id}`,
          status: it.status || 'unknown',
          priority: it.priority,
          createdAt: it.createdAt || '',
          url: `/tickets/${it.id}`,
          requester: it.requesterName,
        })),
        ...(changesResp.items ?? []).filter((c) => c.id != null).map((c) => ({
          id: c.id!,
          type: 'change' as const,
          title: c.title || `${t('approvalCenter.bizChange')} #${c.id}`,
          status: c.status || 'unknown',
          priority: c.priority,
          createdAt: c.scheduledStart || c.createdAt || '',
          url: `/changes/${c.id}`,
          requester: c.requesterName,
        })),
        ...(srResp.items ?? []).filter((s) => s.id != null).map((s) => ({
          id: s.id!,
          type: 'service_request' as const,
          title: s.title || `${t('approvalCenter.bizServiceRequest')} #${s.id}`,
          status: s.status || 'unknown',
          priority: s.priority,
          createdAt: s.createdAt || '',
          url: `/service-requests/${s.id}`,
          requester: s.requesterName,
        })),
      ];
      setLegacyItems(items);
    } catch {
      setLegacyError(t('approvalCenter.loadLegacyFailed'));
      message.error(t('approvalCenter.loadLegacyFailed'));
    } finally {
      setLegacyLoading(false);
    }
  }, [message, t]);

  useEffect(() => {
    loadTasks();
    loadLegacy();
  }, [loadTasks, loadLegacy]);

  const handleRefresh = () => {
    loadTasks();
    loadLegacy();
    void refreshOverviews();
  };

  // 领取任务（无负责人时）
  const handleClaim = async (task: BpmnMyTask) => {
    setClaiming(task.id);
    try {
      await WorkflowApi.claimMyTask(task.id);
      message.success(t('approvalCenter.claimed'));
      loadTasks();
    } catch (e) {
      message.error(e instanceof Error ? e.message : t('approvalCenter.claimFailed'));
    } finally {
      setClaiming(null);
    }
  };

  // 打开审批决策弹窗
  const openDecision = (task: BpmnMyTask, action: 'approve' | 'reject') => {
    setDecisionComment('');
    setDecision({ task, action });
  };

  // 提交审批决策：批准可不填意见，拒绝必须填写（与后端校验一致）
  const submitDecision = async () => {
    if (!decision) return;
    const comment = decisionComment.trim();
    if (decision.action === 'reject' && !comment) {
      message.warning(t('approvalCenter.rejectCommentRequired'));
      return;
    }
    setSubmitting(true);
    try {
      await WorkflowApi.submitTaskDecision(decision.task.id, {
        action: decision.action,
        comment,
      });
      if (decision.action === 'reject') {
        message.success(t('approvalCenter.rejectedDone'));
      } else {
        message.success(
          isApprovalTask(decision.task) ? t('approvalCenter.approvedDone') : t('approvalCenter.completedDone')
        );
      }
      setDecision(null);
      loadTasks();
      loadLegacy();
    } catch (e) {
      message.error(e instanceof Error ? e.message : t('approvalCenter.decisionFailed'));
    } finally {
      setSubmitting(false);
    }
  };

  const openBatch = (action: 'approve' | 'reject') => {
    if (selectedRowKeys.length === 0) return;
    setBatchAction(action);
    setBatchComment('');
    setBatchResult(null);
  };

  const submitBatch = async () => {
    if (!batchAction || batchBlocked || batchRunning) return;
    const comment = batchComment.trim();
    if (batchAction === 'reject' && !comment) {
      message.warning(t('approvalCenter.rejectCommentRequired'));
      return;
    }
    const result = await runBatch(selectedRowKeys, { action: batchAction, comment });
    setBatchResult(result);
    setBatchAction(null);
    if (result.failedIds.length === 0) {
      message.success(t('approvalCenter.batchAllSuccess', { count: result.successCount }));
      setSelectedRowKeys([]);
    } else {
      // 失败项保留选中，便于直接重试（H2）；成功项随 loadTasks 刷新移除。
      setSelectedRowKeys(result.failedIds);
      message.warning(
        t('approvalCenter.batchPartialSummary', {
          success: result.successCount,
          failed: result.failedIds.length,
        })
      );
    }
    loadTasks();
    loadLegacy();
  };

  const openDelegation = (task: BpmnMyTask) => {
    setDelegation({ task });
    setDelegateToUserId(undefined);
  };

  const submitDelegation = async () => {
    if (submitting || !delegation || !delegateToUserId) return;
    setSubmitting(true);
    try {
      await WorkflowApi.submitTaskDecision(delegation.task.id, {
        action: 'delegate',
        delegateToUserId,
      });
      message.success(t('approvalCenter.delegated'));
      setDelegation(null);
      loadTasks();
    } catch (e) {
      message.error(e instanceof Error ? e.message : t('approvalCenter.delegateFailed'));
    } finally {
      setSubmitting(false);
    }
  };

  const openAddApprover = (task: BpmnMyTask) => {
    setAddApprover({ task });
    setAddApproverUserId(undefined);
  };

  const submitAddApprover = async () => {
    if (submitting || !addApprover || !addApproverUserId) return;
    setSubmitting(true);
    try {
      await WorkflowApi.submitTaskDecision(addApprover.task.id, {
        action: 'add_approver',
        addApproverUserId,
      });
      message.success(t('approvalCenter.addApproverDone'));
      setAddApprover(null);
      loadTasks();
    } catch (e) {
      message.error(e instanceof Error ? e.message : t('approvalCenter.addApproverFailed'));
    } finally {
      setSubmitting(false);
    }
  };

  // BPMN 待办表格列
  const taskColumns: ColumnsType<BpmnMyTask> = [
    {
      title: t('approvalCenter.colTask'),
      dataIndex: 'taskName',
      key: 'taskName',
      // 必须给显式宽度：其余列都是固定宽，scroll.x 又小于这些宽度之和，
      // 唯一自适应的一列会被压到接近 0px，中文按单字换行（2026-10-25 实测
      // 审批中心出现「任/务」「请/求/受/理」竖排）。
      width: 160,
      render: (text: string, record: BpmnMyTask) => {
        const purposeKey = taskPurposeKeyMap[(record.taskPurpose || '').toLowerCase()];
        return (
          <div>
            <div className="font-medium text-gray-900">{text || t('approvalCenter.unnamedNode')}</div>
            {purposeKey && (
              <Text type="secondary" className="text-xs">{t(`approvalCenter.${purposeKey}`)}</Text>
            )}
          </div>
        );
      },
    },
    {
      title: t('approvalCenter.colBusiness'),
      key: 'business',
      width: 180,
      render: (_: unknown, record: BpmnMyTask) => {
        const link = getBusinessLink(record);
        if (!link) return <Text type="secondary">-</Text>;
        return (
          <Link href={link.url} className="text-blue-600 hover:text-blue-700 inline-flex items-center gap-1">
            {link.label}
            <ExternalLink className="w-3 h-3" />
          </Link>
        );
      },
    },
    {
      title: t('approvalCenter.colProcess'),
      dataIndex: 'processDefinitionKey',
      key: 'processDefinitionKey',
      width: 180,
      responsive: ['lg'],
      // 优先显示后端回填的流程定义名；定义缺失回退 Key，不丢排查信息
      render: (key: string, record: BpmnMyTask) => {
        const label = record.processDefinitionName || key;
        return label ? <Tag icon={<GitBranch className="w-3 h-3 inline mr-1" />}>{label}</Tag> : '-';
      },
    },
    {
      title: t('approvalCenter.colStatus'),
      dataIndex: 'status',
      key: 'status',
      width: 100,
      render: (_: string, record: BpmnMyTask) => statusTag(record),
    },
    {
      title: t('approvalCenter.colOwner'),
      dataIndex: 'assignee',
      key: 'assignee',
      // 「系统管理员」这类 5 字姓名在 110px 里会折成三行，放宽到 130 并允许省略
      width: 130,
      ellipsis: true,
      responsive: ['md'],
      render: (_: string, record: BpmnMyTask) =>
        hasAssignee(record) ? (
          record.assigneeName || t('approvalCenter.ownerUnknown')
        ) : (
          <Text type="secondary">{t('approvalCenter.ownerUnclaimed')}</Text>
        ),
    },
    {
      title: t('approvalCenter.colCreated'),
      dataIndex: 'createdTime',
      key: 'createdTime',
      width: 130,
      responsive: ['xl'],
      render: (value: string) => value ? (
        <Tooltip title={dayjs(value).format('YYYY-MM-DD HH:mm:ss')}>
          <span className="text-gray-500">{dayjs(value).fromNow()}</span>
        </Tooltip>
      ) : '-',
    },
    {
      title: t('approvalCenter.colActions'),
      key: 'action',
      width: 280,
      // 审批页的主操作（完成/驳回/领取）必须常驻可见：列宽改到 1160 之后
      // 表格会横向滚动，不固定这一列就要先滚到最右才能处理待办。
      fixed: 'right',
      render: (_: unknown, record: BpmnMyTask) => {
        const approval = isApprovalTask(record);
        return (
          <Space size="small">
            {!hasAssignee(record) && (
              <Button
                size="small"
                icon={<Hand className="w-3 h-3" />}
                loading={claiming === record.id}
                onClick={() => handleClaim(record)}
              >
                {t('approvalCenter.claim')}
              </Button>
            )}
            <Button
              type="primary"
              size="small"
              icon={<Check className="w-3 h-3" />}
              onClick={() => openDecision(record, 'approve')}
              className="!bg-green-500 !border-green-500 hover:!bg-green-600 hover:!border-green-600"
            >
              {approval ? t('approvalCenter.approve') : t('approvalCenter.complete')}
            </Button>
            <Button
              danger
              size="small"
              icon={<X className="w-3 h-3" />}
              onClick={() => openDecision(record, 'reject')}
            >
              {t('approvalCenter.reject')}
            </Button>
            {!!((record.taskVariables as Record<string, unknown>)?.allowDelegate) && (
              <Button
                size="small"
                icon={<ArrowRightLeft className="w-3 h-3" />}
                onClick={() => openDelegation(record)}
              >
                {t('approvalCenter.delegate')}
              </Button>
            )}
            {!!((record.taskVariables as Record<string, unknown>)?.allowAddApprover) && (
              <Button
                size="small"
                icon={<UserPlus className="w-3 h-3" />}
                onClick={() => openAddApprover(record)}
              >
                {t('approvalCenter.addApprover')}
              </Button>
            )}
          </Space>
        );
      },
    },
  ];

  // 旧业务参考视图表格列（只读，仅提供跳转）
  const legacyColumns: ColumnsType<LegacyPendingItem> = [
    {
      title: t('approvalCenter.colType'),
      dataIndex: 'type',
      key: 'type',
      width: 100,
      render: (type: LegacyPendingItem['type']) => {
        const meta = legacyTypeMeta[type];
        return <Tag>{meta.icon}{t(`approvalCenter.${meta.labelKey}`)}</Tag>;
      },
    },
    {
      title: t('approvalCenter.colTitle'),
      dataIndex: 'title',
      key: 'title',
      render: (text: string, record: LegacyPendingItem) => (
        <Link href={record.url} className="font-medium text-gray-900 hover:text-blue-600 transition-colors">
          {text}
        </Link>
      ),
    },
    {
      title: t('approvalCenter.colPriority'),
      dataIndex: 'priority',
      key: 'priority',
      width: 90,
      render: (p: string) => p ? <Tag color={priorityColorMap[p] || 'default'}>{p.toUpperCase()}</Tag> : '-',
    },
    {
      title: t('approvalCenter.colStatus'),
      dataIndex: 'status',
      key: 'status',
      width: 100,
      // 状态文案按业务类型分派：工单/变更/服务请求三套词表不同，
      // 且必须显示中文——直接渲染后端原始串会让同一页面出现
      // 「流程待办=待指派」与「业务待办=pending」两套标准。
      render: (s: string, record?: LegacyPendingItem) => {
        const type = record?.type ?? 'ticket';
        const key = (s || '').toLowerCase();
        const label = LEGACY_STATUS_LABELS[type]?.[key];
        const color = LEGACY_STATUS_COLORS[type]?.[key];
        return (
          <Tag color={color || 'default'}>
            {label ?? (s || '-')}
          </Tag>
        );
      },
    },
    {
      title: t('approvalCenter.colRequester'),
      dataIndex: 'requester',
      key: 'requester',
      width: 110,
      responsive: ['md'],
      render: (name: string) => name || '-',
    },
    {
      title: t('approvalCenter.colCreated'),
      dataIndex: 'createdAt',
      key: 'createdAt',
      width: 130,
      responsive: ['lg'],
      render: (value: string) => value ? (
        <Tooltip title={dayjs(value).format('YYYY-MM-DD HH:mm:ss')}>
          <span className="text-gray-500">{dayjs(value).fromNow()}</span>
        </Tooltip>
      ) : '-',
    },
    {
      title: t('approvalCenter.colActions'),
      key: 'action',
      width: 90,
      render: (_: unknown, record: LegacyPendingItem) => (
        <Link href={record.url}>
          <Button size="small" icon={<ExternalLink className="w-3 h-3" />}>{t('approvalCenter.view')}</Button>
        </Link>
      ),
    },
  ];

  const LoadingSkeleton = () => (
    <div className="space-y-4">
      {[1, 2, 3].map((i) => (
        <Skeleton key={i} active paragraph={{ rows: 2 }} />
      ))}
    </div>
  );

  const pagination = {
    pageSize: 10,
    showSizeChanger: true,
    showTotal: (total: number) => t('approvalCenter.totalCount', { total }),
  };

  const decisionIsApproval = isApprovalTask(decision?.task);
  const decisionTitle = !decision
    ? ''
    : decision.action === 'reject'
      ? t('approvalCenter.rejectTitle')
      : decisionIsApproval
        ? t('approvalCenter.approveTitle')
        : t('approvalCenter.completeTitle');
  const decisionOkText =
    decision?.action === 'reject'
      ? t('approvalCenter.confirmReject')
      : decisionIsApproval
        ? t('approvalCenter.confirmApprove')
        : t('approvalCenter.confirmComplete');

  return (
    <div className="p-4 md:p-6">
      {/* 头部区域 */}
      <div className="mb-4 md:mb-6 flex flex-col md:flex-row md:justify-between md:items-center gap-4">
        <div className="flex items-center gap-3">
          <div className="w-10 h-10 md:w-12 md:h-12 rounded-xl bg-blue-50 flex items-center justify-center">
            <CheckCircle className="text-xl md:text-2xl text-blue-500" />
          </div>
          <div>
            <Title level={3} className="!mb-0 !text-xl md:!text-2xl">{t('approvalCenter.title')}</Title>
            <Text type="secondary" className="text-sm">
              {taskLoading || taskFailed ? null : user?.username
                ? t('approvalCenter.greetingWithName', { username: user.username, count: tasks.length })
                : t('approvalCenter.greeting', { count: tasks.length })}
            </Text>
          </div>
        </div>
        <Button
          icon={<RotateCcw className={taskLoading || legacyLoading ? 'animate-spin' : ''} />}
          onClick={handleRefresh}
          loading={taskLoading || legacyLoading}
        >
          {t('approvalCenter.refresh')}
        </Button>
      </div>

      {/* 统计卡片 */}
      <Row gutter={[12, 12]} className="mb-4 md:mb-6">
        <Col xs={12} sm={8}>
          <Card className="border-l-4 border-l-blue-500">
            <div className="flex items-center justify-between">
              <div>
                <div className="text-xs md:text-sm text-gray-500">{t('approvalCenter.statProcessTasks')}</div>
                <div className="text-2xl md:text-3xl font-bold text-blue-600">{taskLoading || taskFailed ? '—' : tasks.length}</div>
              </div>
              <div className="w-10 h-10 md:w-12 md:h-12 rounded-lg bg-blue-50 flex items-center justify-center">
                <GitBranch className="text-lg md:text-xl text-blue-500" />
              </div>
            </div>
          </Card>
        </Col>
        <Col xs={12} sm={8}>
          <Card className="border-l-4 border-l-gold-500">
            <div className="flex items-center justify-between">
              <div>
                <div className="text-xs md:text-sm text-gray-500">{t('approvalCenter.statClaimable')}</div>
                <div className="text-2xl md:text-3xl font-bold text-amber-500">
                  {taskLoading || taskFailed ? '—' : tasks.filter(task => !hasAssignee(task)).length}
                </div>
              </div>
              <div className="w-10 h-10 md:w-12 md:h-12 rounded-lg bg-amber-50 flex items-center justify-center">
                <Hand className="text-lg md:text-xl text-amber-500" />
              </div>
            </div>
          </Card>
        </Col>
        <Col xs={12} sm={8}>
          <Card className="border-l-4 border-l-purple-500">
            <div className="flex items-center justify-between">
              <div>
                <div className="text-xs md:text-sm text-gray-500">{t('approvalCenter.statLegacy')}</div>
                <div className="text-2xl md:text-3xl font-bold text-purple-600">{legacyLoading || legacyError ? '—' : legacyItems.length}</div>
              </div>
              <div className="w-10 h-10 md:w-12 md:h-12 rounded-lg bg-purple-50 flex items-center justify-center">
                <Clock className="text-lg md:text-xl text-purple-500" />
              </div>
            </div>
          </Card>
        </Col>
      </Row>

      {/* Tab 内容 */}
      <Card>
        <Tabs
          activeKey={activeTab}
          onChange={setActiveTab}
          items={[
            {
              key: 'bpmn-tasks',
              label: (
                <span className="flex items-center gap-2">
                  <GitBranch /> {t('approvalCenter.tabProcessTasks')}
                  <Badge count={tasks.length} showZero={false} />
                </span>
              ),
              children: taskLoading ? (
                <LoadingSkeleton />
              ) : taskFailed ? (
                <Alert type="error" showIcon title={t('approvalCenter.loadTasksFailed')}
                  action={<Button onClick={() => void loadTasks()}>{t('common.retry')}</Button>} />
              ) : (
                <div className="space-y-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <Button
                      type="primary"
                      disabled={batchBlocked || batchRunning}
                      loading={batchRunning}
                      onClick={() => openBatch('approve')}
                    >
                      {t(workOnly ? 'approvalCenter.batchComplete' : 'approvalCenter.batchApprove')}
                    </Button>
                    <Button
                      danger
                      disabled={batchBlocked || batchRunning}
                      loading={batchRunning}
                      onClick={() => openBatch('reject')}
                    >
                      {t('approvalCenter.batchReject')}
                    </Button>
                    <Text type="secondary" className="text-sm">
                      {t('approvalCenter.batchSelected', { count: selectedRowKeys.length })}
                    </Text>
                    {mixedSelection && <Text type="warning">{t('approvalCenter.batchMixed')}</Text>}
                  </div>
                  {batchResult && batchResult.failedIds.length > 0 && (
                    <Alert
                      type="warning"
                      showIcon
                      closable={{ onClose: () => setBatchResult(null) }}
                      title={t('approvalCenter.batchPartialTitle')}
                      description={
                        <div className="space-y-1">
                          <div>
                            {t('approvalCenter.batchPartialSummary', {
                              success: batchResult.successCount,
                              failed: batchResult.failedIds.length,
                            })}
                          </div>
                          <ul className="list-disc pl-5">
                            {batchResult.failedIds.map((id) => (
                              <li key={id}>
                                #{id}：{batchResult.errors[id]}
                              </li>
                            ))}
                          </ul>
                        </div>
                      }
                    />
                  )}
                  <Table
                    rowKey="id"
                    dataSource={tasks}
                    columns={taskColumns}
                    pagination={pagination}
                    rowSelection={{
                      selectedRowKeys,
                      onChange: (keys) => setSelectedRowKeys(keys.map((k) => Number(k))),
                    }}
                    // 必须 >= 各列固定宽度之和（160+180+180+100+130+130+280=1160），
                    // 否则自适应列被压扁，中文逐字换行。
                    scroll={{ x: 1160 }}
                    locale={{
                      emptyText: (
                        <div className="py-12 text-center">
                          <Clock className="mx-auto mb-3 text-gray-300 w-10 h-10" />
                          <div className="text-gray-500 mb-1">{t('approvalCenter.emptyTasksTitle')}</div>
                          <Text type="secondary" className="text-sm">{t('approvalCenter.emptyTasksDesc')}</Text>
                        </div>
                      ),
                    }}
                  />
                </div>
              ),
            },
            {
              key: 'legacy',
              label: (
                <span className="flex items-center gap-2">
                  <FileText /> {t('approvalCenter.tabLegacy')}
                  <Badge count={legacyItems.length} showZero={false} color="#999" />
                </span>
              ),
              children: (
                <div>
                  <div className="mb-3 px-3 py-2 bg-amber-50 border border-amber-200 rounded text-sm text-amber-700">
                    {t('approvalCenter.legacyNotice')}
                  </div>
                  {legacyError ? (
                    <div role="alert" className="py-10 text-center">
                      <p>{legacyError}</p>
                      <Button onClick={() => void loadLegacy()}>重试</Button>
                    </div>
                  ) : legacyLoading ? (
                    <LoadingSkeleton />
                  ) : (
                    <Table
                      rowKey={(r) => `${r.type}-${r.id}`}
                      dataSource={legacyItems}
                      columns={legacyColumns}
                      pagination={pagination}
                      scroll={{ x: 800 }}
                    />
                  )}
                </div>
              ),
            },
            ...(enabledDomains.includes('service')
              ? [{
                  key: 'service-approvals',
                  label: (
                    <span className="flex items-center gap-2">
                      <FileText /> {t('approvalCenter.tabServiceApprovals')}
                      <Badge count={overviewStates.service.error ? undefined : overviewStates.service.total} overflowCount={9999} showZero={false} />
                    </span>
                  ),
                  children: (
                    <ApprovalOverviewTable
                      domain="service"
                      state={overviewStates.service}
                      onRetry={() => void refreshOverviews()}
                      statusLabel={overviewStatusLabel}
                      labels={overviewLabels}
                    />
                  ),
                }]
              : []),
            ...(enabledDomains.includes('knowledge')
              ? [{
                  key: 'knowledge-reviews',
                  label: (
                    <span className="flex items-center gap-2">
                      <BookOpen /> {t('approvalCenter.tabKnowledgeReviews')}
                      <Badge count={overviewStates.knowledge.error ? undefined : overviewStates.knowledge.total} overflowCount={9999} showZero={false} />
                    </span>
                  ),
                  children: (
                    <ApprovalOverviewTable
                      domain="knowledge"
                      state={overviewStates.knowledge}
                      onRetry={() => void refreshOverviews()}
                      statusLabel={overviewStatusLabel}
                      labels={overviewLabels}
                    />
                  ),
                }]
              : []),
            ...(enabledDomains.includes('aiTool')
              ? [{
                  key: 'ai-tool-approvals',
                  label: (
                    <span className="flex items-center gap-2">
                      <ShieldAlert /> {t('approvalCenter.tabAiToolApprovals')}
                      <Badge count={overviewStates.aiTool.items.length} showZero={false} />
                    </span>
                  ),
                  children: (
                    <ApprovalOverviewTable
                      domain="aiTool"
                      state={overviewStates.aiTool}
                      onRetry={() => void refreshOverviews()}
                      statusLabel={overviewStatusLabel}
                      labels={overviewLabels}
                    />
                  ),
                }]
              : []),
          ]}
        />
      </Card>

      {/* 审批决策弹窗 */}
      <Modal
        title={decisionTitle}
        open={!!decision}
        onOk={submitDecision}
        onCancel={() => setDecision(null)}
        okText={decisionOkText}
        okButtonProps={{
          danger: decision?.action === 'reject',
          loading: submitting,
        }}
        cancelText={t('approvalCenter.cancel')}
        destroyOnHidden
      >
        {decision && (
          <div className="space-y-3">
            <div>
              <Text type="secondary">{t('approvalCenter.lblTask')}</Text>
              <Text strong>{decision.task.taskName || decision.task.taskDefinitionKey}</Text>
            </div>
            {(() => {
              const link = getBusinessLink(decision.task);
              return link ? (
                <div>
                  <Text type="secondary">{t('approvalCenter.lblBusiness')}</Text>
                  <Link href={link.url} className="text-blue-600">{link.label}</Link>
                </div>
              ) : null;
            })()}
            <div>
              <Text type="secondary">
                {decision.action === 'reject' || decisionIsApproval
                  ? t('approvalCenter.lblApprovalComment')
                  : t('approvalCenter.lblWorkComment')}
                {decision.action === 'reject'
                  ? t('approvalCenter.commentRequiredSuffix')
                  : t('approvalCenter.commentOptionalSuffix')}
              </Text>
              <TextArea
                rows={3}
                className="mt-1"
                value={decisionComment}
                onChange={(e) => setDecisionComment(e.target.value)}
                placeholder={
                  decision.action === 'reject'
                    ? t('approvalCenter.placeholderReject')
                    : decisionIsApproval
                      ? t('approvalCenter.placeholderApprove')
                      : t('approvalCenter.placeholderWork')
                }
                maxLength={500}
                showCount
              />
            </div>
          </div>
        )}
      </Modal>

      {/* 批量审批弹窗 */}
      <Modal
        title={
          batchAction === 'reject'
            ? t('approvalCenter.batchRejectTitle')
            : t(workOnly ? 'approvalCenter.batchComplete' : 'approvalCenter.batchApproveTitle')
        }
        open={!!batchAction}
        onOk={submitBatch}
        onCancel={() => { if (!batchRunning) setBatchAction(null); }}
        cancelButtonProps={{ disabled: batchRunning }}
        okText={
          batchAction === 'reject'
            ? t('approvalCenter.confirmReject')
            : t(workOnly ? 'approvalCenter.confirmComplete' : 'approvalCenter.confirmApprove')
        }
        okButtonProps={{ danger: batchAction === 'reject', loading: batchRunning, disabled: batchBlocked }}
        cancelText={t('approvalCenter.cancel')}
        destroyOnHidden
      >
        <div className="space-y-3">
          <Text type="secondary">
            {t('approvalCenter.batchSelected', { count: selectedRowKeys.length })}
          </Text>
          <ul className="max-h-44 overflow-y-auto rounded border p-2 text-sm">
            {selectedTasks.map(task => (
              <li key={task.id}>#{task.id} · {task.taskName || task.taskDefinitionKey} · {task.processInstanceKey}</li>
            ))}
          </ul>
          <div>
            <Text type="secondary">
              {t(workOnly && batchAction !== 'reject' ? 'approvalCenter.lblWorkComment' : 'approvalCenter.batchCommentLabel')}
              {batchAction === 'reject'
                ? t('approvalCenter.commentRequiredSuffix')
                : t('approvalCenter.commentOptionalSuffix')}
            </Text>
            <TextArea
              rows={3}
              className="mt-1"
              value={batchComment}
              onChange={(e) => setBatchComment(e.target.value)}
              placeholder={
                batchAction === 'reject'
                  ? t('approvalCenter.placeholderReject')
                  : t(workOnly ? 'approvalCenter.placeholderWork' : 'approvalCenter.placeholderApprove')
              }
              maxLength={500}
              showCount
            />
          </div>
        </div>
      </Modal>

      {/* 委托弹窗 */}
      <Modal
        title={t('approvalCenter.delegateTitle')}
        open={!!delegation}
        onOk={submitDelegation}
        onCancel={() => !submitting && setDelegation(null)}
        okText={t('approvalCenter.confirmDelegate')}
        okButtonProps={{ disabled: !delegateToUserId, loading: submitting }}
        cancelText={t('approvalCenter.cancel')}
        destroyOnHidden
      >
        {delegation && (
          <div className="space-y-3">
            <div>
              <Text type="secondary">{t('approvalCenter.lblTask')}</Text>
              <Text strong>{delegation.task.taskName || delegation.task.taskDefinitionKey}</Text>
            </div>
            {(() => {
              const link = getBusinessLink(delegation.task);
              return link ? (
                <div>
                  <Text type="secondary">{t('approvalCenter.lblBusiness')}</Text>
                  <Link href={link.url} className="text-blue-600">{link.label}</Link>
                </div>
              ) : null;
            })()}
            <div>
              <Text type="secondary">{t('approvalCenter.lblDelegateTo')}</Text>
              <TaskRecipientSelect
                placeholder={t('approvalCenter.placeholderSelectDelegate')}
                disabled={submitting}
                value={delegateToUserId}
                onChange={setDelegateToUserId}
              />
            </div>
            <div className="text-xs text-gray-400">
              {t('approvalCenter.delegateHint')}
            </div>
          </div>
        )}
      </Modal>

      {/* 加签弹窗 */}
      <Modal
        title={t('approvalCenter.addApproverTitle')}
        open={!!addApprover}
        onOk={submitAddApprover}
        onCancel={() => !submitting && setAddApprover(null)}
        okText={t('approvalCenter.confirmAddApprover')}
        okButtonProps={{ disabled: !addApproverUserId, loading: submitting }}
        cancelText={t('approvalCenter.cancel')}
        destroyOnHidden
      >
        {addApprover && (
          <div className="space-y-3">
            <div>
              <Text type="secondary">{t('approvalCenter.lblTask')}</Text>
              <Text strong>{addApprover.task.taskName || addApprover.task.taskDefinitionKey}</Text>
            </div>
            {(() => {
              const link = getBusinessLink(addApprover.task);
              return link ? (
                <div>
                  <Text type="secondary">{t('approvalCenter.lblBusiness')}</Text>
                  <Link href={link.url} className="text-blue-600">{link.label}</Link>
                </div>
              ) : null;
            })()}
            <div>
              <Text type="secondary">{t('approvalCenter.lblAddApproverTo')}</Text>
              <TaskRecipientSelect
                placeholder={t('approvalCenter.placeholderSelectAddApprover')}
                disabled={submitting}
                value={addApproverUserId}
                onChange={setAddApproverUserId}
              />
            </div>
            <div className="text-xs text-gray-400">
              {t('approvalCenter.addApproverHint')}
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
