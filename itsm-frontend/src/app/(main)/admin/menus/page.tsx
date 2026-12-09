'use client';

import {
  Plus,
  Edit,
  Trash2,
  Menu as MenuIcon,
  Eye,
  EyeOff,
  Power,
  PowerOff,
  RefreshCw,
  Search,
  Link as LinkIcon,
  Hash,
} from 'lucide-react';

import React, { useEffect, useMemo, useState } from 'react';
import {
  Card,
  Table,
  Button,
  Input,
  Space,
  Typography,
  Modal,
  Form,
  Switch,
  InputNumber,
  Row,
  Col,
  Statistic,
  Tooltip,
  Popconfirm,
  Alert,
  Tag,
  App,
  Popover,
} from 'antd';
import AppSelect from '@/components/ui/AppSelect';
import type { ColumnsType } from 'antd/es/table';
import { MenuAdminAPI, notifyMenusUpdated, type MenuItem, type MenuRequest } from '@/lib/api/menu-api';
import { RoleAPI } from '@/lib/api/role-api';
import { iconMap, getIconByName } from '@/components/layout/sidebar/icons';
import { useI18n } from '@/lib/i18n';
import { buildMenuTree, selectableParentIds } from './menuTreeUtils';

const { Title, Text } = Typography;

/**
 * 菜单管理页面
 * - 树形列表展示（按 parentId 组装、sortOrder 升序）
 * - 新增 / 编辑 / 删除
 * - 启用/可见性 切换
 * - 图标选择器 + 权限码自动补全
 */
