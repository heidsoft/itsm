// Browser requests default to same-origin so production traffic goes through the
// reverse proxy. Server-side requests are redirected to ITSM_BACKEND_URL by
// HttpClient without exposing the container hostname to the browser bundle.
export const API_BASE_URL = process.env.NEXT_PUBLIC_API_URL || '';
export const API_VERSION = process.env.NEXT_PUBLIC_API_VERSION || 'v1';
export const API_TIMEOUT = parseInt(process.env.NEXT_PUBLIC_API_TIMEOUT || '30000');

// 通用 API 响应接口
export interface ApiResponse<T> {
  code: number;
  message: string;
  data: T;
}

// API 错误码定义
export const API_ERROR_CODES = {
  SUCCESS: 0,
  PARAM_ERROR: 1001,
  VALIDATION_ERROR: 1002,
  AUTH_FAILED: 2001,
  FORBIDDEN: 2003,
  NOT_FOUND: 4004,
  INTERNAL_ERROR: 5001,
} as const;

// 分页请求接口
export interface PaginationRequest {
  page?: number;
  pageSize?: number;
}

// 分页响应接口
export interface PaginationResponse<T> {
  items: T[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

// 租户相关接口
export interface Tenant {
  id: number;
  name: string;
  code: string;
  domain?: string;
  type:
    | 'standard'
    | 'internal'
    | 'saas_customer'
    | 'msp_provider'
    | 'msp_customer'
    | 'msp'
    | 'customer'
    // Legacy frontend/session values kept for compatibility with existing auth state.
    | 'trial'
    | 'professional'
    | 'enterprise';
  status: 'active' | 'suspended' | 'expired' | 'deleted';
  // 会话视图（/auth/session）只给租户摘要、不返回时间戳，所以这三个字段是可选的；
  // 声明成必填只会逼调用方伪造时间。
  createdAt?: string;
  updatedAt?: string;
  expiresAt?: string;
  settings?: Record<string, unknown>;
  // 资源使用读数（缺陷 O8）。由列表端点按租户聚合填充；详情/创建/更新响应
  // 不做聚合，字段缺席。缺席语义是「未计算」，**不是** 0 —— 展示层必须显示「—」
  // 而不是 `|| 0`（Default Tenant 显示「0 用户 0 工单」而实际有 3 用户 2 工单
  // 正是这个口径错误）。
  userCount?: number;
  ticketCount?: number;
}

export interface TenantListResponse {
  items: Tenant[];
  total: number;
  page: number;
  pageSize: number;
  totalPages?: number;
}

// 租户产品基线的单组件只读验证结果
export interface TenantComponentVerification {
  component: string;
  verified: boolean;
  error?: string;
}

// 租户产品基线安装状态：ready 由逐组件只读验证决定，不看命令表面状态
export interface TenantInitializationStatus {
  tenantId: number;
  templateVersion: string;
  recordedVersion?: string;
  recordedAt?: string;
  commandId?: number;
  commandStatus: 'none' | 'pending' | 'processing' | 'succeeded' | 'dead_letter';
  commandAttempts: number;
  commandError?: string;
  ready: boolean;
  components: TenantComponentVerification[];
}

export interface CreateTenantRequest {
  name: string;
  code: string;
  domain?: string;
  type: string;
  expiresAt?: string;
  settings?: Record<string, unknown>;
}

export interface UpdateTenantRequest {
  name?: string;
  domain?: string;
  type?: string;
  status?: string;
  expiresAt?: string;
  settings?: Record<string, unknown>;
}

export interface GetTenantsParams {
  page?: number;
  pageSize?: number;
  status?: string;
  type?: string;
  search?: string;
}

// 工单契约的唯一声明处在 ./ticket-api（对齐后端 dto/ticket_dto.go）。
// 这里只补前端视图字段，不得重复定义契约字段。
import type { Ticket as TicketContract } from './ticket-api';

export type {
  CreateTicketRequest,
  GetTicketsParams,
  TicketListResponse,
  TicketSource,
  TicketStatsResponse,
  TicketType,
  UpdateStatusRequest,
  UpdateTicketRequest,
  UserBasicInfo,
} from './ticket-api';
export { TicketStatus, TicketPriority } from '@/constants/taxonomy';

/**
 * 兼容旧页面使用的工单类型。
 * 下列附加字段后端 dto.TicketResponse 并不返回，属于待清理的前端遗留视图字段；
 * 新代码请使用 ./ticket-api 的 Ticket 契约类型。
 */
export interface Ticket extends TicketContract {
  tenant?: Tenant;
  subcategory?: string;
  impact?: string;
  urgency?: string;
  workNotes?: string;
  businessValue?: string;
  customFields?: Record<string, unknown>;
}

// 附件接口
export interface Attachment {
  id: number;
  filename: string;
  originalName: string;
  fileSize: number;
  mimeType: string;
  url: string;
  uploadedBy: number;
  uploadedAt: string;
  uploader?: User;
}

// 工作流步骤接口
export interface WorkflowStep {
  id: number;
  stepName: string;
  stepOrder: number;
  status: 'pending' | 'in_progress' | 'completed' | 'skipped';
  assigneeId?: number;
  assignee?: User;
  startedAt?: string;
  completedAt?: string;
  comments?: string;
  requiredApproval: boolean;
  approvalStatus?: 'pending' | 'approved' | 'rejected';
  approvalComments?: string;
}

// 评论接口
export interface Comment {
  id: number;
  ticketId?: number;
  content: string;
  type?: 'comment' | 'work_note' | 'system';
  createdBy?: number;
  userId?: number;
  createdAt: string;
  updatedAt?: string;
  author?: User;
  isInternal: boolean;
  mentions?: number[];
  attachments?: number[];
  user?: {
    id: number;
    username: string;
    name: string;
    email: string;
    role?: string;
    department?: string;
    tenantId?: number;
  };
}

// SLA信息接口
export interface SLAInfo {
  slaId: number;
  slaName: string;
  responseTime: number; // 分钟
  resolutionTime: number; // 分钟
  startTime: string;
  dueTime: string;
  breachTime?: string;
  status: 'active' | 'breached' | 'completed';
}

export interface User {
  id: number;
  username: string;
  email: string;
  name: string;
  tenantId?: number;
  role?: string;
  department?: string;
  permissions?: string[];
  createdAt?: string;
  updatedAt?: string;
}

// 服务目录相关接口（添加租户支持）
export interface ServiceCatalog {
  id: number;
  name: string;
  description: string;
  category: string;
  price?: number;
  tenantId: number;
  isActive: boolean;
  formSchema?: Record<string, unknown>;
  createdAt: string;
  updatedAt: string;
  tenant?: Tenant;
}

export interface ServiceRequest {
  id: number;
  catalogId: number;
  requesterId: number;
  tenantId: number;
  status: string;
  reason: string;
  formData?: Record<string, unknown>;
  createdAt: string;
  updatedAt: string;
  catalog?: ServiceCatalog;
  requester?: User;
  tenant?: Tenant;
}

// 角色相关接口
// 与后端 dto.RoleDTO 逐字段对齐
export interface Role {
  id: number;
  name: string;
  code?: string;
  description: string;
  permissions: string[];
  status?: 'active' | 'inactive';
  isSystem?: boolean;
  userCount?: number;
  /** 数据范围：all / department / owner */
  dataScope?: string;
  tenantId?: number;
  createdAt: string;
  updatedAt: string;
}

// 与后端 dto.RoleListResponse 逐字段对齐（集合键是平台标准的 items）
export interface RoleListResponse {
  items: Role[];
  total: number;
  page: number;
  pageSize: number;
  totalPages?: number;
}

export interface CreateRoleRequest {
  name: string;
  code?: string;
  description: string;
  permissions: string[];
  status: 'active' | 'inactive';
}

export interface UpdateRoleRequest {
  name?: string;
  code?: string;
  description?: string;
  permissions?: string[];
  status?: 'active' | 'inactive';
}

export interface GetRolesParams {
  page?: number;
  pageSize?: number;
  status?: string;
  search?: string;
}

export interface PermissionCatalogItem {
  id: number;
  code: string;
  name: string;
  description?: string;
  resource: string;
  action: string;
  tenantId?: number;
  createdAt?: string;
  updatedAt?: string;
  // 运行期策略（后端 dto.PermissionResponse；管理员可在权限页调整，改完即时生效）
  riskLevel?: string;
  allowedPrincipals?: string[];
  requiresApproval?: boolean;
  minApprovals?: number;
  isActive?: boolean;
  isSystem?: boolean;
  /** false=仍是历史纯文本行、策略为派生初值（AI 零权限），需管理员显式确认 */
  configured?: boolean;
  category?: string;
  categoryLabel?: string;
  displayName?: string;
  icon?: string;
  color?: string;
  i18nKey?: string;
  sortOrder?: number;
}

/** 权限运行期策略更新载荷（对应后端 dto.UpdatePermissionRequest，整体替换） */
export interface PermissionPolicyPayload {
  riskLevel: string;
  allowedPrincipals: string[];
  requiresApproval: boolean;
  minApprovals: number;
  category: string;
  displayName?: string;
  icon?: string;
  color?: string;
  i18nKey?: string;
  sortOrder: number;
  isActive: boolean;
}

/** 权限策略元数据（对应 GET /api/v1/permissions/meta） */
export interface PermissionCatalogMeta {
  minApprovalsMax: number;
  [key: string]: unknown;
}

// 系统配置相关接口
export interface SystemConfig {
  id: number;
  key: string;
  value: string;
  description?: string;
  category: string;
  createdAt: string;
  updatedAt: string;
}

export interface SystemConfigListResponse {
  items: SystemConfig[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

export interface UpdateSystemConfigRequest {
  key: string;
  value: string;
  valueType?: string;
  description?: string;
}

export interface GetSystemConfigsParams {
  category?: string;
  page?: number;
  pageSize?: number;
}
