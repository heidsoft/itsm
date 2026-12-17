/**
 * CMDB API 服务 - 统一使用生产路由 /api/v1/cmdb
 *
 * 注意：云资源/云账号/云服务/发现/对账等子资源在后端被挂在
 * `/api/v1/cmdb/*` 下（不是 `/api/v1/configuration-items/*`），
 * 所有 CMDB 资源统一走 `/api/v1/cmdb/*`，避免依赖已弃用的兼容别名。
 */

import { httpClient } from './http-client';
import type { PaginationResponse } from './types';
import type {
  CIType,
  CIHistoryItem,
  ReconciliationResponse,
  CloudService,
  CloudAccount,
  CloudResource,
  ConfigurationItem,
} from '@/types/biz/cmdb';
import type { TopologyGraph, ImpactAnalysisResponse } from './cmdb-relationship';

export interface CIRelationship {
  id: number;
  type: string;
  description?: string;
  parentId: number;
  childId: number;
  createdAt: string;
}

export interface CreateCIRequest {
  name: string;
  ciTypeId: number;
  status: string;
  environment?: string;
  criticality?: string;
  assetTag?: string;
  serialNumber?: string;
  model?: string;
  vendor?: string;
  location?: string;
  assignedTo?: string;
  ownedBy?: string;
  ownerId?: number;
  departmentId?: number;
  discoverySource?: string;
  source?: string;
  description?: string;
  attributes?: Record<string, unknown>;
  cloudProvider?: string;
  cloudAccountId?: string;
  cloudRegion?: string;
  cloudZone?: string;
  cloudResourceId?: string;
  cloudResourceType?: string;
  cloudSyncStatus?: string;
  cloudResourceRefId?: number;
  cloudMetadata?: Record<string, unknown>;
  type?: string;
  lifecycleStatus?: string;
  effectiveAt?: string;
  expireAt?: string;
}

// 与后端 dto.UpdateCIRequest 对齐：ownerId/departmentId 用 null 表示「显式清空」。
export type UpdateCIRequest = Omit<Partial<CreateCIRequest>, 'ownerId' | 'departmentId'> & {
  ownerId?: number | null;
  departmentId?: number | null;
  version?: number;
};

export interface GetCIListRequest {
  ciType?: string;
  ciTypeId?: number;
  search?: string;
  status?: string;
  environment?: string;
  page?: number;
  pageSize?: number;
}

// ==================== 数据认证任务（后端 dto/cmdb_certification_dto.go 逐字段对齐） ====================

export type CertificationStatus = 'pending' | 'confirmed' | 'overdue';

export interface CICertificationTask {
  isOverdue: boolean;
  id: number;
  ciId: number;
  /** CI 名称（后端批量回填，缺省为空串，不代表「没有 CI」） */
  ciName?: string;
  /** pending 待办 / confirmed 已确认；overdue 是 pending 且 dueAt 已过的派生视图 */
  status: string;
  assigneeId?: number;
  confirmedBy?: number;
  confirmedAt?: string;
  dueAt?: string;
  evidence?: string;
  source?: string;
  createdAt: string;
  updatedAt: string;
}

export interface CICertificationTaskListResponse {
  allTotal: number;
  items: CICertificationTask[];
  total: number;
  pending: number;
  overdue: number;
  confirmed: number;
  page: number;
  pageSize: number;
  totalPages: number;
}

export interface CreateCICertificationTaskRequest {
  ciId: number;
  assigneeId?: number;
  dueAt?: string;
  evidence?: string;
}

export interface ConfirmCICertificationTaskRequest {
  evidence?: string;
}

// 与后端 dto.CIListResponse 逐字段一致；不要再声明第二套键名。
export type GetCIListResponse = PaginationResponse<ConfigurationItem>;

// 与后端 dto.CIStatsResponse 逐字段一致。
export interface CMDBStatsSummary {
  total: number;
  statusDistribution: Record<string, number>;
  typeDistribution: Record<string, number>;
  environmentDistribution: Record<string, number>;
  criticalityDistribution: Record<string, number>;
}

