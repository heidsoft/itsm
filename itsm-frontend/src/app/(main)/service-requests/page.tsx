'use client';

import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useAuthStore } from '@/lib/store/auth-store';
import { Alert, Card, Row, Col, Statistic, Typography, Tabs, Table, Button } from 'antd';
import ServiceRequestList from '@/components/service-request/ServiceRequestList';
import ServiceDeskQueue from '@/components/service-request/ServiceDeskQueue';
import { FileText, Clock, CheckCircle, Inbox, Plus } from 'lucide-react';
import { useRouter } from 'next/navigation';
import { serviceRequestAPI } from '@/lib/api/service-request-api';
import { ServiceRequestStatus } from '@/constants/service-request';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { formatDateTime } from '@/lib/formatters';
import { PERM } from '@/lib/permissions';

const { Title, Text } = Typography;

// 审批待办收件箱行：只承载后端 ServiceRequestResponse 真实存在的字段。
// 原来的「优先级」列取自 r.priority，而服务请求 DTO 从未定义该字段，
// 每一行都只能渲染成占位符「-」，属于把未实现伪装成已有能力，故整列删除。
interface PendingApprovalRow {
  id: number;
  requestNumber: string;
  title: string;
  applicant: string;
  createdAt: string;
}

export default function ServiceRequestsPage() {
  const { currentTenant, user } = useAuthStore();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  if (!tenantId || !user?.id) return <Alert type="warning" title="请先登录并选择租户" />;
  return <RequestInbox key={`${tenantId}:${user.id}`} tenantId={tenantId} actorId={user.id} />;
}

