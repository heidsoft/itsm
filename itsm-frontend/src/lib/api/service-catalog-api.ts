/**
 * 服务目录 API 服务
 */

import { httpClient } from './http-client';
import type {
  ServiceItem,
  ServiceStatus,
  ServiceCategory,
  ServiceType,
  PortalConfig,
  ServiceFavorite,
  ServiceRating,
  ServiceCatalogStats,
  CreateServiceItemRequest,
  UpdateServiceItemRequest,
  CreateServiceRequestRequest,
  ServiceQuery,
  ServiceRequestQuery,
  ServiceRequest,
  ServiceRequestStatus,
} from '@/types/service-catalog';

// 必须是字符串字面量：派生模板常量无法被 api-contract 扫描器静态解析。
const SERVICE_CATALOGS_PATH = '/api/v1/service-catalogs';
// 后端 dto 里 0 是合法业务值（审批级别 0、排序 0、SLA 0），但可选数值字段在
// 响应里可能整体缺席；用显式判断代替 `||`，避免 0 被当成缺失。
function optionalNumber(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}
// 关联字段恒定返回，0 表示「未关联」（解除关联就是显式提交 0）。
// 组件里的空值只有 undefined，所以在这层一次归一，页面不再各自判断 0。
function associationId(value: unknown): number | undefined {
  const id = optionalNumber(value);
  return id === undefined || id <= 0 ? undefined : id;
}
// 后端 common.MaxPageSize=100。超过它的页长不报错，而是被单点回落成默认 20，
// 所以「取全」只能翻页表达。
const MAX_PAGE_SIZE = 100;

