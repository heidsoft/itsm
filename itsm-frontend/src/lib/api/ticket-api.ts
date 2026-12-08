import { httpClient } from './http-client';
import { handleApiRequest } from './base-api-handler';
import { TicketStatus, TicketPriority } from '@/constants/taxonomy';
import type { WorkflowUserInfo } from '@/types/ticket-workflow-state';

// 枚举本体（含展示配置）在 @/constants/taxonomy；此处以值形式再导出，
// 使契约模块成为 status/priority 词表的唯一对外入口。
export { TicketStatus, TicketPriority };

/**
 * 工单 API 契约的唯一声明处。
 *
 * 字段逐一对齐后端 itsm-backend/dto/ticket_dto.go
 * （TicketResponse / ListTicketsResponse / CreateTicketRequest / UpdateTicketRequest /
 * ListTicketsRequest），状态词表对齐 itsm-backend/common/constants.go 的工单状态机
 * （单一事实来源，见 itsm-backend/repository/ticket/model.go CanTransitionTo）。
 *
 * lib/api/types.ts、lib/api/api-config.ts、types/ticket.ts 只能再导出本模块，
 * 不得另立字段。后端 DTO 把 status/priority/type 声明为 string，前端按词表收窄以便渲染，
 * 未知值仍由调用方的 Record<string, ...> 兜底。
 */

/** 工单 ITIL 类型词表；与后端 binding `oneof=incident service_request change ticket problem improvement` 一致 */
export const TICKET_TYPES = [
  'incident',
  'service_request',
  'change',
  'problem',
  'ticket',
  'improvement',
] as const;

export type TicketType = (typeof TICKET_TYPES)[number];

/** 把后端返回的自由字符串收窄为 TicketType */
export const isTicketType = (value: string): value is TicketType =>
  (TICKET_TYPES as readonly string[]).includes(value);

/** 工单来源；后端 TicketResponse 不返回该字段，仅前端筛选/展示使用 */
export type TicketSource = 'web' | 'email' | 'phone' | 'chat' | 'api' | 'mobile';

/**
 * 用户对象形状。工单接口已不再返回该结构（改用 requesterName/assigneeName 投影），
 * 仍被 incident/change/service-request 的旧声明引用。
 */
export interface UserBasicInfo {
  id: number;
  username: string;
  name: string;
  email: string;
  role: string;
}

/** 对应后端 dto.TicketResponse */
export interface Ticket {
  id: number;
  ticketNumber: string;
  title: string;
  description: string;
  status: TicketStatus;
  priority: TicketPriority;
  type: string;
  ticketTypeId?: number;
  ticketTypeCode?: string;
  ticketTypeName?: string;
  formFields?: Record<string, unknown>;
  requesterId: number;
  assigneeId?: number;
  tenantId: number;
  categoryId?: number;
  departmentId?: number;
  parentTicketId?: number;
  templateId?: number | null;
  version: number;
  createdAt: string;
  updatedAt: string;
  /** 报障人/处理人显示名，由服务端按当前租户投影；未命中时前端回退显示用户 ID */
  requesterName?: string;
  assigneeName?: string;
  resolution?: string;
  resolutionCategory?: string;
  resolvedAt?: string;
  closedAt?: string;
  firstResponseAt?: string;
  slaResponseDeadline?: string;
  slaResolutionDeadline?: string;
  rating?: number;
}

