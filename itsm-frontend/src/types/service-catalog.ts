/**
 * 服务目录和自助门户类型定义
 */

// ==================== 服务目录 ====================

/**
 * 服务类别
 */
export enum ServiceCategory {
  IT_SERVICE = 'it_service',
  BUSINESS_SERVICE = 'business_service',
  TECHNICAL_SERVICE = 'technical_service',
  SUPPORT_SERVICE = 'support_service',
}

/**
 * 服务状态
 */
export enum ServiceStatus {
  DRAFT = 'draft',
  PUBLISHED = 'published',
  RETIRED = 'retired',
}

/**
 * 服务类型 - 用于动态表单
 */
export enum ServiceType {
  VM = 'vm', // 云服务器
  RDS = 'rds', // 数据库
  OSS = 'oss', // 对象存储
  NETWORK = 'network', // 网络
  STORAGE = 'storage', // 存储
  SECURITY = 'security', // 安全服务
  CUSTOM = 'custom', // 自定义服务
}

/**
 * 服务项
 */
export interface ServiceItem {
  id: string;
  name: string;
  category: ServiceCategory;
  status: ServiceStatus;
  shortDescription: string;
  fullDescription?: string;
  ciTypeId?: number;
  cloudServiceId?: number;

  // 服务类型 - 用于动态表单
  serviceType?: ServiceType;

  // 审批配置
  requiresApproval?: boolean;
  approvalLevel?: number;
  approvers?: number[];

  /**
   * 目录专属审批链绑定。0/未定义表示未绑定，服务请求回退租户激活审批链。
   *
   * 绑定失效（链被删/停用/跨租户）不会静默清零，而是由 approvalChainStatus
   * 如实披露——静默清零会让管理员以为还绑着，实际审批已走别的链。
   */
  approvalChainId?: number;
  /** 绑定可用性：ok / missing / inactive / wrong_entity_type / cross_tenant；空=未绑定 */
  approvalChainStatus?: string;
  /** 已绑定审批链名称（仅 status=ok 时有值） */
  approvalChainName?: string;

  // SLA配置
  slaResponseTime?: number;
  slaResolutionTime?: number;

  // 交付与展示
  /** 后端 deliveryTime（字符串承载的整数天数）投影；1..3650 天，不是小时 */
  deliveryDays?: number;
  /** 计价单位，与后端 dto.unit 同枚举：月 | 次 | 用户，空串表示未配置 */
  unit?: string;
  price?: number;
  sortOrder?: number;

  // 表单配置
  formSchema?: Record<string, unknown>;
  availableRegions?: string[];
  availableSpecs?: string[];

  // 图标和图片
  icon?: string;
  banner?: string;
  screenshots?: string[];

  // 服务详情
  provider?: string; // 服务提供商
  owner?: number; // 负责人ID
  ownerName?: string;
  supportTeam?: string; // 支持团队

  // 定价
  pricing?: {
    type: 'free' | 'fixed' | 'variable';
    amount?: number;
    currency?: string;
    billingCycle?: 'one_time' | 'monthly' | 'yearly';
  };

  // 可用性
  availability?: {
    businessHours?: string;
    supportLevel?: 'basic' | 'standard' | 'premium';
    responseTime?: number; // 响应时间（小时）；服务目录的交付时长用 deliveryDays（天），不要复用本字段
    resolutionTime?: number; // 解决时间（小时）
  };

  // 关联
  relatedCIs?: string[]; // 关联的CI
  requiredServices?: string[]; // 依赖的服务
  documentation?: string[]; // 文档链接

  // 表单配置
  requestForm?: ServiceRequestForm;

  // 统计
  viewCount?: number;
  requestCount?: number;
  rating?: number;

  // 标签和搜索
  tags: string[];
  searchKeywords?: string[];

  // 审批流程
  approvalWorkflow?: string; // 审批工作流ID

  // 元数据
  createdBy: number;
  createdByName: string;
  updatedBy?: number;
  updatedByName?: string;
  createdAt: Date;
  updatedAt: Date;
  publishedAt?: Date;
}

/**
 * 配置驱动的服务目录申请表单 schema（version=1）。
 *
 * 与后端 handlers/service_catalog/form_schema.go 的 FormSchema 一一对应；
 * 空 schema（undefined / null / {}）表示旧目录沿用既有通用合规字段，不触发自定义校验。
 */