/** 单个必填属性在租户内的缺失统计（后端 GovernanceQuality.missingByAttribute）。 */
export interface GovernanceMissingAttribute {
  ciTypeId: number;
  attribute: string;
  missing: number;
  applicable: number;
}

/**
 * 治理质量指标。
 *
 * 🔴 `assessable` 是完整率的分母：只有「该 CI 类型配置了必填属性定义」的 CI
 * 才可评估。`assessable === 0` 表示租户还没配任何必填定义——此时
 * `completenessPct` 恒为 0，页面必须显示「未配置」，不能显示「0% 完整」
 * （后者会让运维以为是数据烂，实际是没配规则）。
 */
export interface GovernanceQuality {
  total: number;
  active: number;
  retired: number;
  stale: number;
  orphan: number;
  incomplete: number;
  completenessPct: number;
  assessable: number;
  attributeDefinedTypes: number;
  missingByAttribute: GovernanceMissingAttribute[];
}

/** 一组判为重复的 CI（同一实体建了多笔账）。 */
export interface GovernanceDuplicate {
  key: string;
  reason: 'cloud_identity' | 'asset_tag' | 'serial_name' | string;
  ciIds: number[];
  ciNumbers: string[];
}

/**
 * 确认新鲜度（CMDB Health 的 Compliance 维度）。
 *
 * 🔴 三个计数互斥完备：neverConfirmed + staleConfirmed + freshConfirmed === verified，
 * 可以直接画堆叠条。但 verified **不等于** quality.assessable：
 * 前者额外排除退役 CI（不该要求已退役资产确认仍然准确）。
 * 页面上两个百分比的分母不同，不能拿其中一个去校验另一个。
 *
 * verified === 0 时 freshnessPct 恒为 0，含义是「没有可评估资产」，
 * 不是「全部过期」，也不是「全部新鲜」。
 */
export interface GovernanceCertification {
  verified: number;
  neverConfirmed: number;
  staleConfirmed: number;
  freshConfirmed: number;
  freshnessPct: number;
  /** 后端本次判定用的阈值天数。必须从响应里取，不能在前端硬编码。 */
  freshThresholdDays: number;
}

export interface GovernanceReport {
  quality: GovernanceQuality;
  certification: GovernanceCertification;
  diff: Record<string, number>;
  cloudResources: number;
  cis: number;
  duplicateGroups: GovernanceDuplicate[];
  duplicateCiCount: number;
  duplicateRatePct: number;
}

export type CMDBCapabilityState = 'disabled' | 'unconfigured' | 'unready' | 'ready';

export interface CMDBRuntimeCapability {
  key: string;
  state: CMDBCapabilityState;
  buildCapability: boolean;
  deploymentReadiness: boolean;
  tenantReadiness: boolean;
  actorPermission: boolean;
  missingRequirements: string[];
}

export interface CMDBCapabilitiesResponse {
  items: CMDBRuntimeCapability[];
}

// 与后端 dto.ListCloudResourcesRequest + CloudResourceListResponse 逐字段一致。
// 刻意没有 offset/limit/accountId/service_id：后端只认这份查询串。
export interface GetCloudResourcesRequest {
  provider?: string;
  cloudAccountId?: number;
  serviceId?: number;
  region?: string;
  status?: string;
  search?: string;
  page?: number;
  pageSize?: number;
}

export type CloudResourceListResponse = PaginationResponse<CloudResource>;

// 与后端 dto.CloudServiceListResponse / CloudAccountListResponse 一致：
// 这两个端点不分页，所以契约里就没有 page/pageSize/totalPages，前端不得假造。
export interface CloudServiceListResponse {
  items: CloudService[];
  total: number;
}

export interface CloudAccountListResponse {
  items: CloudAccount[];
  total: number;
}

// —— 云发现人工补全入口（与后端 dto.PendingDiscoveryResourceResponse 等逐字段一致）——

