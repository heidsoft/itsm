'use client';

/**
 * 服务台待受理队列（V17 §4 P0-B）
 *
 * 三个视图对应服务台的三种工作面：
 *   - pending   待受理：本租户内**无人受理**的申请（受理动作本身会写入
 *                processor_id，因此这批单据在读面既不属于申请人也不属于任何
 *                受理人；后端在持有 service_request:provision 时才放开这一档）。
 *   - mine      我的履约任务：已分派给我（processor_id = 我）的申请。
 *   - completed 已完成：我经办且已交付的申请。
 *
 * 可见性与操作资格必须相匹配：看不到的单据不会有「受理」按钮，避免出现
 * 「看得见却点不动」的队列（那比看不见更糟）。本页的「受理」入口只是跳转到
 * 详情页，真正���状态变更由后端 PUT /service-requests/:id/status 裁决。
 *
 * 隐私：申请人列只显示姓名（request 名），不展示邮箱 / 电话等联系方式——
 * 队列是履约工作面，不是通讯录。
 */

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { App, Button, Card, DatePicker, Input, Select, Space, Table, Tag, Tooltip } from 'antd';
import { Eye, RefreshCw, PlayCircle } from 'lucide-react';
import { useRouter } from 'next/navigation';
import dayjs from 'dayjs';

import LoadingEmptyError from '@/components/ui/LoadingEmptyError';
import { serviceRequestAPI } from '@/lib/api/service-request-api';
import type { ServiceRequest } from '@/lib/api/service-request-api';
import {
  ServiceRequestStatus,
  serviceRequestStatusLabel,
} from '@/constants/service-request';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

const { RangePicker } = DatePicker;

type QueueView = 'pending' | 'mine' | 'completed';

interface QueueFilters {
  keyword: string;
  status: string;
  serviceType: string;
  createdRange: [dayjs.Dayjs | null, dayjs.Dayjs | null] | null;
}

const statusColors: Record<string, string> = {
  [ServiceRequestStatus.SUBMITTED]: 'blue',
  [ServiceRequestStatus.MANAGER_APPROVED]: 'cyan',
  [ServiceRequestStatus.IT_APPROVED]: 'geekblue',
  [ServiceRequestStatus.SECURITY_APPROVED]: 'purple',
  [ServiceRequestStatus.PROVISIONING]: 'processing',
  [ServiceRequestStatus.DELIVERED]: 'green',
  [ServiceRequestStatus.FAILED]: 'red',
  [ServiceRequestStatus.REJECTED]: 'red',
  [ServiceRequestStatus.CANCELLED]: 'default',
};

// 服务类型取自服务目录的 service_type 词表（vm|rds|oss|network|storage|security|custom）。
const SERVICE_TYPES = [
  { value: 'all', label: '全部服务类型' },
  { value: 'vm', label: '虚拟机' },
  { value: 'rds', label: '数据库' },
  { value: 'oss', label: '对象存储' },
  { value: 'network', label: '网络' },
  { value: 'storage', label: '存储' },
  { value: 'security', label: '安全' },
  { value: 'custom', label: '自定义' },
];

const STATUS_OPTIONS = [
  { value: 'all', label: '全部状态' },
  { value: ServiceRequestStatus.SECURITY_APPROVED, label: '待受理' },
  { value: ServiceRequestStatus.PROVISIONING, label: '处理中' },
  { value: ServiceRequestStatus.DELIVERED, label: '已交付' },
  { value: ServiceRequestStatus.FAILED, label: '失败' },
  { value: ServiceRequestStatus.CANCELLED, label: '已取消' },
];