/** GET /api/v1/service-catalogs 的信封；集合键只有 items，页长只有 pageSize。 */
interface ServiceCatalogListEnvelope {
  items: ServiceCatalogRaw[];
  total: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

/**
 * 后端 `dto.ServiceCatalogResponse` 的原始形状。
 *
 * 此前 `toServiceItem(raw: any)` 让调用方可以对着任意字段名读写，`raw.statu`
 * 这类拼写错误要到运行时才表现为「状态永远是 retired」。这里把后端会返回的字段
 * 显式列出来，可选性按后端是否恒定返回标注（关联 ID 恒定返回但可能是 0）。
 */
interface ServiceCatalogRaw {
  id?: number | string;
  name?: string;
  category?: string;
  status?: string;
  description?: string;
  ciTypeId?: number | string | null;
  cloudServiceId?: number | string | null;
  serviceType?: string;
  requiresApproval?: boolean;
  approvalLevel?: number;
  approvers?: Array<number | string> | null;
  /** 目录专属审批链绑定；0/缺省=未绑定（回退租户激活链） */
  approvalChainId?: number | string | null;
  /** 绑定可用性：ok/missing/inactive/wrong_entity_type/cross_tenant；缺省=未绑定 */
  approvalChainStatus?: string | null;
  /** 已绑定审批链名称（仅 status=ok 时有值） */
  approvalChainName?: string | null;
  slaResponseTime?: number;
  slaResolutionTime?: number;
  sortOrder?: number;
  price?: number;
  unit?: string;
  /** 字符串承载的整数「天数」，不是小时。 */
  deliveryTime?: string | number;
  /** 目录级 formSchema（version=1）；空对象/null 表示旧目录沿用通用字段。 */
  formSchema?: Record<string, unknown> | null;
  createdAt?: string;
  updatedAt?: string;
}

/**
 * 后端服务请求响应的原始形状。
 *
 * `id` / `status` / `priority` 标为必填：它们由后端恒定返回，也是 `ServiceRequest`
 * 的必填字段——标成可选会让 `toServiceRequest` 的返回值缺字段而必须加断言。
 * 其余字段在「未关联 / 未填」时可能整体缺席，一律可选且用 `??` 兜底。
 */
interface ServiceRequestRaw {
  id: number;
  status: ServiceRequestStatus;
  priority: ServiceRequest['priority'];
  catalogId?: number | string;
  serviceId?: number | string;
  requestNumber?: string;
  serviceName?: string;
  title?: string;
  reason?: string;
  category?: string;
  requesterId?: number | string;
  requestedBy?: number | string;
  requesterName?: string;
  requestedByName?: string;
  requestedByEmail?: string;
  ciId?: number | null;
  formData?: Record<string, unknown>;
  costCenter?: string;
  dataClassification?: string;
  needsPublicIp?: boolean;
  needsPublicIP?: boolean;
  sourceIpWhitelist?: string[];
  sourceIPWhitelist?: string[];
  complianceAck?: boolean;
  currentLevel?: number;
  totalLevels?: number;
  expireAt?: string;
  createdAt?: string;
  updatedAt?: string;
  catalog?: { serviceType?: string; id?: number | string; name?: string; category?: string; description?: string };
  requester?: { id?: number | string; name?: string; email?: string };
}

/**
 * `toServiceRequest` 在后端原始字段之上补齐的派生字段。
 *
 * 服务请求详情页消费的是「后端字段 + 这些派生字段」的并集，缺了任一半都渲染
 * 不出完整信息，所以派生部分单独命名与后端原始形状区分开。
 */
export interface ServiceRequestDerivedFields {
  manualDeliveryTarget?: 'provisioning' | 'delivered';
  reason?: string;
  requestNumber: string;
  /** 请求人展示名。ServiceRequest 只有 requestedByName，但后端与派生逻辑
   *  都同时产出 requesterName，详情页按 requesterName 读取。 */
  requesterName?: string;
  requestedBy?: number | string;
  requestedByName: string;
  catalogId?: number | string;
  requesterId?: number | string;
  catalog?: { serviceType?: string; id?: number | string; name?: string; category?: string; description?: string };
  requester?: { id?: number | string; name?: string; email?: string };
  ciId?: number | null;
  costCenter?: string;
  dataClassification?: string;
  needsPublicIp?: boolean;
  sourceIpWhitelist?: string[];
  complianceAck?: boolean;
  currentLevel?: number;
  totalLevels?: number;
  expireAt?: string;
}

/**
 * 服务请求详情的**线上形状**。
 *
 * 刻意不写成 `ServiceRequest`：域类型有三处与后端实际返回不符，直接用会把错误
 * 的形状固化成契约——
 *   - `createdAt`/`updatedAt` 声明为 `Date`，后端返回 ISO 字符串；
 *   - `requestedBy` 声明为 `number`，未关联时后端给 undefined；
 *   - `approvals[]` 声明的是 `{approverId,approverName,status}`，后端实际返回
 *     `{id,level,step,status}`（审批是按层级推进的，没有 level 就无法判断
 *     当前停在第几级）。
 * 此前这里一律是 `any`，差异被藏了起来；现在按实际返回声明，需要 `Date` 的
 * 调用方自行 `new Date(...)`。
 */
export type ServiceRequestDetail = Omit<
  ServiceRequest,
  'createdAt' | 'updatedAt' | 'requestedBy' | 'approvals'
> &
  ServiceRequestDerivedFields & {
    createdAt?: string;
    updatedAt?: string;
    approvals?: ServiceRequestApprovalRecord[];
  };

/** 服务请求审批记录（`GET /api/v1/service-requests/:id` 的 approvals[]）。 */
export interface ServiceRequestApprovalRecord {
  id: number;
  level: number;
  step: string;
  status: string;
  approverName?: string;
  comment?: string;
}

export class ServiceCatalogApi {
  // ==================== 内部适配（对齐后端 /api/v1/service-catalogs & /api/v1/service-requests） ====================

  private static unsupportedFeature(feature: string): never {
    throw new Error(`${feature}暂未开放`);
  }