export interface PendingDiscoveryAttribute {
  name: string;
  displayName: string;
  dataType: string;
  enumValues: string[];
  defaultValue: string;
  placeholder: string;
  helpText: string;
  satisfied: boolean;
  currentValue: string;
}

export interface PendingDiscoveryResource {
  id: number;
  resourceId: string;
  resourceName: string;
  provider: string;
  region: string;
  zone: string;
  status: string;
  serviceCode: string;
  resourceType: string;
  sourceId: string;
  tags?: Record<string, string>;
  lastSeenAt?: string;
  targetCiType: string;
  targetCiTypeId: number;
  requiredAttributes: PendingDiscoveryAttribute[];
  missingAttributeNames: string[];
}

export type PendingDiscoveryResourceListResponse = PaginationResponse<PendingDiscoveryResource>;

export interface RegisterPendingDiscoveryResourceRequest {
  name?: string;
  environment?: string;
  assignedTo?: string;
  attributes?: Record<string, unknown>;
}

// —— 发现任务读面（与后端 dto.DiscoveryJobDetailResponse 逐字段一致） ——

// 一个 (serviceCode, region) 执行单元失败的结构化归因。
export interface DiscoveryScopeFailure {
  serviceCode: string;
  region: string;
  errorCode?: string;
  message?: string;
}

export interface DiscoveryJobSummary {
  discovered?: number;
  created?: number;
  updated?: number;
  unchanged?: number;
  missing?: number;
  pending?: number;
  pendingDuplicates?: number;
  applyFailed?: number;
  failedScopes?: string[];
  failedScopeDetails?: DiscoveryScopeFailure[];
}

export interface DiscoveryJob {
  id: number;
  sourceId: string;
  status: string;
  progress: number;
  errorCode?: string;
  errorMessage?: string;
  queuedAt?: string;
  startedAt?: string;
  finishedAt?: string;
  failedScopes?: string[];
  summary?: DiscoveryJobSummary;
  createdAt: string;
  updatedAt: string;
}

export type DiscoveryJobListResponse = PaginationResponse<DiscoveryJob>;

const CMDB_BASE = '/api/v1/cmdb';
// 必须是字符串字面量：派生模板常量无法被 api-contract 扫描器静态解析。
const CIS_BASE = '/api/v1/cmdb/cis';
// 后端 common.MaxPageSize：请求更大的页长不会报错，而是被单点回落成默认 20。
// 需要「尽量取全」的数据源只能翻页，不能靠放大页长实现。
const MAX_PAGE_SIZE = 100;

export class CMDBApi {
  static async getCapabilities(): Promise<CMDBCapabilitiesResponse> {
    return httpClient.get(`${CMDB_BASE}/capabilities`);
  }

  // ==================== CI CRUD ====================

  static async getCIs(query?: GetCIListRequest): Promise<GetCIListResponse> {
    return httpClient.get(CIS_BASE, query);
  }

  private static async pageThrough<T>(
    fetchPage: (page: number, pageSize: number) => Promise<PaginationResponse<T>>,
    maxRecords = Number.POSITIVE_INFINITY,
  ): Promise<T[]> {
    const all: T[] = [];
    for (let page = 1; ; page += 1) {
      const response = await fetchPage(page, MAX_PAGE_SIZE);
      all.push(...response.items);
      // 终止条件用响应里的生效页长，不用请求值：后端回落时两者可能不同。
      if (
        response.items.length < response.pageSize ||
        all.length >= Math.min(maxRecords, response.total)
      ) {
        break;
      }
    }
    return all;
  }

  /** 翻页读满 maxRecords 或读到末页；用于下拉/穿梭框这类需要候选集的数据源。 */
  static async getAllCIs(
    params: Omit<GetCIListRequest, 'page' | 'pageSize'> = {},
    maxRecords = 200,
  ): Promise<ConfigurationItem[]> {
    return this.pageThrough(
      (page, pageSize) => httpClient.get<GetCIListResponse>(CIS_BASE, { ...params, page, pageSize }),
      maxRecords,
    );
  }

