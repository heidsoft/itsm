import { API_BASE_URL } from '@/lib/api/api-config';
import { getTenantCode } from '@/lib/auth/token-storage';
import { httpClient } from '@/lib/api/http-client';
import { ServiceRequestStatus } from '@/constants/service-request';
import type { ServiceRequestPriority } from '@/types/service-catalog';

export interface ServiceRequest {
  id: number;
  requestNumber: string;
  catalogId: number;
  requesterId: number;
  status: ServiceRequestStatus;
  title?: string;
  reason?: string;
  /**
   * 审批求值上下文用的可信优先级（后端 QA-0499 / PR #538）。
   * 后端恒定返回；缺省时后端归一为 medium。
   */
  priority?: ServiceRequestPriority;
  formData?: Record<string, unknown>;
  costCenter?: string;
  dataClassification?: 'public' | 'internal' | 'confidential' | 'restricted';
  needsPublicIp?: boolean;
  sourceIpWhitelist?: string[];
  expireAt?: string | null;
  complianceAck: boolean;
  currentLevel: number;
  totalLevels: number;
  /**
   * 后端判定的「当前用户是否具备当前审批节点的审批资格」。
   * 决定是否渲染「通过/拒绝」按钮——只按状态渲染会让越权者看到必然失败的入口。
   */
  canApprove?: boolean;
  manualDeliveryTarget?: 'provisioning' | 'delivered';
  version: number;
  processorId?: number;
  approvedAt?: string;
  startedAt?: string;
  completedAt?: string;
  completionNote?: string;
  lastError?: string;
  createdAt: string;
  updatedAt: string;
  approvals?: ServiceRequestApproval[];
  catalog?: {
    id: number;
    name: string;
    category: string;
    description: string;
    deliveryTime: string;
    /** 服务类型：vm|rds|oss|network|storage|security|custom。决定是否支持自动云资源交付。 */
    serviceType?: string;
  };
  requester?: {
    id: number;
    username: string;
    name: string;
    email: string;
    department: string;
  };
}

/**
 * 审批步骤记录：与后端 dto.ServiceRequestApprovalResponse 逐字段对齐，
 * 是本接口唯一的类型来源。
 */
export interface ServiceRequestApproval {
  id: number;
  serviceRequestId: number;
  level: number;
  step: string;
  status: string;
  approverId?: number;
  approverName?: string;
  action?: string;
  comment?: string;
  createdAt: string;
  processedAt?: string;
  timeoutHours?: number;
  dueAt?: string;
  isEscalated?: boolean;
  delegatedToId?: number;
  escalationReason?: string;
}