function RequestInbox({ tenantId, actorId }: { tenantId: number; actorId: number }) {
  const router = useRouter();
  const scope = ['service-requests', tenantId, actorId] as const;
  const { hasPermission } = usePermissions();
  const canCreateServiceRequest =
    hasPermission(PERM.service_request.write);
  // 服务台队列仅对持有「执行服务交付」权限的坐席开放（与后端队列可见性同口径）。
  const canProvisionServiceRequest =
    hasPermission(PERM.service_request.provision);
  const [activeTab, setActiveTab] = useState('requests');
  const [page, setPage] = useState(1);
  const pageSize = 20;
  const inbox = useQuery({
    queryKey: [...scope, 'pending', page, pageSize],
    queryFn: () => serviceRequestAPI.getPendingApprovals({ page, pageSize }),
    retry: false,
  });
  const mine = useQuery({
    queryKey: [...scope, 'my-totals'],
    queryFn: async () => {
      const count = async (status?: ServiceRequestStatus) =>
        (await serviceRequestAPI.getUserServiceRequests({ page: 1, pageSize: 1, status })).total;
      const [totalRequests, processing, completed] = await Promise.all([
        count(), count(ServiceRequestStatus.PROVISIONING), count(ServiceRequestStatus.DELIVERED),
      ]);
      return { totalRequests, processing, completed };
    },
    retry: false,
  });
  const pendingApprovals: PendingApprovalRow[] = (inbox.data?.items ?? []).map(r => ({
    id: r.id,
    requestNumber: r.requestNumber,
    title: r.title || r.catalog?.name || '服务请求',
    applicant: r.requester?.name || r.requester?.username || '-',
    createdAt: r.createdAt,
  }));

  const approvalColumns = [
    {
      title: '请求号',
      dataIndex: 'requestNumber',
      key: 'requestNumber',
    },
    {
      title: '标题',
      dataIndex: 'title',
      key: 'title',
    },
    {
      title: '申请人',
      dataIndex: 'applicant',
      key: 'applicant',
    },
    {
      title: '申请时间',
      dataIndex: 'createdAt',
      key: 'createdAt',
      render: (value: string) => formatDateTime(value),
    },
    {
      title: '操作',
      key: 'action',
      render: (_: unknown, record: PendingApprovalRow) => (
        <Button
          size="small"
          type="link"
          onClick={() => router.push(`/service-requests/${record.id}`)}
        >
          审批
        </Button>
      ),
    },
  ];

  return (
    <div className="p-6 min-h-screen bg-gray-50">
      {/* 页面头部 */}
      <div className="mb-6 flex justify-between items-center">
        <div>
          <Title level={2} style={{ marginBottom: 4 }}>
            服务请求
          </Title>
          <Text type="secondary">
            查看和管理服务请求及审批流程
          </Text>
        </div>
        {canCreateServiceRequest && (
          <Button
            type="primary"
            icon={<Plus size={16} />}
            onClick={() => router.push('/service-requests/new')}
          >
            新建服务请求
          </Button>
        )}
      </div>

      {/* 统计卡片 */}
      {mine.isError && <Alert type="warning" title="我的请求统计加载失败"
        action={<Button onClick={() => void mine.refetch()}>重试统计</Button>} />}
      {inbox.isError && <Alert type="error" title="审批收件箱加载失败"
        action={<Button onClick={() => void inbox.refetch()}>重试审批</Button>} />}
      <Row gutter={[16, 16]} className="mb-6">
        <Col xs={24} sm={12} lg={6}>
          <Card className="rounded-lg shadow-sm">
            <Statistic
              title="我的请求"
              value={mine.data?.totalRequests ?? '—'}
              prefix={<FileText className="text-blue-500 mr-2" />}
              styles={{ content: { color: '#1890ff' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={12} lg={6}>
          <Card className="rounded-lg shadow-sm">
            <Statistic
              title="待我审批"
              value={inbox.data?.total ?? '—'}
              prefix={<Clock className="text-orange-500 mr-2" />}
              styles={{ content: { color: '#fa8c16' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={12} lg={6}>
          <Card className="rounded-lg shadow-sm">
            <Statistic
              title="处理中"
              value={mine.data?.processing ?? '—'}
              prefix={<Inbox className="text-blue-500 mr-2" />}
              styles={{ content: { color: '#1890ff' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={12} lg={6}>
          <Card className="rounded-lg shadow-sm">
            <Statistic
              title="已完成"
              value={mine.data?.completed ?? '—'}
              prefix={<CheckCircle className="text-green-500 mr-2" />}
              styles={{ content: { color: '#52c41a' } }}
            />
          </Card>
        </Col>
      </Row>

      {/* 主要内容 */}
      <Card>
        <Tabs
          activeKey={activeTab}
          onChange={setActiveTab}
          items={[
            {
              key: 'requests',
              label: (
                <span className="flex items-center gap-2">
                  <FileText />
                  我的请求
                </span>
              ),
              children: <ServiceRequestList />,
            },
            {
              key: 'service-desk',
              label: (
                <span className="flex items-center gap-2">
                  <Inbox />
                  服务台队列
                </span>
              ),
              // 仅坐席可见：队列里的单据必须能受理，否则就是「看得见点不动」。
              children: canProvisionServiceRequest ? (
                <ServiceDeskQueue />
              ) : (
                <Alert
                  type="info"
                  title="服务台队列仅对持有「执行服务交付」权限的服务台人员开放"
                />
              ),
            },
            {
              key: 'approvals',
              label: (
                <span className="flex items-center gap-2">
                  <Clock />
                  待我审批 ({inbox.data?.total ?? '—'})
                </span>
              ),
              children: (
                <Table
                  columns={approvalColumns}
                  dataSource={pendingApprovals}
                  rowKey="id"
                  loading={inbox.isFetching}
                  locale={{ emptyText: inbox.isError ? '审批数据不可用' : '当前没有待审批请求' }}
                  pagination={{ current: page, pageSize, total: inbox.data?.total ?? 0,
                    showSizeChanger: false, onChange: setPage }}
                />
              ),
            },
          ]}
        />
      </Card>
    </div>
  );
}