  static async getCI(id: string | number): Promise<ConfigurationItem> {
    return httpClient.get(`${CIS_BASE}/${id}`);
  }

  static async createCI(request: CreateCIRequest): Promise<ConfigurationItem> {
    return httpClient.post(CIS_BASE, request);
  }

  static async updateCI(
    id: string | number,
    request: UpdateCIRequest
  ): Promise<ConfigurationItem> {
    return httpClient.put(`${CIS_BASE}/${id}`, request);
  }

  static async deleteCI(id: string | number): Promise<void> {
    return httpClient.delete(`${CIS_BASE}/${id}`);
  }

  // ==================== Stats & Types ====================

  static async getCMDBStats(params?: Record<string, unknown>): Promise<CMDBStatsSummary> {
    return httpClient.get(`${CIS_BASE}/stats`, params);
  }

  static async getCITypes(): Promise<CIType[]> {
    return this.pageThrough(
      (page, pageSize) =>
        httpClient.get<PaginationResponse<CIType>>(`${CMDB_BASE}/ci-types`, { page, pageSize }),
    );
  }

  static async getCMDBTypes(): Promise<CIType[]> {
    return this.getCITypes();
  }

  static async createCITypes(data: {
    name: string;
    description?: string;
    icon?: string;
    color?: string;
    attributeSchema?: string;
    parentTypeId?: number;
    isActive?: boolean;
  }): Promise<CIType> {
    return httpClient.post(`${CMDB_BASE}/ci-types`, data);
  }

  static async updateCITypes(
    id: number,
    data: {
      name: string;
      description?: string;
      icon?: string;
      color?: string;
      attributeSchema?: string;
      parentTypeId?: number;
      clearParent?: boolean;
      isActive?: boolean;
    }
  ): Promise<CIType> {
    return httpClient.put(`${CMDB_BASE}/ci-types/${id}`, data);
  }

  static async deleteCITypes(id: number): Promise<void> {
    return httpClient.delete(`${CMDB_BASE}/ci-types/${id}`);
  }

  // ==================== Topology & Impact ====================

  static async getCITopology(id: number, depth = 3): Promise<TopologyGraph> {
    return httpClient.get(`${CIS_BASE}/${id}/topology`, { depth });
  }

  static async getCIImpactAnalysis(id: number): Promise<ImpactAnalysisResponse> {
    return httpClient.get(`${CIS_BASE}/${id}/impact-analysis`);
  }

  /**
   * 本体自描述端点（version/ciTypes/relationshipTypes/enums/aiTools）
   * 单一接口取代散落的硬编码元数据；fail-soft 用于前端词汇表初始化。
   */
  static async getOntology(): Promise<Record<string, unknown>> {
    return httpClient.get(`${CMDB_BASE}/ontology`);
  }

  /**
   * 关系词表（来自 /cmdb/relationship-types，单一源 13 种 + reverse）
   * 配合 relationship-vocabulary.ts 的 loadRelationshipVocabulary() 做本地缓存。
   */
  static async getRelationshipTypes(): Promise<{
    types: Array<{
      type: string;
      name: string;
      description: string;
      direction: string;
      icon?: string;
      reverse?: string;
    }>;
  }> {
    return httpClient.get(`${CMDB_BASE}/relationship-types`);
  }

  static async analyzeImpact(request: {
    ciId: string;
    analysisType?: string;
    maxDepth?: number;
  }): Promise<ImpactAnalysisResponse> {
    return httpClient.get(`${CIS_BASE}/${request.ciId}/impact-analysis`, {
      maxDepth: request.maxDepth,
    });
  }

  static async getCIChangeHistory(
    id: number,
    params?: { page?: number; pageSize?: number }
  ): Promise<PaginationResponse<CIHistoryItem>> {
    return httpClient.get(`${CIS_BASE}/${id}/history`, params);
  }

