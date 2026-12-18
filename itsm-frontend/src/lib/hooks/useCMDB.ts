/**
 * CMDB React Query Hooks
 */

import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { message } from 'antd';
import { CMDBApi } from '@/lib/api/cmdb-api';
import { CIRelationshipAPI } from '@/lib/api/cmdb-relationship';
import type {
  GetCIListRequest,
  GetCloudResourcesRequest,
  RegisterPendingDiscoveryResourceRequest,
} from '@/lib/api/cmdb-api';
import type { GraphQuery, ImpactAnalysisRequest } from '@/types/cmdb';

import { useAuthStore } from '@/lib/store/auth-store';

function useCIScope() {
  const { user, currentTenant } = useAuthStore();
  return [currentTenant?.id ?? user?.tenantId, user?.id] as const;
}

export const CMDB_KEYS = {
  all: ['cmdb'] as const,
  cis: () => [...CMDB_KEYS.all, 'cis'] as const,
  ciList: (query?: GetCIListRequest) => [...CMDB_KEYS.cis(), 'list', query] as const,
  ciDetail: (id: string) => [...CMDB_KEYS.cis(), 'detail', id] as const,
  ciRelationships: (id: string) => [...CMDB_KEYS.cis(), 'relationships', id] as const,
  // 所有 CI 关系查询的共同前缀。关系的增删改可能发生在两侧 CI 上（而 mutation
  // 入参只有关系 id，拿不到源/目标），所以按「cis/relationships」整棵失效，
  // 不能用 ['cmdb','relationships']——那条键与上面的 ciRelationships 路径不匹配，
  // 会让删除后列表原地不动（曾因此出现「删了还在」）。
  relationshipsRoot: () => [...CMDB_KEYS.cis(), 'relationships'] as const,
  ciChanges: (id: string) => [...CMDB_KEYS.cis(), 'changes', id] as const,
  graph: (query: GraphQuery) => [...CMDB_KEYS.all, 'graph', query] as const,
  impactAnalysis: (ciId: string) => [...CMDB_KEYS.all, 'impact-analysis', ciId] as const,
  ciTypes: () => [...CMDB_KEYS.all, 'ci-types'] as const,
  stats: () => [...CMDB_KEYS.all, 'stats'] as const,
  discovery: () => [...CMDB_KEYS.all, 'discovery'] as const,
};

// Query Hooks
export function useCIsQuery(query?: GetCIListRequest) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.ciList(query), ...scope],
    queryFn: () => CMDBApi.getCIs(query),
    staleTime: 60000,
  });
}

export function useCIQuery(id: string, enabled = true) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.ciDetail(id), ...scope],
    queryFn: () => CMDBApi.getCI(id),
    enabled: enabled && !!id,
    staleTime: 300000,
  });
}

export function useCIRelationshipsQuery(
  ciId: string,
  params?: { direction?: 'incoming' | 'outgoing' | 'both'; types?: string[] },
  enabled = true
) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.ciRelationships(ciId), params, ...scope],
    queryFn: () => CMDBApi.getCIRelationships(ciId, params),
    enabled: enabled && !!ciId,
    staleTime: 60000,
  });
}

export function useRelationshipGraphQuery(query: GraphQuery, enabled = true) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.graph(query), ...scope],
    queryFn: () => CMDBApi.getCITopology(Number(query.rootCI), query.depth),
    enabled: enabled && !!query.rootCI,
    staleTime: 60000,
  });
}

export function useImpactAnalysisQuery(request: ImpactAnalysisRequest, enabled = true) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.impactAnalysis(request.ciId), request, ...scope],
    queryFn: () => CMDBApi.analyzeImpact(request),
    enabled: enabled && !!request.ciId,
    staleTime: 300000,
  });
}

export function useCITypesQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.ciTypes(), ...scope],
    queryFn: () => CMDBApi.getCITypes(),
    staleTime: 600000,
  });
}

// 关系词表来自后端单一源 /cmdb/relationship-types，返回结构含
// name/description/direction/reverse/icon；lib/cmdb/relationship-vocabulary.ts
// 会把它加工成本地缓存，后端不可达时回退静态默认值。
export function useRelationshipTypesQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'relationship-types', ...scope],
    queryFn: () => CMDBApi.getRelationshipTypes(),
    staleTime: 600000,
  });
}

// 走 CIRelationshipAPI.getRelationshipTypes：该接口把返回结构归一化成数组，供关系管理 UI 使用
export function useRelationshipTypesV2Query() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'relationship-types-v2', ...scope] as const,
    queryFn: () => CIRelationshipAPI.getRelationshipTypes(),
    staleTime: 600000,
  });
}

