'use client';

import React, { Suspense, useRef, useState } from 'react';
import { Alert, Table, Tag, Button, Card, App, Space, Modal, Input, Spin } from 'antd';
import { ServiceCatalogApi, type ServiceRequestDetail } from '@/lib/api/service-catalog-api';
import { useI18n } from '@/lib/i18n';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { useQueryClient } from '@tanstack/react-query';
import { ApiRequestError } from '@/lib/api/http-client';
import {
  useApprovalScope,
  useServiceQueue,
  useClampQueuePage,
  useQueuePagination,
} from '@/lib/hooks/use-approval-queues';

type ServiceRequestRecord = ServiceRequestDetail;

export default function ServiceApprovalsPage() {
  const scope = useApprovalScope();
  if (!scope[0] || !scope[1])
    return <Alert type='warning' title='请登录并选择租户后查看审批队列' />;
  return (
    <Suspense fallback={<Spin />}>
      <ServiceQueue key={scope.join('/')} />
    </Suspense>
  );
}

function ServiceQueue() {
  const { message } = App.useApp();
  const { t } = useI18n();
  // 审批动作由后端 POST /service-requests/:id/approval 上的 service_request:approve
  // 把关，菜单准入用的却是 service_request:read。只按 read 放人进来，会出现
  // 「能看到待审列表、点审批必 403」——service_catalog_admin / technician /
  // end_user / audit_admin 都只持 read。这里按真实动作码收敛按钮。
  const { hasPermission } = usePermissions();
  const canApprove = hasPermission(PERM.service_request.approve);
  const scope = useApprovalScope();
  const client = useQueryClient();
  const { page, pageSize, changePage } = useQueuePagination();
  const queue = useServiceQueue(page, pageSize);
  const listLoading = queue.isPending || queue.isFetching;
  useClampQueuePage(
    page,
    pageSize,
    listLoading || queue.isError ? undefined : queue.data?.total,
    changePage
  );

  const [action, setAction] = useState<'view' | 'approve' | 'reject'>('view');
  const [selectedRequest, setSelectedRequest] = useState<ServiceRequestRecord | null>(null);
  const [rejectReason, setRejectReason] = useState('');
  const inFlight = useRef(false);
  const [submitting, setSubmitting] = useState(false);

  const openRequest = (request: ServiceRequestRecord, next: typeof action) => {
    setAction(next);
    setRejectReason('');
    setSelectedRequest(request);
  };

  const submit = async () => {
    if (inFlight.current || !selectedRequest || !canApprove || action === 'view') return;
    if (action === 'reject' && !rejectReason.trim()) {
      message.error(t('service.rejectReasonRequired'));
      return;
    }
    inFlight.current = true;
    setSubmitting(true);
    try {
      if (action === 'approve') {
        await ServiceCatalogApi.approveServiceRequest(selectedRequest.id);
        message.success('已提交审批意见，最终结果以审批流程为准');
      } else {
        await ServiceCatalogApi.rejectServiceRequest(selectedRequest.id, rejectReason.trim());
        message.success(t('service.rejectSuccess'));
      }
      setSelectedRequest(null);
      await client.invalidateQueries({ queryKey: ['service-approvals', ...scope] });
    } catch (error) {
      if (error instanceof ApiRequestError && (error.status === 409 || error.status === 403)) {
        message.warning(
          error.status === 409 ? '请求状态已变化，请重新查看' : '当前账号无权处理此请求'
        );
        setSelectedRequest(null);
        await client.invalidateQueries({ queryKey: ['service-approvals', ...scope] });
      } else {
        message.error('审批提交失败，请核对处理结果后重试');
      }
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  const columns = [
    { title: t('service.requestId'), dataIndex: 'id' },
    { title: t('service.serviceName'), dataIndex: 'serviceName' },
    { title: t('service.requester'), dataIndex: 'requesterName' },
    { title: t('service.createdAt'), dataIndex: 'createdAt' },
    {
      title: t('ticketDetail.labelStatus'),
      render: (_: unknown, record: ServiceRequestRecord) => (
        <Tag color='orange'>{t('service.pending')}</Tag>
      ),
    },
    {
      title: t('common.actions'),
      render: (_: unknown, record: ServiceRequestRecord) => (
        <Space>
          {canApprove && (
            <Button size='small' type='primary' onClick={() => openRequest(record, 'approve')}>
              {t('service.approve')}
            </Button>
          )}
          <Button size='small' onClick={() => openRequest(record, 'view')}>
            {t('common.view')}
          </Button>
          {canApprove && (
            <Button size='small' danger onClick={() => openRequest(record, 'reject')}>
              {t('service.reject')}
            </Button>
          )}
        </Space>
      ),
    },
  ];

  return (
    <div className='p-6'>
      <Card title={t('service.pendingApprovals')}>
        {!canApprove && (
          <Alert
            type='info'
            showIcon
            title='当前账号可查看待审列表，但没有审批权限'
            description='审批与驳回需要 service_request:approve。这里只提供查看，需要处理时请联系审批人。'
            style={{ marginBottom: 16 }}
          />
        )}
        {queue.isError ? (
          <Alert
            type='error'
            showIcon
            title={
              queue.error instanceof ApiRequestError && queue.error.status === 403
                ? '无权查看服务请求审批队列'
                : '无法读取服务请求审批队列'
            }
            action={
              <Button loading={queue.isFetching} onClick={() => void queue.refetch()}>
                重试
              </Button>
            }
          />
        ) : (
          <Table
            columns={columns}
            dataSource={queue.data?.items ?? []}
            loading={listLoading}
            rowKey='id'
            pagination={{
              current: page,
              pageSize,
              total: queue.data?.total,
              showSizeChanger: true,
              showTotal: total => `共 ${total} 条记录`,
              onChange: (next, size) => changePage(size === pageSize ? next : 1, size),
            }}
          />
        )}
      </Card>

      <Modal
        title={
          action === 'view'
            ? t('service.requestDetail')
            : action === 'approve'
              ? '确认批准服务请求'
              : t('service.rejectRequest')
        }
        open={!!selectedRequest}
        onCancel={() => {
          if (!inFlight.current) setSelectedRequest(null);
        }}
        footer={action === 'view' || !canApprove ? null : undefined}
        confirmLoading={submitting}
        okText={action === 'approve' ? t('service.approve') : t('service.reject')}
        okButtonProps={{ danger: action === 'reject' }}
        cancelButtonProps={{ disabled: submitting }}
        onOk={submit}
      >
        {selectedRequest && (
          <div className='space-y-2'>
            <p>
              <strong>
                #{selectedRequest.id} {selectedRequest.serviceName}
              </strong>
            </p>
            <p>
              {t('service.requester')} · {selectedRequest.requesterName}
            </p>
            <p>
              {t('service.reason')} · {selectedRequest.reason || '—'}
            </p>
            {action === 'reject' && (
              <Input.TextArea
                aria-label={t('service.rejectReason')}
                placeholder={t('service.rejectReason')}
                value={rejectReason}
                disabled={submitting}
                onChange={e => setRejectReason(e.target.value)}
                rows={4}
              />
            )}
          </div>
        )}
      </Modal>
    </div>
  );
}