  // ==================== Relationships ====================

  static async createCIRelationship(data: {
    parentId: number;
    childId: number;
    type: string;
    description?: string;
  }): Promise<CIRelationship> {
    return httpClient.post(`${CMDB_BASE}/relationships`, data);
  }

  static async createRelationship(request: {
    sourceCiId: number;
    targetCiId: number;
    type: string;
    description?: string;
  }): Promise<CIRelationship> {
    return this.createCIRelationship({
      parentId: request.sourceCiId,
      childId: request.targetCiId,
      type: request.type,
      description: request.description,
    });
  }

  static async getCIRelationships(
    ciId: string | number,
    params?: {
      direction?: 'incoming' | 'outgoing' | 'both';
      types?: string[];
    }
  ): Promise<CIRelationship[]> {
    return httpClient.get(`${CIS_BASE}/${ciId}/relationships`, params);
  }

  static async deleteRelationship(id: string): Promise<void> {
    return httpClient.delete(`${CMDB_BASE}/relationships/${id}`);
  }

  // ==================== Reconciliation ====================

  static async getReconciliationResults(
    params?: Record<string, unknown>
  ): Promise<ReconciliationResponse> {
    return httpClient.get<ReconciliationResponse>(`${CMDB_BASE}/reconciliation`, params);
  }

  /**
   * CMDB 治理看板（质量指标 + 发现差异分桶 + 重复组）。
   *
   * 数据面在服务端算好再下发，前端**不得**再另算一套：
   * 报表页此前用硬编码 9 个字段在前端自算完整度，与后端治理看板口径互不相通，
   * 同一租户在两处看到两个数字。完整率的事实来源是该 CI 类型的必填属性定义
   * （由租户在「属性定义」里配置），只有后端能读到。
   */
  static async getGovernanceReport(): Promise<GovernanceReport> {
    return httpClient.get(`${CMDB_BASE}/governance/report`);
  }

  // ==================== Cloud ====================
  //
  // 云账号/云服务/云资源只有 /api/v1/cmdb/cloud-* 这一套表面；
  // 曾并存的 /api/v1/cloud/* 已删除，不要再加第二套实现。
  // 云账号与云服务是 CI 表单/云资源页的选择器数据源，后端整份返回，契约只有 {items,total}；
  // 云资源是真实分页列表，契约为 {items,total,page,pageSize,totalPages}。

  static async getCloudServices(
    provider?: string
  ): Promise<CloudServiceListResponse> {
    return httpClient.get(`${CMDB_BASE}/cloud-services`, provider ? { provider } : undefined);
  }

  static async createCloudService(data: Record<string, unknown>): Promise<CloudService> {
    return httpClient.post(`${CMDB_BASE}/cloud-services`, data);
  }

  static async updateCloudService(
    id: string | number,
    data: Record<string, unknown>
  ): Promise<CloudService> {
    return httpClient.put(`${CMDB_BASE}/cloud-services/${id}`, data);
  }

  static async deleteCloudService(id: string | number): Promise<void> {
    return httpClient.delete(`${CMDB_BASE}/cloud-services/${id}`);
  }

  static async getCloudAccounts(): Promise<CloudAccountListResponse> {
    return httpClient.get(`${CMDB_BASE}/cloud-accounts`);
  }

  static async createCloudAccount(data: Record<string, unknown>): Promise<CloudAccount> {
    return httpClient.post(`${CMDB_BASE}/cloud-accounts`, data);
  }

  static async deleteCloudAccount(id: string): Promise<void> {
    return httpClient.delete(`${CMDB_BASE}/cloud-accounts/${id}`);
  }

  static async updateCloudAccount(
    id: string | number,
    data: Record<string, unknown>
  ): Promise<CloudAccount> {
    return httpClient.put(`${CMDB_BASE}/cloud-accounts/${id}`, data);
  }