/** 后端标准列表信封 common.ListResponse：集合只在 items 下 */
export interface TicketListResponse {
  items: Ticket[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

/** 对应后端 dto.CreateTicketRequest */
export interface CreateTicketRequest {
  title: string;
  description?: string;
  priority: TicketPriority;
  type?: TicketType;
  ticketTypeId?: number;
  /** legacy 租户配置工单类型编码 */
  typeId?: string;
  category?: string;
  categoryId?: number;
  templateId?: number;
  assigneeId?: number;
  parentTicketId?: number;
  tagIds?: number[];
  tags?: string[];
  formFields?: Record<string, unknown>;
  attachments?: string[];
  workflowDefinitionKey?: string;
}

/** 对应后端 dto.UpdateTicketRequest（PUT/PATCH 共用同一 handler） */
export interface UpdateTicketRequest {
  title?: string;
  description?: string;
  priority?: TicketPriority;
  status?: TicketStatus;
  type?: TicketType;
  category?: string;
  categoryId?: number;
  assigneeId?: number;
  tags?: string[];
  resolution?: string;
  formFields?: Record<string, unknown>;
  /** 乐观锁版本；后端 Force 字段是 json:"-"，客户端不可传 */
  version?: number;
}

/** PUT /tickets/:id/status 请求体（后端 handlers/ticket/handler.go:349 匿名 struct） */
export interface UpdateStatusRequest {
  status: TicketStatus;
}

/** 对应后端 dto.AssignTicketRequest；后端只绑定 assigneeId，没有 reason/comment */
export interface AssignTicketRequest {
  assigneeId: number;
}

/** 对应后端 dto.EscalateTicketRequest；reason 必填，后端没有 level/assigneeId 字段 */
export interface EscalateTicketRequest {
  reason: string;
}

/**
 * 对应后端 dto.ResolveTicketRequest。
 * 后端同时接受 resolution 与 solution 是历史兼容，前端统一只发 resolution，不再双写。
 */
export interface ResolveTicketRequest {
  resolution: string;
  resolutionCategory?: string;
  workNotes?: string;
}

/** 对应后端 dto.CloseTicketRequest */
export interface CloseTicketRequest {
  closeReason?: string;
  closeNotes?: string;
  feedback?: string;
}

/**
 * 对应后端 dto.TicketExportRequest（POST /tickets/export，JSON body）。
 * 后端 handler 目前只消费 format 与 filters.status/priority。
 * format 只列后端真实实现的格式，pdf 会被后端拒绝为参数错误。
 */
export interface TicketExportRequest {
  format: 'csv' | 'excel';
  filters?: Pick<GetTicketsParams, 'status' | 'priority'>;
}

/** 对应后端 dto.ListTicketsRequest */
export interface GetTicketsParams {
  page?: number;
  pageSize?: number;
  status?: string;
  priority?: string;
  type?: string;
  category?: string;
  categoryId?: number;
  assigneeId?: number;
  requesterId?: number;
  parentTicketId?: number;
  templateId?: number;
  keyword?: string;
  dateFrom?: string;
  dateTo?: string;
  isOverdue?: boolean;
  // 只取尚未分配处理人的工单（后端 assignee_id IS NULL）。坐席「待领取」队列用。
  // 后端仅在调用者持 ticket:assign 时放开范围：无该权限时结果为空而不是 403，
  // 因为「读未分配单」本身是合法读操作，只是能力不足时不放宽。
  unassigned?: boolean;
  sortBy?: string;
  sortOrder?: 'asc' | 'desc';
}

/** 对应后端 dto.TicketStatusCount */
export interface TicketStatusCount {
  status: string;
  count: number;
}

/** 对应后端 dto.TicketPriorityCount */
export interface TicketPriorityCount {
  priority: string;
  count: number;
}

/** 对应后端 dto.TicketStatsWindowResponse（窗口回显，未传日期时缺省） */
export interface TicketStatsWindow {
  dateFrom: string;
  dateTo: string;
  days: number;
}

/** 对应后端 dto.TicketDailyTrendPoint */
export interface TicketDailyTrendPoint {
  date: string;
  created: number;
  resolved: number;
}

/** 对应后端 dto.TicketSLAComplianceResponse（租户口径，见 scope） */
export interface TicketSLACompliance {
  complianceRate: number;
  sampledTickets: number;
  violatedTickets: number;
  avgResponseMinutes: number;
  avgResolutionHours: number;
  windowDays: number;
  /** 固定为 'tenant'：SLA 达标率按租户全量计算，不跟随登录者的行级数据范围。 */
  scope: string;
}

/** 统计范围取值，与后端 dto.TicketStatsResponse.scope 词表一致。 */
export type TicketStatsScope = 'all' | 'department' | 'owner';

/** 对应后端 dto.TicketStatsResponse */
export interface TicketStatsResponse {
  total: number;
  open: number;
  inProgress: number;
  resolved: number;
  closed: number;
  pending: number;
  highPriority: number;
  overdue: number;
  // 租户全量的分组计数，只含真实存在的取值，顺序按后端词表基准。
  // 报表分布必须用它：前端拉一页列表自己数会被页长静默截断。
  byStatus: TicketStatusCount[];
  byPriority: TicketPriorityCount[];
  /** 计数器与分布跟随的行级数据范围，与 GET /api/v1/tickets 列表同一判定。 */
  scope: TicketStatsScope;
  /** 本次实际生效的统计窗口；未传日期时缺省，表示「可见范围内全量」。 */
  window?: TicketStatsWindow;
  /** 仅带窗口时返回；缺省表示本次未取趋势，不等于窗口内没有工单。 */
  dailyTrend?: TicketDailyTrendPoint[];
  /** 仅带窗口时返回；缺省表示 SLA 计时服务未接入或读数失败，不得渲染成 0%。 */
  sla?: TicketSLACompliance;
}

/** 对应 GET /api/v1/tickets/stats 的查询参数：dateFrom/dateTo 必须成对提供。 */
export interface GetTicketStatsParams {
  dateFrom?: string;
  dateTo?: string;
}

/**
 * 对应后端 service.TicketSLAInfo（GET /tickets/:id/sla 直接序列化该结构体）。
 * 后端把响应/解决拆成两套剩余时间与违约标记，前端不得合并成单一 isBreached。
 */
export interface TicketSLAInfo {
  ticketId: number;
  ticketNumber: string;
  priority: string;
  slaDefinitionId: number;
  slaDefinitionName: string;
  responseDeadline: string;
  resolutionDeadline: string;
  responseTimeLeftMinutes: number;
  isResponseBreached: boolean;
  resolutionTimeLeftMinutes: number;
  isResolutionBreached: boolean;
  firstResponseAt?: string;
  resolvedAt?: string;
}

// AI-Native：工单关联的配置项（受影响配置项区块使用）
export interface TicketConfigurationItem {
  id: number;
  name: string;
  ciType: string;
  status: string;
  serialNumber?: string;
}

/**
 * 单条工单抄送记录。
 *
 * 字段逐一对齐后端 itsm-backend/dto/ticket_workflow_dto.go 的 TicketCCRecordResponse。
 * user/addedBy 复用 WorkflowUserInfo（后端同名结构体，由 service.workflowUserInfoFromEnt
 * 用 user.Name 回填 fullName）：后端不发 `name` 键，前端类型若按 `user.name` 读取，
 * 「抄送人/添加人」两列就会一直落到 username。
 */
export interface TicketCCRecord {
  id: number;
  ticketId: number;
  ticketNumber: string;
  title: string;
  status: string;
  priority: string;
  user: WorkflowUserInfo;
  addedBy: WorkflowUserInfo;
  addedAt: string;
  isActive: boolean;
}

/**
 * 抄送列表信封。
 *
 * GET /api/v1/tickets/cc/my 与 GET /api/v1/tickets/:id/cc 都不分页
 * （service 用 Where(tenant_id)+All(ctx) 整表取回、Total=len(records)），
 * 所以契约只有 {items,total}，前端不得伪造 page/pageSize/totalPages。
 */
export interface ListTicketCCRecordsResponse {
  items: TicketCCRecord[];
  total: number;
}

export class TicketApi {
  // Get ticket list
  static async getTickets(params?: GetTicketsParams): Promise<TicketListResponse> {
    return handleApiRequest(httpClient.get<TicketListResponse>('/api/v1/tickets', params), {
      errorMessage: 'Failed to fetch tickets',
      silent: true,
    });
  }

  // Create ticket
  static async createTicket(data: CreateTicketRequest): Promise<Ticket> {
    return handleApiRequest(httpClient.post<Ticket>('/api/v1/tickets', data), {
      errorMessage: 'Failed to create ticket',
      showSuccess: true,
    });
  }

  // Get ticket details
  // id 支持数字 ID 与业务工单号(TKT-202609-000010):
  // 后端 GET /tickets/:id 在 Atoi 失败时会 fallback 到 GetTicketByNumber。
  static async getTicket(id: number | string): Promise<Ticket> {
    return handleApiRequest(httpClient.get<Ticket>(`/api/v1/tickets/${id}`), {
      errorMessage: 'Failed to fetch ticket details',
    });
  }

  // AI-Native：工单→配置项反向查询（受影响配置项）
  // 对应后端 GET /api/v1/tickets/:id/configuration-items
  static async getTicketConfigurationItems(id: number): Promise<TicketConfigurationItem[]> {
    return handleApiRequest(
      httpClient.get<TicketConfigurationItem[]>(`/api/v1/tickets/${id}/configuration-items`),
      {
        errorMessage: 'Failed to fetch ticket configuration items',
        silent: true,
      }
    );
  }

  // Update ticket status
  static async updateTicketStatus(id: number, status: TicketStatus): Promise<Ticket> {
    return handleApiRequest(httpClient.put<Ticket>(`/api/v1/tickets/${id}/status`, { status }), {
      errorMessage: 'Failed to update ticket status',
      showSuccess: true,
    });
  }

  // Update ticket information
  static async updateTicket(id: number, data: UpdateTicketRequest): Promise<Ticket> {
    return handleApiRequest(httpClient.put<Ticket>(`/api/v1/tickets/${id}`, data), {
      errorMessage: 'Failed to update ticket',
      showSuccess: true,
    });
  }

  // Delete ticket
  static async deleteTicket(id: number): Promise<void> {
    return handleApiRequest(httpClient.delete(`/api/v1/tickets/${id}`), {
      errorMessage: 'Failed to delete ticket',
      showSuccess: true,
    });
  }

  // Approve ticket - 使用后端实际的 workflow/approve 端点
  static async approveTicket(
    id: number,
    data: {
      action: 'approve' | 'reject' | 'delegate';
      comment?: string;
      ticketId: number;
      delegateToUserId?: number;
    }
  ): Promise<{
    success: boolean;
    message: string;
  }> {
    return httpClient.post(`/api/v1/tickets/workflow/approve`, data);
  }

  // Add comment
  static async addComment(
    id: number,
    content: string
  ): Promise<{
    id: number;
    ticketId: number;
    content: string;
    createdBy: number;
    createdAt: string;
    author?: {
      id: number;
      name: string;
      username: string;
    };
  }> {
    return httpClient.post(`/api/v1/tickets/${id}/comments`, { content });
  }

  // Assign ticket
  static async assignTicket(id: number, data: AssignTicketRequest): Promise<Ticket> {
    return httpClient.post<Ticket>(`/api/v1/tickets/${id}/assign`, data);
  }

  // Escalate ticket
  static async escalateTicket(id: number, data: EscalateTicketRequest): Promise<Ticket> {
    return httpClient.post<Ticket>(`/api/v1/tickets/${id}/escalate`, data);
  }

  // Resolve ticket
  static async resolveTicket(id: number, data: ResolveTicketRequest): Promise<Ticket> {
    return httpClient.post<Ticket>(`/api/v1/tickets/${id}/resolve`, data);
  }

  // Close ticket
  static async closeTicket(id: number, data: CloseTicketRequest = {}): Promise<Ticket> {
    return httpClient.post<Ticket>(`/api/v1/tickets/${id}/close`, data);
  }

  // Search tickets
  static async searchTickets(
    query: string,
    params?: { page?: number; pageSize?: number },
  ): Promise<TicketListResponse> {
    return httpClient.get<TicketListResponse>('/api/v1/tickets/search', { q: query, ...params });
  }

  // Get overdue tickets
  static async getOverdueTickets(params?: {
    page?: number;
    pageSize?: number;
  }): Promise<TicketListResponse> {
    return httpClient.get<TicketListResponse>('/api/v1/tickets/overdue', params);
  }

  // Get subtasks (child tickets)
  static async getSubtasks(parentTicketId: number): Promise<Ticket[]> {
    const response = await httpClient.get<Ticket[]>(`/api/v1/tickets/${parentTicketId}/subtasks`);
    return response ?? [];
  }

  // Create subtask
  static async createSubtask(parentTicketId: number, data: Partial<Ticket>): Promise<Ticket> {
    return httpClient.post<Ticket>(`/api/v1/tickets/${parentTicketId}/subtasks`, {
      ...data,
      parentTicketId: parentTicketId,
    });
  }

  // Update subtask
  static async updateSubtask(
    parentTicketId: number,
    subtaskId: number,
    data: Partial<Ticket>
  ): Promise<Ticket> {
    return httpClient.patch<Ticket>(
      `/api/v1/tickets/${parentTicketId}/subtasks/${subtaskId}`,
      data
    );
  }

  // Delete subtask
  static async deleteSubtask(parentTicketId: number, subtaskId: number): Promise<void> {
    return httpClient.delete(`/api/v1/tickets/${parentTicketId}/subtasks/${subtaskId}`);
  }

  // Get tickets by assignee
  static async getTicketsByAssignee(assigneeId: number): Promise<Ticket[]> {
    return httpClient.get<Ticket[]>(`/api/v1/tickets/assignee/${assigneeId}`);
  }

  // Get ticket activity log
  static async getTicketActivity(id: number): Promise<
    Array<{
      action: string;
      timestamp: string;
      userId: number;
      details: string;
    }>
  > {
    return httpClient.get(`/api/v1/tickets/${id}/activity`);
  }

  // Get ticket comments
  static async getTicketComments(id: number): Promise<{
    comments: Array<{
      id: number;
      ticketId: number;
      userId: number;
      content: string;
      isInternal: boolean;
      mentions: number[];
      attachments: number[];
      user?: {
        id: number;
        username: string;
        name: string;
        email: string;
        role?: string;
        department?: string;
        tenantId?: number;
      };
      createdAt: string;
      updatedAt: string;
    }>;
    total: number;
  }> {
    return httpClient.get(`/api/v1/tickets/${id}/comments`);
  }

  // Add ticket comment
  static async addTicketComment(
    id: number,
    data: {
      content: string;
      isInternal?: boolean;
      mentions?: number[];
      attachments?: number[];
    }
  ): Promise<{
    id: number;
    ticketId: number;
    userId: number;
    content: string;
    isInternal: boolean;
    mentions: number[];
    attachments: number[];
    user?: {
      id: number;
      username: string;
      name: string;
      email: string;
      role?: string;
      department?: string;
      tenantId?: number;
    };
    createdAt: string;
    updatedAt: string;
  }> {
    return httpClient.post(`/api/v1/tickets/${id}/comments`, data);
  }

  // Update ticket comment
  static async updateTicketComment(
    ticketId: number,
    commentId: number,
    data: {
      content?: string;
      isInternal?: boolean;
      mentions?: number[];
    }
  ): Promise<{
    id: number;
    ticketId: number;
    userId: number;
    content: string;
    isInternal: boolean;
    mentions: number[];
    attachments: number[];
    user?: {
      id: number;
      username: string;
      name: string;
      email: string;
      role?: string;
      department?: string;
      tenantId?: number;
    };
    createdAt: string;
    updatedAt: string;
  }> {
    return httpClient.put(`/api/v1/tickets/${ticketId}/comments/${commentId}`, data);
  }

  // Delete ticket comment
  static async deleteTicketComment(ticketId: number, commentId: number): Promise<void> {
    return httpClient.delete(`/api/v1/tickets/${ticketId}/comments/${commentId}`);
  }

  // Upload ticket attachment
  static async uploadTicketAttachment(
    id: number,
    file: File,
    onProgress?: (progress: number) => void
  ): Promise<{
    id: number;
    ticketId: number;
    fileName: string;
    fileUrl: string;
    fileSize: number;
    fileType: string;
    mimeType: string;
    uploadedBy: number;
    uploader?: {
      id: number;
      username: string;
      name: string;
      email: string;
    };
    createdAt: string;
  }> {
    const formData = new FormData();
    formData.append('file', file);

    return httpClient.post(`/api/v1/tickets/${id}/attachments`, formData, {
      onUploadProgress: onProgress,
    });
  }

  // Download ticket attachment
  static getAttachmentDownloadUrl(ticketId: number, attachmentId: number): string {
    return `/api/v1/tickets/${ticketId}/attachments/${attachmentId}`;
  }

  // Preview ticket attachment
  static getAttachmentPreviewUrl(ticketId: number, attachmentId: number): string {
    return `/api/v1/tickets/${ticketId}/attachments/${attachmentId}/preview`;
  }

  // Delete ticket attachment
  static async deleteTicketAttachment(ticketId: number, attachmentId: number): Promise<void> {
    return httpClient.delete(`/api/v1/tickets/${ticketId}/attachments/${attachmentId}`);
  }

  // Get ticket workflow state - 使用后端实际的 workflow/state 端点
  static async getTicketWorkflow(id: number): Promise<{
    ticketId: number;
    currentStatus: string;
    availableActions: Array<{
      action: string;
      label: string;
      requiresComment: boolean;
    }>;
    workflowHistory: Array<{
      fromStatus: string;
      toStatus: string;
      action: string;
      performedAt: string;
      performedBy: number;
      comment?: string;
    }>;
  }> {
    return httpClient.get(`/api/v1/tickets/${id}/workflow/state`);
  }

  // Accept ticket (接单)
  static async acceptTicket(ticketId: number): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/accept`, { ticketId: ticketId });
  }

  /**
   * 解决工单（走 /tickets/workflow/* 事务服务）。
   * 与 resolveTicket 的区别：该入口在同事务内推进 BPMN 待办并写流转记录，
   * /tickets/:id/resolve 只改工单表。详情页的动作入口一律使用本方法。
   */
  static async resolveTicketWorkflow(
    ticketId: number,
    data: { resolution?: string; solution?: string; resolutionCategory?: string; workNotes?: string } = {}
  ): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/resolve`, { ticketId, ...data });
  }