  private static toBackendStatus(status?: unknown): 'enabled' | 'disabled' | undefined {
    // V0：后端服务目录状态枚举为 enabled/disabled；前端为 draft/published/retired
    if (!status) return undefined;
    const s = String(status);
    if (s === 'published') return 'enabled';
    if (s === 'enabled') return 'enabled';
    if (s === 'disabled') return 'disabled';
    return 'disabled';
  }

  private static toFrontendStatus(status?: unknown) {
    // 后端 /api/v1/service-catalogs 契约枚举：enabled/disabled。
    // 旧 schema 默认曾为 'active'，迁移 017_normalize_service_catalog_status 后
    // 只会出现 enabled/disabled，但保留 'active' 别名兼容在途事务中的快照。
    const s = String(status || '');
    if (s === 'enabled' || s === 'active') return 'published' as ServiceStatus;
    return 'retired' as ServiceStatus;
  }

  private static toBackendRequestStatus(status?: unknown): string | undefined {
    if (!status) return undefined;
    const s = String(status);
    if (s === 'pending_approval' || s === 'pending') return 'submitted';
    if (s === 'approved') return 'security_approved';
    if (s === 'in_progress') return 'provisioning';
    if (s === 'completed') return 'delivered';
    return s;
  }

  private static toServiceItem(raw: ServiceCatalogRaw): ServiceItem {
    // 后端 dto.ServiceCatalogResponse 是契约唯一来源。
    // deliveryTime 是字符串承载的整数「天数」，不是小时，也不再冒充 availability.responseTime。
    const deliveryDays = Number(raw?.deliveryTime);
    return {
      id: String(raw?.id),
      name: String(raw?.name || ''),
      // 这里保留后端 category 的原始字符串（前端页面目前以中文分类做统计/图标）
      category: (raw?.category as ServiceCategory) || ('it_service' as ServiceCategory),
      status: ServiceCatalogApi.toFrontendStatus(raw?.status),
      shortDescription: String(raw?.description || ''),
      fullDescription: String(raw?.description || ''),
      ciTypeId: associationId(raw?.ciTypeId),
      cloudServiceId: associationId(raw?.cloudServiceId),
      serviceType: raw?.serviceType ? (String(raw.serviceType) as ServiceType) : undefined,
      tags: [],
      // requiresApproval 恒定由后端返回；旧实现硬编码 true，会把「不需要审批」的目录
      // 显示成需要审批，并在编辑回填后把 false 又写回 true。
      requiresApproval: raw?.requiresApproval === true,
      approvalLevel: optionalNumber(raw?.approvalLevel),
      // 绑定状态如实投影：失效绑定（链被停用/删除）必须能让管理页看到，
      // 不能因为后端没给 ok 就当成「未绑定」——两者运行时行为不同。
      approvalChainId: optionalNumber(raw?.approvalChainId),
      approvalChainStatus: raw?.approvalChainStatus ? String(raw.approvalChainStatus) : undefined,
      approvalChainName: raw?.approvalChainName ? String(raw.approvalChainName) : undefined,
      approvers: Array.isArray(raw?.approvers)
        ? raw.approvers.map((id: unknown) => Number(id))
        : undefined,
      slaResponseTime: optionalNumber(raw?.slaResponseTime),
      slaResolutionTime: optionalNumber(raw?.slaResolutionTime),
      sortOrder: optionalNumber(raw?.sortOrder),
      price: optionalNumber(raw?.price),
      unit: raw?.unit ? String(raw.unit) : undefined,
      deliveryDays: Number.isFinite(deliveryDays) ? deliveryDays : undefined,
      formSchema: raw?.formSchema && typeof raw.formSchema === 'object' && !Array.isArray(raw.formSchema)
        ? (raw.formSchema as Record<string, unknown>)
        : undefined,
      createdBy: 0,
      createdByName: '',
      createdAt: raw?.createdAt ? new Date(raw.createdAt) : new Date(),
      updatedAt: raw?.updatedAt ? new Date(raw.updatedAt) : new Date(),
    };
  }

   
  private static toServiceRequest(raw: ServiceRequestRaw): ServiceRequestDetail {
    const catalogId = raw?.catalogId ?? raw?.serviceId;
    const requesterId = raw?.requesterId ?? raw?.requestedBy;
    const createdAt = raw?.createdAt;
    const updatedAt = raw?.updatedAt;
    const catalog = raw?.catalog || {
      id: catalogId,
      name: raw?.serviceName || raw?.title || (catalogId ? `服务 #${catalogId}` : '未知服务'),
      category: raw?.category || '',
      description: raw?.reason || '',
    };
    const requester = raw?.requester || {
      id: requesterId,
      name: raw?.requesterName || raw?.requestedByName || (requesterId ? `用户 #${requesterId}` : '-'),
      email: raw?.requestedByEmail || '',
    };

    return {
      ...raw,
      requestNumber: raw?.requestNumber || `REQ-${String(raw?.id || 0).padStart(5, '0')}`,
      serviceId: String(catalogId || ''),
      serviceName: raw?.serviceName || catalog?.name || '-',
      requesterName: raw?.requesterName || requester?.name || '-',
      requestedBy: requesterId,
      requestedByName: raw?.requestedByName || requester?.name || '-',
      catalog,
      requester,
      catalogId,
      requesterId,
      ciId: raw?.ciId,
      formData: raw?.formData ?? {},
      costCenter: raw?.costCenter,
      dataClassification: raw?.dataClassification,
      needsPublicIp: raw?.needsPublicIp ?? raw?.needsPublicIP,
      sourceIpWhitelist: raw?.sourceIpWhitelist ?? raw?.sourceIPWhitelist,
      complianceAck: raw?.complianceAck,
      currentLevel: raw?.currentLevel,
      totalLevels: raw?.totalLevels,
      expireAt: raw?.expireAt,
      createdAt,
      updatedAt,
    };
  }