  static async getCloudResources(
    params?: GetCloudResourcesRequest
  ): Promise<CloudResourceListResponse> {
    return httpClient.get(`${CMDB_BASE}/cloud-resources`, params);
  }

  /** 翻页读满 maxRecords 或读到末页；仪表盘这类聚合数据源不能靠放大页长取全。 */
  static async getAllCloudResources(
    params: Omit<GetCloudResourcesRequest, 'page' | 'pageSize'> = {},
    maxRecords = 200,
  ): Promise<CloudResource[]> {
    return this.pageThrough(
      (page, pageSize) =>
        httpClient.get<CloudResourceListResponse>(`${CMDB_BASE}/cloud-resources`, {
          ...params,
          page,
          pageSize,
        }),
      maxRecords,
    );
  }

  // ==================== Discovery ====================

  static async getDiscoveryRules(): Promise<Array<Record<string, unknown>>> {
    return httpClient.get(`${CMDB_BASE}/discovery/sources`);
  }

  static async getDiscoverySources(): Promise<Array<Record<string, unknown>>> {
    return httpClient.get(`${CMDB_BASE}/discovery/sources`);
  }

  // 发现历史 = 发现任务列表。每轮发现一条任务，失败范围与归因在 summary 里，
  // 不要用 /discovery/results（那是逐资源差异，没有任务状态和起止时间）。
  static async getDiscoveryHistory(): Promise<DiscoveryJobListResponse> {
    return httpClient.get<DiscoveryJobListResponse>(`${CMDB_BASE}/discovery/jobs`);
  }

  static async runDiscoveryRule(ruleId: string): Promise<void> {
    return httpClient.post(`${CMDB_BASE}/discovery/jobs`, { sourceId: ruleId });
  }

  // 人工补全入口：发现 deferred（必填属性凑不齐）的资源队列与补录建账。
  static async getPendingDiscoveryResources(
    params?: { page?: number; pageSize?: number },
  ): Promise<PendingDiscoveryResourceListResponse> {
    return httpClient.get<PendingDiscoveryResourceListResponse>(
      `${CMDB_BASE}/discovery/pending-resources`,
      params,
    );
  }

  static async registerPendingDiscoveryResource(
    id: number,
    data: RegisterPendingDiscoveryResourceRequest,
  ): Promise<ConfigurationItem> {
    return httpClient.post<ConfigurationItem>(
      `${CMDB_BASE}/discovery/pending-resources/${id}/register`,
      data,
    );
  }

  // ==================== 数据认证任务（CMDB Health / Compliance） ====================

  /**
   * 认证任务列表。pending/overdue/confirmed 三个计数随列表一并发回，
   * 页面不必为统计再发三次请求（三处口径漂移是这类统计最常见的问题来源）。
   */
  static async listCICertificationTasks(params?: {
    status?: CertificationStatus;
    page?: number;
    pageSize?: number;
  }): Promise<CICertificationTaskListResponse> {
    return httpClient.get<CICertificationTaskListResponse>(
      `${CMDB_BASE}/certification/tasks`,
      params,
    );
  }

  static async createCICertificationTask(
    data: CreateCICertificationTaskRequest,
  ): Promise<CICertificationTask> {
    return httpClient.post<CICertificationTask>(`${CMDB_BASE}/certification/tasks`, data);
  }

  static async confirmCICertificationTask(
    id: number,
    data?: ConfirmCICertificationTaskRequest,
  ): Promise<CICertificationTask> {
    return httpClient.post<CICertificationTask>(
      `${CMDB_BASE}/certification/tasks/${id}/confirm`,
      data ?? {},
    );
  }

  // ==================== Batch ====================

  static async batchCreateCIs(requests: CreateCIRequest[]): Promise<ConfigurationItem[]> {
    const results: ConfigurationItem[] = [];
    for (const request of requests) {
      try {
        results.push(await this.createCI(request));
      } catch (error) {
        console.error('批量创建CI失败:', error);
      }
    }
    return results;
  }
}

export default CMDBApi;