  /** 关闭工单（走 /tickets/workflow/* 事务服务，同事务推进流程到终态）。 */
  static async closeTicketWorkflow(
    ticketId: number,
    data: { closeReason?: string; closeNotes?: string } = {}
  ): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/close`, { ticketId, ...data });
  }

  // Reject ticket (驳回)
  static async rejectTicket(ticketId: number, reason: string): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/reject`, { ticketId: ticketId, reason });
  }

  // Withdraw ticket (撤回)
  static async withdrawTicket(ticketId: number, reason?: string): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/withdraw`, { ticketId: ticketId, reason });
  }

  // Forward ticket (转发)
  static async forwardTicket(
    ticketId: number,
    toUserId: number,
    comment?: string
  ): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/forward`, {
      ticketId: ticketId,
      toUserId: toUserId,
      comment,
    });
  }

  // CC ticket (抄送)
  static async ccTicket(
    ticketId: number,
    ccUserIds: number[],
    comment?: string,
    notifyChannels?: string[]
  ): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/cc`, {
      ticketId: ticketId,
      ccUsers: ccUserIds,
      comment,
      notifyChannels,
    });
  }

  static async getMyCCRecords(): Promise<ListTicketCCRecordsResponse> {
    return httpClient.get<ListTicketCCRecordsResponse>(`/api/v1/tickets/cc/my`);
  }

  static async getTicketCCRecords(ticketId: number): Promise<ListTicketCCRecordsResponse> {
    return httpClient.get<ListTicketCCRecordsResponse>(`/api/v1/tickets/${ticketId}/cc`);
  }

  // Reopen ticket (重开)
  static async reopenTicket(ticketId: number, reason?: string): Promise<{ message: string }> {
    return httpClient.post(`/api/v1/tickets/workflow/reopen`, { ticketId: ticketId, reason });
  }

  // Update workflow step
  static async updateWorkflowStep(
    ticketId: number,
    stepId: number,
    data: {
      status: string;
      comments?: string;
      assigneeId?: number;
    }
  ): Promise<{
    id: number;
    stepName: string;
    stepOrder: number;
    status: string;
    assigneeId?: number;
    startedAt?: string;
    completedAt?: string;
    comments?: string;
  }> {
    return httpClient.put(`/api/v1/tickets/${ticketId}/workflow/${stepId}`, data);
  }

  // Add ticket tags
  static async addTicketTags(
    id: number,
    tags: string[]
  ): Promise<{
    success: boolean;
    ticketId: number;
    tags: string[];
    message: string;
  }> {
    return httpClient.post(`/api/v1/tickets/${id}/tags`, { tags });
  }

  // Remove ticket tags
  static async removeTicketTags(
    id: number,
    tags: string[]
  ): Promise<{
    success: boolean;
    ticketId: number;
    removedTags: string[];
    remainingTags: string[];
    message: string;
  }> {
    return httpClient.request({
      method: 'DELETE',
      url: `/api/v1/tickets/${id}/tags`,
      data: { tags },
    });
  }

  // Get ticket history
  static async getTicketHistory(id: number): Promise<
    Array<{
      id: number;
      action: string;
      details?: string;
      createdAt: string;
      userId?: number;
      userName?: string;
      oldValue?: string | null;
      newValue?: string | null;
    }>
  > {
    return httpClient.get(`/api/v1/tickets/${id}/history`);
  }

  // Batch delete tickets
  static async batchDeleteTickets(ticketIds: number[]): Promise<void> {
    return httpClient.request({
      method: 'DELETE',
      url: '/api/v1/tickets/batch-delete',
      data: { ticketIds: ticketIds },
    });
  }

  // Get ticket statistics
  // 不传日期时后端保持「可见范围内全量」旧口径（工作台/列表页卡片依赖这一点）；
  // dateFrom/dateTo 必须成对提供，缺一端后端返回 400 而不是静默补全。
  static async getTicketStats(params?: GetTicketStatsParams): Promise<TicketStatsResponse> {
    return httpClient.get<TicketStatsResponse>('/api/v1/tickets/stats', params);
  }

  // Export tickets
  static async exportTickets(data: TicketExportRequest): Promise<Blob> {
    const response = await httpClient.request<Blob>({
      method: 'POST',
      url: '/api/v1/tickets/export',
      data,
      responseType: 'blob',
    });
    return response;
  }

  // Batch update tickets
  static async batchUpdateTickets(
    ticketIds: number[],
    action: string,
    data?: Record<string, unknown>
  ): Promise<void> {
    return httpClient.post('/api/v1/tickets/batch-assign', {
      ticketIds: ticketIds,
      action,
      data,
    });
  }

  // Get ticket templates
  // 后端列表不分页也不支持 category 过滤（信封只有 items + total），
  // 因此这里不声明任何分页/过滤参数——发送过去只会被忽略。
  static async getTemplates(): Promise<{
    items: Array<{
      id: number;
      name: string;
      description: string;
      category: string;
      priority: string;
      fields?: Array<Record<string, unknown>>;
      formFields: Record<string, unknown>;
      workflowSteps?: Array<Record<string, unknown>>;
      isActive: boolean;
      createdAt: string;
      updatedAt: string;
    }>;
    total: number;
  }> {
    return httpClient.get('/api/v1/tickets/templates');
  }

  static async getTemplate(id: number | string): Promise<{
    id: number;
    name: string;
    description: string;
    category: string;
    priority: string;
    fields?: Array<Record<string, unknown>>;
    formFields: Record<string, unknown>;
    workflowSteps?: Array<Record<string, unknown>>;
    isActive: boolean;
    createdAt: string;
    updatedAt: string;
  }> {
    return httpClient.get(`/api/v1/tickets/templates/${id}`);
  }

  // Create ticket template
  static async createTemplate(payload: {
    name: string;
    description?: string;
    category?: string;
    priority?: string;
    formFields?: Record<string, unknown>;
    fields?: Array<Record<string, unknown>>;
    workflowSteps?: Array<Record<string, unknown>>;
    isActive?: boolean;
  }): Promise<unknown> {
    return httpClient.post('/api/v1/tickets/templates', payload);
  }

  // Update ticket template
  static async updateTemplate(
    id: number | string,
    payload: {
      name?: string;
      description?: string;
      category?: string;
      priority?: string;
      formFields?: Record<string, unknown>;
      fields?: Array<Record<string, unknown>>;
      workflowSteps?: Array<Record<string, unknown>>;
      isActive?: boolean;
    }
  ): Promise<unknown> {
    return httpClient.put(`/api/v1/tickets/templates/${id}`, payload);
  }

  // Delete ticket template
  static async deleteTemplate(id: number | string): Promise<void> {
    return httpClient.delete(`/api/v1/tickets/templates/${id}`);
  }

  // Copy ticket template（后端按源模板整份复制，name 省略时使用「原名 - 副本」）
  static async copyTemplate(id: number | string, name?: string): Promise<unknown> {
    return httpClient.post(`/api/v1/tickets/templates/${id}/copy`, name ? { name } : {});
  }

  // Update template status
  static async updateTemplateStatus(id: number | string, isActive: boolean): Promise<unknown> {
    return httpClient.patch(`/api/v1/tickets/templates/${id}/status`, { isActive });
  }

  // Get ticket SLA info
  static async getTicketSLA(id: number): Promise<TicketSLAInfo> {
    return httpClient.get<TicketSLAInfo>(`/api/v1/tickets/${id}/sla`);
  }
}

// 统一导出别名
export const TicketAPI = TicketApi;
export default TicketAPI;
