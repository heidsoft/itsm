'use client';

import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Alert,
  AutoComplete,
  Button,
  Card,
  Col,
  Empty,
  Form,
  Input,
  InputNumber,
  Modal,
  Row,
  Select,
  Space,
  Steps,
  Table,
  Tag,
  Typography,
  App,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import dayjs from 'dayjs';
import { GitBranch, Pencil, Plus, RefreshCw, Search } from 'lucide-react';
import type { DomainConfig, EffectiveConfig, EffectiveFieldSource } from '@/lib/api/domain-config-api';
import { DomainConfigApi } from '@/lib/api/domain-config-api';
import { httpClient } from '@/lib/api/http-client';
import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';
import { teamService } from '@/lib/services/team-service';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

const { Title, Text } = Typography;

interface ScopeOption {
  id: number;
  name: string;
}

interface FieldSourceRow extends EffectiveFieldSource {
  field: string;
}

/** 后端部门/团队目录按页返回；100 是后端单页上限，避免只取到默认第一页 10 条。 */
async function loadDepartmentOptions(): Promise<ScopeOption[]> {
  const list = await httpClient.get<ScopeOption[]>('/api/v1/departments', {
    page: 1,
    pageSize: BACKEND_MAX_PAGE_SIZE,
  });
  return (list || []).map(item => ({ id: item.id, name: item.name }));
}

