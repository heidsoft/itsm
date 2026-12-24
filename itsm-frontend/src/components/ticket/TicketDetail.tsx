'use client';

/**
 * 工单详情组件
 * 从 tickets/[ticketId]/page.tsx 抽取，与 IncidentDetail/ProblemDetail/ChangeDetail 域组件模式对齐
 * 包含：基本信息、SLA、审批/拒绝/分配/编辑/抄送/删除操作、详情 Tabs（评论/附件/审批链/历史/关联）
 */

import React, { useState, useEffect, useCallback, useRef } from 'react';
import { useParams } from 'next/navigation';
import { TicketApi, type EscalateTicketRequest, type TicketConfigurationItem, type TicketSLAInfo } from '@/lib/api/ticket-api';
import { TicketStatus, TicketPriority } from '@/constants/taxonomy';
import { TicketApprovalApi } from '@/lib/api/ticket-approval-api';
import type { TicketWorkflowState } from '@/types/ticket-workflow';
import { TicketWorkflowStateApi } from '@/lib/api/ticket-workflow-state-api';
import { TicketTypeApi } from '@/lib/api/ticketTypeApi';
import type { Ticket } from '@/lib/api/api-config';
import type { User } from '@/lib/api/user-api';
import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';
import { useUserListQuery } from '@/lib/hooks/useUserListQuery';
import {
  ArrowLeft,
  AlertCircle,
  XCircle,
  UserCheck,
  Edit,
  Save,
  X,
  Trash2,
  Check,
  XIcon,
  Users,
} from 'lucide-react';
import Link from 'next/link';
import {
  Button,
  Card,
  Typography,
  App,
  Badge,
  Tag,
  Descriptions,
  Space,
  Modal,
  Alert,
  Form,
  Select,
  Input,
  Tabs,
  Skeleton,
  List,
  Empty,
} from 'antd';
import { useAuthStore } from '@/lib/store/auth-store';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { useErrorHandler } from '@/lib/hooks/useErrorHandler';
import { displayUserName, formatDateTime } from '@/lib/formatters';
import { SafeTextBlock } from '@/components/common/SafeContent';
import { AISuggestionPanel } from '@/components/business/AISuggestionPanel';
import { AIInvestigationPanel } from '@/components/ticket/AIInvestigationPanel';
import { WorkflowProgressCard } from '@/components/business/WorkflowProgressCard';
import {
  isValidTransition,
  getAllowedTransitions,
  isFinalStatus,
} from '@/lib/utils/workflow-state-machine';
import {
  CommentPanel,
  AttachmentPanel,
  HistoryTimeline,
  ApprovalWorkflowPanel,
  ticketCommentAdapter,
  ticketAttachmentAdapter,
  fetchAuditLogHistory,
} from '@/components/business/detail-tabs';
import { RelationPanel } from '@/components/ticket-relations/RelationPanel';
import {
  MessageSquare,
  Paperclip,
  History as HistoryIcon,
  GitBranch,
  Link2,
  Info,
  ArrowUpCircle,
} from 'lucide-react';
import { useI18n } from '@/lib/i18n/useI18n';
import { PERM } from '@/lib/permissions';

const { Title, Text } = Typography;
const { TextArea } = Input;

// 状态映射配置接口
interface StatusConfig {
  text: string;
  status: 'success' | 'processing' | 'default' | 'error' | 'warning';
}

// 优先级映射配置接口
interface PriorityConfig {
  label: string;
  color?: string;
}

// 处理人下拉项：label 是带部门 Tag 的 React 节点，无法直接做字符串匹配，
// 因此单独携带可搜索文本供 filterOption 使用。
interface AssigneeOption {
  value: number;
  label: React.ReactNode;
  searchText: string;
}

// 创建状态映射的工厂函数
// 键必须是后端工单状态词表（common/constants.go）的值：
// pending_approval 属于 Change/ServiceRequest 领域，工单永远不会返回它，故不在此列出。
const createStatusMap = (t: (key: string) => string): Record<string, StatusConfig> => ({
  new: { text: t('ticketDetail.statusNew'), status: 'default' },
  open: { text: t('ticketDetail.statusOpen'), status: 'default' },
  in_progress: { text: t('ticketDetail.statusInProgress'), status: 'processing' },
  assigned: { text: t('ticketDetail.statusAssigned'), status: 'processing' },
  pending: { text: t('ticketDetail.statusPending'), status: 'warning' },
  resolved: { text: t('ticketDetail.statusResolved'), status: 'success' },
  closed: { text: t('ticketDetail.statusClosed'), status: 'default' },
  cancelled: { text: t('ticketDetail.statusCancelled'), status: 'error' },
  rejected: { text: t('ticketDetail.statusRejected'), status: 'error' },
  approved: { text: t('ticketDetail.statusApproved'), status: 'success' },
});

// 创建优先级映射的工厂函数
const createPriorityMap = (t: (key: string) => string): Record<string, string> => ({
  critical: t('ticketDetail.priorityCritical'),
  urgent: t('ticketDetail.priorityUrgent'),
  high: t('ticketDetail.priorityHigh'),
  medium: t('ticketDetail.priorityMedium'),
  low: t('ticketDetail.priorityLow'),
});

// 编辑弹窗的表单模型：只有这四项可编辑，提交时并入 UpdateTicketRequest
interface TicketEditFormValues {
  title: string;
  description: string;
  priority: TicketPriority;
  status: TicketStatus;
}

// 词表唯一来源 = @/constants/taxonomy（对齐后端状态机），不再手写字面量数组
const toTicketPriority = (value: string): TicketPriority =>
  (Object.values(TicketPriority) as string[]).includes(value)
    ? (value as TicketPriority)
    : TicketPriority.MEDIUM;

// 后端内部生成的 formFields（如 A2UI 智能提单的 aiTicketType）没有租户工单类型
// schema，键名与取值都是内部枚举。展示层必须本地化，不能直出 "aiTicketType: hardware"。
const INTERNAL_FORM_FIELD_LABELS: Record<string, string> = {
  aiTicketType: 'AI 工单类型',
};

const INTERNAL_FORM_FIELD_VALUE_LABELS: Record<string, Record<string, string>> = {
  aiTicketType: {
    hardware: '硬件',
    software: '软件',
    network: '网络',
    access: '权限申请',
    service_request: '服务请求',
    problem: '问题',
    change: '变更',
    other: '其他',
  },
};

// 把任意 formFields 值渲染为只读文案。避免对 object / array 直接 toString 产生 [object Object]
const renderFormFieldValue = (value: unknown): React.ReactNode => {
  if (value === null || value === undefined || value === '') {
    return <Text type="secondary">-</Text>;
  }
  if (typeof value === 'string') {
    return value;
  }
  if (typeof value === 'number' || typeof value === 'boolean') {
    return String(value);
  }
  if (Array.isArray(value)) {
    return value.map(item => (typeof item === 'object' ? JSON.stringify(item) : String(item))).join(', ');
  }
  if (typeof value === 'object') {
    try {
      return JSON.stringify(value);
    } catch {
      return '-';
    }
  }
  return String(value);
};

