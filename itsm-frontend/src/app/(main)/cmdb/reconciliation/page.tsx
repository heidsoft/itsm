'use client';

import React, { useMemo, useState } from 'react';
import { useRouter } from 'next/navigation';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  App,
  Breadcrumb,
  Button,
  Card,
  Modal,
  Space,
  Statistic,
  Table,
  Tag,
} from 'antd';
import dayjs from 'dayjs';
import type { ColumnsType } from 'antd/es/table';

import CISearchSelect, { type CISelectOption } from '@/components/cmdb/CISearchSelect';
import { CMDBApi } from '@/lib/api/cmdb-api';
import { CMDB_KEYS, useCloudServicesQuery, useReconciliationQuery } from '@/lib/hooks/useCMDB';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { useAuthStore } from '@/lib/store/auth-store';
import { PERM } from '@/lib/permissions';
import { serverErrorMessage } from '@/lib/api/http-client';
import type { CloudResource, ConfigurationItem, RetirementReview } from '@/types/biz/cmdb';

const summaryLabels = [
  { key: 'resourceTotal', label: '资源总数' },
  { key: 'boundResourceCount', label: '已绑定资源' },
  { key: 'unboundResourceCount', label: '待绑定资源' },
  { key: 'orphanCICount', label: '孤儿CI' },
  { key: 'unlinkedCICount', label: '未关联CI' },
];

export default function ReconciliationPage() {
  const { user, currentTenant } = useAuthStore();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  const { hasPermission } = usePermissions();
  if (!tenantId || !user?.id || !hasPermission(PERM.cmdb.read)) {
    return <Alert type="error" title="没有查看云资源核对的权限" />;
  }
  return <ReconciliationView key={`${tenantId}:${user.id}`} />;
}