export type CatalogFormFieldType = 'text' | 'number' | 'select' | 'date' | 'textarea';

export interface CatalogFormField {
  key: string;
  label: string;
  type: CatalogFormFieldType;
  required?: boolean;
  placeholder?: string;
  options?: string[];
  min?: number;
  max?: number;
  maxLength?: number;
}

export interface CatalogFormSchema {
  version: 1;
  fields: CatalogFormField[];
}

/**
 * 服务请求表单
 */
export interface ServiceRequestForm {
  fields: ServiceFormField[];
  layout?: 'single' | 'two_column';
  submitButtonText?: string;
  successMessage?: string;
}

/**
 * 表单字段
 */
export interface ServiceFormField {
  id: string;
  name: string;
  label: string;
  type:
    | 'text'
    | 'textarea'
    | 'number'
    | 'date'
    | 'select'
    | 'multiselect'
    | 'checkbox'
    | 'radio'
    | 'file';
  required: boolean;
  placeholder?: string;
  defaultValue?: unknown;
  options?: Array<{
    label: string;
    value: string;
  }>;
  validation?: {
    min?: number;
    max?: number;
    pattern?: string;
    message?: string;
  };
  helpText?: string;
  dependsOn?: {
    field: string;
    value: unknown;
  };
}

// ==================== 服务请求 ====================

/**
 * 服务请求状态
 */
export enum ServiceRequestStatus {
  DRAFT = 'draft',
  SUBMITTED = 'submitted',
  PENDING_APPROVAL = 'pending_approval',
  APPROVED = 'approved',
  REJECTED = 'rejected',
  IN_PROGRESS = 'in_progress',
  COMPLETED = 'completed',
  CANCELLED = 'cancelled',
}

/**
 * 服务请求
 */
export interface ServiceRequest {
  id: number;
  requestNumber: string;
  serviceId: string;
  serviceName: string;

  status: ServiceRequestStatus;
  priority: ServiceRequestPriority;

  // 请求内容
  formData: Record<string, any>;
  additionalNotes?: string;
  attachments?: string[];

  // 关联工单
  ticketId?: number;
  ticketNumber?: string;

  // 审批信息
  approvals?: Array<{
    approverId: number;
    approverName: string;
    status: 'pending' | 'approved' | 'rejected';
    comment?: string;
    decidedAt?: Date;
  }>;

  // 履行信息
  fulfillmentNotes?: string;
  estimatedCompletionTime?: Date;
  actualCompletionTime?: Date;

  // 评价
  rating?: number;
  feedback?: string;

  // 请求人信息
  requestedBy: number;
  requestedByName: string;
  requestedByEmail?: string;
  requestedFor?: number; // 为谁请求
  requestedForName?: string;

  // 元数据
  createdAt: Date;
  updatedAt: Date;
  submittedAt?: Date;
  completedAt?: Date;
}

// ==================== 自助门户 ====================

/**
 * 门户配置
 */
export interface PortalConfig {
  id: string;
  name: string;

  // 品牌
  branding: {
    logo?: string;
    primaryColor?: string;
    secondaryColor?: string;
    headerText?: string;
    footerText?: string;
  };

  // 首页配置
  homepage: {
    banner?: {
      title: string;
      subtitle?: string;
      image?: string;
    };
    featuredServices?: string[]; // 推荐服务ID
    announcement?: string;
    quickLinks?: Array<{
      title: string;
      url: string;
      icon?: string;
    }>;
  };

  // 功能配置
  features: {
    enableSearch: boolean;
    enableRating: boolean;
    enableFavorites: boolean;
    enableNotifications: boolean;
    showServicePrice: boolean;
    showServiceOwner: boolean;
  };

  // 自定义页面
  customPages?: Array<{
    id: string;
    title: string;
    slug: string;
    content: string;
    order: number;
  }>;

  updatedAt: Date;
}

/**
 * 服务收藏
 */
export interface ServiceFavorite {
  id: string;
  serviceId: string;
  userId: number;
  createdAt: Date;
}

/**
 * 服务评分
 */
export interface ServiceRating {
  id: string;
  serviceId: string;
  requestId?: number;
  userId: number;
  userName: string;
  rating: number; // 1-5
  comment?: string;
  helpful?: number; // 有用计数
  createdAt: Date;
}