// 本体自描述端点 /api/v1/cmdb/ontology（version/ciTypes/relationshipTypes/enums/aiTools）：
// 一个接口取回所有 schema 元数据，避免前端维护多份副本。
export function useOntologyQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'ontology', ...scope] as const,
    queryFn: () => CMDBApi.getOntology(),
    staleTime: 600000,
  });
}

export function useCIChangeHistoryQuery(
  ciId: string,
  params?: {
    startDate?: string;
    endDate?: string;
    page?: number;
    pageSize?: number;
  },
  enabled = true
) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.ciChanges(ciId), params, ...scope],
    queryFn: () => CMDBApi.getCIChangeHistory(Number(ciId), params),
    enabled: enabled && !!ciId,
    staleTime: 60000,
  });
}

export function useCMDBStatsQuery(params?: { startDate?: string; endDate?: string }) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.stats(), params, ...scope],
    queryFn: () => CMDBApi.getCMDBStats(params),
    staleTime: 300000,
  });
}

export function useDiscoveryRulesQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.discovery(), 'rules', ...scope],
    queryFn: () => CMDBApi.getDiscoveryRules(),
    staleTime: 300000,
  });
}

export function useDiscoveryHistoryQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.discovery(), 'history', ...scope],
    queryFn: () => CMDBApi.getDiscoveryHistory(),
    staleTime: 60000,
  });
}

// 出/入向关系列表（CI 关系管理 UI 用）
export function useCIRelationshipsListQuery(
  ciId: number,
  options?: { includeOutgoing?: boolean; includeIncoming?: boolean; activeOnly?: boolean },
  enabled = true
) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.ciRelationships(String(ciId)), 'list', options, ...scope],
    queryFn: () => CIRelationshipAPI.getCIRelationships(ciId, options),
    enabled: enabled && !!ciId,
    staleTime: 60000,
  });
}

// 可关联的候选 CI（创建关系时搜索源/目标）
export function useAvailableCIsQuery(ciId: number, search?: string, enabled = true) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.cis(), 'available', String(ciId), search, ...scope],
    queryFn: () => CIRelationshipAPI.getAvailableCIs(ciId, search),
    enabled: enabled && !!ciId,
    staleTime: 30000,
  });
}

// 拓扑图（环检测用）
export function useTopologyGraphQuery(ciId: number, depth = 5, enabled = true) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'topology', ciId, depth, ...scope],
    queryFn: () => CIRelationshipAPI.getTopologyGraph(ciId, depth),
    enabled: enabled && !!ciId,
    staleTime: 60000,
  });
}

// 云资源 / 云服务 / 云账号（CI 表单的级联选择数据源）
// 返回值就是后端信封：云资源是分页页，云账号/云服务是整份的 {items,total}。
export function useCloudResourcesQuery(params?: GetCloudResourcesRequest) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'cloud-resources', params, ...scope],
    queryFn: () => CMDBApi.getCloudResources(params),
    staleTime: 300000,
  });
}

/**
 * CI 表单的云资源候选集：后端云资源列表是分页的（默认 20 条），
 * 选择器不能只拿第一页冒充全部，所以这里翻页读满 200 条并返回扁平数组。
 */
export function useAllCloudResourcesQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'cloud-resources', 'all', ...scope],
    queryFn: () => CMDBApi.getAllCloudResources(),
    staleTime: 300000,
  });
}

export function useCloudServicesQuery(provider?: string) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'cloud-services', provider, ...scope],
    queryFn: () => CMDBApi.getCloudServices(provider),
    staleTime: 300000,
  });
}

export function useCloudAccountsQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'cloud-accounts', ...scope],
    queryFn: () => CMDBApi.getCloudAccounts(),
    staleTime: 300000,
  });
}

// 发现源（注册中心页，与 discovery rules 同端点但语义独立）
export function useDiscoverySourcesQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.discovery(), 'sources', ...scope],
    queryFn: () => CMDBApi.getDiscoverySources(),
    staleTime: 300000,
  });
}

// 后端能力开关（cmdbDiscovery 就绪状态等，注册中心告警条用）
export function useCapabilitiesQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'capabilities', ...scope],
    queryFn: () => CMDBApi.getCapabilities(),
    staleTime: 60000,
  });
}

// 云资源对账结果（summary + 待绑定/孤儿/未关联列表）
export function useReconciliationQuery() {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.all, 'reconciliation', ...scope] as const,
    queryFn: () => CMDBApi.getReconciliationResults(),
    staleTime: 60000,
  });
}