export interface ServiceRequestListResponse {
  items: ServiceRequest[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

/**
 * GET /api/v1/service-requests 的查询条件（不含 userId：操作者身份只取认证上下文）。
 *
 * 数据可见性完全由后端 DataScope 决定，前端不通过参数放宽权限：
 * - 普通用户仅本人创建/处理的请求单；
 * - 持有 service_request:provision 的服务台在可见范围内额外包含本租户无人受理单；
 * - 管理员可见全租户。
 * scope=queue / unclaimed=true 只取可见范围内的「未受理」子集，不放宽可见性。
 */
export interface ServiceRequestListParams {
  page?: number;
  pageSize?: number;
  status?: string;
  keyword?: string;
  scope?: 'me' | 'queue';
  unclaimed?: boolean;
  catalogId?: number;
  serviceType?: string;
  createdFrom?: string;
  createdTo?: string;
}

export interface CreateServiceRequestRequest {
  catalogId: number;
  title?: string;
  reason?: string;
  formData?: Record<string, unknown>;
  costCenter?: string;
  dataClassification?: 'public' | 'internal' | 'confidential' | 'restricted';
  needsPublicIp?: boolean;
  sourceIpWhitelist?: string[];
  expireAt?: string;
  complianceAck: boolean;
}

export interface UpdateServiceRequestStatusRequest {
  status:
    | 'submitted'
    | 'manager_approved'
    | 'it_approved'
    | 'security_approved'
    | 'provisioning'
    | 'delivered'
    | 'failed'
    | 'rejected'
    | 'cancelled';
}

export interface ServiceRequestApprovalActionRequest {
  action: 'approve' | 'reject';
  comment?: string;
}

/**
 * 分派/转派服务请求履约责任人请求（POST /api/v1/service-requests/:id/assign）。
 * 身份与租户归属只由后端认证上下文判定，前端禁止发送 tenantId/actorId。
 */
export interface ServiceRequestAssignmentRequest {
  assigneeId: number;
  reason?: string;
}

class ServiceRequestAPI {
  private baseURL: string;

  constructor() {
    this.baseURL = API_BASE_URL;
  }

  private async request<T>(endpoint: string, options: RequestInit = {}): Promise<T> {
    const tenantCode = getTenantCode();
    // 认证凭证只由后端 httpOnly cookie 承载，JS 读不到，因此这里不再从 cookie 里
    // 拼 Authorization 头（该分支在浏览器中永远拿不到值，只会造成第二套认证假象）。

    // 为 mutating 请求添加 CSRF token（与 httpClient 保持一致）
    const method = (options.method || 'GET').toUpperCase();
    const csrfHeaders: Record<string, string> = {};
    if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(method)) {
      try {
        const csrfToken = await httpClient.getCSRFTokenForExternal();
        if (csrfToken) {
          csrfHeaders['X-CSRF-Token'] = csrfToken;
        }
      } catch {
        // CSRF token 获取失败不阻塞请求
      }
    }

    try {
      const response = await fetch(`${this.baseURL}${endpoint}`, {
        ...options,
        credentials: 'include',
        headers: {
          'Content-Type': 'application/json',
          ...(tenantCode && { 'X-Tenant-Code': tenantCode }),
          ...csrfHeaders,
          ...options.headers,
        },
      });

      if (!response.ok) {
        // 后端统一返回 {code,message,data} 信封：优先透出领域文案，
        // 让用户看到「交付配置不完整，请检查…可地域与凭据」这类可行动提示，
        // 而不是把 `API Error: 500 Internal Server Error - {...}` 原始报文
        // 直接抛给界面（prod 实测 O1）。
        const errorText = await response.text();
        let serverMessage = '';
        try {
          const parsed = JSON.parse(errorText);
          if (parsed && typeof parsed.message === 'string' && parsed.message.trim()) {
            serverMessage = parsed.message.trim();
          }
        } catch {
          // 非 JSON 响应（如网关错误页）：退回状态码文案，不透出原始 HTML。
        }
        throw new Error(
          serverMessage || `请求失败（HTTP ${response.status}），请稍后重试或联系管理员`
        );
      }

      const data = await response.json();

      // Check backend response code field
      if (data.code !== 0) {
        throw new Error(data.message || 'Request failed');
      }

      // Backend rotates the CSRF cookie after every successful mutation; invalidate
      // the cache so the next mutation forces a fresh token (otherwise stale cache
      // races with the rotated cookie and triggers 403 "CSRF token mismatch").
      if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(method)) {
        httpClient.invalidateCSRFToken();
      }

      return data.data; // Backend response format: { code, message, data }
    } catch (error) {
      // console.error('API request failed:', error);
      throw error;
    }
  }

  private normalizeRequest(raw: any): ServiceRequest {
    const catalogId = raw?.catalogId;
    const requesterId = raw?.requesterId;
    const createdAt = raw?.createdAt;
    const updatedAt = raw?.updatedAt;
    return {
      ...raw,
      catalogId,
      requesterId,
      ciId: raw?.ciId,
      formData: raw?.formData ?? {},
      costCenter: raw?.costCenter,
      dataClassification: raw?.dataClassification,
      needsPublicIp: raw?.needsPublicIp ?? raw?.needsPublicIP,
      sourceIpWhitelist: raw?.sourceIpWhitelist ?? raw?.sourceIPWhitelist,
      expireAt: raw?.expireAt,
      complianceAck: raw?.complianceAck,
      currentLevel: raw?.currentLevel,
      totalLevels: raw?.totalLevels,
      canApprove: raw?.canApprove,
      createdAt,
      updatedAt,
      catalog: raw?.catalog || {
        id: catalogId,
        name: raw?.serviceName || (catalogId ? `服务 #${catalogId}` : '未知服务'),
        category: raw?.category || '',
        description: raw?.reason || '',
        deliveryTime: raw?.deliveryTime || raw?.deliveryTime || '',
        // 后端未下发目录项时没有类型证据，保留 undefined：
        // 界面据此「不擅自断言」，而不是猜成 vm 去开云资源。
        serviceType: undefined,
      },
      requester: raw?.requester || {
        id: requesterId,
        username: raw?.requesterName || raw?.requestedByName || '',
        name: raw?.requesterName || raw?.requestedByName || (requesterId ? `用户 #${requesterId}` : '-'),
        email: raw?.requestedByEmail || '',
        department: '',
      },
    } as ServiceRequest;
  }