  // ==================== 服务项管理 ====================

  /**
   * 获取服务列表（单页）。
   *
   * 集合键固定为 items，页长固定为 pageSize；后端 common.GetPaginationFromQuery 是
   * 唯一的夹紧所有者（缺省 1/20，只采纳 (0,100]）。需要读全量的调用方走
   * ServiceCatalogApi.getAllServices，不要靠放大 pageSize 表达「全部」。
   *
   * search 是服务端关键词过滤（q，匹配名称或描述），与 category/status 叠加；
   * total 就是过滤后的命中数。禁止在返回的当前页上做二次关键词过滤后当成全量。
   */
  static async getServices(query?: ServiceQuery): Promise<{
    services: ServiceItem[];
    total: number;
    page: number;
    pageSize: number;
    totalPages: number;
  }> {
    const page = query?.page ?? 1;
    const category = query?.category ? String(query.category) : undefined;
    const status = ServiceCatalogApi.toBackendStatus(query?.status);
    const keyword = query?.search?.trim();

    const resp = await httpClient.get<ServiceCatalogListEnvelope>(SERVICE_CATALOGS_PATH, {
      page,
      pageSize: query?.pageSize ?? 10,
      ...(category ? { category } : {}),
      ...(status ? { status } : {}),
      ...(keyword ? { q: keyword } : {}),
      ...(query?.ciTypeId ? { ciTypeId: query.ciTypeId } : {}),
      ...(query?.cloudServiceId ? { cloudServiceId: query.cloudServiceId } : {}),
    });

    return {
      services: resp.items.map(ServiceCatalogApi.toServiceItem),
      total: resp.total,
      page: resp.page,
      pageSize: resp.pageSize,
      totalPages: resp.totalPages,
    };
  }