const ServiceDeskQueue: React.FC = () => {
  const router = useRouter();
  const { message } = App.useApp();
  const { hasPermission } = usePermissions();
  // 只有持有 service_request:provision（执行服务交付）的人才是服务台坐席，
  // 队列页面对其余角色不显示——避免出现「点不动」的队列入口。
  const canProvision = hasPermission(PERM.service_request.provision);

  const [view, setView] = useState<QueueView>('pending');
  const [page, setPage] = useState(1);
  const pageSize = 10;
  const [filters, setFilters] = useState<QueueFilters>({
    keyword: '',
    status: 'all',
    serviceType: 'all',
    createdRange: null,
  });
  // 关键词输入与实际查询分离：每敲一个字符就查一次会把后端打满。
  const [keywordInput, setKeywordInput] = useState('');

  const queryKey = useMemo(
    () => ['service-desk-queue', view, page, pageSize, filters] as const,
    [view, page, pageSize, filters]
  );

  const queue = useQuery({
    queryKey,
    enabled: canProvision,
    retry: false,
    queryFn: async () => {
      const createdFrom = filters.createdRange?.[0]
        ? filters.createdRange[0]!.startOf('day').toISOString()
        : undefined;
      const createdTo = filters.createdRange?.[1]
        ? filters.createdRange[1]!.endOf('day').toISOString()
        : undefined;

      if (view === 'pending') {
        return serviceRequestAPI.getServiceDeskQueue({
          page,
          pageSize,
          status: filters.status === 'all' ? undefined : filters.status,
          keyword: filters.keyword || undefined,
          serviceType: filters.serviceType === 'all' ? undefined : filters.serviceType,
          createdFrom,
          createdTo,
        });
      }
      // 「我的履约任务」与「已完成」走 /me 路径：后端按
      // OwnedOrAssigned 收窄到「本人创建或本人处理」，已受理的单据
      // processor_id 就是我，因此天然是「我的任务」。
      const status =
        view === 'completed' ? ServiceRequestStatus.DELIVERED : ServiceRequestStatus.PROVISIONING;
      return serviceRequestAPI.getUserServiceRequests({
        page,
        pageSize,
        status,
      });
    },
  });

  const loadData = useCallback(async () => {
    await queue.refetch();
  }, [queue]);

  // 切换视图时回到第一页：保留旧页码会落到空页，看起来像「没数据」。
  useEffect(() => {
    setPage(1);
  }, [view, filters]);

  if (!canProvision) {
    return (
      <Card className="rounded-lg shadow-sm border border-gray-200">
        <LoadingEmptyError
          state="empty"
          empty={{
            title: '没有服务台队列权限',
            description: '该视图仅对持有「执行服务交付」权限的服务台人员开放。',
            icon: <PlayCircle size={48} />,
          }}
        />
      </Card>
    );
  }

  const columns = [
    {
      title: '请求号',
      dataIndex: 'requestNumber',
      key: 'requestNumber',
      width: 160,
    },
    {
      title: '标题',
      dataIndex: 'title',
      key: 'title',
      render: (text: string, record: ServiceRequest) => (
        <div className="flex flex-col">
          <span className="font-medium text-gray-900">{text || `请求 #${record.id}`}</span>
          <span className="text-xs text-gray-500">{record.catalog?.name || '未知服务'}</span>
        </div>
      ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      key: 'status',
      width: 120,
      render: (status: string) => (
        <Tag color={statusColors[status] || 'default'}>{serviceRequestStatusLabel(status)}</Tag>
      ),
    },
    {
      title: '申请人',
      key: 'requester',
      width: 120,
      responsive: ['md'],
      // 队列是履约工作面，不是通讯录：只显示姓名，不展示邮箱/电话。
      render: (_: unknown, record: ServiceRequest) =>
        record.requester?.name || record.requester?.username || '-',
    },
    {
      title: '申请时间',
      dataIndex: 'createdAt',
      key: 'createdAt',
      width: 170,
      responsive: ['sm'],
      render: (date: string) => dayjs(date).format('YYYY-MM-DD HH:mm'),
    },
    {
      title: '操作',
      key: 'action',
      width: 160,
      render: (_: unknown, record: ServiceRequest) => (
        <Space size="small">
          <Tooltip title="查看详情">
            <Button
              type="text"
              aria-label={`查看服务请求 ${record.id} 详情`}
              icon={<Eye />}
              className="text-blue-600 hover:text-blue-800 hover:bg-blue-50"
              onClick={() => router.push(`/service-requests/${record.id}`)}
            />
          </Tooltip>
          {view === 'pending' && (
            <Tooltip title="受理">
              <Button
                type="text"
                aria-label={`受理服务请求 ${record.id}`}
                icon={<PlayCircle />}
                className="text-green-600 hover:text-green-800 hover:bg-green-50"
                onClick={() => router.push(`/service-requests/${record.id}`)}
              />
            </Tooltip>
          )}
        </Space>
      ),
    },
  ];

  return (
    <Card className="rounded-lg shadow-sm border border-gray-200">
      <div className="flex flex-wrap items-center gap-3 mb-4">
        <Select<QueueView>
          value={view}
          onChange={(next: QueueView) => setView(next)}
          className="w-48"
          options={[
            { value: 'pending', label: '待受理' },
            { value: 'mine', label: '我的履约任务' },
            { value: 'completed', label: '已完成' },
          ]}
        />
        <Input.Search
          allowClear
          placeholder="搜索标题或申请原因"
          value={keywordInput}
          onChange={(e) => setKeywordInput(e.target.value)}
          onSearch={(value) => setFilters((prev) => ({ ...prev, keyword: value.trim() }))}
          style={{ width: 240 }}
        />
        <Select
          value={filters.status}
          onChange={(value: string) => setFilters((prev) => ({ ...prev, status: value }))}
          options={STATUS_OPTIONS}
          style={{ width: 140 }}
        />
        {view === 'pending' && (
          <Select
            value={filters.serviceType}
            onChange={(value: string) => setFilters((prev) => ({ ...prev, serviceType: value }))}
            options={SERVICE_TYPES}
            style={{ width: 160 }}
          />
        )}
        {view === 'pending' && (
          <RangePicker
            value={filters.createdRange as never}
            onChange={(range) =>
              setFilters((prev) => ({
                ...prev,
                createdRange: range as QueueFilters['createdRange'],
              }))
            }
            placeholder={['申请起始日', '申请截止日']}
          />
        )}
        <Button icon={<RefreshCw />} onClick={() => void loadData()}>
          刷新
        </Button>
      </div>

      <Table
        rowKey="id"
        columns={columns as never}
        dataSource={queue.data?.items ?? []}
        loading={queue.isFetching}
        scroll={{ x: 'max-content' }}
        locale={{
          emptyText: (
            <LoadingEmptyError
              state={queue.isError ? 'error' : 'empty'}
              error={{
                title: '服务台队列加载失败',
                actionText: '重试',
                onAction: () => void loadData(),
                showRetry: true,
              }}
              empty={{
                title:
                  view === 'pending'
                    ? '当前没有待受理的服务请求'
                    : view === 'mine'
                      ? '当前没有分配给你的履约任务'
                      : '当前没有已完成的履约记录',
                icon: <PlayCircle size={48} />,
              }}
            />
          ),
        }}
        pagination={{
          current: page,
          pageSize,
          total: queue.data?.total ?? 0,
          onChange: (nextPage: number) => setPage(nextPage),
          showSizeChanger: false,
          showQuickJumper: true,
          showTotal: (total: number) => `共 ${total} 条记录`,
        }}
      />
      {queue.isError && (
        <div className="mt-3">
          <Button onClick={() => void loadData()}>重试</Button>
        </div>
      )}
    </Card>
  );
};

export default ServiceDeskQueue;