  /**
   * 列表信封只有一个形状：`{items,total,page,pageSize,totalPages}`。
   * 这里只逐项补全展示字段，分页元数据原样透传；键名与默认值的猜测已随
   * normalizeList 一起删除，因为后端 common.SuccessWithPagination 恒定输出五键。
   */
  private mapList(raw: ServiceRequestListResponse): ServiceRequestListResponse {
    return { ...raw, items: raw.items.map(item => this.normalizeRequest(item)) };
  }

  /**
   * 服务请求全量读面（GET /api/v1/service-requests）。
   * 服务台「待受理队列」「履约队列」「已交付」与管理员视图共用此入口；
   * 参数仅表达过滤条件，可见范围由后端按认证身份判定。
   */
  async getServiceRequests(
    params: ServiceRequestListParams = {}
  ): Promise<ServiceRequestListResponse> {
    const searchParams = new URLSearchParams();

    if (params.page) searchParams.append('page', params.page.toString());
    if (params.pageSize) searchParams.append('pageSize', params.pageSize.toString());
    if (params.status && params.status !== 'all') searchParams.append('status', params.status);
    if (params.keyword?.trim()) searchParams.append('keyword', params.keyword.trim());
    if (params.scope) searchParams.append('scope', params.scope);
    if (params.unclaimed) searchParams.append('unclaimed', 'true');
    if (params.catalogId && params.catalogId > 0) {
      searchParams.append('catalogId', params.catalogId.toString());
    }
    if (params.serviceType?.trim()) searchParams.append('serviceType', params.serviceType.trim());
    if (params.createdFrom) searchParams.append('createdFrom', params.createdFrom);
    if (params.createdTo) searchParams.append('createdTo', params.createdTo);

    const qs = searchParams.toString();
    const resp = await this.request<ServiceRequestListResponse>(
      `/api/v1/service-requests${qs ? `?${qs}` : ''}`
    );
    return this.mapList(resp);
  }

  // Get current user's service request list
  async getUserServiceRequests(
    params: {
      page?: number;
      pageSize?: number;
      status?: string;
    } = {}
  ): Promise<ServiceRequestListResponse> {
    const searchParams = new URLSearchParams();

    if (params.page) searchParams.append('page', params.page.toString());
    if (params.pageSize) searchParams.append('pageSize', params.pageSize.toString());
    if (params.status && params.status !== 'all') searchParams.append('status', params.status);

    const resp = await this.request<ServiceRequestListResponse>(
      `/api/v1/service-requests/me?${searchParams.toString()}`
    );
    return this.mapList(resp);
  }

  // Get pending approvals (approver inbox)
  async getPendingApprovals(
    params: { page?: number; pageSize?: number } = {}
  ): Promise<ServiceRequestListResponse> {
    const searchParams = new URLSearchParams();
    if (params.page) searchParams.append('page', params.page.toString());
    if (params.pageSize) searchParams.append('pageSize', params.pageSize.toString());
    const qs = searchParams.toString();
    const resp = await this.request<ServiceRequestListResponse>(
      `/api/v1/service-requests/approvals/pending${qs ? `?${qs}` : ''}`
    );
    return this.mapList(resp);
  }

  // Get service request details
  async getServiceRequestDetails(id: number): Promise<ServiceRequest> {
    const resp = await this.request<ServiceRequest>(`/api/v1/service-requests/${id}`);
    return this.normalizeRequest(resp);
  }

  // Create service request
  async createServiceRequest(data: CreateServiceRequestRequest): Promise<ServiceRequest> {
    const resp = await this.request<ServiceRequest>('/api/v1/service-requests', {
      method: 'POST',
      body: JSON.stringify(data),
    });
    return this.normalizeRequest(resp);
  }

  // Update service request status (admin operation)
  async updateServiceRequestStatus(
    id: number,
    status: string,
    comment?: string
  ): Promise<ServiceRequest> {
    const resp = await this.request<ServiceRequest>(`/api/v1/service-requests/${id}/status`, {
      method: 'PUT',
      body: JSON.stringify({ status, comment }),
    });
    return this.normalizeRequest(resp);
  }

