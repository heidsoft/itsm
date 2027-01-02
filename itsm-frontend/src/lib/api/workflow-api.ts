/**
 * 工作流 API 服务
 */

import { httpClient } from './http-client';
import { BACKEND_MAX_PAGE_SIZE } from './pagination';
import type {
  WorkflowDefinition,
  WorkflowInstance,
  WorkflowTemplate,
  WorkflowStats,
  NodeInstance,
  ValidationResult,
  CreateWorkflowRequest,
  UpdateWorkflowRequest,
  StartWorkflowRequest,
  CompleteNodeRequest,
  WorkflowQuery,
  WorkflowExport,
  NodeExecutionStats,
  InstanceStats,
} from '@/types/workflow';
import { WorkflowStatus, WorkflowType, WorkflowInstanceStatus, ValidationError } from '@/types/workflow';
import type { ApprovalConfig, SLAConfig } from '@/components/workflow/designer/WorkflowTypes';

// Re-export commonly used workflow types for page imports
export type {
  WorkflowDefinition,
  WorkflowInstance,
  WorkflowTemplate,
  WorkflowStats,
  NodeInstance,
  ValidationResult,
  CreateWorkflowRequest,
  UpdateWorkflowRequest,
  StartWorkflowRequest,
  CompleteNodeRequest,
  WorkflowQuery,
  WorkflowExport,
  NodeExecutionStats,
  InstanceStats,
};

// Backward-compatible alias used by some pages
export type WorkflowTask = NodeInstance;

// ============================================================
// BPMN 原始 DTO（对应后端 /api/v1/bpmn 接口的原生结构）
// ============================================================

export interface BpmnProcessDefinition {
  id: number;
  key: string;
  name: string;
  description?: string;
  category?: string;
  /** process_definitions.version 的原始字符串（"1.0.0" / "1.1.0"），同时是版本寻址键。 */
  version: string;
  bpmnXml: string;
  deploymentId?: number;
  deploymentTime?: string;
  tenantId?: number;
  createdBy?: number;
  createdAt?: string;
  updatedAt?: string;
}

