'use client';

import {
  Plus,
  Edit,
  Trash2,
  Shield,
  Users,
  Key,
  CheckCircle,
  XCircle,
  Search,
} from 'lucide-react';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import React, { useState, useEffect, useCallback, useRef } from 'react';
import { useDebounce } from '@/lib/component-utils';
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
  Switch,
  Checkbox,
  Row,
  Col,
  Statistic,
  Badge,
  Tooltip,
  Popconfirm,
  App,
  Divider,
  Alert,
  Tabs,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { RoleAPI } from '@/lib/api/role-api';
import { formatDateTime } from '@/lib/formatters';
import { UserApi } from '@/lib/api/user-api';
import type { PermissionCatalogItem, Role } from '@/lib/api/api-config';
import { useI18n } from '@/lib/i18n/useI18n';

const { Title, Text } = Typography;

// 按 resource 分组的权限模块，从后端 permission catalog 动态派生
interface PermissionModule {
  resource: string;
  label: string;
  actions: string[]; // 该资源下可用的操作代码，按 catalog 顺序去重
}

/**
 * 从后端权限目录（PermissionCatalogItem[]）派生前端权限矩阵。
 * - 按 resource 分组，组内 action 按出现顺序去重
 * - 分组标题 = i18n 资源名（resourceLabels）优先；未收录时兜底到后端中文 name
 *   （去掉「查看/管理」等动作前缀），最后才退回 resource 代码。
 *
 * 修复要点：旧实现把「该组第一条权限的 name」（如「查看工单」）当整组标题，
 * 既与组内 action 语义错位，也在两资源共用同名首权限时产生重复标题；
 * 且 t() 未命中时直接暴露英文 resource code。现统一走资源名口径。
 */
const RESOURCE_NAME_PREFIXES = ['查看', '管理', '创建', '编辑', '删除', '分配', '审批', '更新'];

function resourceDisplayName(
  resource: string,
  firstItem: PermissionCatalogItem | undefined,
  t: (key: string) => string
): string {
  const i18nKey = `roles.resourceLabels.${resource}`;
  const i18nLabel = t(i18nKey);
  if (i18nLabel && i18nLabel !== i18nKey) return i18nLabel;

  // 后端 name 是中文动作短语（如「查看工单标签」），去掉动作前缀得到资源名。
  const backendName = firstItem?.name && firstItem.name !== firstItem.code ? firstItem.name : '';
  if (backendName) {
    for (const prefix of RESOURCE_NAME_PREFIXES) {
      if (backendName.startsWith(prefix) && backendName.length > prefix.length) {
        return backendName.slice(prefix.length);
      }
    }
    return backendName;
  }
  return resource;
}

/** action 展示名：i18n 命中即用，未命中才退回 code（i18n 已覆盖后端全部 action）。 */
export function actionDisplay(action: string, t: (key: string) => string): string {
  const key = `roles.actionLabels.${action}`;
  const label = t(key);
  return label && label !== key ? label : action;
}

/**
 * 权限数量单元格的展示口径（单一事实源，列表与详情共用）。
 *
 * super_admin 在后端是全局旁路：登录/SSO 会话签发返回 ["*"]（auth/service.go
 * userPermissions），DB role_permissions 从不播种其权限码行
 * （pkg/seeder/role_permission_guard_test.go 契约豁免）。因此该角色的
 * `permissions` 恒为空数组，直接渲染 length 会显示 0，被误读为「超管没有任何
 * 权限」。此处按权威语义展示通配权限，而非伪造计数；其余角色展示真实
 * role_permissions 计数。
 */
export function permissionCountDisplay(
  permissions: string[] | undefined | null,
  roleCode: string | undefined | null,
  t: (key: string) => string
): string {
  if (roleCode === 'super_admin') {
    return t('roles.wildcardPermission');
  }
  return String(permissions?.length ?? 0);
}

export function derivePermissionModules(
  catalog: PermissionCatalogItem[],
  t: (key: string) => string
): PermissionModule[] {
  const grouped = new Map<string, { firstItem: PermissionCatalogItem; actions: string[] }>();
  for (const item of catalog) {
    const resource = item.resource || '';
    const action = item.action || '';
    if (!resource || !action) continue;
    let bucket = grouped.get(resource);
    if (!bucket) {
      bucket = { firstItem: item, actions: [] };
      grouped.set(resource, bucket);
    }
    if (!bucket.actions.includes(action)) {
      bucket.actions.push(action);
    }
  }
  return Array.from(grouped.entries()).map(([resource, { firstItem, actions }]) => ({
    resource,
    label: resourceDisplayName(resource, firstItem, t),
    actions,
  }));
}