// ==================== 服务目录统计 ====================

/**
 * 服务目录统计 —— 与后端 handlers/service_catalog.ServiceStats 一一对应。
 * 请求量、趋势、热门服务等字段后端没有实现，未接入前不得在此声明，
 * 否则调用方只能靠补零来满足类型，把「能力未接」伪装成「数据为 0」。
 */
export interface ServiceCatalogStats {
  totalServices: number;
  publishedServices: number;
  categories: Record<string, number>;
}

// ==================== API请求/响应 ====================

/**
 * 创建服务请求
 */
export interface CreateServiceItemRequest {
  name: string;
  /** 后端 dto 为 `binding:"required,max=100"` 的自由文本，没有枚举校验 */
  category: string;
  shortDescription: string;
  fullDescription?: string;
  ciTypeId?: number;
  cloudServiceId?: number;
  icon?: string;
  provider?: string;
  owner?: number;
  supportTeam?: string;
  pricing?: ServiceItem['pricing'];
  availability?: ServiceItem['availability'];
  requestForm?: ServiceRequestForm;
  /** 目录级申请表单配置；version=1，空表示沿用旧目录通用字段 */
  formSchema?: Record<string, unknown>;
  tags?: string[];
  requiresApproval?: boolean;
  approvalWorkflow?: string;
  status?: ServiceStatus;

  // 与后端 dto.UpdateServiceCatalogRequest 一一对应的可写字段
  serviceType?: ServiceType;
  approvalLevel?: number;
  approvers?: number[];
  /** 目录专属审批链绑定；0 表示显式清除绑定（恢复走租户激活链） */
  approvalChainId?: number;
  slaResponseTime?: number;
  slaResolutionTime?: number;
  sortOrder?: number;
  deliveryDays?: number;
  unit?: string;
  price?: number;
}

/**
 * 更新服务请求
 */
export type UpdateServiceItemRequest = Partial<CreateServiceItemRequest>;

/**
 * 服务请求优先级取值口径 —— 与后端 `dto.CreateServiceRequestRequest.Priority`
 * 的 `oneof=low medium high critical urgent` 严格一致（后端按不区分大小写比较，
 * 取值非法一律拒绝）。
 *
 * 此前本文件散落两份 4 档词表（low|medium|high|urgent），缺 `critical`，
 * 与后端 5 档口径不一致：前端无法选择 critical，带 critical 条件的审批层
 * 在真实用户路径上永不命中。改由单一来源导出，避免再次分叉。
 */
export const SERVICE_REQUEST_PRIORITIES = ['low', 'medium', 'high', 'critical', 'urgent'] as const;

export type ServiceRequestPriority = (typeof SERVICE_REQUEST_PRIORITIES)[number];

/**
 * 创建服务请求
 */
export interface CreateServiceRequestRequest {
  serviceId: string;
  formData: Record<string, any>;
  priority?: ServiceRequestPriority;
  additionalNotes?: string;
  requestedFor?: number;
  /**
   * 提交幂等键：一次提交会话内保持稳定，重试/双击携带同一个值。
   * 服务端按 (租户, 申请人, requestId) 去重，命中时返回同一条申请。
   */
  requestId?: string;
}

/**
 * 服务查询参数 —— 只声明后端 GET /api/v1/service-catalogs 真正过滤的字段。
 * search 落到查询参数 q（名称或描述），关联筛选落到 ciTypeId/cloudServiceId；
 * 0/未传表示不过滤。评级、标签、排序后端没有实现，不在这里留悬空字段。
 */
export interface ServiceQuery {
  /** 后端按原始字符串精确匹配 category，取值来自数据本身而不是枚举 */
  category?: string;
  status?: ServiceStatus;
  search?: string;
  ciTypeId?: number;
  cloudServiceId?: number;
  page?: number;
  pageSize?: number;
}

/**
 * 服务请求查询
 */
export interface ServiceRequestQuery {
  serviceId?: string;
  status?: ServiceRequestStatus;
  requestedBy?: number;
  startDate?: string;
  endDate?: string;
  page?: number;
  pageSize?: number;
  // 服务端关键字过滤（匹配标题/申请原因），随分页一起生效
  keyword?: string;
}

export default ServiceItem;