  /**
   * 翻页读满 maxRecords 条或读到末页。
   *
   * 后端 common.MaxPageSize=100：请求更大的页长不报错，而是被单点回落成默认 20，
   * 所以「取全」只能翻页。返回 complete=false 表示数据源被 maxRecords 截断，
   * 调用方（导出/报表）必须显式处理，不能把截断结果当成全集。
   */
  static async getAllServices(
    query?: Omit<ServiceQuery, 'page' | 'pageSize'>,
    maxRecords = 200,
  ): Promise<{ services: ServiceItem[]; total: number; complete: boolean }> {
    const category = query?.category ? String(query.category) : undefined;
    const status = ServiceCatalogApi.toBackendStatus(query?.status);
    const keyword = query?.search?.trim();
    const services: ServiceItem[] = [];
    let total = 0;

    for (let page = 1; ; page += 1) {
      const resp = await httpClient.get<ServiceCatalogListEnvelope>(SERVICE_CATALOGS_PATH, {
        page,
        pageSize: MAX_PAGE_SIZE,
        ...(category ? { category } : {}),
        ...(status ? { status } : {}),
        ...(keyword ? { q: keyword } : {}),
        ...(query?.ciTypeId ? { ciTypeId: query.ciTypeId } : {}),
        ...(query?.cloudServiceId ? { cloudServiceId: query.cloudServiceId } : {}),
      });
      total = resp.total;
      services.push(...resp.items.map(ServiceCatalogApi.toServiceItem));

      // 终止条件用响应里的生效页长，不用请求值：后端回落时两者可能不同。
      if (
        resp.items.length < resp.pageSize ||
        services.length >= Math.min(maxRecords, resp.total)
      ) {
        break;
      }
    }

    return { services, total, complete: services.length >= total };
  }

  /**
   * 获取单个服务
   */
  static async getService(id: string): Promise<ServiceItem> {
    const resp = await httpClient.get<ServiceCatalogRaw>(`/api/v1/service-catalogs/${id}`);
    return ServiceCatalogApi.toServiceItem(resp);
  }

  /**
   * 创建服务。
   *
   * 表单可见的字段必须全部落到后端；旧实现只发 6 个字段，服务类型/审批/SLA/排序
   * 在页面上填了也不会保存。
   */
  static async createService(request: CreateServiceItemRequest): Promise<ServiceItem> {
    const payload = {
      name: request.name,
      category: String(request.category),
      description: request.shortDescription || request.fullDescription || '',
      ciTypeId: request.ciTypeId,
      cloudServiceId: request.cloudServiceId,
      icon: request.icon,
      serviceType: request.serviceType || undefined,
      requiresApproval: request.requiresApproval ?? true,
      approvalLevel: request.approvalLevel,
      approvers: request.approvers,
      // 目录专属审批链绑定：0=未绑定（走租户激活链），后端校验链可用性。
      approvalChainId: request.approvalChainId,
      slaResponseTime: request.slaResponseTime,
      slaResolutionTime: request.slaResolutionTime,
      sortOrder: request.sortOrder,
      price: request.price,
      unit: request.unit || undefined,
      deliveryTime: String(request.deliveryDays ?? 1),
      formSchema: request.formSchema,
      status: ServiceCatalogApi.toBackendStatus(request.status) || 'enabled',
    };
    const resp = await httpClient.post<ServiceCatalogRaw>('/api/v1/service-catalogs', payload);
    return ServiceCatalogApi.toServiceItem(resp);
  }