const TicketDetail: React.FC<{ id?: string }> = ({ id: propId }) => {
  const params = useParams();
  const { message: antMessage } = App.useApp();
  const { t } = useI18n();
  const { user: currentUser } = useAuthStore();
  const { hasPermission } = usePermissions();
  const { handleError } = useErrorHandler();

  // 创建基于翻译的状态和优先级映射
  const statusMap = createStatusMap(t);
  const priorityMap = createPriorityMap(t);
  const getPriorityText = (priority: string): string => {
    return priorityMap[priority] || priority;
  };

  const [ticket, setTicket] = useState<Ticket | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [assignModalVisible, setAssignModalVisible] = useState(false);
  const [editModalVisible, setEditModalVisible] = useState(false);
  // 编辑保存重入守卫：ref 关闭「同一帧双击」的竞态窗口，editing 驱动按钮 loading。
  // 请求带 version 乐观锁，重复提交会让第二次请求 409「已被修改」，误导用户以为保存失败。
  const [editing, setEditing] = useState(false);
  const editInFlightRef = useRef(false);
  const [ccModalVisible, setCCModalVisible] = useState(false);
  const [deleteModalVisible, setDeleteModalVisible] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [assigning, setAssigning] = useState(false);
  const [ccing, setCCing] = useState(false);
  const [approving, setApproving] = useState(false);
  const [rejecting, setRejecting] = useState(false);
  // 审批/驳回走 BPMN bridge：保留原 handleApprove/handleReject 触点，但改为打开评论 modal
  // 并改调 TicketApprovalApi.submitApproval（其底层即 /api/v1/tickets/workflow/approve），
  // 避免旧 updateTicketStatus(ticketId,'approved') 直接改 ticket.status 造成的双轨分叉。
  const [approvalModalVisible, setApprovalModalVisible] = useState(false);
  const [approvalAction, setApprovalAction] = useState<'approve' | 'reject'>('approve');
  // 升级：后端 POST /tickets/:id/escalate 早已注册（ticket:escalate 权限），
  // 2026-10-14 前前端无入口，escalateTicket API 零调用。
  const [escalateModalVisible, setEscalateModalVisible] = useState(false);
  const [escalating, setEscalating] = useState(false);
  const [escalateForm] = Form.useForm();

  // 流程流转动作（接单 / 解决 / 关闭）由后端 state-v2 的 availableActions 驱动。
  // 只按权限码渲染会让「工单状态已推进、流程节点没动」的动作继续亮着；
  // 接口不可用时按 fail-closed 隐藏新动作，不猜状态机。
  // undefined 表示请求中，null 表示读取失败。正常的空动作列表无需重试。
  const [workflowState, setWorkflowState] = useState<TicketWorkflowState | null>();
  const workflowActions: readonly string[] = workflowState?.availableActions ?? [];
  const workflowInFlight = useRef(false);
  const approvalInFlight = useRef(false);
  const [workflowActionSeq, setWorkflowActionSeq] = useState(0);
  const [workflowActionModal, setWorkflowActionModal] = useState<'resolve' | 'close' | null>(null);
  const [workflowActionBusy, setWorkflowActionBusy] = useState(false);
  const [workflowActionForm] = Form.useForm();

  // AI-Native：受影响配置项（工单→CI 反向查询）
  const [cis, setCis] = useState<TicketConfigurationItem[]>([]);
  const [cisLoading, setCisLoading] = useState(false);
  // users / loadingUsers 由 useUserListQuery 提供（带缓存）
  const [slaInfo, setSlaInfo] = useState<TicketSLAInfo | null>(null);
  // 动态表单字段的「字段名 → 标签」映射：formFields 的 key 是工单类型
  // custom_fields 定义的字段名（如 account_type），标签只存在于类型 schema 中。
  const [formFieldLabels, setFormFieldLabels] = useState<Record<string, string>>({});
  const [assignForm] = Form.useForm();
  const [editForm] = Form.useForm();
  const [ccForm] = Form.useForm();
  const [approvalForm] = Form.useForm();

  // 支持通过 props 传入 id，或通过 useParams 获取
  // 既支持数字 ID，也支持业务工单号(例:TKT-202609-000010)。
  // 后端事实（审核核实）：仅 GET /tickets/:id 支持单号 fallback（GetByNumber），
  // 其余端点（status/SLA/CI/cc/escalate/relations/approval）都是 strconv.Atoi 严格
  // 数字解析。因此：详情查询用 rawId（单号/数字均可）；拿到 ticket 后统一用
  // ticket.id（数字）驱动所有下游操作与子组件 props。
  const rawId = (propId ?? (params?.ticketId as string)) || '';
  const parsedId = parseInt(rawId, 10);
  const isNumericId = Number.isFinite(parsedId) && String(parsedId) === rawId;
  // 仅当路由参数是纯数字时才有可用的数字 ID；单号路由在 ticket 加载前为 undefined。
  const numericId: number | undefined = isNumericId && parsedId > 0 ? parsedId : undefined;
  // 详情查询键：数字 ID 或单号（后端 GetTicket 双模式）。
  const ticketKey: number | string = numericId ?? rawId;

  // 判断当前用户是否是工单申请人
  const isRequester = ticket?.requesterId === currentUser?.id;

  // 判断工单是否处于终态（不可再操作）
  const isTicketFinal = ticket ? isFinalStatus(ticket.status as any) : false;

  // 操作按钮按后端 RequirePermission 的真实权限码收口：
  // 报障人（end_user）只持 ticket:read/write/create/update，没有 assign/escalate/
  // delete/approve，此前这些按钮照常渲染，点下去只有 403。
  // 隐藏只负责呈现，授权仍以后端为准（AGENTS「前端不得替代后端授权」）。
  const canUpdateTicket = hasPermission(PERM.ticket.update);
  const canAssignTicket = hasPermission(PERM.ticket.assign);
  const canEscalateTicket = hasPermission(PERM.ticket.escalate);
  const canDeleteTicket = hasPermission(PERM.ticket.delete);
  // 批准/拒绝、抄送是「对这张工单的动作」，后端分别挂在 ticket:approve 与 ticket:assign；
  // workflow:write 的目录语义是流程定义管理（含发布流程模板），一线角色不持它，
  // 此前用它门控会让坐席看得到按钮却必然 403。
  const pendingApprovalId = workflowState?.pendingApprovalId;
  const canApproveTicket = hasPermission(PERM.ticket.approve) && !isRequester && !isTicketFinal &&
    workflowState?.canApprove === true && !!pendingApprovalId;
  // 审批链面板读取 /tickets/approval/records（后端 approval:read）；
  // 只持 ticket:approve 的一线角色能审批但读不了审批链，展示该页签只会得到 403。
  const canViewApprovals = hasPermission(PERM.approval.read);
  const canCcTicket = canAssignTicket;
  // /tickets/workflow/accept|resolve|close 各自的 RequirePermission 权限码；
  // 与后端路由闸门保持一致，避免出现「看得到、点下去必然 403」的按钮。
  const canAcceptTicket = canAssignTicket;
  const canResolveTicket = hasPermission(PERM.ticket.resolve);
  const canCloseTicket = hasPermission(PERM.ticket.close);
  const hasAnyTicketAction =
    canApproveTicket ||
    canAssignTicket ||
    canEscalateTicket ||
    canUpdateTicket ||
    canCcTicket ||
    canDeleteTicket ||
    canAcceptTicket ||
    canResolveTicket ||
    canCloseTicket;

  // 所有下游操作（写操作/子组件/关联面板）统一使用数字 ID。
  // 单号路由下 ticket 加载完成后即有值；加载前子组件隐藏或禁用。
  const resolvedTicketId: number | undefined = numericId ?? (ticket as { id?: number } | null)?.id;

  // 深链 /tickets/1 → /tickets/2 复用同一组件实例：ticketKey 变化时旧请求仍在途，
  // 慢响应会覆盖新工单数据，且 ticket/slaInfo/cis 等 per-id 状态不会自动清空（串页）。
  // 用 generation 守卫：每次 ticketKey 变化先作废旧序号并重置 per-id 状态，
  // 各 fetch 仅在当前序号仍匹配时才写回状态。
  const detailSeqRef = useRef(0);

  // Get ticket details
  const fetchTicket = useCallback(async () => {
    // 同时支持数字 ID 与业务工单号(例:TKT-202609-000010);
    // 仅在完全为空时才拦截,不再做 isNaN 判断。
    if (!ticketKey || (typeof ticketKey === 'number' && ticketKey <= 0)) {
      setError(t('ticketDetail.invalidTicketId'));
      setLoading(false);
      return;
    }

    const seq = detailSeqRef.current;
    try {
      setLoading(true);
      setError(null);
      const data = await TicketApi.getTicket(ticketKey);
      if (seq !== detailSeqRef.current) return;
      setTicket(data as Ticket);
    } catch (error) {
      if (seq !== detailSeqRef.current) return;
      setError(error instanceof Error ? error.message : 'Network error');
    } finally {
      if (seq === detailSeqRef.current) setLoading(false);
    }
  }, [ticketKey]);

  // Get users for assignment（通过 React Query 缓存，避免每次详情页挂载都重新拉取）
  // 通讯录只在真的打开选人弹窗时拉：详情接口已投影处理人/申请人姓名，
  // 无 assign 权限的角色不再因为详情页而全量读取用户目录。
  const usersQuery = useUserListQuery({
    pageSize: BACKEND_MAX_PAGE_SIZE,
    enabled: canAssignTicket && (assignModalVisible || ccModalVisible),
  });
  const users = (usersQuery.data?.items ?? []) as User[];
  const loadingUsers = usersQuery.isLoading;
  const usersUnavailable = usersQuery.isError;

  // Get ticket SLA info
  const fetchSLAInfo = useCallback(async () => {
    // SLA 端点仅接受数字 ID，单号路由需等详情加载后取 ticket.id
    if (!resolvedTicketId) return;
    const seq = detailSeqRef.current;
    try {
      const data = await TicketApi.getTicketSLA(resolvedTicketId);
      if (seq === detailSeqRef.current) setSlaInfo(data);
    } catch (error) {
      // SLA获取失败时不显示SLA信息
      if (seq === detailSeqRef.current) setSlaInfo(null);
    }
  }, [resolvedTicketId]);

  // AI-Native：工单→配置项反向查询（受影响配置项）
  const fetchCIs = useCallback(async () => {
    // CI 查询端点仅接受数字 ID，单号路由需等详情加载后取 ticket.id
    if (!resolvedTicketId) return;
    const seq = detailSeqRef.current;
    setCisLoading(true);
    try {
      const data = await TicketApi.getTicketConfigurationItems(resolvedTicketId);
      if (seq !== detailSeqRef.current) return;
      setCis(Array.isArray(data) ? data : []);
    } catch {
      // CI 查询失败不阻塞工单详情展示
      if (seq === detailSeqRef.current) setCis([]);
    } finally {
      if (seq === detailSeqRef.current) setCisLoading(false);
    }
  }, [resolvedTicketId]);

  // ticketKey 变化（深链切换）：先作废旧请求并清空 per-id 状态，避免串页。
  // 必须放在下面三个数据 effect 之前——effect 按声明顺序执行，重置先于拉取。
  useEffect(() => {
    detailSeqRef.current += 1;
    setTicket(null);
    setSlaInfo(null);
    setCis([]);
    setCisLoading(false);
    setFormFieldLabels({});
    setWorkflowState(undefined);
    setWorkflowActionModal(null);
    setApprovalModalVisible(false);
    setError(null);
  }, [ticketKey]);

  useEffect(() => {
    if (ticketKey) {
      fetchTicket();
    }
  }, [ticketKey]);

  // 每次动作成功后重新拉一次状态机：按钮与流程节点共用后端这一个事实源。
  useEffect(() => {
    setWorkflowState(undefined);
    if (!resolvedTicketId) return;
    let cancelled = false;
    TicketWorkflowStateApi.tryGetWorkflowState(resolvedTicketId).then(state => {
      if (!cancelled) {
        setWorkflowState(state?.ticketId === resolvedTicketId && Array.isArray(state.availableActions)
          ? state : null);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [resolvedTicketId, workflowActionSeq]);

  useEffect(() => {
    if (ticketKey) {
      fetchSLAInfo();
      fetchCIs();
    }
  }, [ticketKey, fetchSLAInfo, fetchCIs]);

  // 动态表单字段的展示标签来自**工单类型 schema**：formFields 的 key 是类型
  // custom_fields 的字段名（如 account_type），直接渲染只会显示原始键名。
  // 这里按 ticketTypeId 拉取类型定义做 name → label 映射；失败或类型缺失时
  // 静默回退原始键名（展示降级，不影响详情可用性）。
  const ticketTypeId = ticket?.ticketTypeId;
  const hasFormFields = !!ticket?.formFields && Object.keys(ticket.formFields).length > 0;
  useEffect(() => {
    if (!ticketTypeId || !hasFormFields) {
      setFormFieldLabels({});
      return;
    }
    let cancelled = false;
    TicketTypeApi.get(ticketTypeId)
      .then(definition => {
        if (cancelled) return;
        const labels: Record<string, string> = {};
        (definition.customFields ?? []).forEach(field => {
          if (field.name) {
            labels[field.name] = field.label || field.name;
          }
        });
        setFormFieldLabels(labels);
      })
      .catch(() => {
        if (!cancelled) {
          setFormFieldLabels({});
        }
      });
    return () => {
      cancelled = true;
    };
  }, [ticketTypeId, hasFormFields]);

  // 用户列表由 useUserListQuery 内部处理挂载与缓存。

  // 审批记录由当前用户的 state-v2 提供。失败时保留意见，不另走状态更新。
  const handleApprovalSubmit = async (values: { comment?: string }) => {
    const isApprove = approvalAction === 'approve';
    if (!resolvedTicketId || !canApproveTicket || !pendingApprovalId || approvalInFlight.current ||
        !workflowActions.includes(isApprove ? 'approve' : 'approve_reject')) return;
    approvalInFlight.current = true;
    const seq = detailSeqRef.current;
    const setBusy = isApprove ? setApproving : setRejecting;
    setBusy(true);
    try {
      await TicketApprovalApi.submitApproval({
        ticketId: resolvedTicketId,
        approvalId: pendingApprovalId,
        action: approvalAction,
        comment: values.comment?.trim() ?? '',
      });
      if (seq !== detailSeqRef.current) return;
      antMessage.success(
        isApprove ? t('ticketDetail.approveSuccess') : t('ticketDetail.rejectSuccess'),
      );
      setApprovalModalVisible(false);
      approvalForm.resetFields();
      refreshWorkflowState();
    } catch (error) {
      handleError(
        error,
        isApprove ? 'approveTicket' : 'rejectTicket',
        isApprove ? t('ticketDetail.approveFailed') : t('ticketDetail.rejectFailed'),
      );
    } finally {
      approvalInFlight.current = false;
      setBusy(false);
    }
  };

  // 打开审批 modal：实际提交走 handleApprovalSubmit -> TicketApprovalApi.submitApproval
  // 走 BPMN bridge 后由后端更新 ticket.status，避免与流程分叉。
  const handleApprove = () => {
    setApprovalAction('approve');
    setApprovalModalVisible(true);
  };

  const handleCCSubmit = async (values: {
    ccUsers: number[];
    comment?: string;
    notifyChannels?: string[];
  }) => {
    try {
      setCCing(true);
      await TicketApi.ccTicket(
        resolvedTicketId!,
        values.ccUsers,
        values.comment,
        values.notifyChannels || ['in_app']
      );
      antMessage.success(t('ticketDetail.ccSuccess'));
      setCCModalVisible(false);
      ccForm.resetFields();
      fetchTicket();
    } catch (error) {
      handleError(error, 'ccTicket', t('ticketDetail.ccFailed'));
    } finally {
      setCCing(false);
    }
  };

  // 打开驳回 modal：实际提交走 handleApprovalSubmit -> TicketApprovalApi.submitApproval
  const handleReject = () => {
    setApprovalAction('reject');
    setApprovalModalVisible(true);
  };

  // Handle assignment
  const handleAssign = () => {
    setAssignModalVisible(true);
  };

  // 升级工单：reason 为后端必填字段
  const handleEscalateSubmit = async (values: { reason: string }) => {
    const reason = values.reason?.trim();
    if (!reason) {
      antMessage.warning(t('ticketDetail.escalateReasonRequired'));
      return;
    }
    try {
      setEscalating(true);
      const payload: EscalateTicketRequest = { reason };
      await TicketApi.escalateTicket(resolvedTicketId!, payload);
      antMessage.success(t('ticketDetail.escalateSuccess'));
      setEscalateModalVisible(false);
      escalateForm.resetFields();
      fetchTicket();
    } catch (error) {
      handleError(error, 'escalateTicket', t('ticketDetail.escalateFailed'));
    } finally {
      setEscalating(false);
    }
  };

  // Handle assignment submit
  const handleAssignSubmit = async (values: { assigneeId: number; comment?: string }) => {
    try {
      setAssigning(true);
      await TicketApi.assignTicket(resolvedTicketId!, values);
      antMessage.success(t('ticketDetail.assignSuccess'));
      setAssignModalVisible(false);
      assignForm.resetFields();
      refreshWorkflowState();
    } catch (error) {
      handleError(error, 'assignTicket', t('ticketDetail.assignFailed'));
    } finally {
      setAssigning(false);
    }
  };

  // 工单主链路动作统一走 /tickets/workflow/*：工单状态、流转记录与 BPMN 待办
  // 在同一事务里提交。动作成功后重新取一次状态机，按钮与流程节点始终同源。
  const refreshWorkflowState = () => {
    setWorkflowState(undefined);
    fetchTicket();
    setWorkflowActionSeq(v => v + 1);
  };

  const handleAcceptTicket = async () => {
    if (!resolvedTicketId || workflowInFlight.current || !canAcceptTicket ||
        !workflowActions.includes('accept')) return;
    workflowInFlight.current = true;
    const seq = detailSeqRef.current;
    setWorkflowActionBusy(true);
    try {
      await TicketApi.acceptTicket(resolvedTicketId);
      if (seq !== detailSeqRef.current) return;
      antMessage.success('接单成功，流程已推进');
      refreshWorkflowState();
    } catch (error) {
      handleError(error, 'acceptTicket', '接单失败');
    } finally {
      workflowInFlight.current = false;
      setWorkflowActionBusy(false);
    }
  };

  const openWorkflowActionModal = (action: 'resolve' | 'close') => {
    workflowActionForm.resetFields();
    setWorkflowActionModal(action);
  };

  const handleWorkflowActionSubmit = async (values: { note?: string }) => {
    if (!resolvedTicketId || !workflowActionModal || workflowInFlight.current ||
        !workflowActions.includes(workflowActionModal) ||
        !(workflowActionModal === 'resolve' ? canResolveTicket : canCloseTicket)) return;
    workflowInFlight.current = true;
    const seq = detailSeqRef.current;
    setWorkflowActionBusy(true);
    try {
      if (workflowActionModal === 'resolve') {
        await TicketApi.resolveTicketWorkflow(resolvedTicketId, {
          resolution: values.note ?? '',
          workNotes: values.note ?? '',
        });
      } else {
        await TicketApi.closeTicketWorkflow(resolvedTicketId, { closeNotes: values.note ?? '' });
      }
      if (seq !== detailSeqRef.current) return;
      antMessage.success(
        workflowActionModal === 'resolve' ? '工单已解决，流程已推进' : '工单已关闭，流程已结束'
      );
      setWorkflowActionModal(null);
      refreshWorkflowState();
    } catch (error) {
      handleError(error, 'ticketWorkflowAction', '操作失败');
    } finally {
      workflowInFlight.current = false;
      setWorkflowActionBusy(false);
    }
  };

  // Handle edit
  const handleUpdate = () => {
    if (ticket) {
      editForm.setFieldsValue({
        title: ticket.title,
        description: ticket.description,
        priority: ticket.priority,
        status: ticket.status,
      });
      setEditModalVisible(true);
    }
  };

  // Handle edit submit
  const handleEditSubmit = async (values: TicketEditFormValues) => {
    // 双击守卫：必须在任何 await 之前同步置位，否则两次点击都能越过 ref。
    if (editInFlightRef.current) return;
    editInFlightRef.current = true;
    setEditing(true);
    try {
      // 状态转换验证
      if (values.status && ticket?.status && values.status !== ticket.status) {
        if (!isValidTransition(ticket.status as any, values.status as any)) {
          antMessage.error(
            `不允许从 "${statusMap[ticket.status]?.text || ticket.status}" 转换到 "${statusMap[values.status]?.text || values.status}"`
          );
          return;
        }
      }

      // 添加版本号用于乐观锁
      const updatePayload = {
        ...values,
        version: ticket?.version,
      };

      await TicketApi.updateTicket(resolvedTicketId!, updatePayload);
      antMessage.success(t('ticketDetail.editSuccess'));
      setEditModalVisible(false);
      fetchTicket();
    } catch (error) {
      handleError(error, 'updateTicket', t('ticketDetail.editFailed'));
    } finally {
      editInFlightRef.current = false;
      setEditing(false);
    }
  };

  // Handle delete click
  const handleDeleteClick = () => {
    setDeleteModalVisible(true);
  };

  // Handle delete confirm
  const handleDeleteConfirm = async () => {
    try {
      setDeleting(true);
      await TicketApi.deleteTicket(resolvedTicketId!);
      antMessage.success(t('ticketDetail.deleteSuccess'));
      setDeleteModalVisible(false);
      // Navigate back to ticket list
      window.location.href = '/tickets';
    } catch (error) {
      handleError(error, 'deleteTicket', t('ticketDetail.deleteFailed'));
    } finally {
      setDeleting(false);
    }
  };

  // 工单操作快捷键：Alt+R 刷新，Alt+E 编辑，Esc 关闭当前弹窗。
  useEffect(() => {
    const handleShortcut = (event: KeyboardEvent) => {
      const target = event.target as HTMLElement | null;
      if (target?.closest('input, textarea, select, [contenteditable="true"]')) return;

      if (event.key === 'Escape') {
        setAssignModalVisible(false);
        setEditModalVisible(false);
        setCCModalVisible(false);
        setDeleteModalVisible(false);
        return;
      }
      if (!event.altKey) return;
      if (event.key.toLowerCase() === 'r') {
        event.preventDefault();
        fetchTicket();
      } else if (event.key.toLowerCase() === 'e' && ticket && !isTicketFinal) {
        event.preventDefault();
        editForm.setFieldsValue({
          title: ticket.title,
          description: ticket.description,
          priority: ticket.priority,
          status: ticket.status,
        });
        setEditModalVisible(true);
      }
    };

    window.addEventListener('keydown', handleShortcut);
    return () => window.removeEventListener('keydown', handleShortcut);
  }, [editForm, fetchTicket, isTicketFinal, ticket]);

  if (loading) {
    return (
      <div className="p-6">
        <Card>
          <Skeleton active title={{ width: '45%' }} paragraph={{ rows: 10 }} />
        </Card>
      </div>
    );
  }

  if (error) {
    return (
      <div className="p-6">
        <Card>
          <div className="text-center py-8">
            <AlertCircle className="w-12 h-12 text-red-500 mx-auto mb-4" />
            <Title level={4} className="text-red-600 mb-2">
              {t('ticketDetail.loadFailed')}
            </Title>
            <Text type="secondary">{error}</Text>
            <div className="mt-4">
              <Button type="primary" onClick={fetchTicket}>
                {t('ticketDetail.retry')}
              </Button>
            </div>
          </div>
        </Card>
      </div>
    );
  }

  if (!ticket) {
    return (
      <div className="p-6">
        <Card>
          <div className="text-center py-8">
            <XCircle className="w-12 h-12 text-gray-400 mx-auto mb-4" />
            <Title level={4} className="text-gray-600 mb-2">
              {t('ticketDetail.notFound')}
            </Title>
            <Text type="secondary">{t('ticketDetail.notFoundDesc')}</Text>
            <div className="mt-4">
              <Link href="/tickets">
                <Button type="primary">{t('ticketDetail.backToList')}</Button>
              </Link>
            </div>
          </div>
        </Card>
      </div>
    );
  }

  return (
    <div className="p-4 sm:p-6">
      {/* Page header */}
      <div className="mb-6">
        <div className="flex flex-col gap-4 lg:flex-row lg:items-center lg:justify-between mb-4">
          <div className="flex min-w-0 items-start sm:items-center space-x-2 sm:space-x-4">
            <Link href="/tickets">
              <Button icon={<ArrowLeft />} type="text">
                {t('common.back')}
              </Button>
            </Link>
            <div className="min-w-0">
              <Title level={2} className="!mb-1 !text-gray-900">
                {t('ticketDetail.title')} #{ticket.id}
              </Title>
              <Text type="secondary" className="block truncate">{ticket.title}</Text>
            </div>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Badge
              status={statusMap[ticket.status]?.status || 'default'}
              text={statusMap[ticket.status]?.text || ticket.status}
            />
            <Tag
              color={
                ticket.priority === 'high'
                  ? 'red'
                  : ticket.priority === 'medium'
                    ? 'orange'
                    : 'green'
              }
            >
              {getPriorityText(ticket.priority)}
            </Tag>
          </div>
        </div>
      </div>

      {/* AI Suggestion Panel */}
      {ticket && (
        <AISuggestionPanel
          title={ticket.title}
          description={ticket.description}
          // 带 ticketId：后端按工单幂等，同一工单只分析一次，
          // 重复进入详情页不会重复调用模型、分类也不再漂移（prod 实测 F2）。
          ticketId={resolvedTicketId ? Number(resolvedTicketId) : undefined}
          onAccept={async suggestion => {
            // 采纳必须真正落库（updateTicket 写入建议的 category + priority），只打开编辑弹窗不算采纳。
            // 只比对 priority：后端 TicketResponse 不回传 category（写入口有、读出口无），
            // ticket.category 恒为 undefined，比对它等于永不相等。
            if (suggestion.priority === ticket.priority) {
              antMessage.info('AI建议与当前优先级一致，无需更新');
              return;
            }
            try {
              const updated = await TicketApi.updateTicket(resolvedTicketId!, {
                category: suggestion.category,
                priority: toTicketPriority(suggestion.priority),
                version: ticket.version,
              });
              antMessage.success(
                `已采纳AI建议：分类 ${suggestion.category}，优先级 ${suggestion.priority}`,
              );
              // Update local state immediately with the server response, then refetch in background
              if (updated.id) {
                setTicket(prev => (prev ? {...prev, ...updated} : prev));
              }
              await fetchTicket();
            } catch (err) {
              handleError(err, 'applyAISuggestion', '采纳建议失败');
            }
          }}
        />
      )}

      {/* AI 调查编排：显式触发的只读调查链（triage→KB→CMDB→综合）。
          ai:read 才展示；后端仍强制 ai:read + ticket:read 双权限授权，
          前端显隐只是展示层。 */}
      {ticket && resolvedTicketId && hasPermission(PERM.ai.read) && (
        <div style={{ marginTop: 16 }}>
          <AIInvestigationPanel
            ticketId={Number(resolvedTicketId)}
            ticketTitle={ticket.title}
          />
        </div>
      )}

      {/* AI-Native：受影响配置项（工单→CI 反向查询，复用本体链路外键） */}
      <Card
        className="rounded-lg shadow-sm border border-gray-200"
        title={
          <Space>
            <Tag color="purple">AI-Native</Tag>
            <span>受影响配置项</span>
            {cis.length > 0 && <Tag>{cis.length}</Tag>}
          </Space>
        }
      >
        {cisLoading ? (
          <Skeleton active paragraph={{ rows: 2 }} />
        ) : cis.length === 0 ? (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description="该工单尚未关联配置项"
          />
        ) : (
          <List
            size="small"
            dataSource={cis}
            renderItem={(ci) => (
              <List.Item
                actions={[
                  <Link key="open" href={`/cmdb/cis/${ci.id}`}>
                    查看
                  </Link>,
                ]}
              >
                <List.Item.Meta
                  title={
                    <Space>
                      <Link href={`/cmdb/cis/${ci.id}`}>{ci.name}</Link>
                      <Tag color="blue">{ci.ciType}</Tag>
                    </Space>
                  }
                  description={
                    <Space size={4} wrap>
                      <Text type="secondary">#{ci.id}</Text>
                      {ci.serialNumber ? <Text type="secondary">SN: {ci.serialNumber}</Text> : null}
                      <Tag color={ci.status === 'active' ? 'green' : 'default'}>{ci.status}</Tag>
                    </Space>
                  }
                />
              </List.Item>
            )}
          />
        )}
      </Card>

      <Card className="rounded-lg shadow-sm border border-gray-200">
        <Space orientation="vertical" size={16} style={{ width: '100%' }}>
          <Descriptions column={2} bordered size="middle">
            <Descriptions.Item label={t('ticketDetail.labelTitle')}>{ticket.title}</Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelNumber')}>{ticket.ticketNumber || '-'}</Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelStatus')}>{statusMap[ticket.status]?.text || ticket.status}</Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelPriority')}>{getPriorityText(ticket.priority)}</Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelCreatedAt')}>{formatDateTime(ticket.createdAt)}</Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelUpdatedAt')}>{formatDateTime(ticket.updatedAt)}</Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelAssignee')}>
              {displayUserName(ticket.assigneeName, ticket.assigneeId, t('ticketDetail.unassigned'))}
            </Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelRequester')}>
              {displayUserName(ticket.requesterName, ticket.requesterId, '-')}
            </Descriptions.Item>
            <Descriptions.Item label={t('ticketDetail.labelDescription')} span={2}>
              <SafeTextBlock content={ticket.description} fallback={t('ticketDetail.labelNoDescription')} />
            </Descriptions.Item>
          </Descriptions>

          {/* 动态表单字段（来自 tenant 工单类型配置） */}
          {ticket.formFields && Object.keys(ticket.formFields).length > 0 && (
            <Card size="small" title={t('ticketDetail.formFields') || '动态表单字段'} className="mt-2">
              <Descriptions column={2} bordered size="small">
                {Object.entries(ticket.formFields).map(([key, value]) => (
                  <Descriptions.Item
                    key={key}
                    label={formFieldLabels[key] ?? INTERNAL_FORM_FIELD_LABELS[key] ?? key}
                  >
                    {typeof value === 'string'
                      ? (INTERNAL_FORM_FIELD_VALUE_LABELS[key]?.[value] ??
                        renderFormFieldValue(value))
                      : renderFormFieldValue(value)}
                  </Descriptions.Item>
                ))}
              </Descriptions>
            </Card>
          )}

          {/* SLA Information */}
          {slaInfo && slaInfo.slaDefinitionId > 0 && (
            <Card size="small" title={t('ticketDetail.slaInfo')} className="mt-4">
              <Space orientation="vertical" style={{ width: '100%' }}>
                <div className="flex justify-between">
                  <Text type="secondary">{t('ticketDetail.slaDefinition')}:</Text>
                  <Tag
                    color={
                      slaInfo.isResponseBreached || slaInfo.isResolutionBreached ? 'red' : 'blue'
                    }
                  >
                    {slaInfo.slaDefinitionName || '-'}
                  </Tag>
                </div>
                <div className="flex justify-between">
                  <Text type="secondary">{t('ticketDetail.responseDeadline')}:</Text>
                  <Text type={slaInfo.isResponseBreached ? 'danger' : undefined}>
                    {formatDateTime(slaInfo.responseDeadline) || '-'}
                    {slaInfo.isResponseBreached && ` (${t('ticketDetail.responseTimeout')})`}
                  </Text>
                </div>
                <div className="flex justify-between">
                  <Text type="secondary">{t('ticketDetail.resolutionDeadline')}:</Text>
                  <Text type={slaInfo.isResolutionBreached ? 'danger' : undefined}>
                    {formatDateTime(slaInfo.resolutionDeadline) || '-'}
                    {slaInfo.isResolutionBreached && ` (${t('ticketDetail.resolutionTimeout')})`}
                  </Text>
                </div>
                {(slaInfo.isResponseBreached || slaInfo.isResolutionBreached) && (
                  <Tag color="red">{t('ticketDetail.slaBreached')}</Tag>
                )}
              </Space>
            </Card>
          )}

          {workflowState?.bpmnProcessState?.bpmnStatus === 'suspended' && (
            <Alert
              type="warning"
              showIcon
              title="关联流程已挂起"
              description={
                <Space orientation="vertical">
                  <span>{workflowState.bpmnProcessState.suspendedReason || '未填写挂起原因'}</span>
                  {hasPermission(PERM.bpmn.write) ? (
                    <Link href="/workflow/instances">
                      前往流程实例管理恢复流程（{workflowState.bpmnProcessState.processInstanceId}）
                    </Link>
                  ) : (
                    <span>请联系流程管理员恢复流程。</span>
                  )}
                </Space>
              }
              action={
                <Button size="small" onClick={() => setWorkflowActionSeq(value => value + 1)}>
                  刷新流程状态
                </Button>
              }
            />
          )}
          {workflowState === null && !isTicketFinal &&
            (canAcceptTicket || canResolveTicket || canCloseTicket || hasPermission(PERM.ticket.approve)) && (
              <Alert
                type="warning"
                showIcon
                title={t('ticketDetail.workflowUnavailable')}
                action={
                  <Button size="small" onClick={() => setWorkflowActionSeq(value => value + 1)}>
                    {t('ticketDetail.retryWorkflow')}
                  </Button>
                }
              />
            )}
          {hasAnyTicketAction && (
            <Space>
              {canApproveTicket && workflowActions.includes('approve') && (
                <Button
                  type="primary"
                  icon={<Check size={16} />}
                  onClick={handleApprove}
                  loading={approving}
                >
                  {t('ticketDetail.approve')}
                </Button>
              )}
              {canApproveTicket && workflowActions.includes('approve_reject') && (
                <Button
                  danger
                  icon={<XIcon size={16} />}
                  onClick={handleReject}
                  loading={rejecting}
                >
                  {t('ticketDetail.reject')}
                </Button>
              )}
              {workflowActions.includes('accept') && canAcceptTicket && (
                <Button
                  type="primary"
                  icon={<Check size={16} />}
                  onClick={handleAcceptTicket}
                  loading={workflowActionBusy}
                  disabled={isTicketFinal}
                >
                  接单
                </Button>
              )}
              {workflowActions.includes('resolve') && canResolveTicket && (
                <Button
                  icon={<Check size={16} />}
                  onClick={() => openWorkflowActionModal('resolve')}
                  disabled={isTicketFinal}
                >
                  解决
                </Button>
              )}
              {workflowActions.includes('close') && canCloseTicket && (
                <Button
                  onClick={() => openWorkflowActionModal('close')}
                  disabled={isTicketFinal}
                >
                  关闭
                </Button>
              )}
              {canAssignTicket && (
                <Button
                  icon={<UserCheck size={16} />}
                  onClick={handleAssign}
                  disabled={isTicketFinal}
                  title={isTicketFinal ? t('ticketDetail.ticketFinalNoAssign') : ''}
                >
                  {t('ticketDetail.assign')}
                </Button>
              )}
              {canEscalateTicket && (
                <Button
                  icon={<ArrowUpCircle size={16} />}
                  onClick={() => setEscalateModalVisible(true)}
                  disabled={isTicketFinal}
                  title={isTicketFinal ? t('ticketDetail.escalateFinalHint') : t('ticketDetail.escalateHint')}
                >
                  {t('ticketDetail.escalate')}
                </Button>
              )}
              {canUpdateTicket && (
                <Button
                  icon={<Edit size={16} />}
                  onClick={handleUpdate}
                  disabled={isTicketFinal}
                  title={isTicketFinal ? t('ticketDetail.ticketFinalNoEdit') : ''}
                >
                  {t('common.edit')}
                </Button>
              )}
              {canCcTicket && (
                <Button
                  icon={<Users size={16} />}
                  onClick={() => setCCModalVisible(true)}
                  disabled={isTicketFinal}
                  title={isTicketFinal ? t('ticketDetail.ticketFinalNoCc') : ''}
                >
                  {t('ticketDetail.cc')}
                </Button>
              )}
              {canDeleteTicket && (
                <Button danger icon={<Trash2 size={16} />} onClick={handleDeleteClick}>
                  {t('common.delete')}
                </Button>
              )}
            </Space>
          )}

          {isTicketFinal && (
            <Text type="secondary" className="block mt-2">
              {t('ticketDetail.ticketFinalHint')}
            </Text>
          )}

          {isRequester && !isTicketFinal && (
            <Text type="secondary" className="block mt-2">
              {t('ticketDetail.requesterCannotApprove')}
            </Text>
          )}

          {!isRequester && !isTicketFinal && hasAnyTicketAction && (
            <Text type="secondary">{t('ticketDetail.fullOperationSupport')}</Text>
          )}

          {!hasAnyTicketAction && (
            <Text type="secondary" className="block mt-2">
              {t('ticketDetail.readonlyForViewer')}
            </Text>
          )}
        </Space>

        {/* 流转动作：解决 / 关闭。接单无需附加信息，直接提交。 */}
        <Modal
          title={workflowActionModal === 'resolve' ? '解决工单' : '关闭工单'}
          open={workflowActionModal !== null}
          onCancel={() => setWorkflowActionModal(null)}
          footer={null}
        >
          <Form form={workflowActionForm} layout="vertical" onFinish={handleWorkflowActionSubmit}>
            <Form.Item
              name="note"
              label={workflowActionModal === 'resolve' ? '解决方案 / 工作记录' : '关闭说明（可选）'}
              rules={
                workflowActionModal === 'resolve'
                  ? [{ required: true, whitespace: true, message: '请填写解决方案' }]
                  : []
              }
            >
              <TextArea rows={3} maxLength={1000} showCount />
            </Form.Item>
            <Form.Item style={{ marginBottom: 0 }}>
              <Space>
                <Button type="primary" htmlType="submit" loading={workflowActionBusy}>
                  确认
                </Button>
                <Button onClick={() => setWorkflowActionModal(null)}>取消</Button>
              </Space>
            </Form.Item>
          </Form>
        </Modal>

        {/* Assignment Modal */}
        <Modal
          title={
            <Space>
              <UserCheck className="w-5 h-5 text-blue-600" />
              {t('ticketDetail.assignTitle')}
            </Space>
          }
          open={assignModalVisible}
          onCancel={() => {
            setAssignModalVisible(false);
            assignForm.resetFields();
          }}
          footer={null}
          width={500}
        >
          <Form form={assignForm} layout="vertical" onFinish={handleAssignSubmit}>
            {usersUnavailable && (
              <Alert type="warning" showIcon className="mb-4" title={t('ticketDetail.usersUnavailable')} />
            )}
            <Form.Item
              label={t('ticketDetail.assignTo')}
              name="assigneeId"
              rules={[{ required: true, message: t('ticketDetail.assigneeRequired') }]}
            >
              <Select<number, AssigneeOption>
                placeholder={t('ticketDetail.selectAssignee')}
                loading={loadingUsers}
                showSearch
                filterOption={(input, option) =>
                  (option?.searchText ?? '').includes(input.toLowerCase())
                }
                options={users.map(user => ({
                  value: user.id,
                  label: (
                    <Space>
                      <span>{user.name}</span>
                      <Text type="secondary" className="text-xs">
                        ({user.username})
                      </Text>
                      {user.department && <Tag color="blue">{user.department}</Tag>}
                    </Space>
                  ),
                  searchText: `${user.name ?? ''} ${user.username ?? ''} ${user.department ?? ''}`.toLowerCase(),
                }))}
              />
            </Form.Item>
            <Form.Item label={t('ticketDetail.remark')} name="comment">
              <TextArea rows={3} placeholder={t('ticketDetail.assignRemarkPlaceholder')} maxLength={500} showCount />
            </Form.Item>
            <Form.Item className="mb-0">
              <Space className="w-full justify-end">
                <Button
                  icon={<X />}
                  onClick={() => {
                    setAssignModalVisible(false);
                    assignForm.resetFields();
                  }}
                >
                  {t('common.cancel')}
                </Button>
                <Button type="primary" htmlType="submit" icon={<Save />} loading={assigning}>
                  {t('ticketDetail.confirmAssign')}
                </Button>
              </Space>
            </Form.Item>
          </Form>
        </Modal>

        {/* Edit Modal */}
        <Modal
          title={
            <Space>
              <Edit className="w-5 h-5 text-green-600" />
              {t('ticketDetail.editTitle')}
            </Space>
          }
          open={editModalVisible}
          onCancel={() => {
            setEditModalVisible(false);
            editForm.resetFields();
          }}
          footer={null}
          width={600}
        >
          <Form form={editForm} layout="vertical" onFinish={handleEditSubmit}>
            <Form.Item
              label={t('ticketDetail.ticketTitle')}
              name="title"
              rules={[
                { required: true, message: t('ticketDetail.ticketTitleRequired') },
                { max: 100, message: t('ticketDetail.ticketTitleMaxLength') },
              ]}
            >
              <Input placeholder={t('ticketDetail.ticketTitlePlaceholder')} />
            </Form.Item>
            <Form.Item
              label={t('ticketDetail.ticketDescription')}
              name="description"
              rules={[
                { required: true, message: t('ticketDetail.ticketDescriptionRequired') },
                { max: 2000, message: t('ticketDetail.ticketDescriptionMaxLength') },
              ]}
            >
              <TextArea rows={6} placeholder={t('ticketDetail.ticketDescriptionPlaceholder')} showCount maxLength={2000} />
            </Form.Item>
            <div className="grid grid-cols-2 gap-4">
              <Form.Item
                label={t('ticketDetail.priority')}
                name="priority"
                rules={[{ required: true, message: t('ticketDetail.priorityRequired') }]}
              >
                <Select
                  placeholder={t('ticketDetail.selectPriority')}
                  options={[
                    {
                      value: 'low',
                      label: (
                        <>
                          <Tag color="green">{t('ticketDetail.priorityLow')}</Tag>
                        </>
                      ),
                    },
                    {
                      value: 'medium',
                      label: (
                        <>
                          <Tag color="orange">{t('ticketDetail.priorityMedium')}</Tag>
                        </>
                      ),
                    },
                    {
                      value: 'high',
                      label: (
                        <>
                          <Tag color="red">{t('ticketDetail.priorityHigh')}</Tag>
                        </>
                      ),
                    },
                  ]}
                />
              </Form.Item>
              <Form.Item
                label={t('ticketDetail.status')}
                name="status"
                rules={[{ required: true, message: t('ticketDetail.statusRequired') }]}
                extra={ticket ? `${t('ticketDetail.currentStatus')}: ${statusMap[ticket.status]?.text || ticket.status}` : ''}
              >
                <Select
                  placeholder={t('ticketDetail.selectStatus')}
                  options={Object.entries(statusMap).map(([value, cfg]) => ({
                    value,
                    label: cfg.text,
                  }))}
                />
              </Form.Item>
            </div>
            <Form.Item className="mb-0">
              <Space className="w-full justify-end">
                <Button
                  icon={<X />}
                  onClick={() => {
                    setEditModalVisible(false);
                    editForm.resetFields();
                  }}
                >
                  {t('common.cancel')}
                </Button>
                <Button
                  type="primary"
                  htmlType="submit"
                  icon={<Save />}
                  loading={editing}
                  disabled={editing}
                >
                  {t('ticketDetail.saveChanges')}
                </Button>
              </Space>
            </Form.Item>
          </Form>
        </Modal>

        {/* Approval / Reject Modal — 走 BPMN bridge */}
        <Modal
          title={
            <Space>
              {approvalAction === 'approve' ? (
                <UserCheck className="w-5 h-5 text-green-600" />
              ) : (
                <XCircle className="w-5 h-5 text-red-600" />
              )}
              {approvalAction === 'approve'
                ? t('ticketDetail.approve') || '审批通过'
                : t('ticketDetail.reject') || '审批驳回'}
            </Space>
          }
          open={approvalModalVisible}
          onCancel={() => {
            setApprovalModalVisible(false);
            approvalForm.resetFields();
          }}
          footer={null}
          width={480}
        >
          <Form form={approvalForm} layout="vertical" onFinish={handleApprovalSubmit}>
            <Form.Item
              label={t('ticketDetail.remark') || '备注'}
              name="comment"
              rules={[
                {
                  required: approvalAction === 'reject',
                  whitespace: approvalAction === 'reject',
                  message:
                    approvalAction === 'reject'
                      ? t('ticketDetail.rejectReason')
                      : undefined,
                },
              ]}
            >
              <TextArea
                rows={3}
                placeholder={
                  approvalAction === 'approve'
                    ? t('ticketDetail.approvalComment')
                    : t('ticketDetail.rejectReason')
                }
                maxLength={500}
                showCount
              />
            </Form.Item>
            <Form.Item className="mb-0">
              <Space className="w-full justify-end">
                <Button
                  icon={<X />}
                  onClick={() => {
                    setApprovalModalVisible(false);
                    approvalForm.resetFields();
                  }}
                >
                  {t('common.cancel')}
                </Button>
                <Button
                  type="primary"
                  danger={approvalAction === 'reject'}
                  htmlType="submit"
                  icon={approvalAction === 'approve' ? <Check /> : <XIcon />}
                  loading={approvalAction === 'approve' ? approving : rejecting}
                >
                  {approvalAction === 'approve'
                    ? t('ticketDetail.confirmApprove')
                    : t('ticketDetail.confirmReject')}
                </Button>
              </Space>
            </Form.Item>
          </Form>
        </Modal>

        {/* CC Modal */}
        <Modal
          title={
            <Space>
              <Users className="w-5 h-5 text-blue-600" />
              {t('ticketDetail.ccTitle')}
            </Space>
          }
          open={ccModalVisible}
          onCancel={() => {
            setCCModalVisible(false);
            ccForm.resetFields();
          }}
          footer={null}
          width={520}
        >
          <Form
            form={ccForm}
            layout="vertical"
            initialValues={{ notifyChannels: ['in_app'] }}
            onFinish={handleCCSubmit}
          >
            {usersUnavailable && (
              <Alert type="warning" showIcon className="mb-4" title={t('ticketDetail.usersUnavailable')} />
            )}
            <Form.Item
              label={t('ticketDetail.ccTo')}
              name="ccUsers"
              rules={[{ required: true, message: t('ticketDetail.ccUsersRequired') }]}
            >
              <Select
                mode="multiple"
                placeholder={t('ticketDetail.selectCcUsers')}
                loading={loadingUsers}
                showSearch
                optionFilterProp="label"
                options={users.map(user => ({
                  value: user.id,
                  label: `${user.name || user.username}${user.department ? ` (${user.department})` : ''}`,
                }))}
              />
            </Form.Item>
            <Form.Item label={t('ticketDetail.notifyChannels')} name="notifyChannels">
              <Select
                mode="multiple"
                placeholder={t('ticketDetail.selectNotifyChannels')}
                options={[
                  { value: 'in_app', label: t('ticketDetail.channelInApp') },
                  { value: 'email', label: t('ticketDetail.channelEmail') },
                  { value: 'sms', label: t('ticketDetail.channelSms') },
                  { value: 'feishu', label: t('ticketDetail.channelFeishu') },
                  { value: 'dingtalk', label: t('ticketDetail.channelDingtalk') },
                  { value: 'wecom', label: t('ticketDetail.channelWecom') },
                  { value: 'webhook', label: t('ticketDetail.channelWebhook') },
                ]}
              />
            </Form.Item>
            <Form.Item label={t('ticketDetail.remark')} name="comment">
              <TextArea rows={3} placeholder={t('ticketDetail.ccRemarkPlaceholder')} maxLength={500} showCount />
            </Form.Item>
            <Form.Item className="mb-0">
              <Space className="w-full justify-end">
                <Button
                  icon={<X />}
                  onClick={() => {
                    setCCModalVisible(false);
                    ccForm.resetFields();
                  }}
                >
                  {t('common.cancel')}
                </Button>
                <Button type="primary" htmlType="submit" icon={<Users />} loading={ccing}>
                  {t('ticketDetail.confirmCc')}
                </Button>
              </Space>
            </Form.Item>
          </Form>
        </Modal>

        {/* Delete Confirmation Modal */}
        <Modal
          title={
            <Space>
              <Trash2 className="w-5 h-5 text-red-600" />
              {t('ticketDetail.deleteTitle')}
            </Space>
          }
          open={deleteModalVisible}
          onCancel={() => setDeleteModalVisible(false)}
          footer={null}
          width={400}
        >
          <div className="py-4">
            <div className="flex items-start gap-3 mb-4">
              <AlertCircle className="w-6 h-6 text-red-500 flex-shrink-0 mt-0.5" />
              <div>
                <Typography.Text strong className="text-lg">
                  {t('ticketDetail.deleteConfirm')}
                </Typography.Text>
                <Typography.Paragraph type="secondary" className="mb-0 mt-1">
                  {t('ticketDetail.deleteWarning', { id: ticket.id })}
                </Typography.Paragraph>
              </div>
            </div>
            <div className="bg-gray-50 rounded p-3 mb-4">
              <Typography.Text type="secondary" className="text-sm">
                {t('ticketDetail.ticketInfo')}：
              </Typography.Text>
              <div className="mt-1">
                <Text strong>{ticket.title}</Text>
              </div>
            </div>
          </div>
          <Space className="w-full justify-end">
            <Button onClick={() => setDeleteModalVisible(false)} disabled={deleting}>
              {t('common.cancel')}
            </Button>
            <Button
              danger
              type="primary"
              onClick={handleDeleteConfirm}
              loading={deleting}
              icon={<Trash2 size={14} />}
            >
              {t('ticketDetail.confirmDelete')}
            </Button>
          </Space>
        </Modal>
      </Card>

      {/* 升级 Modal：升级原因必填，与后端 dto.EscalateTicketRequest 对齐 */}
      <Modal
        title={
          <Space>
            <ArrowUpCircle className="w-5 h-5 text-orange-500" />
            {t('ticketDetail.escalateTitle')}
          </Space>
        }
        open={escalateModalVisible}
        onCancel={() => {
          setEscalateModalVisible(false);
          escalateForm.resetFields();
        }}
        footer={null}
        width={480}
      >
        <Form form={escalateForm} layout="vertical" onFinish={handleEscalateSubmit}>
          <Alert
            type="warning"
            showIcon
            className="mb-4"
            title={t('ticketDetail.escalateHint')}
          />
          <Form.Item
            name="reason"
            label={t('ticketDetail.escalateReason')}
            rules={[{ required: true, message: t('ticketDetail.escalateReasonRequired') }]}
          >
            <TextArea
              rows={4}
              maxLength={500}
              showCount
              placeholder={t('ticketDetail.escalateReasonPlaceholder')}
            />
          </Form.Item>
          <Space className="w-full justify-end">
            <Button
              onClick={() => {
                setEscalateModalVisible(false);
                escalateForm.resetFields();
              }}
              disabled={escalating}
            >
              {t('common.cancel')}
            </Button>
            <Button
              type="primary"
              htmlType="submit"
              loading={escalating}
              icon={<ArrowUpCircle size={14} />}
            >
              {t('ticketDetail.escalate')}
            </Button>
          </Space>
        </Form>
      </Modal>

      {/* 流转进度卡片（工单三件套改造）：详情页头部下方、详情 Tabs 上方。
          hidden 在 isTicketFinal 时折叠，避免无效请求。
          单号路由下等详情加载后才有数字 ID，未加载前不渲染。 */}
      {resolvedTicketId != null && (
        <WorkflowProgressCard
          ticketId={resolvedTicketId}
          hidden={isTicketFinal}
          onRefresh={fetchTicket}
        />
      )}

      {/* 详情 Tabs（评论/附件/审批/历史/关联）——统一用数字 ID */}
      {resolvedTicketId != null && (
        <TicketDetailTabs
          ticketId={resolvedTicketId}
          ticketNumber={ticket.ticketNumber}
          ticketType={ticket.type as string | undefined}
          ticketPriority={ticket.priority as string | undefined}
          currentUserId={currentUser?.id}
          isTicketFinal={isTicketFinal}
          canViewApprovals={canViewApprovals}
          onRefresh={fetchTicket}
          t={t}
        />
      )}
    </div>
  );
};