export default function RoleManagement() {
  const { t } = useI18n();
  const { message, modal } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.role.write);
  const canDelete = hasPermission(PERM.role.delete);
  const [roles, setRoles] = useState<Role[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 「角色总数 0」的假统计卡与空表格，再被真实数据覆盖。
  const [listLoading, setListLoading] = useState(true);
  // 保存角色 / 初始化权限是提交动作，不应与列表加载共用一个标志：
  // 共用会让「保存中」把表格也转圈，反之亦然。
  const [actionLoading, setActionLoading] = useState(false);
  const [showModal, setShowModal] = useState(false);
  const [selectedRole, setSelectedRole] = useState<Role | null>(null);
  const [form] = Form.useForm();
  const [searchTerm, setSearchTerm] = useState('');
  const [statusFilter, setStatusFilter] = useState('all');
  // 搜索走后端，逐字符发请求既浪费也会产生竞态；按项目既有约定防抖 300ms。
  const debouncedSearch = useDebounce(searchTerm, 300);
  // 请求序号：只有最新一次请求允许写回 state，防止慢响应覆盖新过滤条件的结果。
  const requestSeqRef = useRef(0);
  // 列表分页：page/pageSize 驱动请求，total 来自后端。
  // total 单独存放，避免写回请求依赖的同一份 state 造成 effect 自我触发。
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(10);
  const [rolesTotal, setRolesTotal] = useState(0);
  const [stats, setStats] = useState({
    totalRoles: 0,
    activeRoles: 0,
    inactiveRoles: 0,
    totalUsers: 0,
  });
  const [, setAvailablePermissions] = useState<string[]>([]);
  // 从后端 permission catalog 动态派生的权限模块矩阵
  const [permissionModules, setPermissionModules] = useState<PermissionModule[]>([]);
  const [permissionCatalog, setPermissionCatalog] = useState<PermissionCatalogItem[]>([]);
  const [permissionsLoading, setPermissionsLoading] = useState(false);
  const [permissionsError, setPermissionsError] = useState<string | null>(null);
  // 权限矩阵本地搜索 / 折叠：目录 50+ 资源全展开会把弹窗拉得很长，默认折叠 + 搜索定位。
  const [permissionFilter, setPermissionFilter] = useState('');
  const [collapsedModules, setCollapsedModules] = useState<Set<string>>(new Set());

  // 加载角色数据
  const loadRoles = useCallback(async () => {
    const seq = ++requestSeqRef.current;
    setListLoading(true);
    try {
      const search = debouncedSearch || undefined;
      const [rolesResponse, activeResponse, inactiveResponse, userStats] = await Promise.all([
        RoleAPI.getRoles({
          page,
          pageSize,
          search,
          status: statusFilter !== 'all' ? statusFilter : undefined,
        }),
        // 统计卡片必须反映全量结果集，不能从被截断的当页数据推导。
        // 这里只取 total，pageSize=1 避免拉回无用的行。
        RoleAPI.getRoles({ page: 1, pageSize: 1, search, status: 'active' }),
        RoleAPI.getRoles({ page: 1, pageSize: 1, search, status: 'inactive' }),
        UserApi.getUserStats().catch(() => ({ total: 0, active: 0, inactive: 0 })),
      ]);

      if (seq !== requestSeqRef.current) return;

      setRoles(rolesResponse.items);
      setRolesTotal(rolesResponse.total);

      // 后端 status 由 is_active 布尔映射，只可能是 active/inactive，两者之和即全量
      setStats({
        totalRoles: activeResponse.total + inactiveResponse.total,
        activeRoles: activeResponse.total,
        inactiveRoles: inactiveResponse.total,
        totalUsers: userStats.total,
      });
    } catch (error) {
      if (seq !== requestSeqRef.current) return;
      console.error('Failed to load roles:', error);
      message.error(t('roles.loadRolesFailed'));
    } finally {
      if (seq === requestSeqRef.current) {
        setListLoading(false);
      }
    }
  }, [page, pageSize, debouncedSearch, statusFilter, message, t]);

  // 加载权限目录（动态派生模块矩阵）
  const loadPermissions = useCallback(async () => {
    setPermissionsLoading(true);
    setPermissionsError(null);
    try {
      const catalog = await RoleAPI.getPermissionCatalog();
      setPermissionCatalog(catalog);
      setAvailablePermissions(catalog.map(p => p.code));
      const modules = derivePermissionModules(catalog, t);
      setPermissionModules(modules);
      if (modules.length === 0) {
        setPermissionsError(t('roles.permissionsEmpty'));
      }
    } catch (error) {
      console.error('Failed to load permission catalog:', error);
      setPermissionCatalog([]);
      setAvailablePermissions([]);
      setPermissionModules([]);
      setPermissionsError(t('roles.loadPermissionsFailed'));
    } finally {
      setPermissionsLoading(false);
    }
  }, [t]);

  // 初始化加载数据
  useEffect(() => {
    loadRoles();
  }, [loadRoles]);

  useEffect(() => {
    loadPermissions();
  }, [loadPermissions]);

  // 处理保存角色
  const handleSaveRole = async () => {
    if (!canWrite || actionLoading) return;
    try {
      await form.validateFields();
    } catch {
      return;
    }
    // 被搜索或折叠隐藏的字段仍保存在 Form store，validateFields 只返回已挂载字段。
    const values = form.getFieldsValue(true);
    const previous = new Set(selectedRole?.permissions ?? []);
    const desired = new Set(previous);
    for (const { resource, actions } of permissionModules) {
      for (const action of actions) {
        const field = values[`${resource}_${action}`];
        const code = `${resource}:${action}`;
        if (field === true) desired.add(code);
        if (field === false) desired.delete(code);
      }
    }
    const added = [...desired].filter(code => !previous.has(code));
    const removed = [...previous].filter(code => !desired.has(code));
    const changed = added.length + removed.length > 0;
    if (changed && (permissionsLoading || permissionsError || !permissionCatalog.length)) return;
    if (changed) {
      const ok = await modal.confirm({
        title: `确认修改「${values.name}」的权限？`,
        content: `新增 ${added.length} 项，移除 ${removed.length} 项。${desired.size ? '将影响持有此角色的用户。' : '将清空此角色的全部直接权限。'}`,
        okText: '确认保存',
        cancelText: '返回编辑',
        okButtonProps: { danger: !desired.size },
      });
      if (!ok) return;
    }
    setActionLoading(true);
    try {
      const roleData = {
        name: values.name,
        code: values.code,
        description: values.description,
        status: (values.status ? 'active' : 'inactive') as 'active' | 'inactive',
        ...(changed ? { permissions: [...desired] } : {}),
      };
      if (selectedRole) {
        await RoleAPI.updateRole(selectedRole.id, roleData);
        message.success(t('roles.updateSuccess'));
      } else {
        await RoleAPI.createRole({ ...roleData, permissions: [...desired] });
        message.success(t('roles.createSuccess'));
      }

      setShowModal(false);
      form.resetFields();
      setSelectedRole(null);
      loadRoles(); // 重新加载数据
    } catch (error) {
      message.error(error instanceof Error ? error.message : t('roles.saveFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  const handleInitPermissions = async () => {
    if (!canWrite || actionLoading) return;
    if (!await modal.confirm({
      title: '初始化当前租户的默认权限？',
      content: '将写入默认权限目录，初始化后请核对各角色授权。',
      okText: '初始化', cancelText: '取消',
    })) return;
    setActionLoading(true);
    try {
      await RoleAPI.initDefaultPermissions();
      await loadPermissions();
      message.success(t('roles.initPermissionsSuccess'));
    } catch (error) {
      message.error(t('roles.initPermissionsFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 处理删除角色
  const handleDeleteRole = async (id: number) => {
    try {
      await RoleAPI.deleteRole(id);
      message.success(t('roles.deleteSuccess'));
      loadRoles(); // 重新加载数据
    } catch (error) {
      message.error(t('roles.deleteFailed'));
    }
  };

  // 处理权限全选
  const handleSelectAllModule = (resource: string, checked: boolean) => {
    const modulePermissions: Record<string, boolean> = {};
    const moduleConfig = permissionModules.find(p => p.resource === resource);
    (moduleConfig?.actions || []).forEach(action => {
      modulePermissions[`${resource}_${action}`] = checked;
    });
    form.setFieldsValue(modulePermissions);
  };

  // 表格列定义
  const columns: ColumnsType<Role> = [
    {
      title: t('roles.title'),
      key: 'info',
      width: 300,
      ellipsis: true,
      render: (_: unknown, record: Role) => (
        <div>
          <div className="font-medium text-gray-900">{record.name}</div>
          <div className="text-sm text-gray-500 truncate">
            {record.code ? `${record.code} · ` : ''}
            {record.description || '-'}
          </div>
        </div>
      ),
    },
    {
      title: t('roles.status'),
      key: 'status',
      width: 120,
      render: (_: unknown, record: Role) => {
        const isActive = record.status !== 'inactive';
        return (
          <Badge
            status={isActive ? 'success' : 'default'}
            text={isActive ? t('roles.active') : t('roles.inactive')}
          />
        );
      },
    },
    {
      title: t('roles.permissionsCount'),
      key: 'permissions',
      dataIndex: 'permissions',
      width: 120,
      render: (permissions: string[], record: Role) => (
        <span>{permissionCountDisplay(permissions, record.code, t)}</span>
      ),
    },
    {
      title: t('roles.createdAt'),
      key: 'createdAt',
      dataIndex: 'createdAt',
      width: 160,
      render: (createdAt: string) => (
        <span>{formatDateTime(createdAt) || '-'}</span>
      ),
    },
    {
      title: t('roles.actions'),
      key: 'actions',
      width: 150,
      render: (_: unknown, record: Role) => (
        <Space size="small">
          <Tooltip title={t('roles.editTooltip')}>
            <Button
              disabled={!canWrite}
              aria-label={t('roles.editTooltip')}
              type="text"
              icon={<Edit className="w-4 h-4" />}
              onClick={() => {
                setPermissionFilter('');
                setSelectedRole(record);
                const formValues: Record<string, unknown> = {
                  name: record.name,
                  code: record.code,
                  description: record.description,
                  status: record.status !== 'inactive',
                };

                permissionModules.forEach(({ resource, actions }) => {
                  actions.forEach(action => {
                    const permission = `${resource}:${action}`;
                    formValues[`${resource}_${action}`] = record.permissions.includes(permission);
                  });
                });

                form.setFieldsValue(formValues);
                setShowModal(true);
              }}
            />
          </Tooltip>
          <Popconfirm
            disabled={!canDelete}
            title={`${t('roles.deleteConfirmTitle')} · ${record.name}（${record.code}）`}
            description={t('roles.deleteConfirmDescription')}
            onConfirm={() => handleDeleteRole(record.id)}
            okText={t('roles.confirm')}
            cancelText={t('roles.cancel')}
          >
            <Tooltip title={t('roles.deleteTooltip')}>
              <Button disabled={!canDelete} aria-label={t('roles.deleteTooltip')} type="text" danger icon={<Trash2 className="w-4 h-4" />} />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  // 权限配置标签页
  const PermissionConfigTab = () => (
    <div className="space-y-6">
      <Alert
        title={t('roles.permissionInfo')}
        description={t('roles.permissionInfoDesc')}
        type="info"
        showIcon
      />

      {permissionsError && (
        <Alert
          title={permissionsError}
          type="warning"
          showIcon
          action={
            <Button size="small" type="link" onClick={loadPermissions} loading={permissionsLoading}>
              重新加载权限目录
            </Button>
          }
        />
      )}

      {permissionsLoading ? (
        <div className="text-center py-8 text-gray-500">{t('roles.loadPermissions')}</div>
      ) : permissionModules.length === 0 && !permissionsError ? (
        <div className="text-center py-8 text-gray-500">{t('roles.noPermissions')}</div>
      ) : (
        <div className="space-y-3">
          <div className="flex items-center gap-2">
            <Input
              allowClear
              value={permissionFilter}
              onChange={e => setPermissionFilter(e.target.value)}
              placeholder={t('roles.permissionSearchPlaceholder')}
              aria-label={t('roles.permissionSearchPlaceholder')}
              prefix={<Search className="w-4 h-4" />}
            />
            <Button size="small" onClick={() => setCollapsedModules(new Set())}>
              {t('roles.expandAllModules')}
            </Button>
            <Button
              size="small"
              onClick={() => setCollapsedModules(new Set(permissionModules.map(m => m.resource)))}
            >
              {t('roles.collapseAllModules')}
            </Button>
          </div>
          <div className="permission-matrix-scroll grid grid-cols-1 md:grid-cols-2 gap-4">
            {permissionModules
              .filter(({ resource, label, actions }) => {
                const q = permissionFilter.trim().toLowerCase();
                if (!q) return true;
                return (
                  resource.toLowerCase().includes(q) ||
                  label.toLowerCase().includes(q) ||
                  actions.some(
                    a =>
                      a.toLowerCase().includes(q) ||
                      actionDisplay(a, t).toLowerCase().includes(q)
                  )
                );
              })
              .map(({ resource, label, actions }) => {
                const collapsed = collapsedModules.has(resource);
                return (
                  <Card
                    key={resource}
                    size="small"
                    className="permission-module-card"
                    title={
                      <button
                        type="button"
                        className="flex items-center text-left w-full"
                        aria-label={`${collapsed ? t('roles.expandModule') : t('roles.collapseModule')} ${label}`}
                        onClick={() =>
                          setCollapsedModules(prev => {
                            const next = new Set(prev);
                            if (next.has(resource)) next.delete(resource);
                            else next.add(resource);
                            return next;
                          })
                        }
                      >
                        <Shield className="w-4 h-4 mr-2 shrink-0" />
                        <span>{label}</span>
                        <Text type="secondary" className="ml-2 text-xs">
                          {actions.length}
                        </Text>
                      </button>
                    }
                  >
                    {collapsed ? (
                      <div className="text-xs text-gray-400">{t('roles.moduleCollapsedHint')}</div>
                    ) : (
                      <div className="space-y-3">
                        <div className="flex items-center justify-between">
                          <span className="text-sm font-medium">{t('roles.selectAll')}</span>
                          <Checkbox
                            aria-label={`${t('roles.selectAll')} ${label}`}
                            onChange={e => handleSelectAllModule(resource, e.target.checked)}
                          />
                        </div>
                        <Divider className="my-2" />
                        <div className="grid grid-cols-2 gap-2">
                          {actions.map(action => (
                            <div key={action} className="flex items-center">
                              <Form.Item
                                name={`${resource}_${action}`}
                                valuePropName="checked"
                                className="mb-0"
                              >
                                <Checkbox>
                                  <span className="text-sm">{actionDisplay(action, t)}</span>
                                </Checkbox>
                              </Form.Item>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}
                  </Card>
                );
              })}
          </div>
        </div>
      )}
    </div>
  );

  // 标签页配置
  const tabItems = [
    {
      key: 'basic',
      label: t('roles.basicTab'),
      children: (
        <div className="space-y-4">
          <Form.Item
            label={t('roles.roleName')}
            name="name"
            rules={[{ required: true, message: t('roles.enterRoleName') }]}
          >
            <Input placeholder={t('roles.enterRoleName')} />
          </Form.Item>
          <Form.Item
            label={t('roles.roleCode')}
            name="code"
            tooltip={t('roles.roleCodeTooltip')}
          >
            <Input placeholder={t('roles.roleCodePlaceholder')} disabled={selectedRole?.isSystem} />
          </Form.Item>
          <Form.Item
            label={t('roles.roleDescription')}
            name="description"
            rules={[{ required: true, message: t('roles.enterRoleDescription') }]}
          >
            <Input.TextArea rows={3} placeholder={t('roles.enterRoleDescription')} />
          </Form.Item>
          <Form.Item label={t('roles.status')} name="status" valuePropName="checked">
            <Switch checkedChildren={t('roles.active')} unCheckedChildren={t('roles.inactive')} />
          </Form.Item>
        </div>
      ),
    },
    {
      key: 'permissions',
      label: t('roles.permissionsTab'),
      children: PermissionConfigTab(),
    },
  ];

  return (
    <div className="space-y-6">
      <div>
        <Title level={2} className="!mb-2">
          <Key className="inline-block w-6 h-6 mr-2" />
          {t('roles.title')}
        </Title>
        <Text type="secondary">{t('roles.description')}</Text>
      </div>

      {/* 统计卡片 */}
      {/* 统计卡片必须门控：还没拉到数据时渲染成「角色总数 0」会被误读成「没有角色」 */}
      {!listLoading && (
        <Row gutter={[16, 16]}>
          <Col xs={24} sm={12} lg={6}>
            <Card className="enterprise-card">
              <Statistic
                title={t('roles.total')}
                value={stats.totalRoles}
                prefix={<Key className="w-5 h-5" />}
              />
            </Card>
          </Col>
          <Col xs={24} sm={12} lg={6}>
            <Card className="enterprise-card">
              <Statistic
                title={t('roles.enabled')}
                value={stats.activeRoles}
                prefix={<CheckCircle className="w-5 h-5" />}
                styles={{ content: { color: '#52c41a' } }}
              />
            </Card>
          </Col>
          <Col xs={24} sm={12} lg={6}>
            <Card className="enterprise-card">
              <Statistic
                title={t('roles.disabled')}
                value={stats.inactiveRoles}
                prefix={<XCircle className="w-5 h-5" />}
                styles={{ content: { color: '#ff4d4f' } }}
              />
            </Card>
          </Col>
          <Col xs={24} sm={12} lg={6}>
            <Card className="enterprise-card">
              <Statistic
                title={t('roles.userCount')}
                value={stats.totalUsers}
                prefix={<Users className="w-5 h-5" />}
                styles={{ content: { color: '#fa8c16' } }}
              />
            </Card>
          </Col>
        </Row>
      )}

      {/* 搜索和过滤 */}
      <Card>
        <Row gutter={[16, 16]} align="middle">
          <Col xs={24} md={12} lg={8}>
            <Input
              placeholder={t('roles.searchPlaceholder')}
              prefix={<Search className="w-4 h-4 text-gray-400" />}
              value={searchTerm}
              onChange={e => {
                setSearchTerm(e.target.value);
                setPage(1);
              }}
              allowClear
            />
          </Col>
          <Col xs={24} md={8} lg={6}>
            <Select
              placeholder={t('roles.selectStatus')}
              value={statusFilter}
              onChange={value => {
                setStatusFilter(value);
                setPage(1);
              }}
              style={{ width: '100%' }}
              options={[
                { value: 'all', label: t('roles.allStatus') },
                { value: 'active', label: t('roles.statusActive') },
                { value: 'inactive', label: t('roles.statusInactive') },
              ]}
            />
          </Col>
          <Col xs={24} md={4} lg={10} className="text-right">
            <Space>
              <Button disabled={!canWrite} onClick={handleInitPermissions} loading={actionLoading}>
                {t('roles.initPermissions')}
              </Button>
              <Button
                type="primary"
                disabled={!canWrite}
                icon={<Plus className="w-4 h-4" />}
                onClick={() => {
                  setPermissionFilter('');
                  setSelectedRole(null);
                  form.resetFields();
                  form.setFieldsValue({ status: true });
                  setShowModal(true);
                }}
              >
                {t('roles.create')}
              </Button>
            </Space>
          </Col>
        </Row>
      </Card>

      {/* 角色列表 */}
      <Card className="enterprise-card">
        <Table
          columns={columns}
          dataSource={roles}
          rowKey="id"
          loading={listLoading}
          pagination={{
            current: page,
            pageSize,
            total: rolesTotal,
            showSizeChanger: true,
            showQuickJumper: true,
            showTotal: total => t('roles.totalLabel', { total }),
            onChange: (nextPage, nextPageSize) => {
              setPage(nextPage);
              setPageSize(nextPageSize);
            },
          }}
          scroll={{ x: 850 }}
          className="enterprise-table"
        />
      </Card>

      {/* 角色编辑模态框 */}
      <Modal
        title={
          <span>
            <Edit className="w-4 h-4 mr-2" />
            {selectedRole ? t('roles.edit') : t('roles.create')}
          </span>
        }
        open={showModal}
        onOk={handleSaveRole}
        onCancel={() => {
          if (actionLoading) return;
          setShowModal(false);
          setSelectedRole(null);
          form.resetFields();
        }}
        width={800}
        confirmLoading={actionLoading}
        okText={t('roles.save')}
        cancelText={t('roles.cancel')}
      >
        <Form disabled={actionLoading} form={form} layout="vertical" className="mt-4">
          <Tabs items={tabItems} type="card" />
        </Form>
      </Modal>
    </div>
  );
}