// 云发现人工补全队列（必填属性凑不齐的 deferred 资源）
export function usePendingDiscoveryResourcesQuery(params?: { page?: number; pageSize?: number }) {
  const scope = useCIScope();
  return useQuery({
    queryKey: [...CMDB_KEYS.discovery(), 'pending-resources', params, ...scope],
    queryFn: () => CMDBApi.getPendingDiscoveryResources(params),
    staleTime: 30000,
  });
}

// 补录建账。反馈文案由调用方（页面）用 App.useApp() 呈现，hook 不碰静态 message。
export function useRegisterPendingDiscoveryResourceMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, data }: { id: number; data: RegisterPendingDiscoveryResourceRequest }) =>
      CMDBApi.registerPendingDiscoveryResource(id, data),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.discovery() });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'reconciliation'] });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'cloud-resources'] });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.cis() });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.stats() });
    },
  });
}

// Mutation Hooks
export function useCreateCIMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: CMDBApi.createCI,
    onSuccess: () => {
      message.success('配置项已创建');
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.cis() });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.stats() });
    },
  });
}

export function useUpdateCIMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, data }: { id: string; data: Parameters<typeof CMDBApi.updateCI>[1] }) =>
      CMDBApi.updateCI(id, data),
    onSuccess: (_, variables) => {
      message.success('配置项已更新');
      queryClient.invalidateQueries({
        queryKey: CMDB_KEYS.ciDetail(variables.id),
      });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.cis() });
    },
  });
}

export function useDeleteCIMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: string) => CMDBApi.deleteCI(id),
    onSuccess: () => {
      message.success('配置项已删除');
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.cis() });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.stats() });
    },
  });
}

export function useBatchCreateCIsMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: CMDBApi.batchCreateCIs,
    onSuccess: result => {
      message.success(`已批量创建 ${result.length} 个配置项`);
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.cis() });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.stats() });
    },
  });
}

export function useCreateRelationshipMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (data: Parameters<typeof CIRelationshipAPI.createRelationship>[0]) =>
      CIRelationshipAPI.createRelationship(data),
    onSuccess: result => {
      message.success('关系已创建');
      queryClient.invalidateQueries({
        queryKey: CMDB_KEYS.ciRelationships(String(result.sourceCiId)),
      });
      queryClient.invalidateQueries({
        queryKey: CMDB_KEYS.ciRelationships(String(result.targetCiId)),
      });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'topology'] });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'graph'] });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.stats() });
    },
  });
}

export function useUpdateRelationshipMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ id, data }: { id: number; data: Parameters<typeof CIRelationshipAPI.updateRelationship>[1] }) =>
      CIRelationshipAPI.updateRelationship(id, data),
    onSuccess: () => {
      message.success('关系已更新');
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.relationshipsRoot() });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'topology'] });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'graph'] });
    },
  });
}

export function useDeleteRelationshipMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (id: number | string) =>
      typeof id === 'number'
        ? CIRelationshipAPI.deleteRelationship(id)
        : CIRelationshipAPI.deleteRelationship(Number(id)),
    onSuccess: () => {
      message.success('关系已删除');
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.relationshipsRoot() });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'topology'] });
    },
  });
}

export function useRunDiscoveryRuleMutation() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (ruleId: string) => CMDBApi.runDiscoveryRule(ruleId),
    onSuccess: () => {
      message.success('发现规则已启动');
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.discovery() });
    },
  });
}

const CMDBHooks = {
  useCIsQuery,
  useCIQuery,
  useCIRelationshipsQuery,
  useCIRelationshipsListQuery,
  useAvailableCIsQuery,
  useTopologyGraphQuery,
  useRelationshipGraphQuery,
  useImpactAnalysisQuery,
  useCITypesQuery,
  useCIChangeHistoryQuery,
  useCMDBStatsQuery,
  useDiscoveryRulesQuery,
  useDiscoveryHistoryQuery,
  useCreateCIMutation,
  useUpdateCIMutation,
  useDeleteCIMutation,
  useBatchCreateCIsMutation,
  useCreateRelationshipMutation,
  useUpdateRelationshipMutation,
  useDeleteRelationshipMutation,
  useRunDiscoveryRuleMutation,
  useRelationshipTypesV2Query,
  useCloudResourcesQuery,
  useAllCloudResourcesQuery,
  useCloudServicesQuery,
  useCloudAccountsQuery,
  useDiscoverySourcesQuery,
  useCapabilitiesQuery,
  useReconciliationQuery,
};

export default CMDBHooks;