  /**
   * 部分更新服务。
   *
   * 未出现在 request 里的键不发送，后端 CatalogPatch 会保持原值；显式传入的
   * false/0/'' 会真的写进去（关闭审批、清零、清除单位都靠这条表达）。
   */
  static async updateService(id: string, request: UpdateServiceItemRequest): Promise<ServiceItem> {
    const payload: Record<string, unknown> = {};
    if (request.name !== undefined) payload.name = request.name;
    if (request.category !== undefined) payload.category = String(request.category);
    if (request.shortDescription !== undefined) payload.description = request.shortDescription;
    else if (request.fullDescription !== undefined) payload.description = request.fullDescription;
    if (request.icon !== undefined) payload.icon = request.icon;
    if (request.serviceType !== undefined) payload.serviceType = request.serviceType;
    if (request.requiresApproval !== undefined) {
      payload.requiresApproval = request.requiresApproval;
    }
    if (request.approvalLevel !== undefined) payload.approvalLevel = request.approvalLevel;
    if (request.approvers !== undefined) payload.approvers = request.approvers;
    // 0 也要发出去：它表示「显式清除目录专属审批链绑定」，
    // 不发这个键后端就保持原值，清除动作会静默失效。
    if (request.approvalChainId !== undefined) payload.approvalChainId = request.approvalChainId;
    if (request.slaResponseTime !== undefined) {
      payload.slaResponseTime = request.slaResponseTime;
    }
    if (request.slaResolutionTime !== undefined) {
      payload.slaResolutionTime = request.slaResolutionTime;
    }
    if (request.sortOrder !== undefined) payload.sortOrder = request.sortOrder;
    if (request.price !== undefined) payload.price = request.price;
    if (request.unit !== undefined) payload.unit = request.unit;
    if (request.deliveryDays !== undefined) payload.deliveryTime = String(request.deliveryDays);
    if (request.ciTypeId !== undefined) payload.ciTypeId = request.ciTypeId;
    if (request.cloudServiceId !== undefined) payload.cloudServiceId = request.cloudServiceId;
    // 显式 {} 表示清空自定义表单配置，省略键则保持后端原值。
    if (request.formSchema !== undefined) payload.formSchema = request.formSchema;
    const st = ServiceCatalogApi.toBackendStatus(request.status);
    if (st) payload.status = st;

    const resp = await httpClient.put<ServiceCatalogRaw>(`/api/v1/service-catalogs/${id}`, payload);
    return ServiceCatalogApi.toServiceItem(resp);
  }

  /**
   * 删除服务
   */
  static async deleteService(id: string): Promise<void> {
    return httpClient.delete(`/api/v1/service-catalogs/${id}`);
  }

  /**
   * 发布服务
   */
  static async publishService(id: string): Promise<ServiceItem> {
    const resp = await httpClient.put<ServiceCatalogRaw>(`/api/v1/service-catalogs/${id}`, {
      status: 'enabled',
    });
    return ServiceCatalogApi.toServiceItem(resp);
  }

  /**
   * 停用服务
   */
  static async retireService(id: string): Promise<ServiceItem> {
    const resp = await httpClient.put<ServiceCatalogRaw>(`/api/v1/service-catalogs/${id}`, {
      status: 'disabled',
    });
    return ServiceCatalogApi.toServiceItem(resp);
  }

  /**
   * 复制服务
   */
  static async cloneService(id: string, name: string): Promise<ServiceItem> {
    const src = await ServiceCatalogApi.getService(id);
    const { id: _omit, ...rest } = src;
    return ServiceCatalogApi.createService({
      ...rest,
      name,
    });
  }

  // ==================== 服务请求管理 ====================

  /**
   * 获取服务请求列表
   *
   * 服务请求列表的信封只有一个形状：`{items,total,page,pageSize,totalPages}`。
   * 这里不再读 `requests` 别名，也不再发送 `size`（后端分页参数的唯一名字是 `pageSize`）。
   * 同一资源在本文件与 `service-request-api.ts` 各有一套客户端实体，已登记为待收敛债务。
   */
  static async getServiceRequests(query?: ServiceRequestQuery): Promise<{
    items: ServiceRequestDetail[];
    total: number;
    page: number;
    pageSize: number;
    totalPages: number;
  }> {
    const page = query?.page ?? 1;
    const pageSize = query?.pageSize ?? 10;
    const requestedStatus = query?.status ? String(query.status) : undefined;
    const isPendingApproval =
      requestedStatus === 'pending_approval' || requestedStatus === 'pending';
    const endpoint = isPendingApproval
      ? '/api/v1/service-requests/approvals/pending'
      : '/api/v1/service-requests/me';
    const status = isPendingApproval
      ? undefined
      : ServiceCatalogApi.toBackendRequestStatus(requestedStatus);

    const resp = await httpClient.get<{
      items: ServiceRequestRaw[];
      total: number;
      page: number;
      pageSize: number;
      totalPages: number;
    }>(endpoint, {
      page,
      pageSize,
      ...(status ? { status } : {}),
      ...(query?.keyword?.trim() ? { keyword: query.keyword.trim() } : {}),
    });
    return {
      items: resp.items.map(ServiceCatalogApi.toServiceRequest),
      total: resp.total,
      page: resp.page,
      pageSize: resp.pageSize,
      totalPages: resp.totalPages,
    };
  }

