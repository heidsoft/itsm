'use client';

/**
 * 服务请求列表组件
 *
 * 视图分两类：
 * - 个人收件箱：「我的请求」（GET /service-requests/me）与「待办审批」
 *   （GET /service-requests/approvals/pending）；
 * - 服务台履约工作队列：「待受理队列」「履约队列」「已交付」
 *   （均走 GET /service-requests，由后端按认证身份的 DataScope 决定可见范围）。
 *
 * 为什么必须有履约队列：#474 之后写路径已允许服务台受理未分配请求，但受理动作
 * 会写入 processor_id；若页面只提供「我的请求」，服务台既不是申请人也不是经办人，
 * 在真实页面上永远看不到可受理的单据，只能凭已知 ID 操作。待受理队列用
 * scope=queue 取后端可见范围内的未受理子集，不放宽数据权限；队列上的「受理」
 * 按钮调用既有 PUT /:id/status(provisioning)，并发领取由后端版本 CAS 保证唯一责任人。
 */

import React, { useState, useEffect } from 'react';
import { App, Table, Tag, Button, Tabs, Card, Space, Tooltip, Popconfirm, Modal, Select, Input } from 'antd';
import { Eye, RefreshCw, CheckCircle, UserCheck, ClipboardCheck, UserPlus } from 'lucide-react';
import { useRouter } from 'next/navigation';
import dayjs from 'dayjs';
import LoadingEmptyError from '@/components/ui/LoadingEmptyError';

import { ServiceRequestApi } from '@/lib/api/';
import { UserApi } from '@/lib/api/user-api';
import type { User } from '@/lib/api/user-api';
import { ServiceRequestStatus, serviceRequestStatusLabel } from '@/constants/service-request';
import type { ServiceRequest } from '@/lib/api/service-request-api';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { useAuthStore } from '@/lib/store/auth-store';
import { PERM } from '@/lib/permissions';

type ListView = 'my-requests' | 'approvals' | 'queue' | 'fulfillment' | 'delivered';

interface ListQuery {
  page: number;
  pageSize: number;
}

// 状态标签颜色映射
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