export default function ConfigInheritancePage() {
  const { message } = App.useApp();
  // 读写不同码：列表与 effective 读取是 bpmn:read，保存是 bpmn:write
  // （handlers/bpmn/process_trigger.go 的 /domain-configs 组）。本菜单的准入码
  // 取 bpmn:read，所以只读角色（change_manager / audit_admin 等）能进页面，
  // 保存会被后端 403。页面按真实写码收敛「新增配置」入口。
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.bpmn.write);
  // 部门/团队目录是另外两个权限域：只有 bpmn:read 的角色不该因此触发 403。
  // 无读权限时退回手填 ID，而不是悄悄少一个筛选项。
  const canReadDepartments = hasPermission(PERM.department.read);
  const canReadTeams = hasPermission(PERM.team.read);

  const [configs, setConfigs] = useState<DomainConfig[]>([]);
  const [effectiveConfig, setEffectiveConfig] = useState<EffectiveConfig | null>(null);
  const fieldSourceRows = useMemo<FieldSourceRow[]>(() => {
    if (!effectiveConfig?.fieldSources) return [];
    return Object.entries(effectiveConfig.fieldSources).map(([field, source]) => ({ field, ...source }));
  }, [effectiveConfig]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 空表格，再被真实数据覆盖。
  const [listLoading, setListLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewed, setPreviewed] = useState(false);
  const [modalOpen, setModalOpen] = useState(false);
  const [editing, setEditing] = useState<DomainConfig | null>(null);
  // 提交中标记：Modal 的 onOk 不会自动 loading（自动 loading 是 Modal.confirm 才有的
  // 行为，见 antd Modal.js 的 handleOk —— 它只调用 onOk 后立刻 onClose）。
  // 没有这个标记时连点两次会提交两次（建两条记录 / 发两次消息）。
  const [submitBusy, setSubmitBusy] = useState(false);
  const [form] = Form.useForm();
  const [previewForm] = Form.useForm();

  const [departments, setDepartments] = useState<ScopeOption[]>([]);
  const [teams, setTeams] = useState<ScopeOption[]>([]);
  const [scopeOptionsLoading, setScopeOptionsLoading] = useState(false);
  const [teamListTruncated, setTeamListTruncated] = useState(false);

  const [typeFilter, setTypeFilter] = useState<string>('all');
  const [keyword, setKeyword] = useState('');

  const loadConfigs = useCallback(async () => {
    setListLoading(true);
    try {
      const data = await DomainConfigApi.list();
      setConfigs(data);
      setLoadError(null);
    } catch (error) {
      setLoadError(error instanceof Error ? error.message : '加载配置失败');
    } finally {
      setListLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadConfigs();
  }, [loadConfigs]);

  useEffect(() => {
    if (!canReadDepartments && !canReadTeams) return;
    let alive = true;
    setScopeOptionsLoading(true);
    const tasks: Promise<void>[] = [];
    if (canReadDepartments) {
      tasks.push(
        loadDepartmentOptions()
          .then(list => {
            if (alive) setDepartments(list);
          })
          .catch(() => {
            // 目录加载失败不阻塞配置管理：表单退回手填 ID。
            if (alive) setDepartments([]);
          })
      );
    }
    if (canReadTeams) {
      tasks.push(
        teamService
          .listTeams({ page: 1, pageSize: BACKEND_MAX_PAGE_SIZE })
          .then(result => {
            if (!alive) return;
            setTeams(result.items.map(team => ({ id: team.id, name: team.name })));
            setTeamListTruncated(result.total > result.items.length);
          })
          .catch(() => {
            if (alive) setTeams([]);
          })
      );
    }
    void Promise.all(tasks).finally(() => {
      if (alive) setScopeOptionsLoading(false);
    });
    return () => {
      alive = false;
    };
  }, [canReadDepartments, canReadTeams]);

  const departmentName = useMemo(() => {
    const map = new Map(departments.map(item => [item.id, item.name]));
    return (id: number) => map.get(id) ?? `#${id}`;
  }, [departments]);

  const teamName = useMemo(() => {
    const map = new Map(teams.map(item => [item.id, item.name]));
    return (id: number) => map.get(id) ?? `#${id}`;
  }, [teams]);

  const typeOptions = useMemo(() => {
    const types = Array.from(new Set(configs.map(config => config.configType).filter(Boolean))).sort();
    return types.map(type => ({ value: type, label: type }));
  }, [configs]);

  const visibleConfigs = useMemo(() => {
    const needle = keyword.trim().toLowerCase();
    return configs.filter(config => {
      if (typeFilter !== 'all' && config.configType !== typeFilter) return false;
      if (!needle) return true;
      return `${config.configKey} ${config.description ?? ''}`.toLowerCase().includes(needle);
    });
  }, [configs, typeFilter, keyword]);

  const openCreate = () => {
    setEditing(null);
    form.resetFields();
    form.setFieldsValue({
      inheritMode: 'override',
      configValue: '{\n  \n}',
      departmentId: undefined,
      teamId: undefined,
    });
    setModalOpen(true);
  };

  const openEdit = (record: DomainConfig) => {
    setEditing(record);
    form.setFieldsValue({
      configType: record.configType,
      configKey: record.configKey,
      departmentId: record.departmentId > 0 ? record.departmentId : undefined,
      teamId: record.teamId > 0 ? record.teamId : undefined,
      inheritMode: record.inheritMode,
      description: record.description ?? '',
      configValue: JSON.stringify(record.configValue ?? {}, null, 2),
    });
    setModalOpen(true);
  };

  const handleSave = async () => {
    if (submitBusy) return;
    let values: Record<string, unknown>;
    try {
      values = await form.validateFields();
    } catch {
      // 表单校验失败已由字段下方红字提示，不再弹「保存失败」盖住原因。
      return;
    }
    setSubmitBusy(true);
    try {
      await DomainConfigApi.save({
        configType: values.configType as string,
        configKey: values.configKey as string,
        configValue: parseJSONObject(values.configValue as string),
        inheritMode: values.inheritMode as DomainConfig['inheritMode'],
        departmentId: (values.departmentId as number | undefined) ?? 0,
        teamId: (values.teamId as number | undefined) ?? 0,
        description: (values.description as string | undefined) ?? '',
      });
      message.success(editing ? '配置已更新' : '配置已保存');
      setModalOpen(false);
      setEditing(null);
      form.resetFields();
      void loadConfigs();
    } catch (error) {
      message.error(error instanceof Error ? error.message : '保存配置失败');
    } finally {
      setSubmitBusy(false);
    }
  };

  const handlePreview = async () => {
    let values: Record<string, unknown>;
    try {
      values = await previewForm.validateFields();
    } catch {
      return;
    }
    setPreviewLoading(true);
    setEffectiveConfig(null);
    setPreviewed(false);
    try {
      const data = await DomainConfigApi.getEffective({
        configType: values.configType as string,
        configKey: values.configKey as string,
        departmentId: (values.departmentId as number | undefined) ?? 0,
        teamId: (values.teamId as number | undefined) ?? 0,
      });
      setEffectiveConfig(data);
      setPreviewed(true);
    } catch (error) {
      message.error(error instanceof Error ? error.message : '解析有效配置失败');
    } finally {
      setPreviewLoading(false);
    }
  };

  const previewRow = (record: DomainConfig) => {
    previewForm.setFieldsValue({
      configType: record.configType,
      configKey: record.configKey,
      departmentId: record.departmentId > 0 ? record.departmentId : undefined,
      teamId: record.teamId > 0 ? record.teamId : undefined,
    });
    void handlePreview();
  };

  const scopeFilterEnabled = canReadDepartments || canReadTeams;

  const renderScopeFields = () => (
    <Row gutter={16}>
      <Col span={12}>
        {canReadDepartments && departments.length > 0 ? (
          <Form.Item name="departmentId" label="部门">
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              loading={scopeOptionsLoading}
              placeholder="不限（租户级）"
              options={departments.map(item => ({ value: item.id, label: item.name }))}
            />
          </Form.Item>
        ) : (
          <Form.Item
            name="departmentId"
            label="部门ID"
            tooltip="当前角色没有部门目录读权限，只能手填 ID；0 表示不限"
          >
            <InputNumber min={0} style={{ width: '100%' }} placeholder="0 表示不限" />
          </Form.Item>
        )}
      </Col>
      <Col span={12}>
        {canReadTeams && teams.length > 0 ? (
          <Form.Item
            name="teamId"
            label="团队"
            tooltip={teamListTruncated ? '团队超过 100 个，这里只列出前 100 个；其余请手填 ID' : undefined}
          >
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              loading={scopeOptionsLoading}
              placeholder="不限（部门/租户级）"
              options={teams.map(item => ({ value: item.id, label: item.name }))}
            />
          </Form.Item>
        ) : (
          <Form.Item
            name="teamId"
            label="团队ID"
            tooltip="当前角色没有团队目录读权限，只能手填 ID；0 表示不限"
          >
            <InputNumber min={0} style={{ width: '100%' }} placeholder="0 表示不限" />
          </Form.Item>
        )}
      </Col>
    </Row>
  );

  const fieldSourceColumns: ColumnsType<FieldSourceRow> = [
    { title: '字段', dataIndex: 'field', key: 'field', width: 140 },
    {
      title: '生效值',
      key: 'value',
      width: 120,
      render: (_, record) => (
        <Text code>{typeof record.value === 'string' ? record.value : JSON.stringify(record.value)}</Text>
      ),
    },
    {
      title: '来源',
      key: 'source',
      width: 190,
      render: (_, record) => `${record.sourceScope} · 配置#${record.sourceConfigId} · v${record.sourceVersion}`,
    },
    {
      title: '继承/覆盖',
      key: 'flags',
      width: 150,
      render: (_, record) => (
        <Space size={4}>
          <Tag color={record.inherited ? 'default' : 'blue'}>{record.inherited ? '继承' : '本层提供'}</Tag>
          {record.overridden && <Tag color="red">已覆盖上级</Tag>}
        </Space>
      ),
    },
    {
      title: '继承路径',
      key: 'inheritancePath',
      render: (_, record) => record.inheritancePath.join(' → '),
    },
  ];

  const columns: ColumnsType<DomainConfig> = [
    {
      title: '配置类型',
      dataIndex: 'configType',
      key: 'configType',
      width: 180,
      render: value => <Tag color="blue">{value}</Tag>,
    },
    {
      title: '配置键',
      dataIndex: 'configKey',
      key: 'configKey',
      ellipsis: true,
    },
    {
      title: '作用域',
      key: 'scope',
      width: 160,
      render: (_, record) => {
        if (record.teamId > 0) return <Tag color="purple">团队 · {teamName(record.teamId)}</Tag>;
        if (record.departmentId > 0) return <Tag color="geekblue">部门 · {departmentName(record.departmentId)}</Tag>;
        if (record.tenantId > 0) return <Tag color="green">租户</Tag>;
        return <Tag>全局</Tag>;
      },
    },
    {
      title: '继承模式',
      dataIndex: 'inheritMode',
      key: 'inheritMode',
      width: 100,
      render: value => {
        const color = value === 'override' ? 'red' : value === 'extend' ? 'gold' : 'default';
        return <Tag color={color}>{value}</Tag>;
      },
    },
    {
      title: '版本',
      dataIndex: 'version',
      key: 'version',
      width: 80,
    },
    {
      title: '描述',
      dataIndex: 'description',
      key: 'description',
      ellipsis: true,
    },
    {
      title: '更新时间',
      dataIndex: 'updatedAt',
      key: 'updatedAt',
      width: 160,
      render: (value?: string) => (value ? dayjs(value).format('YYYY-MM-DD HH:mm') : '—'),
    },
    {
      title: '操作',
      key: 'actions',
      width: 140,
      render: (_, record) => (
        <Space size={0}>
          <Button type="link" size="small" onClick={() => previewRow(record)}>
            预览生效
          </Button>
          {canWrite && (
            <Button
              type="link"
              size="small"
              icon={<Pencil size={13} />}
              onClick={() => openEdit(record)}
            >
              编辑
            </Button>
          )}
        </Space>
      ),
    },
  ];

  const chainItems = useMemo(
    () => [
      { title: '全局', description: '对所有租户生效' },
      { title: '租户', description: '当前租户' },
      { title: '部门', description: '部门祖先链' },
      { title: '团队', description: '团队覆盖' },
    ],
    []
  );

  const hasFilters = typeFilter !== 'all' || keyword.trim().length > 0;

  return (
    <div className="space-y-6">
      <div>
        <Title level={2} className="!mb-2">
          <GitBranch className="mr-2" />
          配置继承
        </Title>
        <Text type="secondary">查看全局 → 租户 → 部门 → 团队 的配置继承与最终生效结果</Text>
      </div>

      <Row gutter={[16, 16]}>
        <Col xs={24} lg={16}>
          <Card
            title="配置列表"
            extra={
              <Space>
                {canWrite && (
                  <Button type="primary" icon={<Plus size={16} />} onClick={openCreate}>
                    新增配置
                  </Button>
                )}
                <Button icon={<RefreshCw size={16} />} onClick={() => void loadConfigs()} loading={listLoading}>
                  刷新
                </Button>
              </Space>
            }
          >
            <Space wrap className="mb-4">
              <Select
                value={typeFilter}
                onChange={setTypeFilter}
                style={{ width: 200 }}
                options={[{ value: 'all', label: '全部类型' }, ...typeOptions]}
              />
              <Input
                allowClear
                prefix={<Search size={14} />}
                placeholder="按配置键或描述搜索"
                style={{ width: 240 }}
                value={keyword}
                onChange={event => setKeyword(event.target.value)}
              />
              {hasFilters && (
                <Button
                  type="link"
                  onClick={() => {
                    setTypeFilter('all');
                    setKeyword('');
                  }}
                >
                  清空条件
                </Button>
              )}
            </Space>

            {loadError && (
              <Alert
                className="mb-4"
                type="error"
                showIcon
                title="配置列表加载失败"
                description={loadError}
                action={
                  <Button size="small" onClick={() => void loadConfigs()}>
                    重试
                  </Button>
                }
              />
            )}

            <Table
              columns={columns}
              dataSource={visibleConfigs}
              rowKey="id"
              loading={listLoading}
              size="small"
              scroll={{ x: 980 }}
              pagination={{ pageSize: 10, hideOnSinglePage: true }}
              locale={{
                emptyText: loadError ? (
                  <Text type="secondary">加载失败，见上方提示</Text>
                ) : configs.length === 0 ? (
                  canWrite ? (
                    <Empty description="还没有任何层级配置">
                      <Button type="primary" onClick={openCreate}>
                        新增第一条配置
                      </Button>
                    </Empty>
                  ) : (
                    <Empty description="还没有任何层级配置" />
                  )
                ) : (
                  <Empty description="没有符合筛选条件的配置" />
                ),
              }}
            />
          </Card>
        </Col>

        <Col xs={24} lg={8}>
          <Card title="继承链" style={{ marginBottom: 16 }}>
            <Steps orientation="vertical" size="small" current={3} items={chainItems} />
            {!scopeFilterEnabled && (
              <Text type="secondary" style={{ fontSize: 12 }}>
                当前角色没有部门/团队目录读权限，作用域只能按 ID 填写与显示。
              </Text>
            )}
          </Card>

          <Card title="有效配置预览">
            <Form form={previewForm} layout="vertical">
              <Form.Item name="configType" label="配置类型" rules={[{ required: true, message: '请输入配置类型' }]}>
                <AutoComplete
                  options={typeOptions}
                  placeholder="process_binding / approval_workflow / sla_rule"
                  filterOption={(input, option) =>
                    String(option?.value ?? '').toLowerCase().includes(input.toLowerCase())
                  }
                />
              </Form.Item>
              <Form.Item name="configKey" label="配置键" rules={[{ required: true, message: '请输入配置键' }]}>
                <Input placeholder="default_sla" />
              </Form.Item>
              {renderScopeFields()}
              <Button block type="primary" icon={<Search size={16} />} loading={previewLoading} onClick={() => void handlePreview()}>
                解析有效配置
              </Button>
            </Form>

            {effectiveConfig && (
              <Alert
                style={{ marginTop: 16 }}
                type="success"
                title={`来源：${effectiveConfig.source} / 模式：${effectiveConfig.inheritMode} / 版本：${effectiveConfig.version}`}
                description={<pre style={{ margin: 0, maxHeight: 320, overflow: 'auto' }}>{JSON.stringify(effectiveConfig.value, null, 2)}</pre>}
              />
            )}
            {effectiveConfig && fieldSourceRows.length > 0 && (
              <div style={{ marginTop: 12 }}>
                <Text strong>字段来源</Text>
                <Table<FieldSourceRow>
                  style={{ marginTop: 8 }}
                  size="small"
                  rowKey="field"
                  pagination={false}
                  dataSource={fieldSourceRows}
                  columns={fieldSourceColumns}
                  scroll={{ x: 620 }}
                />
              </div>
            )}
            {previewed && !effectiveConfig && !previewLoading && (
              <Alert
                style={{ marginTop: 16 }}
                type="info"
                showIcon
                title="全链路未命中配置"
                description="全局 → 租户 → 部门 → 团队 各层级均未定义该配置，运行时使用代码默认值。"
              />
            )}
          </Card>
        </Col>
      </Row>

      <Modal
        title={editing ? `编辑配置 · ${editing.configKey}` : '新增/更新配置'}
        open={modalOpen}
        onCancel={() => {
          setModalOpen(false);
          setEditing(null);
          form.resetFields();
        }}
        confirmLoading={submitBusy}
        okText={editing ? '保存修改' : '保存'}
        onOk={() => void handleSave()}
        width={720}
      >
        <Form form={form} layout="vertical">
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                name="configType"
                label="配置类型"
                rules={[{ required: true, message: '请输入配置类型' }]}
                tooltip={editing ? '作用域 + 类型 + 键唯一确定一条配置，编辑时不可修改' : undefined}
              >
                <AutoComplete
                  disabled={!!editing}
                  options={typeOptions}
                  placeholder="例如 process_binding"
                  filterOption={(input, option) =>
                    String(option?.value ?? '').toLowerCase().includes(input.toLowerCase())
                  }
                />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                name="configKey"
                label="配置键"
                rules={[{ required: true, message: '请输入配置键' }]}
                tooltip={editing ? '作用域 + 类型 + 键唯一确定一条配置，编辑时不可修改' : undefined}
              >
                <Input disabled={!!editing} placeholder="例如 default_sla" />
              </Form.Item>
            </Col>
          </Row>
          {renderScopeFields()}
          <Form.Item name="inheritMode" label="继承模式" initialValue="override">
            <Select
              options={[
                { value: 'inherit', label: 'inherit（跳过本层，沿用父级）' },
                { value: 'override', label: 'override（覆盖父级，可独立生效）' },
                { value: 'extend', label: 'extend（在父级基础上扩展）' },
              ]}
            />
          </Form.Item>
          <Form.Item name="description" label="描述">
            <Input placeholder="这条配置为什么存在、影响哪些流程" />
          </Form.Item>
          <Form.Item
            name="configValue"
            label="配置值 JSON"
            rules={[
              { required: true, message: '请输入 JSON 配置' },
              {
                validator: async (_rule, value?: string) => {
                  parseJSONObject(value ?? '');
                },
              },
            ]}
            validateTrigger={['onBlur', 'onSubmit']}
            extra="必须是 JSON 对象（不能是数组或标量）。保存后会立即进入继承链，可用右侧「有效配置预览」核对。"
          >
            <Input.TextArea rows={8} spellCheck={false} style={{ fontFamily: 'var(--font-mono, monospace)' }} />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}

function parseJSONObject(value: string): Record<string, unknown> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(value || '{}');
  } catch {
    throw new Error('配置值不是合法 JSON，请检查括号、引号与逗号');
  }
  if (!parsed || Array.isArray(parsed) || typeof parsed !== 'object') {
    throw new Error('配置值必须是 JSON 对象');
  }
  return parsed as Record<string, unknown>;
}
