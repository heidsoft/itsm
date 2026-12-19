'use client';

// CI 数据认证任务页（ServiceNow CMDB Health / Compliance 维度）。
//
// 这个页面回答一个问题：**这批 CMDB 数据，还有哪些没人认领确认、逾期多久了？**
// 服务端的治理看板提供的是「整体质量分」，但运维真正要干的活是按任务清单逐条确认。
// 因此本页只做两件事：列出待办/逾期、就地完成确认，并把三个计数（待办/逾期/
// 已完成）随列表一并展示——口径来自后端同一份查询，不在前端二次统计。

import React, { useCallback, useRef, useState } from 'react';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Empty,
  Form,
  Input,
  Modal,
  Row,
  Space,
  Statistic,
  Table,
  Tag,
  Tooltip,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import dayjs from 'dayjs';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { CMDB_KEYS } from '@/lib/hooks/useCMDB';
import { useAuthStore } from '@/lib/store/auth-store';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

import CISearchSelect from '@/components/cmdb/CISearchSelect';
import { kpiValue as kpi } from '@/lib/cmdb/certification-kpi';
import { ManagementPageHeader } from '@/components/ui/ManagementPageHeader';
import { CMDBApi, type CICertificationTask, type CertificationStatus } from '@/lib/api/cmdb-api';
import { serverErrorMessage } from '@/lib/api/http-client';

const PAGE_SIZE = 20;

type TaskStatusFilter = 'all' | CertificationStatus;

export default function CICertificationPage() {
  const { user, currentTenant } = useAuthStore();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  const { hasPermission } = usePermissions();
  if (!tenantId || !user?.id || !hasPermission(PERM.cmdb.read)) {
    return <Alert type='error' title='没有查看数据认证任务的权限' />;
  }
  return (
    <CertificationQueue
      key={`${tenantId}:${user.id}`}
      tenantId={tenantId}
      actorId={user.id}
      canWrite={hasPermission(PERM.cmdb.write)}
    />
  );
}