function ReconciliationView() {
  const router = useRouter();
  const queryClient = useQueryClient();
  const { message } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.cmdb.write);

  // React Query：对账结果 + 云服务目录（替代手写 loadData + setState）
  const reconQuery = useReconciliationQuery();
  const servicesQuery = useCloudServicesQuery();

  const loading = reconQuery.isPending || servicesQuery.isPending;
  // 失败必须显式呈现：只消费 data 时，接口 500/403 会让「资源总数/孤儿CI」等
  // 指标一律显示 0，看起来像是「对账很干净」，实际是根本没取到数据。
  const reconError = reconQuery.isError;
  const reconErrorText = serverErrorMessage(reconQuery.error, '加载对账数据失败，请重试');

  const summary = reconQuery.data?.summary ?? null;
  const unboundResources = reconQuery.data?.unboundResources ?? [];
  const orphanCIs = reconQuery.data?.orphanCIs ?? [];
  const unlinkedCIs = reconQuery.data?.unlinkedCIs ?? [];

  const services = servicesQuery.data?.items ?? [];
  const serviceMap = useMemo(() => new Map(services.map(item => [item.id, item])), [services]);

  const [bindOpen, setBindOpen] = useState(false);
  const [bindResource, setBindResource] = useState<CloudResource | null>(null);
  const [bindCIID, setBindCIID] = useState<number | undefined>(undefined);
  const [bindCIOption, setBindCIOption] = useState<CISelectOption | undefined>(undefined);

  // 绑定已有 CI：写回云资源信息后同时失效对账与 CI 缓存
  const bindMutation = useMutation({
    mutationFn: ({ ciId, data }: { ciId: string; data: Parameters<typeof CMDBApi.updateCI>[1] }) =>
      CMDBApi.updateCI(ciId, data),
    onSuccess: (_result, variables) => {
      message.success(`已将资源绑定到配置项「${bindCIOption?.name ?? variables.ciId}」`);
      setBindOpen(false);
      setBindResource(null);
      setBindCIID(undefined);
      setBindCIOption(undefined);
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'reconciliation'] });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.cis() });
      queryClient.invalidateQueries({ queryKey: [...CMDB_KEYS.all, 'cloud-resources'] });
      queryClient.invalidateQueries({ queryKey: CMDB_KEYS.stats() });
    },
    onError: error => {
      message.error(serverErrorMessage(error, '绑定失败，请重试'));
    },
  });

  const handleBindExisting = () => {
    if (!canWrite || reconError || bindMutation.isPending) return;
    if (!bindResource || !bindCIID) {
      message.warning('请先选择要绑定的配置项');
      return;
    }
    const service = serviceMap.get(bindResource.serviceId);
    bindMutation.mutate({
      ciId: String(bindCIID),
      data: {
        cloudResourceRefId: bindResource.id,
        cloudProvider: service?.provider,
        cloudAccountId: bindResource.cloudAccountId ? String(bindResource.cloudAccountId) : undefined,
        cloudRegion: bindResource.region,
        cloudZone: bindResource.zone,
        cloudResourceId: bindResource.resourceId,
        cloudResourceType: service?.resourceTypeCode,
        cloudMetadata: bindResource.metadata,
        cloudSyncStatus: 'success',
      },
    });
  };

  const resourceColumns: ColumnsType<CloudResource> = [
    {
      title: '资源名称',
      width: 180,
      render: (_: unknown, record: CloudResource) =>
        record.resourceName || record.resourceId,
    },
    {
      title: '资源ID',
      dataIndex: 'resourceId',
      width: 200,
    },
    {
      title: '资源类型',
      width: 160,
      render: (_: unknown, record: CloudResource) => {
        const service = serviceMap.get(record.serviceId);
        return service?.resourceTypeName || `#${record.serviceId}`;
      },
    },
    {
      title: 'Region',
      dataIndex: 'region',
      width: 120,
      render: (value?: string) => value || '-',
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 110,
      render: (value?: string) => <Tag color={value ? 'green' : 'default'}>{value || '未知'}</Tag>,
    },
    {
      title: '最近发现',
      width: 160,
      render: (_: unknown, record: CloudResource) => {
        return record.lastSeenAt ? dayjs(record.lastSeenAt).format('YYYY-MM-DD HH:mm') : '-';
      },
    },
    {
      title: '操作',
      key: 'action',
      width: 160,
      render: (_: unknown, record: CloudResource) => canWrite && !reconError ? (
        <Space>
          <Button
            type="link"
            onClick={() => router.push(`/cmdb/cis/create?cloudResourceRefId=${record.id}`)}
          >
            新建CI
          </Button>
          <Button
            type="link"
            onClick={() => {
              setBindResource(record);
              setBindCIID(undefined);
              setBindCIOption(undefined);
              setBindOpen(true);
            }}
          >
            绑定已有
          </Button>
        </Space>
      ) : null,
    },
  ];

  const ciColumns: ColumnsType<ConfigurationItem> = [
    {
      title: 'CI ID',
      dataIndex: 'id',
      width: 90,
    },
    {
      title: '名称',
      dataIndex: 'name',
      width: 200,
      render: (value: string, record: ConfigurationItem) => (
        <Button type="link" onClick={() => router.push(`/cmdb/cis/${record.id}`)}>
          {value}
        </Button>
      ),
    },
    {
      title: '云资源ID',
      width: 200,
      render: (_: unknown, record: ConfigurationItem) => record.cloudResourceId || '-',
    },
    {
      title: '云厂商',
      width: 120,
      render: (_: unknown, record: ConfigurationItem) => record.cloudProvider || '-',
    },
  ];

  return (
    <Card>
      <div style={{ marginBottom: 16 }}>
        <h1 className="text-2xl font-bold">云资源核对</h1>
        <p className="text-gray-500 mt-1">核对云资源与 CMDB 配置项绑定状态，处理待绑定、孤儿和未关联资产。</p>
      </div>

      <Breadcrumb
        style={{ marginBottom: 16 }}
        items={[
          { title: '首页' },
          { title: '配置管理' },
          { title: <a onClick={() => router.push('/cmdb')}>配置项列表</a> },
          { title: '云资源核对' },
        ]}
      />

      {reconError && (
        <Alert
          type="error"
          showIcon
          style={{ marginBottom: 16 }}
          title={reconErrorText}
          action={
            <Button size="small" onClick={() => reconQuery.refetch()}>
              重试
            </Button>
          }
        />
      )}

      <Card style={{ marginBottom: 16 }}>
        <Space size="large" wrap>
          {summaryLabels.map(item => (
            <Statistic
              key={item.key}
              title={item.label}
              // 取数失败时显示「—」而不是 0：0 会被读成「没有问题」，
              // 而真实含义是「不知道」。
              value={
                reconError
                  ? '—'
                  : summary
                    ? ((summary as unknown as Record<string, number>)[item.key] ?? 0)
                    : 0
              }
            />
          ))}
        </Space>
      </Card>

      {!reconError && reconQuery.data?.retirementReviews && (
        <Card title={`退役复核（${reconQuery.data.retirementReviews.length}）`} className="mb-4"
          extra={<Button loading={reconQuery.isFetching} onClick={() => reconQuery.refetch()}>刷新核对结果</Button>}>
          <p className="mb-3 text-sm text-gray-600">
            连续缺失可能由采集范围或权限变化引起。请核对云端状态和业务依赖，再决定是否退役。系统不会自动退役。
          </p>
          <Table<RetirementReview>
            rowKey="ciId"
            size="small"
            dataSource={reconQuery.data.retirementReviews}
            locale={{ emptyText: '暂无需要复核的配置项' }}
            pagination={{ pageSize: 8, hideOnSinglePage: true }}
            scroll={{ x: 900 }}
            columns={[
              { title: '配置项', render: (_, row) => (
                <Button type="link" onClick={() => router.push(`/cmdb/cis/${row.ciId}`)}>
                  {row.ciName} #{row.ciId}
                </Button>
              ) },
              { title: '云资源 ID', dataIndex: 'resourceId' },
              { title: '发现源', dataIndex: 'sourceName' },
              { title: '地域', dataIndex: 'region' },
              { title: '连续缺失 / 阈值', render: (_, row) => (
                <Tag color="orange">{row.missingCount} / {row.staleThreshold} 次</Tag>
              ) },
              { title: '最近发现', render: (_, row) => dayjs(row.lastSeenAt).format('YYYY-MM-DD HH:mm') },
            ]}
          />
        </Card>
      )}

      <Card title="待绑定云资源" style={{ marginBottom: 16 }} loading={loading}>
        <Table
          rowKey="id"
          columns={resourceColumns}
          dataSource={unboundResources}
          pagination={{ pageSize: 8 }}
        />
      </Card>

      <Card title="孤儿配置项（引用资源不存在）" style={{ marginBottom: 16 }} loading={loading}>
        <Table
          rowKey="id"
          columns={ciColumns}
          dataSource={orphanCIs}
          pagination={{ pageSize: 8 }}
        />
      </Card>

      <Card title="未关联配置项（有云资源ID但未绑定）" loading={loading}>
        <Table
          rowKey="id"
          columns={ciColumns}
          dataSource={unlinkedCIs}
          pagination={{ pageSize: 8 }}
        />
      </Card>

      <Modal
        title="绑定已有配置项"
        open={bindOpen && canWrite}
        onCancel={() => setBindOpen(false)}
        onOk={handleBindExisting}
        okButtonProps={{ disabled: !bindCIID || reconError }}
        confirmLoading={bindMutation.isPending}
        okText="绑定"
        destroyOnHidden
      >
        <div style={{ marginBottom: 12 }}>
          搜索并选择一个已存在的配置项，云资源信息将写入该配置项。
        </div>
        <CISearchSelect
          value={bindCIID}
          onChange={(value, option) => {
            setBindCIID(value);
            setBindCIOption(option);
          }}
          style={{ width: '100%' }}
          placeholder="输入名称搜索配置项"
        />
        {bindResource && (
          <div className="p-3 bg-gray-50 rounded text-sm text-gray-600" style={{ marginTop: 12 }}>
            <div className="font-medium mb-1">将绑定资源：</div>
            <div>{bindResource.resourceName || bindResource.resourceId}</div>
            <div className="text-gray-400 mt-1">
              {bindResource.region || '-'} / {bindResource.zone || '-'}
            </div>
          </div>
        )}
      </Modal>
    </Card>
  );
}