export interface BpmnProcessDefinitionListResponse {
  items: BpmnProcessDefinition[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

export interface BpmnCreateProcessDefinitionRequest {
  key: string;
  name: string;
  description?: string;
  category?: string;
  bpmnXml: string;
}

export interface BpmnUpdateProcessDefinitionRequest {
  name?: string;
  description?: string;
  category?: string;
  bpmnXml?: string;
}

export interface BpmnCloneProcessDefinitionRequest {
  newKey: string;
  newName: string;
  description?: string;
}

export interface BpmnProcessInstance {
  id: string;
  processDefinitionKey: string;
  processDefinitionVersion?: number;
  businessKey?: string;
  status: 'created' | 'running' | 'completed' | 'terminated' | 'suspended';
  startTime?: string;
  endTime?: string;
  duration?: number;
  startUserId?: number;
  tenantId?: number;
  variables?: Record<string, unknown>;
}

export interface BpmnProcessInstanceListResponse {
  items: BpmnProcessInstance[];
  total: number;
  page: number;
  pageSize: number;
}

export interface BpmnStartProcessRequest {
  processDefinitionKey: string;
  businessKey?: string;
  variables?: Record<string, unknown>;
}

export interface BpmnUserTask {
  id: string;
  name: string;
  taskDefinitionKey: string;
  processInstanceId: string;
  processDefinitionKey?: string;
  assignee?: number;
  assigneeName?: string;
  candidateUsers?: number[];
  candidateGroups?: string[];
  dueDate?: string;
  priority?: number;
  status?: string;
  createdTime?: string;
  claimedTime?: string;
  completedTime?: string;
}

export interface BpmnUserTaskListResponse {
  items: BpmnUserTask[];
  total: number;
  page: number;
  pageSize: number;
}

export interface BpmnCompleteTaskRequest {
  variables?: Record<string, unknown>;
  comment?: string;
}

export interface BpmnSubmitApprovalDecisionRequest {
  action: 'approve' | 'reject';
  comment?: string;
  variables?: Record<string, unknown>;
}

export interface BpmnAssignTaskRequest {
  assignee: number;
}

export interface BpmnReassignTaskRequest {
  newAssigneeId: number;
  reason: string;
}

export interface BpmnProcessApprovalDecision {
  id: number;
  processInstanceId: number;
  processInstanceKey: string;
  processTaskId: number;
  taskId: string;
  processDefinitionKey: string;
  nodeKey: string;
  businessType?: string;
  businessId?: string;
  actorId: number;
  actorName?: string;
  action: 'approve' | 'reject' | 'delegate' | 'transfer' | 'add_approver' | 'create_countersign' | 'withdraw' | 'timeout' | 'system_decision';
  decision: string;
  comment?: string;
  variablesSnapshot?: Record<string, unknown>;
  createdAt: string;
}

export interface BpmnLegacyApprovalMigrationResult {
  workflowId: number;
  processDefinitionKey: string;
  bpmnXml?: string;
  skipped: boolean;
}

export interface BpmnCounterSignRequest {
  users: number[];
  type: 'sequential' | 'parallel';
  voteType: 'agree' | 'disagree' | 'abstain';
}

export interface BpmnVoteRequest {
  vote: 'agree' | 'disagree' | 'abstain';
  comment?: string;
}

/**
 * 对应后端 service.ProcessVersion（bpmn_version_service.go）。
 * GET /api/v1/bpmn/versions 与 GET /api/v1/bpmn/versions/:key/:version 共用此 DTO。
 * 列表接口不回填 deploymentId/changeLog/compatibilityNotes，后端固定返回空串。
 */
export interface BpmnProcessVersion {
  id: string;
  processDefinitionKey: string;
  /**
   * 后端 process_definitions.version 的原始字符串（"1.0.0" / "1.1.0"）。
   * 同时是激活/回滚/删除/比较的寻址键，任何 Number() 归一化都会让这些操作查不到行。
   */
  version: string;
  name: string;
  description: string;
  bpmnXml: string;
  deploymentId: string;
  isActive: boolean;
  createdAt: string;
  updatedAt: string;
  createdBy: string;
  tenantId: number;
  changeLog: string;
  compatibilityNotes: string;
}

export interface BpmnCreateVersionRequest {
  processDefinitionKey: string;
  name: string;
  description?: string;
  bpmnXml: string;
  changeLog?: string;
  compatibilityNotes?: string;
}

/** 对应后端 service.ChangeDetail */
export interface BpmnVersionChange {
  type: string;
  changeType: string;
  elementType: string;
  elementId: string;
  elementName: string;
  description: string;
  impact: string;
  oldValue?: string;
  newValue?: string;
}

/**
 * 对应后端 service.VersionComparison。
 * compatibility 取值：identical / compatible / risky / incompatible / unknown。
 * unknown = 后端比对未能覆盖全部结构面（如仅内容差异或 XML 解析失败），
 * 只声明「未分析」而不推断兼容；页面按未知提示渲染，不当作兼容。
 */
export interface BpmnVersionComparison {
  baseVersion: BpmnProcessVersion | null;
  targetVersion: BpmnProcessVersion | null;
  changes: BpmnVersionChange[];
  breakingChanges: string[];
  compatibility: string;
}

export interface BpmnCounterSignTask {
  id: string;
  mainTaskId: string;
  userId: number;
  userName?: string;
  status: 'pending' | 'approved' | 'rejected';
  comment?: string;
  createdTime?: string;
  completedTime?: string;
}

export interface BpmnCounterSignStatusResponse {
  mainTaskId: string;
  type: string;
  total: number;
  approved: number;
  rejected: number;
  abstained: number;
  completed: boolean;
  createdTime?: string;
  completedTime?: string;
}

export interface BpmnInstanceStats {
  totalInstances: number;
  runningInstances: number;
  completedInstances: number;
  terminatedInstances: number;
  suspendedInstances: number;
  avgDurationMinutes?: number;
  completionRate?: number;
}

export interface BpmnTaskStats {
  totalTasks: number;
  pendingTasks: number;
  completedTasks: number;
  overdueTasks: number;
  avgCompletionTimeMinutes?: number;
  completionRate?: number;
}

// 后端 BPMN 任务原始结构（兼容多种字段命名）
interface BpmnTaskRaw {
  id?: string | number;
  taskId?: string;
  ID?: string;
  processInstanceId?: string | number;
  instanceId?: string;
  taskDefinitionKey?: string;
  taskName?: string;
  taskType?: string;
  status?: string;
  assignee?: string;
  createdTime?: string;
  createdAt?: string;
  dueDate?: string;
  taskVariables?: Record<string, unknown>;
  variables?: Record<string, unknown>;
  retryCount?: number;
}

/**
 * 「我的待办」BPMN 任务视图（对应后端 dto.BPMNTaskResponse），
 * 附带所属流程实例的 businessKey 等业务上下文，供审批中心跳转业务单据。
 */
export interface BpmnMyTask {
  id: number;
  taskId: string;
  taskDefinitionKey: string;
  taskName: string;
  taskType: string;
  status: string;
  priority?: string;
  assignee?: string;
  assigneeName?: string;
  candidateUsers?: string;
  candidateGroups?: string;
  processInstanceId: number;
  processInstanceKey?: string;
  processDefinitionKey?: string;
  // 流程定义显示名（如「工单通用流程」）；定义缺失时为空，UI 回退展示 Key
  processDefinitionName?: string;
  businessKey?: string;
  businessType?: string;
  businessId?: number;
  taskPurpose?: string;
  formKey?: string;
  taskVariables?: Record<string, unknown>;
  dueDate?: string;
  createdTime?: string;
}

function designerApproval(config?: ApprovalConfig) {
  if (!config) return undefined;
  const approvers = config.approvers.map(Number);
  if (approvers.some(id => !Number.isSafeInteger(id) || id <= 0)) throw new Error('审批人 ID 无效');
  return { requireApproval: config.requireApproval, approvalType: config.approvalType, approvers };
}

export class WorkflowApi {
  private static escapeCSV(value: unknown): string {
    const text =
      value instanceof Date
        ? value.toISOString()
        : value === undefined || value === null
          ? ''
          : String(value);
    return `"${text.replace(/"/g, '""')}"`;
  }

  // ==================== 工作流定义管理 ====================

  /**
   * 获取工作流列表
   */
  static async getWorkflows(query?: WorkflowQuery): Promise<{
    workflows: WorkflowDefinition[];
    total: number;
  }> {
    const params: Record<string, string | number> = {};
    if (query?.page) params.page = query.page;
    if (query?.pageSize) params.pageSize = query.pageSize;

    // 修正: 确保路径与后端一致，后端可能是 /api/v1/bpmn/process-definitions
    const res = await httpClient.get<
      {
          items: Array<{
            id: number;
            key: string;
            name: string;
            description?: string;
            version: string;
            status?: string;
            isActive?: boolean;
            category?: string;
            bpmnXml?: string;
            createdAt: string;
            updatedAt: string;
          }>;
          total?: number;
        }
    >('/api/v1/bpmn/process-definitions', params);

    const list = res.items ?? [];
    const total = res.total ?? list.length;
    const workflows: WorkflowDefinition[] = list.map((item: {
      id: number;
      key: string;
      name: string;
      description?: string;
      version: string;
      status?: string;
      isActive?: boolean;
      category?: string;
      bpmnXml?: string;
      createdAt: string;
      updatedAt: string;
    }) => ({
      // BPMN definition routes are keyed by the stable process key. Keep the
      // database identifier out of the route-facing id field used by legacy UI.
      id: item.key || '',
      code: item.key || '',
      name: item.name || '',
      type: WorkflowType.TICKET,
      // 版本号必须原样保留：后续「启用/停用/删除/详情」都用它做寻址键。
      // 旧实现 `Number(item.version) || 1` 把 "1.0.0"/"1.1.0" 一律压成 1，
      // 于是多版本无法区分，且写操作去查 "1" 必然 404。
      version: String(item.version ?? ''),
      status: item.status
        ? (item.status as WorkflowStatus)
        : item.isActive
          ? WorkflowStatus.ACTIVE
          : WorkflowStatus.DRAFT,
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
      createdAt: item.createdAt ? new Date(item.createdAt) : new Date(),
      updatedAt: item.updatedAt ? new Date(item.updatedAt) : new Date(),
      description: item.description,
      category: item.category,
      bpmnXml: item.bpmnXml,
    })) as WorkflowDefinition[];
    return { workflows, total };
  }

  /**
   * 获取单个工作流
   *
   * version 必须显式传入，否则后端只按 is_latest=true 查。
   * 列表接口返回的是**全部版本行**（同一 key 的多个版本各占一行），
   * 不带 version 去取详情必然命中「查不到该版本」→ 404。
   * 这正是「查看详情」对非最新版本必然 404 的根因：
   * 详情请求必须带上与该行一致的版本号。
   */
  static async getWorkflow(id: string, version?: string | number): Promise<WorkflowDefinition> {
    // Assuming id is the key for BPMN controller which uses key
    // 修正: 确保路径与后端一致
    const versionParam = version !== undefined && version !== null && String(version) !== ''
      ? `?version=${encodeURIComponent(String(version))}`
      : '';
    const res = await httpClient.get<{
      id: number;
      key: string;
      name: string;
      description?: string;
      category?: string;
      type?: string;
      version: string;
      status: string;
      isActive?: boolean;
      bpmnXml?: string;
      approvalConfig?: Pick<ApprovalConfig, "requireApproval" | "approvalType"> & { approvers: number[] };
      slaConfig?: Record<string, unknown>;
      createdAt: string;
      updatedAt: string;
    }>(`/api/v1/bpmn/process-definitions/${id}${versionParam}`);

    const item = res;
    return {
      id: item.key || '',
      code: item.key || '',
      name: item.name || '',
      type: WorkflowType.TICKET,
      version: String(item.version ?? ''),
      status: item.status
        ? (item.status as WorkflowStatus)
        : item.isActive
          ? WorkflowStatus.ACTIVE
          : WorkflowStatus.DRAFT,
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
      createdAt: item.createdAt ? new Date(item.createdAt) : new Date(),
      updatedAt: item.updatedAt ? new Date(item.updatedAt) : new Date(),
      description: item.description,
      bpmnXml: item.bpmnXml,
      category: item.category || item.type || 'general',
      approvalConfig: item.approvalConfig ? {
        ...item.approvalConfig,
        approvers: item.approvalConfig.approvers.map(String),
        autoApproveRoles: [],
        escalationRules: [],
      } : undefined,
      slaConfig: item.slaConfig as SLAConfig | undefined,
    };
  }

  // ==================== Backward-compatible method aliases (legacy pages) ====================

  static async getProcessDefinition(key: string, version?: string): Promise<WorkflowDefinition> {
    return WorkflowApi.getWorkflow(key, version);
  }

  static async getProcessVersions(key: string): Promise<WorkflowDefinition[]> {
    return WorkflowApi.getWorkflowVersions(key);
  }

  static async createProcessDefinition(request: CreateWorkflowRequest): Promise<WorkflowDefinition> {
    return WorkflowApi.createWorkflow(request);
  }

  static async createAndPublishProcessDefinition(request: CreateWorkflowRequest): Promise<WorkflowDefinition> {
    return WorkflowApi.createWorkflow({ ...request, publish: true });
  }

  static async updateProcessDefinition(
    key: string,
    request: UpdateWorkflowRequest,
    version?: string
  ): Promise<WorkflowDefinition> {
    return WorkflowApi.updateWorkflow(key, request, version);
  }

  static async deployProcessDefinition(key: string, version: string): Promise<void> {
    // 激活工作流即视为部署
    await WorkflowApi.activateWorkflow(key, version);
  }

  static async publishProcessDefinition(
    key: string,
    version: string,
    request: UpdateWorkflowRequest
  ): Promise<WorkflowDefinition> {
    return httpClient.put(
      `/api/v1/bpmn/process-definitions/${encodeURIComponent(key)}/publish?version=${encodeURIComponent(version)}`,
      {
        name: request.name,
        description: request.description,
        category: request.category,
        bpmnXml: request.bpmnXml,
        processVariables: request.variables,
        approvalConfig: designerApproval(request.approvalConfig),
        slaConfig: request.slaConfig,
      }
    );
  }

  static async createProcessVersion(key: string): Promise<WorkflowDefinition> {
    // 创建新版本（通过复制当前定义）
    const current = await WorkflowApi.getWorkflow(key);
    return WorkflowApi.createWorkflow({
      code: current.code,
      name: current.name,
      description: current.description,
       
      type: current.type,
       
      bpmnXml: current.bpmnXml,
    });
  }

  static async deployWorkflow(workflowId: string, version: string): Promise<void> {
    // 激活工作流即视为部署
    try {
      await WorkflowApi.activateWorkflow(workflowId, version);
    } catch (error) {
      console.error('部署工作流失败:', error);
      throw error;
    }
  }

  static async listWorkflowInstances(
    params?: {
      workflowId?: string;
      ticketId?: number;
      status?: string;
      page?: number;
      pageSize?: number;
    }
  ): Promise<{ instances: WorkflowInstance[]; total: number }> {
    return WorkflowApi.getInstances(params);
  }

  static async listWorkflowTasks(instanceId: string): Promise<WorkflowTask[]> {
    // 按 PI-* 业务键 + 租户过滤指定流程实例的任务（后端 processInstanceKey 解析实例 FK）。
    try {
      const res = await httpClient.get<{ items: BpmnTaskRaw[] }>(
        '/api/v1/bpmn/process-instances/' + instanceId + '/tasks',
        {
          page: 1,
          pageSize: BACKEND_MAX_PAGE_SIZE,
        }
      );

      // 转换为 WorkflowTask 格式
      return res.items.map(task => ({
        id: String(task.id || task.taskId || task.ID || ''),
        instanceId: instanceId,
        nodeId: task.taskId || task.taskDefinitionKey || '',
        nodeName: task.taskName || '',
        nodeType: task.taskType || 'user_task',
        status: (task.status || 'pending') as NodeInstance['status'],
        assignee: task.assignee ? (Number.isFinite(Number(task.assignee)) ? Number(task.assignee) : undefined) : undefined,
        assigneeId: task.assignee ? (Number.isFinite(Number(task.assignee)) ? Number(task.assignee) : undefined) : undefined,
        createdAt: task.createdTime || task.createdAt || new Date().toISOString(),
        dueDate: task.dueDate || null,
        variables: task.taskVariables || task.variables || {},
        retryCount: task.retryCount || 0,
      }));
    } catch (error) {
      console.error('Failed to fetch workflow tasks:', error);
      throw error; // 不再静默返回空数组，让调用方处理错误
    }
  }

  static async suspendWorkflow(instanceId: string): Promise<void> {
    return WorkflowApi.suspendInstance(instanceId);
  }

  /**
   * 获取「我的待办」BPMN 任务列表（基于当前登录用户 ID 过滤）
   *
   * 后端控制器会根据 JWT 中的 user_id 自动过滤包含：
   * - assignee = 当前用户
   * - candidate_users 包含当前用户 ID / username / email
   * - candidate_groups 包含当前用户所在的组
   *
   * @param params 可覆盖分页/状态过滤。
   */
  static async listMyTasks(
    params?: { status?: string; page?: number; pageSize?: number }
  ): Promise<{ items: WorkflowTask[]; total: number; page: number; size: number }> {
    const query: Record<string, unknown> = {
      page: params?.page ?? 1,
      pageSize: params?.pageSize ?? 20,
    };
    if (params?.status) {
      query.status = params.status;
    }
    const res = await httpClient.get<{ items: BpmnTaskRaw[]; total?: number; page?: number; pageSize?: number }>('/api/v1/bpmn/tasks', query);
    const raw: BpmnTaskRaw[] = res.items ?? [];
    const items: WorkflowTask[] = raw.map((task) => ({
      id: String(task.id || task.taskId || task.ID || ''),
      instanceId: String(task.processInstanceId ?? task.instanceId ?? ''),
      nodeId: task.taskId || task.taskDefinitionKey || '',
      nodeName: task.taskName || '',
      nodeType: task.taskType || 'user_task',
      status: (task.status || 'pending') as NodeInstance['status'],
      assignee: task.assignee ? parseInt(task.assignee, 10) : undefined,
      assigneeId: task.assignee ? parseInt(task.assignee, 10) : undefined,
      createdAt: task.createdTime || task.createdAt || new Date().toISOString(),
      dueDate: task.dueDate || null,
      variables: task.taskVariables || task.variables || {},
      retryCount: task.retryCount || 0,
    }));
    const total = Number(res.total ?? items.length);
    const page = Number(res.page ?? params?.page ?? 1);
    const size = Number(res.pageSize ?? params?.pageSize ?? items.length);
    return { items, total, page, size };
  }

  /**
   * 领取任务（claim）。
   */
  static async claimMyTask(taskId: string | number): Promise<void> {
    await httpClient.put(`/api/v1/bpmn/tasks/${taskId}/claim`);
  }

  /**
   * 获取「我的待办」审批任务视图（含业务单据上下文）。
   * 后端按 JWT 用户自动过滤 assignee / candidate_users / candidate_groups。
   */
  static async listMyApprovalTasks(
    params?: { status?: string; page?: number; pageSize?: number }
  ): Promise<{ items: BpmnMyTask[]; total: number; page: number; size: number }> {
    const query: Record<string, unknown> = {
      page: params?.page ?? 1,
      pageSize: params?.pageSize ?? 50,
    };
    if (params?.status) {
      query.status = params.status;
    }
    const res = await httpClient.get<{ items: BpmnMyTask[]; total?: number; page?: number; pageSize?: number }>('/api/v1/bpmn/tasks', query);
    const items: BpmnMyTask[] = res.items ?? [];
    return {
      items,
      total: Number(res.total ?? items.length),
      page: Number(res.page ?? params?.page ?? 1),
      size: Number(res.pageSize ?? params?.pageSize ?? items.length),
    };
  }

  /**
   * 提交审批决策（approve/reject/delegate/add_approver），完成对应 BPMN 任务并推进流程。
   * delegate 动作必须指定 delegateToUserId；add_approver 必须指定 addApproverUserId。
   */
  static async submitTaskDecision(
    taskId: string | number,
    payload:
      | { action: 'approve' | 'reject'; comment?: string; variables?: Record<string, unknown> }
      | { action: 'delegate'; delegateToUserId: number; comment?: string }
      | { action: 'add_approver'; addApproverUserId: number; comment?: string }
  ): Promise<void> {
    await httpClient.post(`/api/v1/bpmn/tasks/${taskId}/decisions`, payload);
  }

  static async resumeWorkflow(instanceId: string): Promise<void> {
    return WorkflowApi.resumeInstance(instanceId);
  }

  static async terminateWorkflow(instanceId: string, reason?: string): Promise<void> {
    return WorkflowApi.cancelInstance(instanceId, reason);
  }

  /**
   * 创建工作流
   */
  static async createWorkflow(request: CreateWorkflowRequest): Promise<WorkflowDefinition> {
    // 租户归属由后端从 JWT 上下文强制注入，前端不得伪造 tenantId
    const payload = {
      key: request.code || `process_${globalThis.crypto?.randomUUID?.() ?? Date.now()}`,
      name: request.name,
      description: request.description,
      category: request.category ?? request.type,
      bpmnXml: request.bpmnXml,
      publish: request.publish ?? false,
      approvalConfig: designerApproval(request.approvalConfig),
      slaConfig: request.slaConfig,
    };
    const created = await httpClient.post<WorkflowDefinition & { key: string }>(
      '/api/v1/bpmn/process-definitions', payload
    );
    return { ...created, id: created.key, code: created.key };
  }

  /**
   * 更新工作流
   */
  static async updateWorkflow(
    id: string,
    request: UpdateWorkflowRequest,
    version?: string
  ): Promise<WorkflowDefinition> {
    const payload = {
      name: request.name,
      description: request.description,
      category: request.category,
      bpmnXml: request.bpmnXml,
      processVariables: request.variables,
      approvalConfig: designerApproval(request.approvalConfig),
      slaConfig: request.slaConfig,
    };
    // Backend expects key in path. Assuming id passed here is key.
    // Also backend needs version parameter. We default to 1.0.0 or need to fetch it.
    const ver = version || '1.0.0';
	return httpClient.put<WorkflowDefinition>(
	  `/api/v1/bpmn/process-definitions/${encodeURIComponent(id)}?version=${encodeURIComponent(ver)}`,
	  payload
	);
  }

  /**
   * 删除工作流
   */
  static async deleteWorkflow(id: string, version: string): Promise<void> {
    // 后端按 (key, version) 精确定位并硬删除（活跃/历史实例有守卫）。
    // 此前硬编码 version=1.0.0：版本号不是 1.0.0 的流程删不掉或删错行，
    // 列表会留下 is_latest=false 的孤儿行（2026-12-05 实测）。
    if (!version) {
      throw new Error('删除工作流必须传入列表返回的真实版本号');
    }
    await httpClient.delete(
      `/api/v1/bpmn/process-definitions/${id}?version=${encodeURIComponent(version)}`
    );
  }

  /**
   * 复制工作流
   */
  static async cloneWorkflow(id: string, name: string): Promise<WorkflowDefinition> {
    // 后端暂不支持，通过获取原工作流并创建新实例来实现
    const original = await WorkflowApi.getWorkflow(id);
    return WorkflowApi.createWorkflow({
      code: `${original.code}_copy_${Date.now()}`,
      name: name || `${original.name} (副本)`,
      description: original.description,
       
      type: original.type,
       
      bpmnXml: original.bpmnXml,
    });
  }

  /**
   * 激活工作流
   *
   * version 必传：后端按 (key, version) 精确定位。此前缺省硬编码 1.0.0，
   * 流程只有 1.1.0 时会去激活一个不存在的版本（404），而调用方以为已生效。
   */
  static async activateWorkflow(id: string, version: string): Promise<void> {
    if (!version) {
      throw new Error('激活工作流必须传入列表返回的真实版本号');
    }
    // httpClient.put 已经处理了错误情况（code !== 0 时会抛出异常）
    // 所以这里不需要再检查 response.code
    await httpClient.put<unknown>(
      `/api/v1/bpmn/process-definitions/${encodeURIComponent(id)}/active?version=${encodeURIComponent(version)}`,
      { active: true }
    );
  }

  /**
   * 停用工作流
   *
   * version 必传，理由同 activateWorkflow。
   */
  static async deactivateWorkflow(id: string, version: string): Promise<void> {
    if (!version) {
      throw new Error('停用工作流必须传入列表返回的真实版本号');
    }
    await httpClient.put(
      `/api/v1/bpmn/process-definitions/${encodeURIComponent(id)}/active?version=${encodeURIComponent(version)}`,
      {
        active: false,
      }
    );
  }

  /**
   * 验证工作流
   */
  static async validateWorkflow(workflow: Partial<WorkflowDefinition>): Promise<ValidationResult> {
    // Workflow definitions are saved to BPMN process-definition endpoints.
    // There is no server-side validation endpoint in that contract, so avoid
    // making a request that would always return 404. Server-side validation is
    // still performed on create/update; this keeps the designer's preflight
    // validation deterministic while offline as well.
    const errors: ValidationError[] = [];
    const warnings: ValidationError[] = [];
    if (!workflow.id) {
      errors.push({ type: 'error', message: '工作流 ID 不能为空' });
    }
    if (!workflow.name) {
      errors.push({ type: 'error', message: '工作流名称不能为空' });
    }
    if (!workflow.nodes?.length) {
      errors.push({ type: 'error', message: '工作流必须包含至少一个节点' });
    }
    if (workflow.nodes?.length && !workflow.connections?.length) {
      warnings.push({ type: 'warning', message: '工作流有节点但无连线，请确认流程是否完整' });
    }
    return { isValid: errors.length === 0, errors, warnings };
  }

  /**
   * 导出工作流
   */
  static async exportWorkflow(id: string): Promise<WorkflowExport> {
    // 后端暂不支持导出功能，返回空数据
    const workflow = await WorkflowApi.getWorkflow(id);
    return {
      version: '1.0',
      exportedAt: new Date(),
      exportedBy: 'system',
      workflow: {
        ...workflow,
        bpmnXml: workflow.bpmnXml || '',
      },
    };
  }

  /**
   * 导入工作流
   */
  static async importWorkflow(data: WorkflowExport): Promise<WorkflowDefinition> {
    // 后端暂不支持导入，使用创建接口
    if (!data.workflow) {
      throw new Error('无效的导入数据');
    }
    return WorkflowApi.createWorkflow({
      code: data.workflow.code || `imported_${Date.now()}`,
      name: data.workflow.name,
      description: data.workflow.description,
      type: data.workflow.type,
      bpmnXml: data.workflow.bpmnXml,
    });
  }

  // ==================== 工作流版本管理 ====================

  /**
   * 获取工作流版本列表
   *
   * 版本级字段（isActive/changeLog/bpmnXml）请用 listVersions，这里只映射流程视图。
   */
  static async getWorkflowVersions(workflowId: string): Promise<WorkflowDefinition[]> {
    const versions = await WorkflowApi.listVersions(workflowId);
    return versions.map(item => ({
      // 后端每个版本是一条 ProcessDefinition 记录，id 唯一；
      // 用 key 当 id 会让所有版本行撞 rowKey。
      id: item.id,
      code: item.processDefinitionKey,
      name: item.name,
      type: WorkflowType.TICKET,
      version: item.version,
      status: item.isActive ? WorkflowStatus.ACTIVE : WorkflowStatus.INACTIVE,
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
      createdAt: new Date(item.createdAt),
      updatedAt: new Date(item.updatedAt),
      description: item.description,
      bpmnXml: item.bpmnXml,
    }));
  }

  static async createWorkflowVersion(data: BpmnCreateVersionRequest): Promise<BpmnProcessVersion> {
    return httpClient.post<BpmnProcessVersion>('/api/v1/bpmn/versions', data);
  }

  /**
   * 发布新版本
   *
   * 后端暂无独立的“发布”动作，取当前已激活版本；没有任何激活版本时报错而不是返回草稿。
   */
  static async publishVersion(workflowId: string): Promise<WorkflowDefinition> {
    const versions = await WorkflowApi.getWorkflowVersions(workflowId);
    const active = versions.find(item => item.status === WorkflowStatus.ACTIVE);
    if (active) {
      return active;
    }
    throw new Error('未找到可发布的版本');
  }

  /**
   * 激活指定版本
   *
   * version 是后端 process_definitions.version 的原始字符串（"1.0.0"），
   * 不是主版本号——传 1 会去查 "1" 而报「目标版本不存在」。
   */
  static async activateVersion(processKey: string, version: string): Promise<void> {
    if (!version) {
      throw new Error('激活版本必须传入列表返回的真实版本号');
    }
    await httpClient.put(
      `/api/v1/bpmn/versions/${encodeURIComponent(processKey)}/${encodeURIComponent(version)}/activate`,
      {}
    );
  }

  /**
   * 回滚到指定版本
   */
  static async rollbackVersion(
    processKey: string,
    version: string,
    reason?: string
  ): Promise<void> {
    if (!version) {
      throw new Error('回滚版本必须传入列表返回的真实版本号');
    }
    await httpClient.put(
      `/api/v1/bpmn/versions/${encodeURIComponent(processKey)}/${encodeURIComponent(version)}/rollback`,
      {
        reason: reason || '回滚操作',
      }
    );
  }

  /**
   * 删除指定版本
   */
  static async deleteVersion(processKey: string, version: string): Promise<void> {
    if (!version) {
      throw new Error('删除版本必须传入列表返回的真实版本号');
    }
    await httpClient.delete(
      `/api/v1/bpmn/process-definitions/${encodeURIComponent(processKey)}?version=${encodeURIComponent(version)}`
    );
  }

  /**
   * 比较两个版本
   *
   * 后端返回 service.VersionComparison：base/target 版本快照 + 变更明细 + 兼容性结论。
   * 版本号相同时后端直接返回空 data，调用方需按“无需比较”处理，不能当成零差异比较结果。
   */
  static async compareVersions(
    processKey: string,
    baseVersion: string,
    targetVersion: string
  ): Promise<BpmnVersionComparison | null> {
    // 字符串整体比较：旧实现按主版本号比，"1.0.0" 与 "1.1.0" 会被判成同一版本。
    if (baseVersion === targetVersion) return null;
    const res = await httpClient.get<BpmnVersionComparison | null>(
      `/api/v1/bpmn/versions/${encodeURIComponent(processKey)}/compare`,
      {
        baseVersion,
        targetVersion,
      }
    );
    return res ?? null;
  }

  // ==================== 工作流实例管理 ====================

  /**
   * 启动工作流实例
   */
  static async startWorkflow(request: StartWorkflowRequest): Promise<WorkflowInstance> {
    const payload = {
      processDefinitionKey: request.workflowId, // Assuming workflowId is the Key
      processVersion: request.processVersion,
      businessKey: request.businessKey || `BIZ-${Date.now()}`, // 优先使用调用方传入的业务键
      variables: request.variables,
    };
    const item = await httpClient.post<{
      id: string;
      instanceId: string;
      processDefinitionKey: string;
      processDefinitionName?: string;
      processDefinitionVersion?: string;
      version?: number;
      businessKey: string;
      status: string;
      startTime: string;
      endTime?: string;
    }>('/api/v1/bpmn/process-instances', payload);
    return {
      id: item.instanceId,
      workflowId: item.processDefinitionKey || '',
      // 后端回填流程定义中文名；缺失时留空由展示层回退 Key，不用 Key 冒充名称。
      workflowName: item.processDefinitionName || '',
      processDefinitionVersion: item.processDefinitionVersion,
      version: item.version ?? 1,
      status: (item.status as WorkflowInstanceStatus) || WorkflowInstanceStatus.RUNNING,
      businessKey: item.businessKey || undefined,
      variables: {},
      startTime: item.startTime ? new Date(item.startTime) : new Date(),
      startedBy: 0,
      startedByName: '',
    };
  }

  /**
   * 获取工作流实例列表
   */
  static async getInstances(params?: {
    workflowId?: string;
    businessKey?: string;
    ticketId?: number;
    status?: string;
    page?: number;
    pageSize?: number;
  }): Promise<{
    instances: WorkflowInstance[];
    total: number;
  }> {
    interface ProcessInstanceResponse {
      id?: string;
      instanceId?: string;
      processDefinitionKey?: string;
      businessKey?: string;
      status?: string;
      startTime?: string;
      endTime?: string;
      [key: string]: unknown;
    }

    const query: Record<string, string | number> = {};
    if (params?.workflowId) query.processDefinitionKey = params.workflowId;
    if (params?.businessKey) query.businessKey = params.businessKey;
    if (params?.status) query.status = params.status;
    if (params?.page) query.page = params.page;
    if (params?.pageSize) query.pageSize = params.pageSize;

    // 修正: 确保路径与后端一致
    const res = await httpClient.get<{
      items: Array<{
        id: string;
        instanceId: string;
        processDefinitionKey: string;
        processDefinitionName?: string;
        processDefinitionVersion?: string;
        version?: number;
        businessKey: string;
        status: string;
        startTime: string;
        endTime?: string;
        currentActivityId?: string;
        currentActivityName?: string;
      }>;
      total?: number;
    }>('/api/v1/bpmn/process-instances', query);
    const list = res.items ?? [];
    const instances: WorkflowInstance[] = list.map(item => ({
      id: item.instanceId,
      workflowId: item.processDefinitionKey || '',
      workflowName: item.processDefinitionName || '',
      processDefinitionVersion: item.processDefinitionVersion,
      version: item.version ?? 1,
      status: (item.status as WorkflowInstanceStatus) || WorkflowInstanceStatus.RUNNING,
      businessKey: item.businessKey || undefined,
      // 列表页要直接回答「这条单子卡在哪个节点」，此前这两个字段在映射里被丢掉，
      // 用户只能点进详情看任务表反推。
      currentActivityId: item.currentActivityId || undefined,
      currentActivityName: item.currentActivityName || undefined,
      variables: {},
      startTime: item.startTime ? new Date(item.startTime) : new Date(),
      endTime: item.endTime ? new Date(item.endTime) : undefined,
      startedBy: 0,
      startedByName: '',
    }));
    return {
      instances,
      total: res?.total ?? list.length,
    };
  }

  /**
   * 获取单个工作流实例
   */
  static async getInstance(instanceId: string): Promise<WorkflowInstance> {
    const item = await httpClient.get<{
      id: string;
      instanceId: string;
      processDefinitionKey: string;
      processDefinitionName?: string;
      processDefinitionVersion?: string;
      version?: number;
      businessKey: string;
      status: string;
      startTime: string;
      endTime?: string;
      currentActivityId?: string;
      currentActivityName?: string;
    }>(`/api/v1/bpmn/process-instances/${instanceId}`);
    return {
      id: item.instanceId,
      workflowId: item.processDefinitionKey || '',
      workflowName: item.processDefinitionName || '',
      processDefinitionVersion: item.processDefinitionVersion,
      version: item.version ?? 1,
      status: (item.status as WorkflowInstanceStatus) || WorkflowInstanceStatus.RUNNING,
      businessKey: item.businessKey || undefined,
      currentActivityId: item.currentActivityId || undefined,
      currentActivityName: item.currentActivityName || undefined,
      variables: {},
      startTime: item?.startTime ? new Date(item.startTime) : new Date(),
      endTime: item?.endTime ? new Date(item.endTime) : undefined,
      startedBy: 0,
      startedByName: '',
    };
  }

  /**
   * 取消工作流实例
   */
  static async cancelInstance(instanceId: string, reason?: string): Promise<void> {
    await httpClient.put(`/api/v1/bpmn/process-instances/${instanceId}/terminate`, { reason });
  }

  /**
   * 暂停工作流实例
   */
  static async suspendInstance(instanceId: string): Promise<void> {
    await httpClient.put(`/api/v1/bpmn/process-instances/${instanceId}/suspend`, {
      reason: 'User requested',
    });
  }

  /**
   * 恢复工作流实例
   */
  static async resumeInstance(instanceId: string): Promise<void> {
    await httpClient.put(`/api/v1/bpmn/process-instances/${instanceId}/resume`);
  }

  /**
   * 重试失败的实例
   */
  static async retryInstance(instanceId: string): Promise<void> {
    // 后端暂不支持重试，标记为已完成
    await WorkflowApi.resumeInstance(instanceId);
  }

  // ==================== 节点实例管理 ====================

  /**
   * 获取节点实例列表
   */
  static async getNodeInstances(instanceId: string): Promise<NodeInstance[]> {
    // 实例详情「节点任务」页签数据源：按 PI-* 业务键 + 租户过滤，返回标准 {items} 信封。
    try {
      const res = await httpClient.get<{
        items: Array<{
          id: string;
          taskId: string;
          /** BPMN 元素 ID（如 Activity_Assign）。taskId 是 `TASK-Activity_Assign-<雪花>`
           *  任务流水号，与 XML 元素 ID 不同，拿去图上打标记会一个都打不中。 */
          taskDefinitionKey?: string;
          taskName?: string;
          name?: string;
          status: string;
          assignee?: string;
          assigneeName?: string;
          createdTime?: string;
          dueDate?: string;
        }>;
      }>('/api/v1/bpmn/process-instances/' + instanceId + '/tasks', {
        page: 1,
        pageSize: BACKEND_MAX_PAGE_SIZE,
      });
      return res.items.map(item => ({
        id: item.taskId || item.id || '',
        instanceId: instanceId,
        // nodeId 必须是 BPMN 元素 ID；历史数据缺 taskDefinitionKey 时退回 taskId，
        // 至少详情表还能显示一行（图上打标记前有 elementRegistry 存在性判断会自然跳过）。
        nodeId: item.taskDefinitionKey || item.taskId || '',
        nodeName: item.taskName || item.name || '',
        status:
          (item.status as 'pending' | 'running' | 'completed' | 'failed' | 'skipped') || 'pending',
        assignee: item.assignee ? parseInt(item.assignee) : undefined,
        assigneeName: item.assigneeName,
        startTime: item.createdTime ? new Date(item.createdTime) : undefined,
        retryCount: 0,
      }));
    } catch {
      return [];
    }
  }

  /**
   * 完成节点任务
   */
  static async completeNode(request: CompleteNodeRequest): Promise<void> {
    await httpClient.put(`/api/v1/bpmn/tasks/${request.nodeId}/complete`, {
      variables: request.output,
    });
  }

  /**
   * 跳过节点
   */
  static async skipNode(instanceId: string, nodeId: string): Promise<void> {
    // 后端暂不支持跳过节点，直接完成节点。
    // 不携带 _skipped 等 _ 前缀标记：引擎保留命名空间在任务完成边界会被
    // 后端整体拒绝（P1-02），且后端从不读取该标记。
    await WorkflowApi.completeNode({ instanceId, nodeId, output: {} });
  }

  /**
   * 重新执行节点
   */
  static async retryNode(instanceId: string, nodeId: string): Promise<void> {
    // 后端暂不支持重新执行节点，创建新任务实例。
    // 同 skipNode：_ 前缀是引擎保留命名空间，完成边界拒绝注入。
    await WorkflowApi.completeNode({ instanceId, nodeId, output: {} });
  }

  // ==================== 工作流模板 ====================

  /**
   * 获取工作流模板列表
   */
  static async getTemplates(params?: {
    category?: string;
    search?: string;
  }): Promise<WorkflowTemplate[]> {
    // Backend does not register /api/v1/workflow-templates; return empty until a BPMN
    // template API lands. Kept as a stable no-op for existing useWorkflowTemplatesQuery callers.
    return [];
  }

  /**
   * 获取单个工作流模板
   */
  static async getTemplate(id: string): Promise<WorkflowTemplate> {
    // 后端暂无模板接口，返回空模板数据
    return {
      id,
      name: '未命名模板',
      description: '',
      category: 'general',
      isPublic: false,
      tags: [],
      definition: {
        code: '',
        name: '',
         
        type: WorkflowType.TICKET,
        version: '1.0.0',
        status: WorkflowStatus.DRAFT,
        nodes: [],
        connections: [],
        variables: [],
        triggers: [],
        settings: {
          allowParallelInstances: true,
          enableVersionControl: true,
          enableAuditLog: true,
        },
      },
      usageCount: 0,
      createdAt: new Date(),
    };
  }

  /**
   * 从模板创建工作流
   */
  static async createFromTemplate(templateId: string, name: string): Promise<WorkflowDefinition> {
    // 后端暂无模板创建接口，使用基础创建
    return WorkflowApi.createWorkflow({
      code: `workflow_${Date.now()}`,
      name,
      description: `从模板 ${templateId} 创建`,
       
      type: WorkflowType.TICKET,
    });
  }

  /**
   * 保存为模板
   */
  static async saveAsTemplate(
    workflowId: string,
    data: {
      name: string;
      category: string;
      description?: string;
      isPublic?: boolean;
      tags?: string[];
    }
  ): Promise<WorkflowTemplate> {
    // 后端暂无保存模板接口，返回模拟数据
     
    const _unused = workflowId;
    return {
      id: `template_${Date.now()}`,
      name: data.name,
      category: data.category,
      description: data.description,
      isPublic: data.isPublic ?? false,
      tags: data.tags ?? [],
      definition: {
        code: '',
        name: data.name,
         
        type: WorkflowType.TICKET,
        version: '1.0.0',
        status: WorkflowStatus.DRAFT,
        nodes: [],
        connections: [],
        variables: [],
        triggers: [],
        settings: {
          allowParallelInstances: true,
          enableVersionControl: true,
          enableAuditLog: true,
        },
      },
      usageCount: 0,
      createdAt: new Date(),
    };
  }

  // ==================== 统计和分析 ====================

  /**
   * 获取工作流统计
   */
  static async getWorkflowStats(
    workflowId: string,
    _params?: {
      startDate?: string;
      endDate?: string;
    }
  ): Promise<WorkflowStats> {
    // Legacy endpoint /api/v1/workflows/:id/stats is not registered on the backend.
    // Canonical workflow analytics are served by BPMNDashboardApi / BPMNMonitoringApi
    // (see bpmn-dashboard-api.ts / bpmn-monitoring-api.ts) and getInstanceStats/getTaskStats
    // which target /api/v1/bpmn/stats/*. Return a zeroed snapshot so callers such as
    // exportReport() fall back to those live sources instead of hitting a 404.
    return {
      workflowId,
      totalInstances: 0,
      runningInstances: 0,
      completedInstances: 0,
      failedInstances: 0,
      avgDuration: 0,
      successRate: 0,
      bottlenecks: [],
    };
  }

  /**
   * 获取实例统计
   */
  static async getInstanceStats(params?: {
    businessKey?: string;
    processDefinitionKey?: string;
    status?: string;
    startDate?: string;
    endDate?: string;
  }): Promise<{
    total: number;
    running: number;
    completed: number;
    suspended: number;
    terminated: number;
  }> {
    const query: Record<string, string> = {};
    if (params?.businessKey) query.businessKey = params.businessKey;
    if (params?.processDefinitionKey)
      query.processDefinitionKey = params.processDefinitionKey;
    if (params?.status) query.status = params.status;
    if (params?.startDate) query.startDate = params.startDate;
    if (params?.endDate) query.endDate = params.endDate;

    const res = await httpClient.get<{
      total: number;
      running: number;
      completed: number;
      suspended: number;
      terminated: number;
    }>('/api/v1/bpmn/stats/instances', query);

    const data = res;
    return data || {
      total: 0,
      running: 0,
      completed: 0,
      suspended: 0,
      terminated: 0,
    };
  }

  /**
   * 获取任务统计
   */
  static async getTaskStats(params?: {
    processDefinitionKey?: string;
    assignee?: string;
    status?: string;
    startDate?: string;
    endDate?: string;
  }): Promise<{
    totalTasks: number;
    completedTasks: number;
    pendingTasks: number;
    overdueTasks: number;
    averageCompletion: number;
  }> {
    const query: Record<string, string> = {};
    if (params?.processDefinitionKey)
      query.processDefinitionKey = params.processDefinitionKey;
    if (params?.assignee) query.assignee = params.assignee;
    if (params?.status) query.status = params.status;
    if (params?.startDate) query.startDate = params.startDate;
    if (params?.endDate) query.endDate = params.endDate;

    const res = await httpClient.get<{
      totalTasks: number;
      completedTasks: number;
      pendingTasks: number;
      overdueTasks: number;
      averageCompletion: number;
    }>('/api/v1/bpmn/stats/tasks', query);

    const data = res;
    return data || {
      totalTasks: 0,
      completedTasks: 0,
      pendingTasks: 0,
      overdueTasks: 0,
      averageCompletion: 0,
    };
  }

  // ==================== 会签审批 ====================

  /**
   * 创建会签任务
   */
  static async createCounterSignTasks(
    taskId: string,
    approvers: string[],
    approvalType: 'serial' | 'parallel' = 'parallel',
    threshold?: number
  ): Promise<
    Array<{
      taskId: string;
      assignee: string;
      status: string;
    }>
  > {
    const res = await httpClient.post<{
      code: number;
      message: string;
      data: Array<{
        taskId: string;
        assignee: string;
        status: string;
      }>;
    }>(`/api/v1/bpmn/tasks/${taskId}/counter-sign`, {
      approvalType: approvalType,
      approvers,
      threshold: threshold || approvers.length,
    });

    return res?.data || [];
  }

  /**
   * 获取会签状态
   */
  static async getCounterSignStatus(taskId: string): Promise<{
    parentTaskId: string;
    total: number;
    completed: number;
    approved: number;
    rejected: number;
    pending: number;
    status: 'pending' | 'approved' | 'rejected';
  }> {
    const res = await httpClient.get<{
      code: number;
      message: string;
      data: {
        parentTaskId: string;
        total: number;
        completed: number;
        approved: number;
        rejected: number;
        pending: number;
        status: 'pending' | 'approved' | 'rejected';
      };
    }>(`/api/v1/bpmn/tasks/${taskId}/counter-sign-status`);

    return (
      res?.data || {
        parentTaskId: taskId,
        total: 0,
        completed: 0,
        approved: 0,
        rejected: 0,
        pending: 0,
        status: 'pending',
      }
    );
  }

  /**
   * 投票（完成会签任务）
   */
  static async vote(taskId: string, approved: boolean, comment?: string): Promise<void> {
    await httpClient.put<{
      code: number;
      message: string;
    }>(`/api/v1/bpmn/tasks/${taskId}/vote`, {
      approved,
      comment,
    });
  }

  /**
   * 获取节点执行统计
   */
  static async getNodeStats(
    workflowId: string,
    params?: {
      startDate?: string;
      endDate?: string;
    }
  ): Promise<NodeExecutionStats[]> {
    // No legacy node-stats endpoint; return empty list (see getWorkflowStats note).
    return [];
  }

  /**
   * 获取性能瓶颈分析
   */
  static async getBottleneckAnalysis(workflowId: string): Promise<{
    bottlenecks: Array<{
      nodeId: string;
      nodeName: string;
      avgDuration: number;
      impact: 'high' | 'medium' | 'low';
      recommendations: string[];
    }>;
  }> {
    // No legacy bottlenecks endpoint; return empty analysis (see getWorkflowStats note).
    return { bottlenecks: [] };
  }

  // ==================== BPMN 原生接口（从 bpmn-workflow-api 收敛） ====================

  /**
   * 迁移旧审批工作流到 BPMN
   */
  static async migrateLegacyApprovalWorkflow(
    workflowId: number,
    dryRun = true
  ): Promise<BpmnLegacyApprovalMigrationResult> {
    const res = await httpClient.post<
      { data?: BpmnLegacyApprovalMigrationResult } | BpmnLegacyApprovalMigrationResult
    >(`/api/v1/approval-workflows/${workflowId}/migrate-to-bpmn?dryRun=${dryRun}`, {});
    return (
      (res as { data?: BpmnLegacyApprovalMigrationResult }).data ??
      (res as BpmnLegacyApprovalMigrationResult)
    );
  }

  /**
   * 导出流程定义 XML
   */
  static async exportProcessDefinition(key: string): Promise<string> {
    const res = await httpClient.get<string>(
      `/api/v1/bpmn/process-definitions/${encodeURIComponent(key)}/export`
    );
    return typeof res === 'string' ? res : (res as unknown as string);
  }

  /**
   * 克隆流程定义（服务端克隆）
   */
  static async cloneProcessDefinition(
    key: string,
    data: BpmnCloneProcessDefinitionRequest,
    version?: string
  ): Promise<BpmnProcessDefinition> {
    const res = await httpClient.post<
      { data?: BpmnProcessDefinition } & BpmnProcessDefinition
    >(`/api/v1/bpmn/process-definitions/${encodeURIComponent(key)}/clone${version ? `?version=${encodeURIComponent(version)}` : ''}`, data);
    return (res as { data?: BpmnProcessDefinition }).data ?? (res as BpmnProcessDefinition);
  }

  /**
   * 设置流程实例变量
   */
  static async setProcessInstanceVariables(
    id: string,
    variables: Record<string, unknown>
  ): Promise<void> {
    await httpClient.put(
      `/api/v1/bpmn/process-instances/${encodeURIComponent(id)}/variables`,
      { variables }
    );
  }

  /**
   * 获取单个 BPMN 任务
   */
  static async getTask(id: string): Promise<BpmnUserTask> {
    const res = await httpClient.get<{ data?: BpmnUserTask } & BpmnUserTask>(
      `/api/v1/bpmn/tasks/${encodeURIComponent(id)}`
    );
    return (res as { data?: BpmnUserTask }).data ?? (res as BpmnUserTask);
  }

  /**
   * 指派任务
   */
  static async assignTask(id: string, data: BpmnAssignTaskRequest): Promise<void> {
    await httpClient.put(
      `/api/v1/bpmn/tasks/${encodeURIComponent(id)}/assign`,
      data
    );
  }

  /** 改派使用待办的 taskId（流程任务标识），与列表数字主键 id 区分。 */
  static async reassignTask(taskId: string, data: BpmnReassignTaskRequest): Promise<void> {
    await httpClient.put(`/api/v1/bpmn/tasks/${encodeURIComponent(taskId)}/reassign`, data);
  }

  /**
   * 完成任务
   */
  static async completeTask(id: string, data?: BpmnCompleteTaskRequest): Promise<void> {
    await httpClient.put(
      `/api/v1/bpmn/tasks/${encodeURIComponent(id)}/complete`,
      data ?? {}
    );
  }

  /**
   * 获取审批历史
   */
  static async getApprovalHistory(
    processInstanceKey: string
  ): Promise<BpmnProcessApprovalDecision[]> {
    const res = await httpClient.get<
      { data?: BpmnProcessApprovalDecision[] } | BpmnProcessApprovalDecision[]
    >(
      `/api/v1/bpmn/process-instances/${encodeURIComponent(processInstanceKey)}/approval-history`
    );
    return (res as { data?: BpmnProcessApprovalDecision[] }).data ??
      (res as BpmnProcessApprovalDecision[]);
  }

  /**
   * 取消任务
   */
  static async cancelTask(id: string): Promise<void> {
    await httpClient.put(
      `/api/v1/bpmn/tasks/${encodeURIComponent(id)}/cancel`,
      {}
    );
  }

  /**
   * 设置任务变量
   */
  static async setTaskVariables(
    id: string,
    variables: Record<string, unknown>
  ): Promise<void> {
    await httpClient.put(
      `/api/v1/bpmn/tasks/${encodeURIComponent(id)}/variables`,
      { variables }
    );
  }

  /**
   * 获取单个版本
   */
  static async getVersion(key: string, version: string): Promise<BpmnProcessVersion> {
    return httpClient.get<BpmnProcessVersion>(
      `/api/v1/bpmn/versions/${encodeURIComponent(key)}/${encodeURIComponent(version)}`
    );
  }

  static async createCounterSignTask(
    id: string,
    data: BpmnCounterSignRequest
  ): Promise<BpmnCounterSignTask[]> {
    const res = await httpClient.post<
      { data?: BpmnCounterSignTask[] } & BpmnCounterSignTask[]
    >(`/api/v1/bpmn/tasks/${encodeURIComponent(id)}/counter-sign`, data);
    return (res as { data?: BpmnCounterSignTask[] }).data ?? (res as BpmnCounterSignTask[]);
  }

  /**
   * 获取版本列表
   *
   * 后端按 version 倒序返回该 key 的全部版本，data 直接是数组。
   */
  static async listVersions(key: string): Promise<BpmnProcessVersion[]> {
    const res = await httpClient.get<BpmnProcessVersion[]>('/api/v1/bpmn/versions', {
      processKey: key,
    });
    return Array.isArray(res) ? res : [];
  }

  /**
   * 导出工作流报告
   */
  static async exportReport(params: {
    workflowId: string;
    format: 'excel' | 'pdf';
    startDate: string;
    endDate: string;
  }): Promise<Blob> {
    const [workflow, workflowStats, instanceStats, taskStats] = await Promise.all([
      WorkflowApi.getWorkflow(params.workflowId).catch(() => null),
      WorkflowApi.getWorkflowStats(params.workflowId, {
        startDate: params.startDate,
        endDate: params.endDate,
      }),
      WorkflowApi.getInstanceStats({
        processDefinitionKey: params.workflowId,
        startDate: params.startDate,
        endDate: params.endDate,
      }),
      WorkflowApi.getTaskStats({
        processDefinitionKey: params.workflowId,
        startDate: params.startDate,
        endDate: params.endDate,
      }),
    ]);

    const rows = [
      ['报告类型', '工作流报告'],
      ['工作流ID', params.workflowId],
      ['工作流名称', workflow?.name || params.workflowId],
      ['开始日期', params.startDate],
      ['结束日期', params.endDate],
      ['总实例数', workflowStats.totalInstances || instanceStats.total],
      ['运行中实例', workflowStats.runningInstances || instanceStats.running],
      ['已完成实例', workflowStats.completedInstances || instanceStats.completed],
      ['失败实例', workflowStats.failedInstances],
      ['暂停实例', instanceStats.suspended],
      ['终止实例', instanceStats.terminated],
      ['总任务数', taskStats.totalTasks],
      ['已完成任务', taskStats.completedTasks],
      ['待办任务', taskStats.pendingTasks],
      ['逾期任务', taskStats.overdueTasks],
      ['平均任务完成时间', taskStats.averageCompletion],
      ['成功率', workflowStats.successRate],
      ['平均耗时', workflowStats.avgDuration],
      ['导出格式请求', params.format],
      ['导出时间', new Date().toISOString()],
    ];
    const csv = rows.map(row => row.map(WorkflowApi.escapeCSV).join(',')).join('\n');
    return new Blob([`\uFEFF${csv}`], { type: 'text/csv;charset=utf-8' });
  }
}

export default WorkflowApi;
export const WorkflowAPI = WorkflowApi;
