'use client';

/**
 * 跨业务域审批待办概览。
 *
 * 只做「概览 + 直达」：从三个审批域各自的权威读接口拉真实待办，统一成一张表，
 * 点标题直达原审批页完成操作。审批逻辑不在本组件重复实现，避免双数据源与
 * 双份操作逻辑（原页面的防重入/证据链/策略四态等守卫保持唯一）。
 *
 * 失败态与空态严格分离：拉取失败显示错误 + 重试，绝不渲染成「暂无待办」。
 */

import React, { useState } from 'react';
import { Table, Button, Tag, Space } from 'antd';
import type { ColumnsType } from 'antd/es/table';
import Link from 'next/link';
import dayjs from 'dayjs';
import { useQuery } from '@tanstack/react-query';
import {
  useApprovalScope,
  useKnowledgeQueue,
  useServiceQueue,
  useClampQueuePage,
} from '@/lib/hooks/use-approval-queues';
import { aiGetToolApprovals, type ToolApproval } from '@/lib/api/ai-api';
import { KnowledgeReviewStatus } from '@/types/knowledge-base';

export type ApprovalDomain = 'service' | 'knowledge' | 'aiTool';

export const APPROVAL_DOMAIN_LINKS: Record<ApprovalDomain, string> = {
  service: '/service-catalog/approvals',
  knowledge: '/knowledge/reviews',
  aiTool: '/ai/approval',
};

export interface OverviewItem {
  key: string;
  title: string;
  subtitle: string;
  time: string;
  status: string;
  statusColor: string;
}

export interface DomainState {
  items: OverviewItem[];
  loading: boolean;
  error: boolean;
  total?: number;
  page?: number;
  onPage?: (page: number) => void;
}

const PAGE_SIZE = 10;

const formatTime = (value?: string): string => {
  if (!value) return '';
  const parsed = dayjs(value);
  return parsed.isValid() ? parsed.format('YYYY-MM-DD HH:mm') : value;
};

// 纯映射函数导出以便单测锁定字段契约。状态只展示读接口返回的真实语义，
// 不臆造审批结论——本页是概览，不是第二个审批控制台。
export function mapServiceItems(
  rows: Array<{
    id?: number | string;
    serviceName?: string;
    title?: string;
    requesterName?: string;
    createdAt?: string;
  }>
): OverviewItem[] {
  return rows.map((row, index) => ({
    key: `service-${row.id ?? index}`,
    title: String(row.serviceName ?? row.title ?? `#${row.id ?? index}`),
    subtitle: String(row.requesterName ?? ''),
    time: formatTime(row.createdAt as string | undefined),
    status: 'pending',
    statusColor: 'orange',
  }));
}

export function mapKnowledgeItems(
  rows: Array<{
    id: number | string;
    reviewStatus?: string;
    title: string;
    author?: string;
    updatedAt?: string;
  }>
): OverviewItem[] {
  return rows
    .filter(row => row.reviewStatus === KnowledgeReviewStatus.UNDER_REVIEW)
    .map(row => ({
      key: `knowledge-${row.id}`,
      title: row.title,
      subtitle: row.author ?? '',
      time: formatTime(row.updatedAt),
      status: 'under_review',
      statusColor: 'orange',
    }));
}

export function mapAiToolItems(rows: ToolApproval[]): OverviewItem[] {
  return rows.map(row => ({
    key: `aiTool-${row.id}`,
    title: row.toolName,
    subtitle: row.riskLevel ? `risk: ${row.riskLevel}` : '',
    time: formatTime(row.createdAt),
    status: row.approvalState || row.status || 'pending',
    statusColor: 'orange',
  }));
}

