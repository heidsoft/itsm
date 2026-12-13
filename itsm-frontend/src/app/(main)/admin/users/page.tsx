'use client';

import {
  Plus,
  Edit,
  Trash2,
  MoreHorizontal,
  Users,
  UserCheck,
  Download,
  Key,
  UserX,
} from 'lucide-react';

import React, { useState, useEffect, useRef } from 'react';
import {
  Card,
  Table,
  Button,
  Input,
  Select,
  Modal,
  Form,
  Space,
  Dropdown,
  Row,
  Col,
  Statistic,
  Typography,
  theme,
  Switch,
  App,
  Tag,
  Empty,
} from 'antd';
import {
  UserApi,
  type User,
  PRIMARY_ROLE_OPTIONS,
  MSP_ROLE_OPTIONS,
  resolveRoleTags,
} from '@/lib/api/user-api';
import { departmentService, type Department } from '@/lib/services/department-service';
import { loadRoleOptions } from '../lib/roleOptions';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import type { Role } from '@/lib/api/api-config';
import { useAuthStore, useAuthStoreHydration } from '@/lib/store/auth-store';
import { useI18n } from '@/lib/i18n/useI18n';
import { formatDateTime } from '@/lib/formatters';

const { Title, Text } = Typography;
const { Search: AntSearch } = Input;