export default function MenuManagementPage() {
  const { t } = useI18n();
  const { message: antMessage } = App.useApp();
  const [menus, setMenus] = useState<MenuItem[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 「0 个菜单」的假统计卡与空表格，再被真实数据覆盖。保存/删除等动作各自有独立状态。
  const [listLoading, setListLoading] = useState(true);
  const [actionLoading, setActionLoading] = useState(false);
  const [searchText, setSearchText] = useState('');
  const [statusFilter, setStatusFilter] = useState<'all' | 'visible' | 'hidden' | 'enabled' | 'disabled'>(
    'all',
  );
  const [showModal, setShowModal] = useState(false);
  const [editing, setEditing] = useState<MenuItem | null>(null);
  const [permissionCatalog, setPermissionCatalog] = useState<{ code: string; name: string }[]>([]);
  const [iconPickerOpen, setIconPickerOpen] = useState(false);
  const [form] = Form.useForm();
  // 编辑已有菜单时，若当前权限码不在候选里（例如候选接口失败），也要把它保留在选项中，
  // 否则表单重提交会把有效码静默清成空串 → 菜单变成对所有登录用户可见。
  const watchedPermissionCode = Form.useWatch('permissionCode', form) as string | undefined;
  const iconValue = Form.useWatch('icon', form);

  // 加载列表
  const loadMenus = async () => {
    setListLoading(true);
    try {
      const res = await MenuAdminAPI.list();
      setMenus(res.items);
    } catch (err) {
      console.error('Failed to load menus', err);
      antMessage.error(t('menus.loadFailed'));
    } finally {
      setListLoading(false);
    }
  };

  useEffect(() => {
    loadMenus();
  }, []);

  // 加载权限注册表：菜单权限码只能从闭集里选，不接受自由输入。
  // 同时取中文名称——管理员在菜单表里看到裸 `ticket_type:manage` 无法判断
  // 它对应哪个功能，配置时只能靠猜；闭集仍以 code 为值，不改变提交契约。
  useEffect(() => {
    RoleAPI.getPermissionCatalog()
      .then(items => setPermissionCatalog((items || []).map(i => ({ code: i.code, name: i.name }))))
      .catch(() => setPermissionCatalog([]));
  }, []);

  const permissionNameByCode = useMemo(() => {
    const map: Record<string, string> = {};
    permissionCatalog.forEach(i => { map[i.code] = i.name; });
    return map;
  }, [permissionCatalog]);

  // 过滤后的列表（后端已按 sortOrder 升序返回整份租户菜单，树形组装时再按同口径排序）
  const filteredMenus = useMemo(() => {
    const q = searchText.trim().toLowerCase();
    return menus.filter(m => {
      if (q) {
        const hay = `${m.name} ${m.path} ${m.permissionCode ?? ''} ${m.icon ?? ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      if (statusFilter === 'visible') return m.isVisible;
      if (statusFilter === 'hidden') return !m.isVisible;
      if (statusFilter === 'enabled') return m.isEnabled;
      if (statusFilter === 'disabled') return !m.isEnabled;
      return true;
    });
  }, [menus, searchText, statusFilter]);

  // 树形表格数据（被过滤掉父级的节点提升为根，保证搜索结果可见）
  const treeMenus = useMemo(() => buildMenuTree(filteredMenus), [filteredMenus]);

  // 统计
  const stats = useMemo(() => {
    return {
      total: menus.length,
      enabled: menus.filter(m => m.isEnabled).length,
      disabled: menus.filter(m => !m.isEnabled).length,
      hidden: menus.filter(m => !m.isVisible).length,
    };
  }, [menus]);

  // 打开新建
  const openCreate = () => {
    setEditing(null);
    form.resetFields();
    form.setFieldsValue({
      sortOrder: 200,
      isVisible: true,
      isEnabled: true,
    });
    setShowModal(true);
  };

  // 打开编辑
  const openEdit = (record: MenuItem) => {
    setEditing(record);
    form.setFieldsValue({
      name: record.name,
      path: record.path,
      icon: record.icon,
      parentId: record.parentId ?? undefined,
      permissionCode: record.permissionCode ?? undefined,
      sortOrder: record.sortOrder,
      isVisible: record.isVisible,
      isEnabled: record.isEnabled,
      description: record.description,
    });
    setShowModal(true);
  };

  // 保存
  const handleSave = async () => {
    try {
      const values = await form.validateFields();
      setActionLoading(true);
      // 全量提交并用空值表达「清空」：PUT 的可选字段是指针，未传保持原值，
      // 只有显式空值才覆盖。parentId 0 = 顶级菜单，icon/permissionCode/description 空串 = 清除。
      const payload: MenuRequest = {
        name: values.name,
        path: values.path,
        icon: values.icon ?? '',
        parentId: values.parentId ?? 0,
        permissionCode: values.permissionCode ?? '',
        sortOrder: values.sortOrder ?? 0,
        isVisible: values.isVisible ?? true,
        isEnabled: values.isEnabled ?? true,
        description: values.description ?? '',
      };
      if (editing) {
        await MenuAdminAPI.update(editing.id, payload);
        antMessage.success(t('menus.updateSuccess'));
      } else {
        await MenuAdminAPI.create(payload);
        antMessage.success(t('menus.createSuccess'));
      }
      setShowModal(false);
      setEditing(null);
      form.resetFields();
      notifyMenusUpdated();
      loadMenus();
    } catch (err: unknown) {
      if (err && typeof err === 'object' && 'errorFields' in err) {
        // 表单校验错误
        return;
      }
      console.error('Save menu failed', err);
      const errMsg = err instanceof Error ? err.message : t('common.saveFailed');
      antMessage.error(errMsg);
    } finally {
      setActionLoading(false);
    }
  };

  // 删除
  const handleDelete = async (id: number) => {
    try {
      await MenuAdminAPI.remove(id);
      antMessage.success(t('menus.deleteSuccess'));
      notifyMenusUpdated();
      loadMenus();
    } catch (err: unknown) {
      console.error('Delete menu failed', err);
      antMessage.error(err instanceof Error ? err.message : t('common.deleteFailed'));
    }
  };

  // 切换启用
  const toggleEnabled = async (record: MenuItem) => {
    try {
      await MenuAdminAPI.update(record.id, { isEnabled: !record.isEnabled });
      antMessage.success(record.isEnabled ? t('menus.disabled') : t('menus.enabled'));
      notifyMenusUpdated();
      loadMenus();
    } catch (err: unknown) {
      antMessage.error(err instanceof Error ? err.message : t('common.operationFailed'));
    }
  };

  // 切换可见性
  const toggleVisible = async (record: MenuItem) => {
    try {
      await MenuAdminAPI.update(record.id, { isVisible: !record.isVisible });
      antMessage.success(record.isVisible ? t('menus.hidden') : t('menus.visible'));
      notifyMenusUpdated();
      loadMenus();
    } catch (err: unknown) {
      antMessage.error(err instanceof Error ? err.message : t('common.operationFailed'));
    }
  };

  // 父菜单候选：侧栏只渲染两级，因此只能选顶级菜单；排除自身及后代避免成环。
  // 已有子项的菜单不能再挂到别人下面，否则它的子项会变成第三级并在导航中消失。
  const parentOptions = useMemo(() => {
    const selectable = selectableParentIds(menus, editing?.id);
    return menus.filter(m => selectable.has(m.id));
  }, [menus, editing]);

  const permissionSelectOptions = useMemo(() => {
    const codes = permissionCatalog.map(p => p.code);
    if (watchedPermissionCode && !codes.includes(watchedPermissionCode)) {
      codes.push(watchedPermissionCode);
    }
    return codes.map(code => {
      const name = permissionNameByCode[code];
      return { value: code, label: name ? `${name}（${code}）` : code };
    });
  }, [permissionCatalog, permissionNameByCode, watchedPermissionCode]);

  const columns: ColumnsType<MenuItem> = [
    {
      title: t('menus.sortOrder'),
      dataIndex: 'sortOrder',
      width: 80,
      sorter: (a, b) => a.sortOrder - b.sortOrder,
      render: (v: number) => <Tag color="blue">{v}</Tag>,
    },
    {
      title: t('menus.menuName'),
      dataIndex: 'name',
      width: 160,
      render: (v: string, r) => (
        <div>
          <div className="font-medium">{v}</div>
          {r.description && (
            <div className="text-xs text-gray-500 mt-0.5">{r.description}</div>
          )}
        </div>
      ),
    },
    {
      title: t('menus.menuPath'),
      dataIndex: 'path',
      // 路由是技术标识，按共享排版契约（code-token）不得逐字符换行；
      // 给足列宽并让表格内部横向滚动，避免把整页撑宽。
      width: 200,
      render: (v: string) => (
        <code className="code-token text-xs bg-gray-100 px-1.5 py-0.5 rounded" title={v || undefined}>
          {v || '-'}
        </code>
      ),
    },
    {
      title: t('menus.icon'),
      dataIndex: 'icon',
      width: 130,
      render: (v?: string) =>
        v ? (
          <Space size={4}>
            {getIconByName(v)}
            <Tag>{v}</Tag>
          </Space>
        ) : (
          <span className="text-gray-400">-</span>
        ),
    },
    {
      title: t('menus.permissionCode'),
      dataIndex: 'permissionCode',
      width: 160,
      render: (v?: string) => {
        if (!v) return <span className="text-gray-400">{t('menus.none')}</span>;
        const name = permissionNameByCode[v];
        return (
          <Tooltip title={name ? `${name} · ${v}` : v}>
            <div className="code-token" style={{ display: 'flex', flexDirection: 'column', alignItems: 'flex-start', gap: 0 }}>
              {name ? <Text style={{ fontSize: 12, lineHeight: 1.2 }}>{name}</Text> : null}
              <Tag color="purple" style={{ marginInlineEnd: 0 }}>{v}</Tag>
            </div>
          </Tooltip>
        );
      },
      },
    {
      title: t('menus.statusColumn'),
      key: 'status',
      width: 170,
      render: (_: unknown, r) => (
        <Space size={4}>
          <Tooltip title={r.isEnabled ? t('menus.toggleDisableTooltip') : t('menus.toggleEnableTooltip')}>
            <Tag
              color={r.isEnabled ? 'green' : 'default'}
              onClick={() => toggleEnabled(r)}
              style={{ cursor: 'pointer' }}
            >
              {r.isEnabled ? t('menus.enabled') : t('menus.disabled')}
            </Tag>
          </Tooltip>
          <Tooltip title={r.isVisible ? t('menus.toggleHideTooltip') : t('menus.toggleShowTooltip')}>
            <Tag
              color={r.isVisible ? 'cyan' : 'default'}
              onClick={() => toggleVisible(r)}
              style={{ cursor: 'pointer' }}
            >
              {r.isVisible ? t('menus.visibleLabel') : t('menus.hiddenLabel')}
            </Tag>
          </Tooltip>
        </Space>
      ),
    },
    {
      title: t('menus.parentMenu'),
      dataIndex: 'parentId',
      width: 140,
      render: (v?: number | null) => {
        if (!v) return <span className="text-gray-400">-</span>;
        const parent = menus.find(m => m.id === v);
        return parent ? parent.name : <span className="text-gray-400">#{v}</span>;
      },
    },
    {
      title: t('common.actions'),
      key: 'actions',
      width: 160,
      fixed: 'right',
      render: (_: unknown, record) => (
        <Space size="small">
          <Tooltip title={t('common.edit')}>
            <Button aria-label={t('common.edit')} type="text" icon={<Edit className="w-4 h-4" />} onClick={() => openEdit(record)} />
          </Tooltip>
          <Popconfirm
            title={t('common.confirmDelete')}
            description={t('menus.deleteWarning')}
            onConfirm={() => handleDelete(record.id)}
            okText={t('common.delete')}
            cancelText={t('common.cancel')}
            okButtonProps={{ danger: true }}
          >
            <Tooltip title={t('common.delete')}>
              <Button aria-label={t('common.delete')} type="text" danger icon={<Trash2 className="w-4 h-4" />} />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <div className="space-y-6">
      <div>
        <Title level={2} className="!mb-2">
          <MenuIcon className="inline-block w-6 h-6 mr-2" />
          {t('menus.title')}
        </Title>
        <Text type="secondary">{t('menus.description')}</Text>
      </div>

      <Alert
        type="info"
        showIcon
        title={t('menus.usageTip')}
        description={
          <div>
            <div>• {t('menus.usageTipLine1')}</div>
            <div>• {t('menus.usageTipLine2')}</div>
            <div>• {t('menus.usageTipLine3')}</div>
          </div>
        }
      />

      {/* 统计卡必须门控：还没拉到数据时渲染成「0 个菜单」会被误读成「系统里没有菜单」 */}
      {!listLoading && (
        <Row gutter={[16, 16]}>
          <Col xs={12} md={6}>
            <Card>
              <Statistic
                title={t('menus.totalMenus')}
                value={stats.total}
                prefix={<Hash className="w-5 h-5" />}
              />
            </Card>
          </Col>
          <Col xs={12} md={6}>
            <Card>
              <Statistic
                title={t('menus.enabledMenus')}
                value={stats.enabled}
                prefix={<Power className="w-5 h-5" />}
                styles={{ content: { color: '#52c41a' } }}
              />
            </Card>
          </Col>
          <Col xs={12} md={6}>
            <Card>
              <Statistic
                title={t('menus.disabledMenus')}
                value={stats.disabled}
                prefix={<PowerOff className="w-5 h-5" />}
                styles={{ content: { color: '#ff4d4f' } }}
              />
            </Card>
          </Col>
          <Col xs={12} md={6}>
            <Card>
              <Statistic
                title={t('menus.hiddenMenus')}
                value={stats.hidden}
                prefix={<EyeOff className="w-5 h-5" />}
                styles={{ content: { color: '#faad14' } }}
              />
            </Card>
          </Col>
        </Row>
      )}

      <Card className="mb-4">
        <Row gutter={[16, 16]} align="middle">
          <Col xs={24} md={10} lg={8}>
            <Input
              placeholder={t('menus.searchPlaceholder')}
              prefix={<Search className="w-4 h-4 text-gray-400" />}
              value={searchText}
              onChange={e => setSearchText(e.target.value)}
              allowClear
            />
          </Col>
          <Col xs={24} md={8} lg={6}>
            <AppSelect
              value={statusFilter}
              onChange={setStatusFilter}
              options={[
                { value: 'all', label: t('menus.allStatus') },
                { value: 'visible', label: t('menus.visibleStatus') },
                { value: 'hidden', label: t('menus.hiddenStatus') },
                { value: 'enabled', label: t('menus.enabledStatus') },
                { value: 'disabled', label: t('menus.disabledStatus') },
              ]}
            />
          </Col>
          <Col xs={24} md={6} lg={10} className="text-right">
            <Space>
              <Button icon={<RefreshCw className="w-4 h-4" />} onClick={loadMenus} loading={listLoading}>
                {t('menus.refresh')}
              </Button>
              <Button type="primary" icon={<Plus className="w-4 h-4" />} onClick={openCreate}>
                {t('menus.createMenu')}
              </Button>
            </Space>
          </Col>
        </Row>
      </Card>

      <Card>
        <Table
          rowKey="id"
          loading={listLoading}
          columns={columns}
          dataSource={treeMenus}
          expandable={{ indentSize: 20 }}
          pagination={{
            showSizeChanger: true,
            showQuickJumper: true,
            showTotal: total => t('menus.totalLabel', { total }),
            pageSize: 20,
          }}
          scroll={{ x: 1220 }}
        />
      </Card>

      <Modal
        title={
          <span>
            {editing ? <Edit className="w-4 h-4 mr-2 inline-block" /> : <Plus className="w-4 h-4 mr-2 inline-block" />}
            {editing ? t('menus.editMenu') : t('menus.createMenu')}
          </span>
        }
        open={showModal}
        onOk={handleSave}
        onCancel={() => {
          setShowModal(false);
          setEditing(null);
          form.resetFields();
        }}
        confirmLoading={actionLoading}
        okText={t('common.save')}
        cancelText={t('common.cancel')}
        width={680}
      >
        {/* 不要设 preserve={false}：Modal 首次打开时字段才挂载，antd v6 会在注册阶段
            丢掉 setFieldsValue 预置的值，导致编辑弹窗所有字段（含权限码）空白。 */}
        <Form form={form} layout="vertical" className="mt-4">
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                label={t('menus.menuName')}
                name="name"
                rules={[{ required: true, message: t('common.required') }]}
              >
                <Input placeholder={t('menus.menuNamePlaceholder')} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                label={t('menus.menuPath')}
                name="path"
                rules={[
                  { required: true, message: t('menus.pathRequired', { name: '请输入路由路径' }) },
                  {
                    pattern: /^\/[\w\-./]*$/,
                    message: t('menus.pathFormatError', { name: '路径必须以 / 开头，仅支持字母、数字、- _ . /' }),
                  },
                ]}
                tooltip={t('menus.pathTooltip', { name: '前端路由地址，例如 /admin/sla-templates' })}
              >
                <Input
                  prefix={<LinkIcon className="w-4 h-4 text-gray-400" />}
                  placeholder={t('menus.pathPlaceholder', { name: '/admin/sla-templates' })}
                />
              </Form.Item>
            </Col>
          </Row>

          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                label={t('menus.icon')}
                name="icon"
                tooltip={t('menus.iconTooltip', { name: 'Lucide React 图标名，可手输或从列表选择' })}
              >
                <Input
                  placeholder={t('menus.iconPlaceholder')}
                  addonBefore={getIconByName(iconValue) ?? <MenuIcon className="w-4 h-4 text-gray-300" />}
                  addonAfter={
                    <Popover
                      title={t('menus.selectIcon')}
                      trigger="click"
                      open={iconPickerOpen}
                      onOpenChange={setIconPickerOpen}
                      content={
                        <div
                          style={{
                            width: 320,
                            maxHeight: 260,
                            overflowY: 'auto',
                            display: 'grid',
                            gridTemplateColumns: 'repeat(8, 1fr)',
                            gap: 4,
                          }}
                        >
                          {Object.keys(iconMap).map(name => (
                            <Tooltip title={name} key={name}>
                              <Button
                                type={iconValue === name ? 'primary' : 'text'}
                                size="small"
                                onClick={() => {
                                  form.setFieldsValue({ icon: name });
                                  setIconPickerOpen(false);
                                }}
                              >
                                {iconMap[name]}
                              </Button>
                            </Tooltip>
                          ))}
                        </div>
                      }
                    >
                      <span style={{ cursor: 'pointer' }}>{t('menus.selectLabel')}</span>
                    </Popover>
                  }
                />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                label={t('menus.sortOrder')}
                name="sortOrder"
                rules={[{ required: true, message: t('menus.sortOrderRequired', { name: '请输入排序号' }) }]}
              >
                <InputNumber min={0} max={9999} style={{ width: '100%' }} />
              </Form.Item>
            </Col>
          </Row>

          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                label={t('menus.permissionCode')}
                name="permissionCode"
                tooltip={t('menus.permissionCodeTooltip', { name: '菜单关联的权限码，留空则对所有登录用户可见' })}
              >
                <AppSelect
                  options={permissionSelectOptions}
                  allowClear
                  placeholder={t('menus.permissionCodePlaceholder')}
                />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item label={t('menus.parentMenu')} name="parentId" tooltip={t('menus.parentMenuTooltip', { name: '二级菜单需指定父菜单' })}>
                <AppSelect allowClear placeholder={t('menus.topLevelMenu')}
                options={parentOptions.map(p => ({ value: p.id, label: p.name }))}
              />
              </Form.Item>
            </Col>
          </Row>

          <Form.Item label={t('common.description')} name="description">
            <Input.TextArea rows={2} maxLength={200} showCount placeholder={t('menus.descriptionPlaceholder')} />
          </Form.Item>

          <Row gutter={16}>
            <Col span={12}>
              <Form.Item label={t('menus.isEnabled')} name="isEnabled" valuePropName="checked">
                <Switch checkedChildren={t('menus.enabled')} unCheckedChildren={t('menus.disabled')} />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item label={t('menus.isVisible')} name="isVisible" valuePropName="checked">
                <Switch
                  checkedChildren={<><Eye className="w-3 h-3 mr-1 inline-block" />{t('menus.showLabel')}</>}
                  unCheckedChildren={<><EyeOff className="w-3 h-3 mr-1 inline-block" />{t('menus.hideLabel')}</>}
                />
              </Form.Item>
            </Col>
          </Row>
        </Form>
      </Modal>
    </div>
  );
}