const ServiceRequestList: React.FC = () => {
  const router = useRouter();
  const { message } = App.useApp();
  // 空态入口独立于页面 primaryAction，需自带门控（同 AssetList 的修法）。
  const { hasPermission } = usePermissions();
  const currentUser = useAuthStore(state => state.user);
  const canCreateServiceRequest = hasPermission(PERM.service_request.write);
  // 受理资格以权限码判定，与后端 canProvisionServiceRequest 同口径：
  // 角色可被租户增删权限，按角色名反推会静默漏掉 m2m 附加角色。
  const canProvision = hasPermission(PERM.service_request.provision);
  const [activeTab, setActiveTab] = useState<ListView>('my-requests');
  const [loading, setLoading] = useState(false);
  const [submittingId, setSubmittingId] = useState<number | null>(null);
  const [data, setData] = useState<ServiceRequest[]>([]);
  const [total, setTotal] = useState(0);
  // 分派/转派弹窗：候选名单只从后端用户列表读取，并按后端同一角色词表过滤。
  const [assignTarget, setAssignTarget] = useState<ServiceRequest | null>(null);
  const [assignCandidates, setAssignCandidates] = useState<User[]>([]);
  const [assigneeId, setAssigneeId] = useState<number | undefined>(undefined);
  const [assignReason, setAssignReason] = useState('');
  const [loadingCandidates, setLoadingCandidates] = useState(false);
  const [assigning, setAssigning] = useState(false);

  const [query, setQuery] = useState<ListQuery>({
    page: 1,
    pageSize: 10,
  });

  const loadData = async () => {
    setLoading(true);
    try {
      let resp;
      switch (activeTab) {
        case 'approvals':
          resp = await ServiceRequestApi.getPendingApprovals({
            page: query.page,
            pageSize: query.pageSize,
          });
          break;
        case 'queue':
          resp = await ServiceRequestApi.getServiceRequests({
            page: query.page,
            pageSize: query.pageSize,
            scope: 'queue',
          });
          break;
        case 'fulfillment':
          resp = await ServiceRequestApi.getServiceRequests({
            page: query.page,
            pageSize: query.pageSize,
            status: ServiceRequestStatus.PROVISIONING,
          });
          break;
        case 'delivered':
          resp = await ServiceRequestApi.getServiceRequests({
            page: query.page,
            pageSize: query.pageSize,
            status: ServiceRequestStatus.DELIVERED,
          });
          break;
        default:
          resp = await ServiceRequestApi.getUserServiceRequests({
            page: query.page,
            pageSize: query.pageSize,
          });
      }
      setData(resp.items);
      setTotal(resp.total);
    } catch {
      message.error('加载服务请求失败');
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    loadData();
  }, [query, activeTab]);

  const handleTabChange = (key: string) => {
    setActiveTab(key as ListView);
    setQuery(prev => ({ ...prev, page: 1 }));
  };

  /** 受理：写入 processor_id = 当前认证用户；并发冲突由后端 409 拒绝，不静默覆盖。 */
  const handleClaim = async (record: ServiceRequest) => {
    setSubmittingId(record.id);
    try {
      await ServiceRequestApi.updateServiceRequestStatus(
        record.id,
        ServiceRequestStatus.PROVISIONING,
        '服务台已受理'
      );
      message.success('已受理，可在「履约队列」跟进交付');
      await loadData();
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : '受理失败，请刷新后重试');
    } finally {
      setSubmittingId(null);
    }
  };

  // 运营状态机仅允许 security_approved -> provisioning（失败单重试另由详情页处理）。
  // 并发抢单下后端版本 CAS 只允许一人写入 processor_id，另一人得到 409。
  const canClaim = (record: ServiceRequest) =>
    canProvision &&
    record.status === ServiceRequestStatus.SECURITY_APPROVED &&
    record.processorId == null;

  // 与后端 handlers/service_request/service.go::canOperateServiceRequest 同口径：
  // admin/super_admin 可管理全租户已分派请求，其余人仅能分派自己受理的单据。
  // 数据可见性由后端 DataScope 决定，这里只判定操作资格，不放宽列表读面。
  const isServiceRequestAdmin =
    currentUser?.role === 'admin' || currentUser?.role === 'super_admin';
  const canAssign = (record: ServiceRequest) =>
    canProvision &&
    record.status === ServiceRequestStatus.PROVISIONING &&
    (isServiceRequestAdmin || record.processorId === currentUser?.id);

  // 与后端 Assign 的履约角色词表保持一致（主角色或 m2m 附加角色均可）。
  const ASSIGNABLE_ROLES = new Set(['agent', 'technician', 'admin', 'super_admin']);
  const isAssignableUser = (user: User, currentProcessorId?: number | null) =>
    user.active &&
    user.id !== currentProcessorId &&
    (ASSIGNABLE_ROLES.has(user.role) ||
      (user.roleNames ?? []).some(name => ASSIGNABLE_ROLES.has(name)));

  const openAssign = async (record: ServiceRequest) => {
    setAssignTarget(record);
    setAssigneeId(undefined);
    setAssignReason('');
    setLoadingCandidates(true);
    try {
      const resp = await UserApi.getUsers({ page: 1, pageSize: 100 });
      setAssignCandidates((resp.items ?? []).filter(u => isAssignableUser(u, record.processorId)));
    } catch {
      setAssignCandidates([]);
      message.error('加载可分派人员失败');
    } finally {
      setLoadingCandidates(false);
    }
  };

  const handleAssign = async () => {
    if (!assignTarget || !assigneeId) return;
    setAssigning(true);
    try {
      await ServiceRequestApi.assignServiceRequest(assignTarget.id, {
        assigneeId,
        reason: assignReason,
      });
      message.success('已分派履约责任人');
      setAssignTarget(null);
      await loadData();
    } catch (e: unknown) {
      message.error(e instanceof Error ? e.message : '分派失败，请刷新后重试');
    } finally {
      setAssigning(false);
    }
  };

  const columns = [
    {
      title: 'ID',
      dataIndex: 'id',
      width: 80,
    },
    {
      title: '标题',
      dataIndex: 'title',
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
      width: 150,
      render: (status: string) => (
        <Tag color={statusColors[status] || 'default'}>{serviceRequestStatusLabel(status)}</Tag>
      ),
    },
    {
      title: '申请人',
      dataIndex: 'requester',
      width: 120,
      responsive: ['md'],
      render: (_: unknown, record: ServiceRequest) =>
        record.requester?.name || (record.requesterId ? `用户 #${record.requesterId}` : '-'),
    },
    {
      title: '受理人',
      dataIndex: 'processorId',
      width: 120,
      render: (processorId?: number | null) => {
        if (processorId == null) return <Tag color="orange">待受理</Tag>;
        if (currentUser?.id === processorId) return <Tag color="blue">我</Tag>;
        return `用户 #${processorId}`;
      },
    },
    {
      title: '当前步骤',
      dataIndex: 'currentLevel',
      width: 120,
      render: (level: number, record: ServiceRequest) => (
        <span>
          Level {level} / {record.totalLevels}
        </span>
      ),
      responsive: ['md'],
    },
    {
      title: '提交时间',
      dataIndex: 'createdAt',
      width: 180,
      render: (date: string) => dayjs(date).format('YYYY-MM-DD HH:mm'),
      responsive: ['sm'],
    },
    {
      title: '操作',
      key: 'action',
      width: 200,
      render: (_: unknown, record: ServiceRequest) => (
        <Space size="small">
          {canClaim(record) && (
            <Popconfirm
              title="确认受理该服务请求？"
              description="受理后您将登记为该请求的唯一责任人。"
              okText="确认受理"
              cancelText="取消"
              onConfirm={() => handleClaim(record)}
            >
              <Button
                type="link"
                size="small"
                aria-label={`受理服务请求 ${record.id}`}
                icon={<UserCheck />}
                loading={submittingId === record.id}
                disabled={submittingId !== null}
              >
                受理
              </Button>
            </Popconfirm>
          )}
          {canAssign(record) && (
            <Tooltip title="分派或转派履约责任人给同租户具备履约资格的执行人">
              <Button
                type="link"
                size="small"
                aria-label={`分派服务请求 ${record.id}`}
                icon={<UserPlus />}
                onClick={() => openAssign(record)}
              >
                分派
              </Button>
            </Tooltip>
          )}
          {canProvision && record.status === ServiceRequestStatus.PROVISIONING && (
            <Tooltip title="前往详情页提交交付证据并确认交付">
              <Button
                type="link"
                size="small"
                aria-label={`交付服务请求 ${record.id}`}
                icon={<ClipboardCheck />}
                onClick={() => router.push(`/service-requests/${record.id}`)}
              >
                交付
              </Button>
            </Tooltip>
          )}
          <Tooltip title="查看详情">
            <Button
              type="text"
              aria-label={`查看服务请求 ${record.id} 详情`}
              icon={<Eye />}
              className="text-blue-600 hover:text-blue-800 hover:bg-blue-50"
              onClick={() => router.push(`/service-requests/${record.id}`)}
            />
          </Tooltip>
          {activeTab === 'approvals' && (
            <Tooltip title="审批">
              <Button
                type="text"
                aria-label={`审批服务请求 ${record.id}`}
                icon={<CheckCircle />}
                className="text-green-600 hover:text-green-800 hover:bg-green-50"
                onClick={() => router.push(`/service-requests/${record.id}`)}
              />
            </Tooltip>
          )}
        </Space>
      ),
    },
  ];

  const tabs = [
    { label: '我的请求', key: 'my-requests' },
    { label: '待办审批', key: 'approvals' },
    ...(canProvision
      ? [
          { label: '待受理队列', key: 'queue' },
          { label: '履约队列', key: 'fulfillment' },
          { label: '已交付', key: 'delivered' },
        ]
      : []),
  ];

  return (
    <Card className="rounded-lg shadow-sm border border-gray-200">
      <div className="flex justify-between items-center mb-4">
        <Tabs
          activeKey={activeTab}
          onChange={handleTabChange}
          size="large"
          className="flex-1"
          items={tabs}
        />
        <Button icon={<RefreshCw />} onClick={loadData}>
          刷新
        </Button>
      </div>

      <Table
        rowKey="id"
        columns={columns as any}
        dataSource={data}
        loading={loading}
        scroll={{ x: 'max-content' }}
        locale={{
          emptyText: (
            <LoadingEmptyError
              state="empty"
              empty={{
                title: '暂无服务请求数据',
                actionText: '新建服务请求',
                onAction: () => router.push('/service-requests/new'),
                showAction: canCreateServiceRequest,
                icon: <CheckCircle size={48} />,
              }}
            />
          ),
        }}
        pagination={{
          current: query.page,
          pageSize: query.pageSize,
          total: total,
          onChange: (page, pageSize) => setQuery(prev => ({ ...prev, page, pageSize })),
          showSizeChanger: true,
          showQuickJumper: true,
          showTotal: total => `共 ${total} 条记录`,
          pageSizeOptions: ['10', '20', '50', '100'],
        }}
      />

      <Modal
        open={assignTarget !== null}
        title="分派履约责任人"
        okText="确认分派"
        cancelText="取消"
        confirmLoading={assigning}
        onOk={handleAssign}
        onCancel={() => setAssignTarget(null)}
        destroyOnHidden
      >
        <div className="space-y-3 py-2">
          <div>
            <div className="mb-1 text-sm text-gray-600">
              服务请求 #{assignTarget?.id} · {assignTarget?.title}
            </div>
            <div className="text-xs text-gray-500">
              当前受理人：{assignTarget?.processorId ? `用户 #${assignTarget.processorId}` : '待受理'}
            </div>
          </div>
          <div>
            <label className="block mb-1 text-sm font-medium">执行人</label>
            <Select
              aria-label="执行人"
              className="w-full"
              placeholder="选择同租户具备履约资格的执行人"
              loading={loadingCandidates}
              value={assigneeId}
              onChange={setAssigneeId}
              options={assignCandidates.map(u => ({
                value: u.id,
                label: `${u.name || u.username}（${u.username}）`,
              }))}
            />
          </div>
          <div>
            <label className="block mb-1 text-sm font-medium">分派说明（可选）</label>
            <Input.TextArea
              rows={2}
              maxLength={500}
              value={assignReason}
              onChange={e => setAssignReason(e.target.value)}
              placeholder="例如：转交技术员完成 VPN 权限开通"
            />
          </div>
        </div>
      </Modal>
    </Card>
  );
};

export default ServiceRequestList;