const UserManagement: React.FC = () => {
  const { token } = theme.useToken();
  // 反馈 API 必须来自 App 上下文：静态 Modal.confirm 无法继承主题与 locale。
  const { message, modal } = App.useApp();
  const { t } = useI18n();
  const { currentTenant } = useAuthStore();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.user.write);
  const canDelete = hasPermission(PERM.user.delete);
  // 附加角色下拉依赖 role:read；只有 user:read 的角色打开本页不应触发角色目录 403。
  const canReadRoles = hasPermission(PERM.role.read);
  useAuthStoreHydration();

  // 状态管理
  const [users, setUsers] = useState<User[]>([]);
  // 列表加载与提交动作分开：mount 必定发起首次拉取，列表初值必须为 true，
  // 否则首帧会把「还没拉取」渲染成「暂无用户」；而提交按钮不应跟着列表一起转圈。
  const [listLoading, setListLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionLoading, setActionLoading] = useState(false);
  const [stats, setStats] = useState({ total: 0, active: 0, inactive: 0 });
  const [pagination, setPagination] = useState({
    current: 1,
    pageSize: 10,
    total: 0,
  });

  // 筛选和搜索
  const [filters, setFilters] = useState({
    status: '',
    department: '',
    search: '',
  });
  const [departments, setDepartments] = useState<string[]>([]);
  const [departmentLoading, setDepartmentLoading] = useState(true);
  const [departmentError, setDepartmentError] = useState(false);
  const [departmentRetry, setDepartmentRetry] = useState(0);
  useEffect(() => {
    let active = true;
    setDepartments([]);
    setDepartmentError(false);
    setDepartmentLoading(true);
    departmentService.getDepartmentTree().then(tree => {
      if (!active) return;
      const names = new Set<string>();
      const visit = (nodes: Department[]) => {
        for (const node of nodes) {
          if (node.name) names.add(node.name);
          if (node.children) visit(node.children);
        }
      };
      visit(tree);
      setDepartments(Array.from(names).sort((a, b) => a.localeCompare(b, 'zh-CN')));
    }).catch(() => {
      if (active) setDepartmentError(true);
    }).finally(() => {
      if (active) setDepartmentLoading(false);
    });
    return () => { active = false; };
  }, [currentTenant?.id, departmentRetry]);

  const departmentProps = {
    allowClear: true,
    showSearch: { optionFilterProp: 'label' },
    loading: departmentLoading,
    options: departments.map(name => ({ value: name, label: name })),
    notFoundContent: departmentLoading ? '正在加载部门…' : departmentError ? (
      <span role="alert">部门目录加载失败
        <Button type="link" onMouseDown={event => event.preventDefault()}
          onClick={() => setDepartmentRetry(prev => prev + 1)}>重试</Button>
      </span>
    ) : departments.length ? '没有匹配的部门' : '暂无部门，请先在部门管理中创建',
  };
  const userRequest = useRef(0);
  // RBAC 角色（roles 表，供表单多选与列表展示）
  const [rbacRoles, setRbacRoles] = useState<Role[]>([]);

  // 模态框状态
  const [isCreateModalVisible, setIsCreateModalVisible] = useState(false);
  const [isEditModalVisible, setIsEditModalVisible] = useState(false);
  const [isPasswordModalVisible, setIsPasswordModalVisible] = useState(false);
  const [selectedUser, setSelectedUser] = useState<User | null>(null);

  // 表单
  const [createForm] = Form.useForm();
  const [editForm] = Form.useForm();
  const [passwordForm] = Form.useForm();

  // 加载用户列表
  const loadUsers = async () => {
    const request = ++userRequest.current;
    setListLoading(true);
    try {
      const params = {
        page: pagination.current,
        pageSize: pagination.pageSize,
        status: filters.status || undefined,
        department: filters.department || undefined,
        search: filters.search || undefined,
      };
      const response = await UserApi.getUsers(params);
      if (request !== userRequest.current) return;
      setUsers(response.items);
      setPagination(prev => ({ ...prev, total: response.total }));

      const userStats = await UserApi.getUserStats(currentTenant?.id);
      if (request !== userRequest.current) return;
      setStats(userStats);
      setLoadError(null);
    } catch (error) {
      if (request !== userRequest.current) return;
      setLoadError(t('users.messages.loadFailed'));
      message.error(t('users.messages.loadFailed'));
    } finally {
      if (request === userRequest.current) setListLoading(false);
    }
  };

  useEffect(() => {
    loadUsers();
    return () => { userRequest.current += 1; };
  }, [pagination.current, pagination.pageSize, filters, currentTenant?.id]);

  const [roleLoading, setRoleLoading] = useState(true);
  const [roleError, setRoleError] = useState(false);
  const [roleRetry, setRoleRetry] = useState(0);
  useEffect(() => {
    if (!canReadRoles) {
      setRoleLoading(false);
      setRoleError(false);
      setRbacRoles([]);
      return;
    }
    let cancelled = false;
    setRoleLoading(true);
    setRoleError(false);
    setRbacRoles([]);
    loadRoleOptions().then(items => {
      if (!cancelled) setRbacRoles(items);
    }).catch(() => {
      if (!cancelled) setRoleError(true);
    }).finally(() => {
      if (!cancelled) setRoleLoading(false);
    });
    return () => { cancelled = true; };
  }, [canReadRoles, currentTenant?.id, roleRetry]);

  const roleSelectProps = {
    showSearch: { optionFilterProp: 'label' },
    disabled: !canReadRoles || roleLoading || roleError,
    loading: roleLoading,
    placeholder: !canReadRoles ? '无权查看角色目录' : roleError ? '无法加载角色' : '请选择附加角色',
    options: rbacRoles.map(r => ({
      value: r.id, label: r.status === 'inactive' ? r.name + '（已停用）' : r.name,
      disabled: r.status === 'inactive',
    })),
    notFoundContent: '暂无匹配角色',
  };
  const roleHelp = roleError && (
    <span>角色目录加载失败，已有授权保持不变。
      <Button type="link" size="small" onClick={() => setRoleRetry(n => n + 1)}>重试</Button>
    </span>
  );

  // 创建用户
  const handleCreateUser = async (values: {
    username: string;
    email: string;
    name: string;
    department: string;
    phone: string;
    password: string;
    role: string;
    roleIds: number[];
  }) => {
    setActionLoading(true);
    try {
      const tenantId = currentTenant?.id;
      if (!tenantId) {
        message.error(t('users.messages.noTenant'));
        return;
      }
      await UserApi.createUser({
        username: values.username,
        email: values.email,
        name: values.name,
        department: values.department,
        phone: values.phone,
        password: values.password,
        tenantId: tenantId,
        role: values.role,
        roleIds: values.roleIds,
      });
      message.success(t('users.messages.createSuccess'));
      setIsCreateModalVisible(false);
      createForm.resetFields();
      loadUsers();
    } catch (error) {
      message.error(error instanceof Error ? error.message : t('users.messages.createFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 更新用户
  const handleUpdateUser = async (values: {
    username: string;
    email: string;
    name: string;
    department: string;
    phone: string;
    role: string;
    roleIds: number[];
    mspRole?: string;
  }) => {
    if (!selectedUser) return;
    setActionLoading(true);
    try {
      await UserApi.updateUser(selectedUser.id, {
        username: values.username,
        email: values.email,
        name: values.name,
        department: values.department,
        phone: values.phone,
        role: values.role,
        // 仅用户主动修改时替换附加角色，避免保存联系方式时覆盖并发授权。
        ...(editForm.isFieldTouched('roleIds') && !roleError && !roleLoading
          ? { roleIds: values.roleIds ?? [] } : {}),
        // MSP 员工身份：undefined=不动，''=清空。
        // 不传时后端保持原值；传空串表示显式解除 MSP 身份。
        ...(values.mspRole !== undefined ? { mspRole: values.mspRole } : {}),
      });
      message.success(t('users.messages.updateSuccess'));
      setIsEditModalVisible(false);
      editForm.resetFields();
      setSelectedUser(null);
      loadUsers();
    } catch (error) {
      message.error(error instanceof Error ? error.message : t('users.messages.updateFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 删除用户
  const handleDeleteUser = async (userId: number) => {
    setActionLoading(true);
    try {
      await UserApi.deleteUser(userId);
      message.success(t('users.messages.deleteSuccess'));
      loadUsers();
    } catch (error) {
      message.error(error instanceof Error ? error.message : t('users.messages.deleteFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 切换用户状态
  const handleToggleUserStatus = async (userId: number, currentStatus: boolean) => {
    setActionLoading(true);
    try {
      const newStatus = !currentStatus;
      await UserApi.changeUserStatus(userId, newStatus);
      setUsers(prev =>
        prev.map(user => (user.id === userId ? { ...user, active: newStatus } : user))
      );
      message.success(newStatus ? t('users.messages.activated') : t('users.messages.deactivated'));
      loadUsers();
    } catch (error) {
      console.error('Failed to toggle user status:', error);
      message.error(error instanceof Error ? error.message : t('users.messages.statusUpdateFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 重置密码
  const handleResetPassword = async (values: { newPassword: string }) => {
    if (!selectedUser) return;
    setActionLoading(true);
    try {
      await UserApi.resetPassword(selectedUser.id, values.newPassword);
      message.success(t('users.messages.passwordResetSuccess'));
      setIsPasswordModalVisible(false);
      passwordForm.resetFields();
      setSelectedUser(null);
    } catch (error) {
      message.error(error instanceof Error ? error.message : t('users.messages.passwordResetFailed'));
    } finally {
      setActionLoading(false);
    }
  };

  // 搜索和筛选逻辑
  const handleSearch = (value: string) => {
    setFilters(prev => ({ ...prev, search: value }));
    setPagination(prev => ({ ...prev, current: 1 }));
  };

  const handleFilterChange = (key: string, value: string) => {
    setFilters(prev => ({ ...prev, [key]: value }));
    setPagination(prev => ({ ...prev, current: 1 }));
  };

  // 表格列定义
  const columns = [
    {
      title: t('users.columns.username'),
      dataIndex: 'username',
      key: 'username',
      width: 120,
      render: (text: string, record: User) => (
        <Space>
          <Text strong>{text}</Text>
          {!record.active && <Tag color="red">{t('users.statusTag.deactivated')}</Tag>}
        </Space>
      ),
    },
    {
      title: t('users.columns.name'),
      dataIndex: 'name',
      key: 'name',
      width: 100,
    },
    {
      title: '角色',
      dataIndex: 'role',
      key: 'role',
      width: 140,
      render: (_: string, record: User) => {
        const tags = resolveRoleTags(record);
        return (
          <Space size={[4, 4]} wrap>
            {tags.map(tag => (
              <Tag
                key={tag.label}
                color={tag.primary ? 'blue' : undefined}
                variant="filled"
              >
                {tag.label}
              </Tag>
            ))}
          </Space>
        );
      },
    },
    {
      title: t('users.columns.email'),
      dataIndex: 'email',
      key: 'email',
      width: 160,
    },
    {
      title: t('users.columns.department'),
      dataIndex: 'department',
      key: 'department',
      width: 110,
    },
    {
      title: t('users.columns.phone'),
      dataIndex: 'phone',
      key: 'phone',
      width: 110,
    },
    {
      title: t('users.columns.status'),
      dataIndex: 'active',
      key: 'active',
      width: 90,
      render: (active: boolean, record: User) => (
        <Switch
          aria-label={`切换用户 ${record.name} 的启用状态`}
          checked={active}
          loading={actionLoading}
          disabled={!canWrite}
          onChange={() => {
            if (!active) return void handleToggleUserStatus(record.id, false);
            modal.confirm({
              title: `停用「${record.name}」（${record.username}）？`,
              content: '该用户将无法再登录系统。请先核对其待办任务。',
              okText: '确认停用', cancelText: '取消', okButtonProps: { danger: true },
              onOk: () => handleToggleUserStatus(record.id, true),
            });
          }}
          checkedChildren={t('users.statusTag.active')}
          unCheckedChildren={t('users.statusTag.deactivated')}
        />
      ),
    },
    {
      title: t('users.columns.createdAt'),
      dataIndex: 'createdAt',
      key: 'createdAt',
      width: 140,
      render: (text: string) => formatDateTime(text) || '-',
    },
    {
      title: t('common.action'),
      key: 'actions',
      width: 60,
      render: (_: unknown, record: User) => (
        <Dropdown
          menu={{
            items: [
              {
                key: 'edit', disabled: !canWrite,
                label: t('common.edit'),
                icon: <Edit size={16} />,
                onClick: () => {
                  setSelectedUser(record);
                  editForm.resetFields();
                  editForm.setFieldsValue({
                    ...record,
                    role: record.role || undefined,
                    roleIds: record.roleIds ?? [],
                    // MSP 员工身份：后端可能返回 undefined（未设置）。
                    mspRole: record.mspRole || undefined,
                  });
                  editForm.setFields([{ name: 'roleIds', touched: false }]);
                  setIsEditModalVisible(true);
                },
              },
              {
                key: 'password', disabled: !canWrite,
                label: t('users.actions.resetPassword'),
                icon: <Key size={16} />,
                onClick: () => {
                  setSelectedUser(record);
                  setIsPasswordModalVisible(true);
                },
              },
              {
                type: 'divider',
              },
              {
                key: 'delete', disabled: !canDelete,
                label: t('common.delete'),
                icon: <Trash2 size={16} />,
                danger: true,
                onClick: () => {
                  modal.confirm({
                    title: t('common.confirmDelete'),
                    content: t('users.confirmDeleteContent', { name: record.name }),
                    okText: t('common.confirm'),
                    cancelText: t('common.cancel'),
                    okButtonProps: { danger: true },
                    onOk: () => handleDeleteUser(record.id),
                  });
                },
              },
            ],
          }}
        >
          <Button type="text" icon={<MoreHorizontal size={16} />} aria-label={t('common.actions')} />
        </Dropdown>
      ),
    },
  ];

  return (
    <div className="space-y-6">
      {/* 页面标题和统计 */}
      <div>
        <Title level={2} style={{ margin: 0, marginBottom: token.marginXS }}>
          <Space>
            <Users style={{ color: token.colorPrimary }} />
{t('users.title')}
          </Space>
        </Title>
        <Text type="secondary">{t('users.description')}</Text>

        {/* 统计卡片：首次拉取未完成时不渲染，否则会把「还没拉到」画成「总用户数 0」 */}
        {!listLoading && !loadError && (
        <Row gutter={16} style={{ marginTop: token.marginLG }}>
          <Col span={8}>
            <Card>
              <Statistic
                title={t('users.stats.total')}
                value={stats.total}
                prefix={<Users style={{ color: token.colorPrimary }} />}
              />
            </Card>
          </Col>
          <Col span={8}>
            <Card>
              <Statistic
                title={t('users.stats.active')}
                value={stats.active}
                prefix={<UserCheck style={{ color: '#52c41a' }} />}
              />
            </Card>
          </Col>
          <Col span={8}>
            <Card>
              <Statistic
                title={t('users.stats.inactive')}
                value={stats.inactive}
                prefix={<UserX style={{ color: '#ff4d4f' }} />}
              />
            </Card>
          </Col>
        </Row>
        )}
      </div>

      {/* 操作栏 */}
      <Card>
        <Row gutter={[16, 16]} align="middle">
          <Col flex="auto">
            <Space wrap>
              <AntSearch
                placeholder={t('users.searchPlaceholder')}
                style={{ width: 280 }}
                onSearch={handleSearch}
                allowClear
              />
              <Select
                placeholder={t('users.filter.status')}
                style={{ width: 120 }}
                allowClear
                onChange={value => handleFilterChange('status', value || '')}
                options={[
                  { value: 'active', label: t('users.statusTag.active') },
                  { value: 'inactive', label: t('users.statusTag.deactivated') },
                ]}
              />
              <Select
                placeholder={t('users.filter.department')}
                style={{ width: 180 }}
                aria-label="按部门筛选"
                {...departmentProps}
                onChange={value => handleFilterChange('department', value || '')}
              />
            </Space>
          </Col>
          <Col>
            <Space>
              <Button
                type="primary"
                icon={<Plus size={16} />}
                disabled={!canWrite} onClick={() => setIsCreateModalVisible(true)}
              >
{t('users.createUser')}
              </Button>
              <Button
                icon={<Download size={16} />}
                onClick={() => {
                  // 导出用户数据
                  const exportData = users.map(user => ({
                    用户名: user.username,
                    姓名: user.name,
                    邮箱: user.email,
                    部门: user.department || '',
                    电话: user.phone || '',
                    状态: user.active ? '激活' : '禁用',
                    创建时间: user.createdAt,
                  }));
                  const headers = ['用户名', '姓名', '邮箱', '部门', '电话', '状态', '创建时间'];
                  const csvContent = [
                    headers.join(','),
                    ...exportData.map(row => headers.map(header => row[header as keyof typeof row]).join(',')),
                  ].join('\n');
                  const blob = new Blob(['\ufeff' + csvContent], {
                    type: 'text/csv;charset=utf-8;',
                  });
                  const url = URL.createObjectURL(blob);
                  const link = document.createElement('a');
                  link.href = url;
                  link.download = `${t('users.exportFilename')}_${new Date().toISOString().split('T')[0]}.csv`;
                  link.click();
                  URL.revokeObjectURL(url);
                  message.success(t('users.messages.exportSuccess'));
                }}
              >
{t('common.export')}
              </Button>
            </Space>
          </Col>
        </Row>
      </Card>

      {/* 用户表格 */}
      <Card>
        {loadError ? (
          <div role="alert" className="py-10 text-center">
            <p>{loadError}</p>
            <Button loading={listLoading} onClick={() => void loadUsers()}>重试</Button>
          </div>
        ) : users.length === 0 && !listLoading ? (
          <Empty description={t('users.empty')} image={Empty.PRESENTED_IMAGE_SIMPLE}>
            <Button type="primary" disabled={!canWrite} onClick={() => setIsCreateModalVisible(true)}>
{t('users.createFirst')}
            </Button>
          </Empty>
        ) : (
          <Table
            columns={columns}
            dataSource={users}
            rowKey="id"
            loading={listLoading}
            scroll={{ x: 980 }}
            pagination={{
              current: pagination.current,
              pageSize: pagination.pageSize,
              total: pagination.total,
              showSizeChanger: true,
              showQuickJumper: true,
              showTotal: total => t('common.totalLabel', { total: total }),
              pageSizeOptions: ['10', '20', '50', '100'],
              onChange: (page, pageSize) => {
                setPagination(prev => ({ ...prev, current: page, pageSize }));
              },
            }}
          />
        )}
      </Card>

      {/* 创建用户模态框 */}
      <Modal
        title={t('users.createUser')}
        open={isCreateModalVisible}
        onCancel={() => {
          setIsCreateModalVisible(false);
          createForm.resetFields();
        }}
        footer={null}
        width={600}
      >
        <Form form={createForm} layout="vertical" onFinish={handleCreateUser}>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="username"
                label={t('users.columns.username')}
                rules={[
                  { required: true, message: t('users.form.requiredUsername') },
                  { min: 3, message: t('users.form.minUsername') },
                ]}
              >
                <Input placeholder={t('users.form.usernamePlaceholder')} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                name="name"
                label={t('users.columns.name')}
                rules={[{ required: true, message: t('users.form.requiredName') }]}
              >
                <Input placeholder={t('users.form.namePlaceholder')} />
              </Form.Item>
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="email"
                label={t('users.columns.email')}
                rules={[
                  { required: true, message: t('users.form.requiredEmail') },
                  { type: 'email', message: t('users.form.invalidEmail') },
                ]}
              >
                <Input placeholder={t('users.form.emailPlaceholder')} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="phone" label={t('users.columns.phone')}>
                <Input placeholder={t('users.form.phonePlaceholder')} />
              </Form.Item>
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item name="department" label={t('users.columns.department')}>
                <Select placeholder={t('users.form.departmentPlaceholder')} {...departmentProps} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                name="password"
                label={t('users.form.password')}
                rules={[
                  { required: true, message: t('users.form.requiredPassword') },
                  { min: 6, message: t('users.form.minPassword') },
                ]}
              >
                <Input.Password placeholder={t('users.form.passwordPlaceholder')} />
              </Form.Item>
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="role"
                label="主角色"
                initialValue="end_user"
                // 角色分层（后端 domain/role 包）：主角色只有 Tier 1 内置 10 值；
                // 变更经理/问题经理/知识经理/CMDB管理员/服务目录管理员及 5 个 MSP
                // 角色是 Tier 2/3 叠加角色（副角色），设计上不进主角色词表。
                tooltip="主角色仅含平台内置角色。变更经理、问题经理、CMDB 管理员等专职角色属「附加角色」，请在右侧 RBAC 角色中叠加授予。"
              >
                <Select placeholder="请选择主角色" options={PRIMARY_ROLE_OPTIONS} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="roleIds" extra={roleHelp} label="附加角色（可多选）" tooltip="专职经理角色（变更/问题/知识/CMDB/服务目录）与 MSP 协作角色在此叠加授予，与主角色权限取并集。">
                <Select
                  mode="multiple"
                  allowClear
                  {...roleSelectProps}
                />
              </Form.Item>
            </Col>
          </Row>
          <Form.Item>
            <Space>
              <Button type="primary" htmlType="submit" loading={actionLoading}>
  {t('users.createUser')}
              </Button>
              <Button
                onClick={() => {
                  setIsCreateModalVisible(false);
                  createForm.resetFields();
                }}
              >
{t('common.cancel')}
              </Button>
            </Space>
          </Form.Item>
        </Form>
      </Modal>

      {/* 编辑用户模态框 */}
      <Modal
        title={t('users.editUser')}
        open={isEditModalVisible}
        onCancel={() => {
          setIsEditModalVisible(false);
          editForm.resetFields();
          setSelectedUser(null);
        }}
        footer={null}
        width={600}
      >
        <Form form={editForm} layout="vertical" onFinish={handleUpdateUser}>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="username"
                label={t('users.username')}
                rules={[{ min: 3, message: t('users.form.minUsername') }]}
              >
                <Input placeholder={t('users.form.usernamePlaceholder')} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="name" label={t('users.fullName')}>
                <Input placeholder={t('users.form.namePlaceholder')} />
              </Form.Item>
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="email"
                label={t('users.email')}
                rules={[{ type: 'email', message: t('users.form.invalidEmail') }]}
              >
                <Input placeholder={t('users.form.emailPlaceholder')} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="phone" label={t('users.phone')}>
                <Input placeholder={t('users.form.phonePlaceholder')} />
              </Form.Item>
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item name="role" label={t('users.role')}>
                <Select placeholder="不修改则留空" allowClear options={PRIMARY_ROLE_OPTIONS} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                name="mspRole"
                label="MSP 员工身份"
                tooltip="MSP 工作台（客户管理 / 客户分配）的准入身份，与上方附加角色中的「MSP管理员」不同：不设置本项则无法进入 MSP 模块。仅在 MSP 服务商租户内生效。"
              >
                <Select
                  placeholder="不修改则留空"
                  allowClear
                  options={MSP_ROLE_OPTIONS}
                />
              </Form.Item>
            </Col>
          </Row>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item name="roleIds" extra={roleHelp} label="附加角色（可多选）" tooltip="专职经理角色（变更/问题/知识/CMDB/服务目录）与 MSP 协作角色在此叠加授予，与主角色权限取并集。">
                <Select
                  mode="multiple"
                  allowClear
                  {...roleSelectProps}
                />
              </Form.Item>
            </Col>
          </Row>
          <Form.Item name="department" label={t('users.department')}>
            <Select
              placeholder={t('users.form.departmentPlaceholder')}
              {...departmentProps}
            />
          </Form.Item>
          <Form.Item>
            <Space>
              <Button type="primary" htmlType="submit" loading={actionLoading}>
{t('users.form.save')}
              </Button>
              <Button
                onClick={() => {
                  setIsEditModalVisible(false);
                  editForm.resetFields();
                  setSelectedUser(null);
                }}
              >
                {t('common.cancel')}
              </Button>
            </Space>
          </Form.Item>
        </Form>
      </Modal>

      {/* 重置密码模态框 */}
      <Modal
        title={t('users.actions.resetPassword')}
        open={isPasswordModalVisible}
        onCancel={() => {
          setIsPasswordModalVisible(false);
          passwordForm.resetFields();
          setSelectedUser(null);
        }}
        footer={null}
      >
        <Form form={passwordForm} layout="vertical" onFinish={handleResetPassword}>
          <Form.Item
            name="newPassword"
            label={t('users.form.newPassword')}
            rules={[
              { required: true, message: t('users.form.requiredNewPassword') },
              { min: 6, message: '密码至少6个字符' },
            ]}
          >
            <Input.Password placeholder={t('users.form.newPasswordPlaceholder')} />
          </Form.Item>
          <Form.Item>
            <Space>
              <Button type="primary" htmlType="submit" loading={actionLoading}>
{t('users.actions.resetPassword')}
              </Button>
              <Button
                onClick={() => {
                  setIsPasswordModalVisible(false);
                  passwordForm.resetFields();
                  setSelectedUser(null);
                }}
              >
                取消
              </Button>
            </Space>
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
};

export default UserManagement;