  /**
   * 获取单个服务请求
   */
  static async getServiceRequest(id: number): Promise<ServiceRequestDetail> {
    const resp = await httpClient.get<ServiceRequestRaw>(`/api/v1/service-requests/${id}`);
    return ServiceCatalogApi.toServiceRequest(resp);
  }

  /**
   * 创建服务请求
   */
  static async createServiceRequest(request: CreateServiceRequestRequest): Promise<ServiceRequestDetail> {
    // 前端 CreateServiceRequestRequest: { serviceId, formData, ... }
    // 后端 CreateServiceRequestRequest: { catalog_id, title, reason, form_data, ... , compliance_ack }
    const reason =
      (request.formData && (request.formData.reason || request.formData.notes)) ||
      request.additionalNotes ||
      '';

    const title = (request.formData && (request.formData.title || request.formData.name)) || '';

    // V0：最小字段集合。复杂字段（成本中心/分级/到期/公网白名单）可先从 formData 透传，后续再做强校验与表单化。
    const payload: unknown = {
      catalogId: Number(request.serviceId),
      title: title ? String(title) : undefined,
      reason,
      formData: request.formData || {},
      complianceAck: Boolean(request.formData?.complianceAck ?? true), // 以表单勾选为准，兜底为 true
      dataClassification: String(request.formData?.dataClassification || 'internal'),
      needsPublicIp: Boolean(request.formData?.needsPublicIp || false),
      sourceIpWhitelist: Array.isArray(request.formData?.sourceIpWhitelist)
        ? request.formData?.sourceIpWhitelist
        : undefined,
      costCenter: request.formData?.costCenter
        ? String(request.formData?.costCenter)
        : undefined,
      expireAt: request.formData?.expireAt ? request.formData?.expireAt : undefined,
      // 审批求值上下文的可信优先级（后端 QA-0499 / PR #538）。
      // 必须透传到顶层：后端 CreateServiceRequestRequest 优先读顶层 priority，
      // 缺失时才回退 formData.priority；不透传则永远走缺省 medium，
      // 带 condition_priorities 的审批层在真实用户路径上永不触发。
      priority: request.priority,
      // 提交幂等键：透传给后端按 (租户, 申请人, requestId) 去重。
      requestId: request.requestId,
    };

    return httpClient.post('/api/v1/service-requests', payload);
  }

  /**
   * 取消服务请求
   */
  static async cancelServiceRequest(id: number, reason?: string): Promise<void> {
    await httpClient.put(`/api/v1/service-requests/${id}/status`, {
      status: 'cancelled',
      comment: reason,
    });
  }

  /**
   * 审批服务请求
   */
  static async approveServiceRequest(id: number, comment?: string): Promise<void> {
    await httpClient.post(`/api/v1/service-requests/${id}/approval`, {
      action: 'approve',
      comment,
    });
  }

  /**
   * 拒绝服务请求
   */
  static async rejectServiceRequest(id: number, reason: string): Promise<void> {
    await httpClient.post(`/api/v1/service-requests/${id}/approval`, {
      action: 'reject',
      comment: reason,
    });
  }

  /**
   * 完成服务请求
   */
  static async completeServiceRequest(id: number, notes?: string): Promise<void> {
    await httpClient.put(`/api/v1/service-requests/${id}/status`, {
      status: 'completed',
      comment: notes,
    });
  }