  /**
   * 分派或转派已受理请求的履约责任人。
   * 后端校验操作资格、目标同租户/活跃/履约角色与版本 CAS；409 表示并发分派已有赢家。
   */
  async assignServiceRequest(
    id: number,
    payload: ServiceRequestAssignmentRequest
  ): Promise<ServiceRequest> {
    const resp = await this.request<ServiceRequest>(`/api/v1/service-requests/${id}/assign`, {
      method: 'POST',
      body: JSON.stringify({
        assigneeId: payload.assigneeId,
        ...(payload.reason?.trim() ? { reason: payload.reason.trim() } : {}),
      }),
    });
    return this.normalizeRequest(resp);
  }

  // Apply approval action on current step
  async applyApprovalAction(
    id: number,
    payload: ServiceRequestApprovalActionRequest
  ): Promise<ServiceRequest> {
    const resp = await this.request<ServiceRequest>(`/api/v1/service-requests/${id}/approvals`, {
      method: 'POST',
      body: JSON.stringify(payload),
    });
    return this.normalizeRequest(resp);
  }

  // Health check
  async healthCheck(): Promise<{ status: string }> {
    // backend exposes public health endpoint under /api/v1/health
    return this.request<{ status: string }>('/api/v1/health');
  }

  // ==================== Provisioning Tasks ====================

  // Start provisioning for a service request
  async startProvisioning(serviceRequestId: number): Promise<{ task: ProvisioningTask }> {
    return this.request<{ task: ProvisioningTask }>(
      `/api/v1/service-requests/${serviceRequestId}/provision`,
      {
        method: 'POST',
      }
    );
  }

  // List provisioning tasks for a service request
  async listProvisioningTasks(serviceRequestId: number): Promise<ProvisioningTask[]> {
    return this.request<ProvisioningTask[]>(
      `/api/v1/service-requests/${serviceRequestId}/provisioning-tasks`
    );
  }

  // Execute a provisioning task
  async executeProvisioningTask(taskId: number): Promise<ProvisioningTask> {
    return this.request<ProvisioningTask>(`/api/v1/provisioning-tasks/${taskId}/execute`, {
      method: 'POST',
    });
  }

  // Retry a failed provisioning task (re-queued, not executed synchronously)
  async retryProvisioningTask(taskId: number, reason?: string): Promise<ProvisioningTask> {
    return this.request<ProvisioningTask>(`/api/v1/provisioning-tasks/${taskId}/retry`, {
      method: 'POST',
      body: JSON.stringify({ reason: reason ?? '' }),
    });
  }

  // Manually resolve a provisioning task when automatic retry cannot succeed.
  // note is mandatory server-side: a takeover without a stated basis is unauditable.
  async resolveProvisioningTask(
    taskId: number,
    outcome: 'delivered' | 'failed',
    note: string
  ): Promise<ProvisioningTask> {
    return this.request<ProvisioningTask>(`/api/v1/provisioning-tasks/${taskId}/resolve`, {
      method: 'POST',
      body: JSON.stringify({ outcome, note }),
    });
  }

  // ==================== 兼容别名 ====================

  /** @deprecated 使用 getServiceRequestDetails */
  async getServiceRequest(id: number): Promise<ServiceRequest> {
    return this.getServiceRequestDetails(id);
  }

  /** @deprecated 使用 applyApprovalAction */
  async applyApproval(id: number, action: string, comment?: string): Promise<ServiceRequest> {
    return this.applyApprovalAction(id, { action: action as 'approve' | 'reject', comment });
  }
}

export interface ProvisioningTask {
  id: number;
  serviceRequestId: number;
  provider: string;
  resourceType: string;
  status: 'pending' | 'running' | 'succeeded' | 'failed';
  payload?: Record<string, unknown>;
  result?: Record<string, unknown>;
  errorMessage?: string;
  /** 已执行次数（含正在运行的那次）。重试本身不加，领取时才 +1。 */
  attemptCount: number;
  /** 服务端下发的重试上限；attemptCount >= maxAttempts 时只能人工判定。 */
  maxAttempts: number;
  lastAttemptAt?: string;
  /** 人工接管留痕：谁判定的。 */
  resolvedByUserId?: number;
  /** 人工接管留痕：判定依据。 */
  resolutionNote?: string;
  createdAt: string;
  updatedAt: string;
}

export const serviceRequestAPI = new ServiceRequestAPI();