/** 并行拉三个审批域的待办，作为聚合页的单一数据源。 */
export function useApprovalOverviews(enabledDomains: ApprovalDomain[]) {
  const scope = useApprovalScope();
  const [servicePage, setServicePage] = useState(1);
  const [knowledgePage, setKnowledgePage] = useState(1);
  const service = useServiceQueue(servicePage, PAGE_SIZE, enabledDomains.includes('service'));
  const knowledge = useKnowledgeQueue(
    knowledgePage,
    PAGE_SIZE,
    KnowledgeReviewStatus.UNDER_REVIEW,
    enabledDomains.includes('knowledge')
  );
  const tools = useQuery({
    queryKey: ['approval-tools', ...scope, 'pending'],
    queryFn: () => aiGetToolApprovals('pending'),
    enabled: Boolean(scope[0] && scope[1] && enabledDomains.includes('aiTool')),
    retry: false,
    staleTime: 0,
  });
  useClampQueuePage(
    servicePage,
    PAGE_SIZE,
    service.isFetching ? undefined : service.data?.total,
    setServicePage
  );
  useClampQueuePage(
    knowledgePage,
    PAGE_SIZE,
    knowledge.isFetching ? undefined : knowledge.data?.total,
    setKnowledgePage
  );

  const states: Record<ApprovalDomain, DomainState> = {
    service: {
      items: mapServiceItems(service.data?.items ?? []),
      total: service.data?.total,
      page: servicePage,
      onPage: setServicePage,
      loading: service.isPending || service.isFetching,
      error: service.isError,
    },
    knowledge: {
      items: mapKnowledgeItems(knowledge.data?.items ?? []),
      total: knowledge.data?.total,
      page: knowledgePage,
      onPage: setKnowledgePage,
      loading: knowledge.isPending || knowledge.isFetching,
      error: knowledge.isError,
    },
    aiTool: {
      items: mapAiToolItems(tools.data?.items ?? []),
      loading: tools.isPending || tools.isFetching,
      error: tools.isError,
    },
  };
  const refresh = () =>
    Promise.all(
      enabledDomains.map(domain => {
        const query = { service, knowledge, aiTool: tools }[domain];
        return query.refetch();
      })
    );
  return { states, refresh };
}

export interface ApprovalOverviewTableProps {
  domain: ApprovalDomain;
  state: DomainState;
  onRetry: () => void;
  statusLabel: (status: string) => string;
  labels: {
    title: string;
    subtitle: string;
    time: string;
    status: string;
    actions: string;
    goHandle: string;
    empty: string;
    loadFailed: string;
    retry: string;
  };
}

export function ApprovalOverviewTable({
  domain,
  state,
  onRetry,
  statusLabel,
  labels,
}: ApprovalOverviewTableProps) {
  const href =
    APPROVAL_DOMAIN_LINKS[domain] +
    (state.page && state.page > 1 ? `?page=${state.page}&pageSize=${PAGE_SIZE}` : '');
  const columns: ColumnsType<OverviewItem> = [
    {
      title: labels.title,
      dataIndex: 'title',
      render: (text: string, record) => <Link href={href}>{text}</Link>,
    },
    { title: labels.subtitle, dataIndex: 'subtitle', render: (v: string) => v || '—' },
    { title: labels.time, dataIndex: 'time', render: (v: string) => v || '—' },
    {
      title: labels.status,
      dataIndex: 'status',
      render: (status: string, record) => (
        <Tag color={record.statusColor}>{statusLabel(status)}</Tag>
      ),
    },
    {
      title: labels.actions,
      key: 'actions',
      width: 120,
      render: () => (
        <Space>
          <Link href={href}>{labels.goHandle}</Link>
        </Space>
      ),
    },
  ];

  if (state.error) {
    return (
      <div role='alert' className='py-10 text-center'>
        <p>{labels.loadFailed}</p>
        <Button onClick={onRetry}>{labels.retry}</Button>
      </div>
    );
  }

  return (
    <Table
      rowKey='key'
      dataSource={state.items}
      columns={columns}
      loading={state.loading}
      pagination={{
        pageSize: PAGE_SIZE,
        showSizeChanger: false,
        current: state.page,
        total: state.total,
        onChange: state.onPage,
      }}
      locale={{
        emptyText: <div className='py-8 text-center text-gray-500'>{labels.empty}</div>,
      }}
    />
  );
}
