'use client';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

import {
  Building2,
  AlertCircle,
  CheckCircle,
  Clock,
  Plus,
  Search,
  Edit,
  Trash2,
  Eye,
  Users,
  Calendar,
  PauseCircle,
  PlayCircle,
} from 'lucide-react';

import React, { useState, useEffect, useRef } from 'react';
import dayjs from 'dayjs';
import { useDebounce } from '@/lib/component-utils';
import type { Dayjs } from 'dayjs';
import { formatDateTime } from '@/lib/formatters';
import {
  Card,
  Table,
  Button,
  Input,
  Select,
  Space,
  Typography,
  Modal,
  Form,
  Row,
  Col,
  Statistic,
  Tooltip,
  Popconfirm,
  App,
  Tag,
  DatePicker,
  Drawer,
  Descriptions,
  Alert,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { TenantAPI } from '@/lib/api/tenant-api';
import type { Tenant as TenantRecord, TenantInitializationStatus } from '@/lib/api/api-config';
import { useI18n } from '@/lib/i18n';
import {
  getTenantTypeConfig,
  resolveTenantType,
  type TranslatorFn,
  type TenantTypeConfigMap,
} from '@/lib/tenant/tenant-display';

const { Title, Text } = Typography;

const getTenantStatusConfig = (t: TranslatorFn) => ({
  active: {
    label: t('tenants.statusLabels.active'),
    color: 'success',
    icon: CheckCircle,
  },
  suspended: {
    label: t('tenants.statusLabels.suspended'),
    color: 'warning',
    icon: AlertCircle,
  },
  expired: { label: t('tenants.statusLabels.expired'), color: 'error', icon: AlertCircle },
  deleted: { label: t('tenants.statusLabels.deleted'), color: 'default', icon: AlertCircle },
});

type TenantStatusKey = 'active' | 'suspended' | 'expired' | 'deleted';

// 单一定义：租户实体用 lib/api/api-config 的 Tenant（含后端真实字段
// userCount / ticketCount、snake_case type 值域）。此前本页另立一份本地
// Tenant 类型并靠 `as Tenant[]` 强转，掩盖了「type 值域写成 camelCase」
// 与「userCount 后端不存在」两处真实不一致（缺陷 O8）。
type Tenant = TenantRecord;

type InitStatusEntry = TenantInitializationStatus | 'loading' | 'error';

type TenantFormValues = {
  name: string;
  code: string;
  domain?: string;
  type: string;
  status: string;
  expiresAt?: Dayjs;
};

export default function TenantManagement() {
  const { message, modal } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.tenant.write);
  const canReplay = hasPermission(PERM.system.write);
  const [listFailed, setListFailed] = useState(false);
  const [pageSize, setPageSize] = useState(10);
  const [pageNumber, setPageNumber] = useState(1);
  const { t } = useI18n();
  const TENANT_STATUS = getTenantStatusConfig(t);
  // 显式标注类型：getTenantTypeConfig 返回 Record<string, ...>，标注成
  // TenantTypeConfigMap 让 resolveTenantType 的入参契约在调用点即可见。
  const TENANT_TYPES: TenantTypeConfigMap = getTenantTypeConfig(t);
  const [tenants, setTenants] = useState<Tenant[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 「租户总数 0」的假统计卡与空表格，再被真实数据覆盖。保存动作另用 actionLoading。
  const [listLoading, setListLoading] = useState(true);
  const [actionLoading, setActionLoading] = useState(false);
  const [showModal, setShowModal] = useState(false);
  const [selectedTenant, setSelectedTenant] = useState<Tenant | null>(null);
  const [viewOnly, setViewOnly] = useState(false);
  const [form] = Form.useForm();
  const [searchTerm, setSearchTerm] = useState('');
  const debouncedSearchTerm = useDebounce(searchTerm, 300);
  const loadSeqRef = useRef(0);
  const [statusFilter, setStatusFilter] = useState('all');
  const [typeFilter, setTypeFilter] = useState('all');
  // 初始化状态按需加载并缓存：状态接口逐组件验证较重，不在列表加载时强拉，
  // 而是后台限流补齐当前页，单行也可手动查询。
  const [initStatuses, setInitStatuses] = useState<Record<number, InitStatusEntry>>({});
  const [initDrawerTenant, setInitDrawerTenant] = useState<Tenant | null>(null);
  const [replaying, setReplaying] = useState(false);
  const [stats, setStats] = useState({
    total: 0,
    active: 0,
    suspended: 0,
    expired: 0,
  });

  const filter = JSON.stringify([debouncedSearchTerm, statusFilter, typeFilter]);
  const previousFilter = useRef(filter);
  const page = previousFilter.current === filter ? pageNumber : 1;

  // 加载租户数据
  const loadTenants = async () => {
    const seq = ++loadSeqRef.current;
    setListLoading(true);
    setListFailed(false);
    try {
      const response = await TenantAPI.getTenants({
        page,
        pageSize,
        search: debouncedSearchTerm || undefined,
        status: statusFilter !== 'all' ? statusFilter : undefined,
        type: typeFilter !== 'all' ? typeFilter : undefined,
      });

      if (seq !== loadSeqRef.current) return;

      // 不再 `as Tenant[]` 强转：接口返回的就是 TenantListResponse.items，
      // 强转正是此前「类型与真实响应不一致却无人发现」的根源（缺陷 O8）。
      if (!response.items.length && page > 1) {
        setPageNumber(Math.max(1, Math.ceil(response.total / pageSize)));
        return;
      }
      setTenants(response.items);
      // 后台串行补齐当前页初始化状态：不阻塞表格渲染，单元格按需点亮
      void loadInitStatusesFor(response.items);

      // 计算统计数据
      const total = response.total;
      const active = response.items.filter(
        (item: { status: string }) => item.status === 'active'
      ).length;
      const suspended = response.items.filter(
        (item: { status: string }) => item.status === 'suspended'
      ).length;
      const expired = response.items.filter(
        (item: { status: string }) => item.status === 'expired'
      ).length;

      setStats({
        total,
        active,
        suspended,
        expired,
      });
    } catch (error) {
      if (seq !== loadSeqRef.current) return;
      setListFailed(true);
    } finally {
      if (seq === loadSeqRef.current) setListLoading(false);
    }
  };

  // 初始化加载数据
  useEffect(() => {
    previousFilter.current = filter;
    setPageNumber(page);
    void loadTenants();
    return () => {
      loadSeqRef.current += 1;
    };
  }, [filter, page, pageSize]);

  // 处理保存租户
  const handleSaveTenant = async () => {
    if (!canWrite || actionLoading) return;
    setActionLoading(true);
    try {
      const values = (await form.validateFields()) as TenantFormValues;
      const changedStatus = !!selectedTenant && values.status !== selectedTenant.status;
      if (
        changedStatus &&
        values.status !== 'active' &&
        !(await modal.confirm({
          title: `确认更改租户「${selectedTenant.name}」的状态？`,
          content: `更改后租户 ${selectedTenant.code} 下的用户可能无法使用服务。`,
          okText: '确认更改',
          cancelText: '取消',
          okButtonProps: { danger: true },
        }))
      )
        return;
      const payload = {
        name: values.name,
        domain: values.domain,
        type: values.type,
        status: selectedTenant && !changedStatus ? undefined : values.status,
        expiresAt: values.expiresAt ? values.expiresAt.toISOString() : undefined,
      };

      if (selectedTenant) {
        // 更新租户
        await TenantAPI.updateTenant(selectedTenant.id, payload);
        message.success(t('tenants.updateSuccess'));
      } else {
        // 创建租户
        await TenantAPI.createTenant({
          ...payload,
          code: values.code,
        });
        message.success(t('tenants.createSuccess'));
      }

      setShowModal(false);
      form.resetFields();
      setSelectedTenant(null);
      loadTenants(); // 重新加载数据
    } catch (error) {
      message.error(t('tenants.saveFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  const openTenantModal = (tenant: Tenant | null, readonly = false) => {
    setSelectedTenant(tenant);
    setViewOnly(readonly);
    if (tenant) {
      form.setFieldsValue({
        ...tenant,
        expiresAt: tenant.expiresAt ? dayjs(tenant.expiresAt) : undefined,
      });
    } else {
      form.resetFields();
    }
    setShowModal(true);
  };

  // 处理删除租户
  const handleDeleteTenant = async (id: number) => {
    try {
      await TenantAPI.deleteTenant(id);
      message.success(t('tenants.deleteSuccess'));
      loadTenants(); // 重新加载数据
    } catch (error) {
      message.error(t('tenants.deleteFailed'));
    }
  };

  const handleChangeTenantStatus = async (tenant: Tenant, status: TenantStatusKey) => {
    if (!canWrite || actionLoading) return;
    if (
      status === 'suspended' &&
      !(await modal.confirm({
        title: `暂停租户「${tenant.name}」？`,
        content: `租户 ${tenant.code} 下的用户将无法正常使用服务。`,
        okText: '确认暂停',
        cancelText: '取消',
        okButtonProps: { danger: true },
      }))
    )
      return;
    setActionLoading(true);
    try {
      await TenantAPI.updateTenant(tenant.id, { status });
      message.success(t('tenants.statusUpdateSuccess', { status: TENANT_STATUS[status].label }));
      loadTenants();
    } catch (error) {
      message.error(t('tenants.statusUpdateFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 查询并缓存单个租户的初始化状态（只读）
  const loadInitStatus = async (tenantId: number) => {
    setInitStatuses(prev => ({ ...prev, [tenantId]: 'loading' }));
    try {
      const status = await TenantAPI.getInitializationStatus(tenantId);
      setInitStatuses(prev => ({ ...prev, [tenantId]: status }));
    } catch {
      setInitStatuses(prev => ({ ...prev, [tenantId]: 'error' }));
    }
  };

  // 后台限流补齐当前页状态：状态接口逐组件验证较重，逐个串行拉取避免压垮后端
  const loadInitStatusesFor = async (list: Tenant[]) => {
    for (const tenant of list) {
      if (initStatuses[tenant.id] === undefined) {
        await loadInitStatus(tenant.id);
      }
    }
  };

  const openInitDrawer = async (record: Tenant) => {
    setInitDrawerTenant(record);
    await loadInitStatus(record.id);
  };

  const handleReplayInstallation = async () => {
    const entry = initDrawerTenant ? initStatuses[initDrawerTenant.id] : undefined;
    if (!canReplay || replaying || !entry || typeof entry === 'string' || !entry.commandId) {
      return;
    }
    if (
      !(await modal.confirm({
        title: `重试「${initDrawerTenant?.name}」的初始化？`,
        content: '系统将使用原命令重试安装租户基线配置。',
        okText: '重试安装',
        cancelText: '取消',
      }))
    )
      return;
    setReplaying(true);
    try {
      await TenantAPI.replayInitializationCommand(entry.commandId);
      message.success(t('tenants.replaySuccess'));
      await loadInitStatus(initDrawerTenant!.id);
    } catch (error) {
      message.error(t('tenants.replayFailed'));
    } finally {
      setReplaying(false);
    }
  };

  // 表格列定义
  const columns: ColumnsType<Tenant> = [
    {
      title: t('tenants.columns.info'),
      key: 'info',
      width: 200,
      render: (_: unknown, record: Tenant) => (
        <div className='flex items-center'>
          <div className='flex-shrink-0 h-10 w-10 rounded-full bg-blue-100 flex items-center justify-center'>
            <Building2 className='h-5 w-5 text-blue-600' />
          </div>
          <div className='ml-4'>
            <div className='text-sm font-medium text-gray-900'>{record.name}</div>
            <div className='text-sm text-gray-500'>
              {record.code} • {record.domain || ''}
            </div>
          </div>
        </div>
      ),
    },
    {
      title: t('tenants.columns.typeStatus'),
      key: 'type-status',
      width: 120,
      render: (_: unknown, record: Tenant) => (
        <div className='space-y-1'>
          <Tag color={resolveTenantType(TENANT_TYPES, record.type).color}>
            {resolveTenantType(TENANT_TYPES, record.type).label}
          </Tag>
          <div className='flex items-center'>
            <Tag color={TENANT_STATUS[record.status]?.color || 'default'}>
              {TENANT_STATUS[record.status]?.label || record.status}
            </Tag>
          </div>
        </div>
      ),
    },
    {
      title: t('tenants.columns.usage'),
      key: 'usage',
      width: 130,
      render: (_: unknown, record: Tenant) => (
        <div className='space-y-1'>
          <div className='flex items-center'>
            <Users className='w-4 h-4 mr-1 text-gray-400' />
            <span>
              {record.userCount ?? '—'} {t('tenants.usage.users')}
            </span>
          </div>
          <div className='text-xs text-gray-500'>
            {record.ticketCount ?? '—'} {t('tenants.usage.tickets')}
          </div>
        </div>
      ),
    },
    {
      title: t('tenants.columns.expires'),
      key: 'expires',
      dataIndex: 'expiresAt',
      width: 150,
      render: (expiresAt: string) => (
        <div className='flex items-center'>
          <Calendar className='w-4 h-4 mr-1 text-gray-400' />
          {formatDateTime(expiresAt) || t('tenants.usage.none')}
        </div>
      ),
    },
    {
      title: t('tenants.columns.initialization'),
      key: 'initialization',
      width: 150,
      render: (_: unknown, record: Tenant) => {
        const entry = initStatuses[record.id];
        if (entry === 'loading') {
          return <Text type='secondary'>{t('tenants.initialization.querying')}</Text>;
        }
        if (entry === 'error') {
          return (
            <Button type='link' size='small' onClick={() => void loadInitStatus(record.id)}>
              {t('tenants.initialization.retry')}
            </Button>
          );
        }
        if (!entry) {
          return (
            <Button type='link' size='small' onClick={() => void openInitDrawer(record)}>
              {t('tenants.initialization.query')}
            </Button>
          );
        }
        const failed = entry.components.filter(item => !item.verified);
        return (
          <div className='space-y-1'>
            <Tag color={entry.ready ? 'success' : 'error'}>
              {entry.ready
                ? t('tenants.initialization.baselineReady')
                : t('tenants.initialization.itemsNotReady', { count: failed.length })}
            </Tag>
            <Button type='link' size='small' onClick={() => void openInitDrawer(record)}>
              {t('tenants.initialization.details')}
            </Button>
          </div>
        );
      },
    },
    {
      title: t('tenants.columns.actions'),
      key: 'actions',
      width: 120,
      render: (_: unknown, record: Tenant) => (
        <Space size='small'>
          {canWrite && (
            <Tooltip title={t('tenants.actions.edit')}>
              <Button
                aria-label={t('tenants.actions.edit')}
                type='text'
                icon={<Edit className='w-4 h-4' />}
                onClick={() => openTenantModal(record)}
              />
            </Tooltip>
          )}
          <Tooltip title={t('tenants.actions.view')}>
            <Button
              aria-label={t('tenants.actions.view')}
              type='text'
              icon={<Eye className='w-4 h-4' />}
              onClick={() => openTenantModal(record, true)}
            />
          </Tooltip>
          {canWrite &&
            (record.status === 'active' ? (
              record.code === 'default' ? (
                <Tooltip title={t('tenants.actions.cannotPauseDefault')}>
                  <Button
                    aria-label={t('tenants.actions.cannotPauseDefault')}
                    type='text'
                    disabled
                    icon={<PauseCircle className='w-4 h-4' />}
                  />
                </Tooltip>
              ) : (
                <Tooltip title={t('tenants.actions.pause')}>
                  <Button
                    aria-label={t('tenants.actions.pause')}
                    type='text'
                    icon={<PauseCircle className='w-4 h-4' />}
                    onClick={() => handleChangeTenantStatus(record, 'suspended')}
                  />
                </Tooltip>
              )
            ) : (
              <Tooltip title={t('tenants.actions.resume')}>
                <Button
                  aria-label={t('tenants.actions.resume')}
                  type='text'
                  icon={<PlayCircle className='w-4 h-4' />}
                  onClick={() => handleChangeTenantStatus(record, 'active')}
                />
              </Tooltip>
            ))}
          {canWrite &&
            (record.code === 'default' ? (
              <Tooltip title={t('tenants.actions.cannotDeleteDefault')}>
                <Button
                  aria-label={t('tenants.actions.cannotDeleteDefault')}
                  type='text'
                  danger
                  disabled
                  icon={<Trash2 className='w-4 h-4' />}
                />
              </Tooltip>
            ) : (
              <Popconfirm
                title={t('tenants.confirmDelete')}
                description={`${record.name}（${record.code}） — ${t('tenants.deleteWarning')}`}
                onConfirm={() => handleDeleteTenant(record.id)}
                okText={t('common.confirm')}
                cancelText={t('common.cancel')}
              >
                <Tooltip title={t('tenants.actions.delete')}>
                  <Button
                    aria-label={t('tenants.actions.delete')}
                    type='text'
                    danger
                    icon={<Trash2 className='w-4 h-4' />}
                  />
                </Tooltip>
              </Popconfirm>
            ))}
        </Space>
      ),
    },
  ];

  return (
    <div className='space-y-6'>
      <div>
        <Title level={2} className='!mb-2'>
          <Building2 className='inline-block w-6 h-6 mr-2' />
          {t('tenants.title')}
        </Title>
        <Text type='secondary'>{t('tenants.description')}</Text>
      </div>

      {/* 统计卡片 */}
      {/* 统计卡片必须门控：还没拉到数据时渲染成「租户总数 0」会被误读成「没有租户」 */}
      {!listLoading && !listFailed && (
        <Row gutter={[16, 16]}>
          <Col xs={24} sm={12} lg={6}>
            <Card className='enterprise-card'>
              <Statistic
                title={t('tenants.totalTenants')}
                value={stats.total}
                prefix={<Building2 className='w-5 h-5' />}
              />
            </Card>
          </Col>
          <Col xs={24} sm={12} lg={6}>
            <Card className='enterprise-card'>
              <Statistic
                title={`${t('tenants.activeTenants')}（本页）`}
                value={stats.active}
                prefix={<CheckCircle className='w-5 h-5' />}
                styles={{ content: { color: '#52c41a' } }}
              />
            </Card>
          </Col>
          <Col xs={24} sm={12} lg={6}>
            <Card className='enterprise-card'>
              <Statistic
                title={`${t('tenants.suspendedTenants')}（本页）`}
                value={stats.suspended}
                prefix={<AlertCircle className='w-5 h-5' />}
                styles={{ content: { color: '#faad14' } }}
              />
            </Card>
          </Col>
          <Col xs={24} sm={12} lg={6}>
            <Card className='enterprise-card'>
              <Statistic
                title={`${t('tenants.expiredTenants')}（本页）`}
                value={stats.expired}
                prefix={<Clock className='w-5 h-5' />}
                styles={{ content: { color: '#1890ff' } }}
              />
            </Card>
          </Col>
        </Row>
      )}

      {/* 搜索和过滤 */}
      <Card>
        <Row gutter={[16, 16]} align='middle'>
          <Col xs={24} md={12} lg={8}>
            <Input
              placeholder={t('tenants.searchPlaceholder')}
              prefix={<Search className='w-4 h-4 text-gray-400' />}
              value={searchTerm}
              onChange={e => setSearchTerm(e.target.value)}
              allowClear
            />
          </Col>
          <Col xs={24} md={8} lg={4}>
            <Select
              placeholder={t('tenants.filterStatus')}
              value={statusFilter}
              onChange={setStatusFilter}
              style={{ width: '100%' }}
              options={[
                { value: 'all', label: t('tenants.allStatus') },
                { value: 'active', label: t('tenants.statusLabels.active') },
                { value: 'suspended', label: t('tenants.statusLabels.suspended') },
                { value: 'expired', label: t('tenants.statusLabels.expired') },
                { value: 'deleted', label: t('tenants.statusLabels.deleted') },
              ]}
            />
          </Col>
          <Col xs={24} md={8} lg={4}>
            <Select
              placeholder={t('tenants.filterType')}
              value={typeFilter}
              onChange={setTypeFilter}
              style={{ width: '100%' }}
              options={[
                { value: 'all', label: t('tenants.allTypes') },
                { value: 'standard', label: t('tenants.typeLabels.standard') },
                { value: 'internal', label: t('tenants.typeLabels.internal') },
                { value: 'saas_customer', label: t('tenants.typeLabels.saasCustomer') },
                { value: 'msp_provider', label: t('tenants.typeLabels.mspProvider') },
                { value: 'msp_customer', label: t('tenants.typeLabels.mspCustomer') },
              ]}
            />
          </Col>
          <Col xs={24} md={4} lg={8} className='text-right'>
            {canWrite && (
              <Button
                type='primary'
                icon={<Plus className='w-4 h-4' />}
                onClick={() => {
                  openTenantModal(null);
                }}
              >
                {t('tenants.create')}
              </Button>
            )}
          </Col>
        </Row>
      </Card>

      {/* 租户列表 */}
      <Card className='enterprise-card'>
        {listFailed ? (
          <Alert
            type='error'
            title={t('tenants.loadFailed')}
            action={<Button onClick={loadTenants}>重试</Button>}
          />
        ) : (
          <Table<Tenant>
            columns={columns}
            dataSource={tenants}
            rowKey='id'
            loading={listLoading}
            scroll={{ x: 920 }}
            pagination={{
              total: stats.total,
              current: page,
              pageSize,
              onChange: (next, size) => {
                setPageNumber(size === pageSize ? next : 1);
                setPageSize(size);
              },
              showSizeChanger: true,
              showQuickJumper: true,
              showTotal: total => t('tenants.pagination.total', { total }),
            }}
            className='enterprise-table'
          />
        )}
      </Card>

      {/* 产品基线安装状态抽屉 */}
      <Drawer
        title={
          initDrawerTenant
            ? t('tenants.initialization.drawerTitleWithTenant', { name: initDrawerTenant.name })
            : t('tenants.initialization.drawerTitle')
        }
        open={Boolean(initDrawerTenant)}
        onClose={() => setInitDrawerTenant(null)}
        size={560}
        extra={
          initDrawerTenant ? (
            <Space>
              <Button size='small' onClick={() => void loadInitStatus(initDrawerTenant.id)}>
                {t('tenants.initialization.refresh')}
              </Button>
              {(() => {
                const entry = initStatuses[initDrawerTenant.id];
                const replayable =
                  entry &&
                  typeof entry !== 'string' &&
                  entry.commandId !== undefined &&
                  entry.commandStatus === 'dead_letter';
                return canReplay && replayable ? (
                  <Button
                    size='small'
                    type='primary'
                    loading={replaying}
                    onClick={() => void handleReplayInstallation()}
                  >
                    {t('tenants.initialization.replayInstall')}
                  </Button>
                ) : null;
              })()}
            </Space>
          ) : null
        }
      >
        {(() => {
          const entry = initDrawerTenant ? initStatuses[initDrawerTenant.id] : undefined;
          if (!entry) {
            return <Text type='secondary'>{t('tenants.initialization.notQueried')}</Text>;
          }
          if (entry === 'loading') {
            return <Text type='secondary'>{t('tenants.initialization.querying')}</Text>;
          }
          if (entry === 'error') {
            return <Text type='danger'>{t('tenants.initialization.queryFailed')}</Text>;
          }
          return (
            <div className='space-y-4'>
              <Descriptions column={1} size='small' bordered>
                <Descriptions.Item label={t('tenants.initialization.baselineReadyLabel')}>
                  <Tag color={entry.ready ? 'success' : 'error'}>
                    {entry.ready ? t('tenants.initialization.yes') : t('tenants.initialization.no')}
                  </Tag>
                </Descriptions.Item>
                <Descriptions.Item label={t('tenants.initialization.installCommand')}>
                  {entry.commandStatus}
                  {entry.commandAttempts > 0
                    ? t('tenants.initialization.attemptCount', { count: entry.commandAttempts })
                    : ''}
                </Descriptions.Item>
                <Descriptions.Item label={t('tenants.initialization.templateVersion')}>
                  {entry.templateVersion}
                </Descriptions.Item>
                {entry.recordedVersion ? (
                  <Descriptions.Item label={t('tenants.initialization.recordedVersion')}>
                    {entry.recordedVersion}
                  </Descriptions.Item>
                ) : null}
                {entry.commandError ? (
                  <Descriptions.Item label={t('tenants.initialization.commandError')}>
                    <Text type='danger'>{entry.commandError}</Text>
                  </Descriptions.Item>
                ) : null}
              </Descriptions>
              <Table<{ component: string; verified: boolean; error?: string }>
                rowKey='component'
                size='small'
                pagination={false}
                dataSource={entry.components}
                columns={[
                  { title: t('tenants.initialization.component'), dataIndex: 'component' },
                  {
                    title: t('tenants.initialization.status'),
                    dataIndex: 'verified',
                    width: 90,
                    render: (verified: boolean) => (
                      <Tag color={verified ? 'success' : 'error'}>
                        {verified
                          ? t('tenants.initialization.ready')
                          : t('tenants.initialization.notReady')}
                      </Tag>
                    ),
                  },
                  {
                    title: t('tenants.initialization.gap'),
                    dataIndex: 'error',
                    render: (error?: string) => error || '—',
                  },
                ]}
              />
            </div>
          );
        })()}
      </Drawer>

      {/* 租户编辑模态框 */}
      <Modal
        title={
          <span>
            {selectedTenant ? (
              <>
                <Edit className='w-4 h-4 mr-2' />
                {viewOnly ? t('tenants.view') : t('tenants.edit')}
              </>
            ) : (
              <>
                <Plus className='w-4 h-4 mr-2' />
                {t('tenants.create')}
              </>
            )}
          </span>
        }
        open={showModal}
        onOk={viewOnly ? undefined : handleSaveTenant}
        onCancel={() => {
          setShowModal(false);
          setSelectedTenant(null);
          setViewOnly(false);
          form.resetFields();
        }}
        width={600}
        confirmLoading={actionLoading}
        okText={t('common.save')}
        cancelText={t('common.cancel')}
        footer={
          viewOnly
            ? [
                <Button
                  key='close'
                  onClick={() => {
                    setShowModal(false);
                    setSelectedTenant(null);
                    setViewOnly(false);
                    form.resetFields();
                  }}
                >
                  {t('common.close')}
                </Button>,
              ]
            : undefined
        }
      >
        <Form
          form={form}
          layout='vertical'
          className='mt-4'
          disabled={viewOnly}
          initialValues={{ type: 'standard', status: 'active' }}
        >
          <Form.Item
            label={t('tenants.tenantName')}
            name='name'
            rules={[{ required: true, message: t('tenants.form.nameRequired') }]}
          >
            <Input placeholder={t('tenants.form.namePlaceholder')} />
          </Form.Item>

          <Form.Item
            label={t('tenants.tenantCode')}
            name='code'
            rules={[
              { required: true, message: t('tenants.form.codeRequired') },
              {
                pattern: /^[a-zA-Z0-9][a-zA-Z0-9_-]*$/,
                message: t('tenants.form.codePattern'),
              },
            ]}
          >
            <Input disabled={!!selectedTenant} placeholder={t('tenants.form.codePlaceholder')} />
          </Form.Item>

          <Form.Item label={t('tenants.domain')} name='domain'>
            <Input placeholder={t('tenants.form.domainPlaceholder')} />
          </Form.Item>

          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                label={t('tenants.tenantType')}
                name='type'
                rules={[{ required: true, message: t('tenants.form.typeRequired') }]}
              >
                <Select
                  placeholder={t('tenants.form.typePlaceholder')}
                  options={[
                    { value: 'standard', label: t('tenants.typeLabels.standard') },
                    { value: 'internal', label: t('tenants.typeLabels.internal') },
                    { value: 'saas_customer', label: t('tenants.typeLabels.saasCustomer') },
                    { value: 'msp_provider', label: t('tenants.typeLabels.mspProvider') },
                    { value: 'msp_customer', label: t('tenants.typeLabels.mspCustomer') },
                  ]}
                />
              </Form.Item>
            </Col>

            <Col span={12}>
              <Form.Item
                label={t('tenants.status')}
                name='status'
                rules={[{ required: true, message: t('tenants.form.statusRequired') }]}
              >
                <Select
                  disabled={selectedTenant?.code === 'default'}
                  placeholder={t('tenants.form.statusPlaceholder')}
                  options={[
                    { value: 'active', label: t('tenants.statusLabels.active') },
                    { value: 'suspended', label: t('tenants.statusLabels.suspended') },
                    { value: 'expired', label: t('tenants.statusLabels.expired') },
                    ...(selectedTenant?.status === 'deleted'
                      ? [
                          {
                            value: 'deleted',
                            disabled: true,
                            label: t('tenants.statusLabels.deleted'),
                          },
                        ]
                      : []),
                  ]}
                />
              </Form.Item>
            </Col>
          </Row>

          <Form.Item label={t('tenants.expiresAt')} name='expiresAt'>
            <DatePicker
              style={{ width: '100%' }}
              placeholder={t('tenants.form.expiresAtPlaceholder')}
            />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}