// ==================== 详情 Tabs 子组件 ====================

interface TicketDetailTabsProps {
  ticketId: number;
  ticketNumber?: string;
  ticketType?: string;
  ticketPriority?: string;
  currentUserId?: number;
  isTicketFinal: boolean;
  canViewApprovals: boolean;
  onRefresh: () => void;
  t: (key: string) => string;
}

const TicketDetailTabs: React.FC<TicketDetailTabsProps> = ({
  ticketId,
  ticketNumber,
  ticketType,
  ticketPriority,
  currentUserId,
  isTicketFinal,
  canViewApprovals,
  onRefresh,
  t,
}) => {
  const items = [
    {
      key: 'comments',
      label: (
        <span>
          <MessageSquare size={14} className="inline mr-1" />
          {t('ticketDetail.tabComments')}
        </span>
      ),
      children: (
        <CommentPanel
          targetType="ticket"
          targetId={ticketId}
          adapter={ticketCommentAdapter}
          currentUserId={currentUserId}
          formatDateTime={formatDateTime}
        />
      ),
    },
    {
      key: 'attachments',
      label: (
        <span>
          <Paperclip size={14} className="inline mr-1" />
          {t('ticketDetail.tabAttachments')}
        </span>
      ),
      children: (
        <AttachmentPanel
          targetType="ticket"
          targetId={ticketId}
          adapter={ticketAttachmentAdapter}
          currentUserId={currentUserId}
          formatDateTime={formatDateTime}
        />
      ),
    },
    ...(canViewApprovals
      ? [
          {
            key: 'approvals',
            label: (
              <span>
                <GitBranch size={14} className="inline mr-1" />
                {t('ticketDetail.tabApprovals')}
              </span>
            ),
            children: (
              <ApprovalWorkflowPanel
                ticketId={ticketId}
                ticketType={ticketType}
                priority={ticketPriority}
                currentUserId={currentUserId}
                isTicketFinal={isTicketFinal}
                onRefresh={onRefresh}
                formatDateTime={formatDateTime}
              />
            ),
          },
        ]
      : []),
    {
      key: 'history',
      label: (
        <span>
          <HistoryIcon size={14} className="inline mr-1" />
          {t('ticketDetail.tabHistory')}
        </span>
      ),
      children: (
        <HistoryTimeline
          targetType="ticket"
          targetId={ticketId}
          fetchHistory={async (id) => {
            const list = await TicketApi.getTicketHistory(Number(id));
            const arr = Array.isArray(list) ? list : [];
            // 后端返回活动流水（camelCase：id/action/details/createdAt/userName/oldValue/newValue）
            return arr.map((raw, idx) => {
              const r = raw as unknown as Record<string, unknown>;
              return {
                id: (r.id as number | undefined) ?? idx,
                createdAt: String(r.createdAt ?? r.timestamp ?? ''),
                user: { name: String(r.userName ?? r.user_name ?? '') },
                action: r.action as string | undefined,
                details: r.details as string | undefined,
                fieldName: r.fieldName as string | undefined,
                oldValue:
                  r.oldValue !== undefined && r.oldValue !== null
                    ? String(r.oldValue)
                    : undefined,
                newValue:
                  r.newValue !== undefined && r.newValue !== null
                    ? String(r.newValue)
                    : undefined,
                changeReason: r.changeReason as string | undefined,
              };
            });
          }}
          fetchAuditLog={fetchAuditLogHistory}
          formatDateTime={formatDateTime}
        />
      ),
    },
    {
      key: 'relations',
      label: (
        <span>
          <Link2 size={14} className="inline mr-1" />
          {t('ticketDetail.tabRelations')}
        </span>
      ),
      children: (
        <div className="p-6">
          <RelationPanel ticketId={ticketId} ticketNumber={ticketNumber || String(ticketId)} />
        </div>
      ),
    },
  ];

  return (
    <Card className="mt-4 rounded-lg shadow-sm border border-gray-200">
      <div className="flex items-center gap-2 mb-2 px-2 pt-2 text-gray-500 text-sm">
        <Info size={14} />
        {t('ticketDetail.detailTabsTitle')}
      </div>
      <Tabs items={items} defaultActiveKey="comments" />
    </Card>
  );
};

export default TicketDetail;
