import { useEffect, useCallback } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSearchParams } from 'next/navigation';
import { KnowledgeBaseApi } from '@/lib/api/knowledge-base-api';
import { ServiceCatalogApi } from '@/lib/api/service-catalog-api';
import { useAuthStore } from '@/lib/store/auth-store';
import { KnowledgeReviewStatus } from '@/types/knowledge-base';
import { ServiceRequestStatus } from '@/types/service-catalog';

export function useApprovalScope() {
  const { user, currentTenant } = useAuthStore();
  return [currentTenant?.id ?? user?.tenantId, user?.id] as const;
}

export function useServiceQueue(page: number, pageSize: number, enabled = true) {
  const [tenantId, actorId] = useApprovalScope();
  return useQuery({
    queryKey: ['service-approvals', tenantId, actorId, page, pageSize],
    queryFn: () =>
      ServiceCatalogApi.getServiceRequests({
        page,
        pageSize,
        status: ServiceRequestStatus.PENDING_APPROVAL,
      }),
    enabled: enabled && Boolean(tenantId && actorId),
    retry: false,
    staleTime: 0,
  });
}

export function useKnowledgeQueue(
  page: number,
  pageSize: number,
  reviewStatus: KnowledgeReviewStatus,
  enabled = true
) {
  const [tenantId, actorId] = useApprovalScope();
  return useQuery({
    queryKey: ['knowledge-reviews', tenantId, actorId, reviewStatus, page, pageSize],
    queryFn: () => KnowledgeBaseApi.getArticles({ page, pageSize, reviewStatus }),
    enabled: enabled && Boolean(tenantId && actorId),
    retry: false,
    staleTime: 0,
  });
}

// 审批中心跳转与独立队列共用一套分页参数，刷新保留当前页。
export function useQueuePagination() {
  const params = useSearchParams();
  const requestedPage = Number(params.get('page'));
  const page = Number.isSafeInteger(requestedPage) && requestedPage > 0 ? requestedPage : 1;
  const pageSize = [10, 20, 50, 100].find(size => size === Number(params.get('pageSize'))) ?? 10;
  const changePage = useCallback((next: number, size: number, status?: KnowledgeReviewStatus) => {
    const query = new URLSearchParams(window.location.search);
    if (status) query.set('reviewStatus', status);
    query.set('page', String(next));
    query.set('pageSize', String(size));
    window.history.replaceState(null, '', '?' + query.toString());
  }, []);
  return { page, pageSize, changePage };
}

export function useClampQueuePage(
  page: number,
  size: number,
  total: number | undefined,
  change: (page: number, size: number) => void
) {
  useEffect(() => {
    if (total === undefined) return;
    const last = Math.max(1, Math.ceil(total / size));
    if (page > last) change(last, size);
  }, [page, size, total, change]);
}