  /**
   * 获取服务请求详情（包含审批历史）
   */
  static async getServiceRequestDetail(id: number): Promise<ServiceRequestDetail> {
    const response = await httpClient.get<ServiceRequestDetail>(`/api/v1/service-requests/${id}`);
    return response;
  }

  /**
   * 获取待审批数量
   */
  static async getPendingApprovalCount(): Promise<number> {
    const response = await httpClient.get<{ total: number }>(
      '/api/v1/service-requests/approvals/pending'
    );
    return response.total || 0;
  }

  // ==================== 收藏和评分 ====================

  /**
   * 添加收藏
   */
  static async addFavorite(serviceId: string): Promise<ServiceFavorite> {
     
    const _serviceId = serviceId;
    return ServiceCatalogApi.unsupportedFeature('服务收藏');
  }

  /**
   * 取消收藏
   */
  static async removeFavorite(serviceId: string): Promise<void> {
     
    const _serviceId = serviceId;
    ServiceCatalogApi.unsupportedFeature('服务收藏');
  }

  /**
   * 获取收藏列表
   */
  static async getFavorites(): Promise<ServiceFavorite[]> {
    // 后端没有收藏接口。读取路径同样显式失败，空列表无法区分「没收藏」和「能力未接」。
    return ServiceCatalogApi.unsupportedFeature('服务收藏');
  }

  /**
   * 评分服务
   */
  static async rateService(
    serviceId: string,
    rating: number,
    comment?: string
  ): Promise<ServiceRating> {
     
    const _args = { serviceId, rating, comment };
    return ServiceCatalogApi.unsupportedFeature('服务评分');
  }

  /**
   * 获取服务评分
   */
  static async getServiceRatings(
    serviceId: string,
    params?: {
      page?: number;
      pageSize?: number;
    }
  ): Promise<{
    ratings: ServiceRating[];
    total: number;
    avgRating: number;
  }> {
    const _args = { serviceId, params };
    return ServiceCatalogApi.unsupportedFeature('服务评分查询');
  }

  /**
   * 标记评分有用
   */
  static async markRatingHelpful(ratingId: string): Promise<void> {
     
    const _ratingId = ratingId;
    ServiceCatalogApi.unsupportedFeature('评分有用标记');
  }

  // ==================== 门户配置 ====================

  /**
   * 获取门户配置
   */
  static async getPortalConfig(): Promise<PortalConfig> {
    // 本地只提供只读默认配置；未接后端的能力默认关闭，避免页面展示不可持久化操作。
    return {
      id: 'default',
      name: '默认门户',
      branding: {
        primaryColor: '#1890ff',
      },
      homepage: {},
      features: {
        enableSearch: true,
        enableRating: false,
        enableFavorites: false,
        enableNotifications: false,
        showServicePrice: false,
        showServiceOwner: true,
      },
      updatedAt: new Date(),
    };
  }

  /**
   * 更新门户配置
   */
  static async updatePortalConfig(config: Partial<PortalConfig>): Promise<PortalConfig> {
     
    const _config = config;
    return ServiceCatalogApi.unsupportedFeature('门户配置更新');
  }

  // ==================== 统计和分析 ====================

  /**
   * 获取服务目录统计
   */
  static async getCatalogStats(): Promise<ServiceCatalogStats> {
    // 契约与 handlers/service_catalog.ServiceStats 逐字段一致：后端只给服务数量与分类计数。
    // 请求量/趋势/热门服务没有服务端实现，不得在这里补零，否则页面会把「没数据」显示成「0 个请求」。
    return httpClient.get<ServiceCatalogStats>('/api/v1/service-catalogs/stats');
  }

  /**
   * 记录服务浏览
   */
  static async recordServiceView(serviceId: string): Promise<void> {
    const _serviceId = serviceId;
    // 写入路径必须显式失败，静默丢弃会让调用方以为浏览量已记录。
    return ServiceCatalogApi.unsupportedFeature('服务浏览记录');
  }
}

export default ServiceCatalogApi;
export const ServiceCatalogAPI = ServiceCatalogApi;