function CertificationQueue({
  tenantId,
  actorId,
  canWrite,
}: {
  tenantId: number;
  actorId: number;
  canWrite: boolean;
}) {
  const { message } = App.useApp();
  const router = useRouter();
  const pathname = usePathname();
  const params = useSearchParams();
  const rawPage = Number(params.get('page'));
  const page = Number.isSafeInteger(rawPage) && rawPage > 0 ? rawPage : 1;
  const rawStatus = params.get('status');
  const statusFilter: TaskStatusFilter =
    rawStatus === 'pending' || rawStatus === 'confirmed' || rawStatus === 'overdue'
      ? rawStatus
      : 'all';
  const navigate = useCallback(
    (status: TaskStatusFilter, next: number) => {
      const query = new URLSearchParams(params.toString());
      if (status === 'all') query.delete('status');
      else query.set('status', status);
      query.set('page', String(next));
      router.replace(`${pathname}?${query}`, { scroll: false });
    },
    [router, pathname, params]
  );
  const client = useQueryClient();
  const scope = ['cmdb', 'certification', tenantId, actorId] as const;
  const {
    data,
    isFetching: loading,
    error,
    refetch,
  } = useQuery({
    queryKey: [...scope, statusFilter, page, PAGE_SIZE],
    queryFn: () =>
      CMDBApi.listCICertificationTasks({
        page,
        pageSize: PAGE_SIZE,
        status: statusFilter === 'all' ? undefined : statusFilter,
      }),
    retry: false,
  });
  const errorText = error ? serverErrorMessage(error, '加载认证任务失败，请重试') : null;
  React.useEffect(() => {
    if (data && !loading && !error && page > Math.max(1, data.totalPages))
      navigate(statusFilter, Math.max(1, data.totalPages));
  }, [data, loading, error, page, navigate, statusFilter]);
  const writing = useRef(false);
  const refresh = useCallback(
    () => client.invalidateQueries({ queryKey: ['cmdb', 'certification', tenantId, actorId] }),
    [client, tenantId, actorId]
  );

  const [createOpen, setCreateOpen] = useState(false);
  const [creating, setCreating] = useState(false);
  const [createForm] = Form.useForm<{ ciId: number; dueAt?: string; evidence?: string }>();
  const [confirmTarget, setConfirmTarget] = useState<CICertificationTask | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [confirmEvidence, setConfirmEvidence] = useState('');

  const handleCreate = useCallback(async () => {
    if (!canWrite || writing.current) return;
    writing.current = true;
    try {
      const values = await createForm.validateFields();
      setCreating(true);
      await CMDBApi.createCICertificationTask({
        ciId: Number(values.ciId),
        dueAt: values.dueAt ? dayjs(values.dueAt).toISOString() : undefined,
        evidence: values.evidence,
      });
      message.success('认证任务已创建');
      setCreateOpen(false);
      createForm.resetFields();
      navigate('pending', 1);
      await refresh();
    } catch (error) {
      if (error && typeof error === 'object' && 'errorFields' in error) return; // 表单校验失败
      message.error(serverErrorMessage(error, '创建认证任务失败'));
    } finally {
      writing.current = false;
      setCreating(false);
    }
  }, [createForm, canWrite, navigate, refresh, message]);

  const handleConfirm = useCallback(async () => {
    if (!canWrite || !confirmTarget || writing.current) return;
    writing.current = true;
    setConfirming(true);
    try {
      await CMDBApi.confirmCICertificationTask(confirmTarget.id, {
        evidence: confirmEvidence || undefined,
      });
      message.success('已完成认证');
      setConfirmTarget(null);
      setConfirmEvidence('');
      // 确认同时更新配置项的认证时间和确认人，避免详情沿用旧快照。
      await Promise.all([
        refresh(),
        client.invalidateQueries({ queryKey: CMDB_KEYS.cis() }),
        client.invalidateQueries({ queryKey: CMDB_KEYS.stats() }),
      ]);
    } catch (error) {
      message.error(serverErrorMessage(error, '完成认证失败'));
    } finally {
      writing.current = false;
      setConfirming(false);
    }
  }, [canWrite, confirmEvidence, confirmTarget, refresh, message, client]);

  const columns: ColumnsType<CICertificationTask> = [
    {
      title: '配置项',
      dataIndex: 'ciName',
      render: (_: unknown, record) =>
        record.ciName ? (
          <a href={`/cmdb/cis/${record.ciId}`}>{record.ciName}</a>
        ) : (
          <span className='text-slate-500'>CI #{record.ciId}</span>
        ),
    },
    {
      title: '状态',
      dataIndex: 'status',
      width: 120,
      render: (_: unknown, record) => {
        if (record.status === 'confirmed') return <Tag color='green'>已确认</Tag>;
        if (record.isOverdue) return <Tag color='red'>已逾期</Tag>;
        return <Tag color='blue'>待确认</Tag>;
      },
    },
    {
      title: '截止时间',
      dataIndex: 'dueAt',
      width: 180,
      render: (value: string | undefined, record) => {
        if (!value) return <span className='text-slate-400'>—</span>;
        return (
          <span className={record.isOverdue ? 'font-medium text-red-600' : undefined}>
            {dayjs(value).format('YYYY-MM-DD HH:mm')}
          </span>
        );
      },
    },
    {
      title: '来源',
      dataIndex: 'source',
      width: 100,
      render: (source?: string) =>
        source === 'schedule'
          ? '周期排期'
          : source === 'manual'
            ? '人工发起'
            : source === 'discovery'
              ? '自动发现'
              : '—',
    },
    {
      title: '责任人',
      dataIndex: 'assigneeId',
      width: 120,
      render: (id?: number) => (id ? `用户 #${id}` : '未指派'),
    },
    {
      title: '确认人',
      dataIndex: 'confirmedBy',
      width: 120,
      render: (value: number | undefined) =>
        value ? `用户 #${value}` : <span className='text-slate-400'>—</span>,
    },
    {
      title: '确认时间',
      dataIndex: 'confirmedAt',
      width: 180,
      render: (value: string | undefined) =>
        value ? dayjs(value).format('YYYY-MM-DD HH:mm') : <span className='text-slate-400'>—</span>,
    },
    {
      title: '依据',
      dataIndex: 'evidence',
      ellipsis: { showTitle: false },
      render: (value: string | undefined) =>
        value ? (
          <Tooltip title={value}>
            <span>{value}</span>
          </Tooltip>
        ) : (
          <span className='text-slate-400'>—</span>
        ),
    },
    {
      title: '操作',
      hidden: !canWrite,
      width: 120,
      render: (_: unknown, record) =>
        record.status === 'pending' ? (
          <Button
            type='link'
            onClick={() => {
              setConfirmEvidence('');
              setConfirmTarget(record);
            }}
          >
            完成认证
          </Button>
        ) : (
          <span className='text-slate-400'>—</span>
        ),
    },
  ];

  return (
    <div className='space-y-6 p-6'>
      <ManagementPageHeader
        title='数据认证'
        description='按任务清单核对配置项是否仍然准确：谁确认、什么时候确认、依据是什么。逾期的待办在列表中单独标出。'
        actions={
          <Space wrap>
            <Button onClick={() => void refetch()} loading={loading}>
              刷新
            </Button>
            {canWrite && (
              <Button type='primary' onClick={() => setCreateOpen(true)}>
                发起认证
              </Button>
            )}
          </Space>
        }
      />

      {errorText ? (
        <Alert
          type='error'
          showIcon
          title='认证任务加载失败'
          description={errorText}
          action={
            <Button size='small' onClick={() => void refetch()}>
              重试
            </Button>
          }
        />
      ) : null}

      <Row gutter={[16, 16]}>
        <Col xs={12} md={6}>
          <Card size='small'>
            <Statistic title='待确认' value={kpi(data?.pending)} loading={loading} />
          </Card>
        </Col>
        <Col xs={12} md={6}>
          <Card size='small'>
            <Statistic
              title='已逾期'
              value={kpi(data?.overdue)}
              loading={loading}
              styles={data && data.overdue > 0 ? { content: { color: '#cf1322' } } : undefined}
            />
          </Card>
        </Col>
        <Col xs={12} md={6}>
          <Card size='small'>
            <Statistic title='已确认' value={kpi(data?.confirmed)} loading={loading} />
          </Card>
        </Col>
        <Col xs={12} md={6}>
          <Card size='small'>
            <Statistic title='任务总数' value={kpi(data?.allTotal)} loading={loading} />
          </Card>
        </Col>
      </Row>

      <Card className='shadow-sm'>
        <Space className='mb-4' wrap>
          <Button
            type={statusFilter === 'all' ? 'primary' : 'default'}
            onClick={() => navigate('all', 1)}
          >
            全部
          </Button>
          <Button
            type={statusFilter === 'pending' ? 'primary' : 'default'}
            onClick={() => navigate('pending', 1)}
          >
            待确认
          </Button>
          <Button
            type={statusFilter === 'overdue' ? 'primary' : 'default'}
            onClick={() => navigate('overdue', 1)}
          >
            已逾期
          </Button>
          <Button
            type={statusFilter === 'confirmed' ? 'primary' : 'default'}
            onClick={() => navigate('confirmed', 1)}
          >
            已确认
          </Button>
        </Space>

        <Table<CICertificationTask>
          rowKey='id'
          columns={columns}
          dataSource={error ? [] : (data?.items ?? [])}
          scroll={{ x: 1150 }}
          loading={loading}
          locale={{
            emptyText: errorText ? (
              <Empty description='数据加载失败，请重试' />
            ) : (
              <Empty description='暂无认证任务。发起一条认证，让资产有人负责。' />
            ),
          }}
          pagination={{
            current: page,
            pageSize: PAGE_SIZE,
            total: data?.total ?? 0,
            showSizeChanger: false,
            onChange: next => navigate(statusFilter, next),
          }}
        />
      </Card>

      <Modal
        open={canWrite && createOpen}
        title='发起数据认证'
        onCancel={() => setCreateOpen(false)}
        onOk={() => void handleCreate()}
        confirmLoading={creating}
        destroyOnHidden
      >
        <Alert
          type='info'
          showIcon
          className='mb-4'
          title='同一配置项同时只能有一条待办任务'
          description='未指定截止时间时，系统默认给 30 天。逾期后会在上方「已逾期」计数里持续暴露。'
        />
        <Form form={createForm} layout='vertical'>
          <Form.Item
            label='配置项'
            name='ciId'
            rules={[{ required: true, message: '请选择要认证的配置项' }]}
          >
            <CISearchSelect placeholder='搜索配置项名称或编号' />
          </Form.Item>
          <Form.Item label='截止时间' name='dueAt'>
            <Input type='datetime-local' />
          </Form.Item>
          <Form.Item label='认证要求/说明' name='evidence'>
            <Input.TextArea rows={3} placeholder='例如：请核对机房位置与资产编号' />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        open={canWrite && Boolean(confirmTarget)}
        title={`完成数据认证 · ${confirmTarget?.ciName ?? '配置项'} #${confirmTarget?.ciId ?? ''}`}
        onCancel={() => setConfirmTarget(null)}
        onOk={() => void handleConfirm()}
        confirmLoading={confirming}
        destroyOnHidden
      >
        <Alert
          type='warning'
          showIcon
          className='mb-4'
          title='确认即声明「这条数据现在仍然准确」'
          description='确认会记入认证历史并更新该配置项的最近确认时间；治理看板的确认新鲜度读的就是它。'
        />
        <Input.TextArea
          rows={3}
          value={confirmEvidence}
          onChange={event => setConfirmEvidence(event.target.value)}
          placeholder='核对依据（可选）：例如已比对 CMDB 与云上实际配置一致'
        />
      </Modal>
    </div>
  );
}
