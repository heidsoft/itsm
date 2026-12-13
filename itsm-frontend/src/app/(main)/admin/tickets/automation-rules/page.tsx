'use client';

import React, { useRef, useState, useEffect } from 'react';
import {
  Card,
  Table,
  Button,
  Space,
  Tag,
  Switch,
  Modal,
  Form,
  Input,
  InputNumber,
  Select,
  App,
  Popconfirm,
  Typography,
  Tooltip,
  Alert,
} from 'antd';
import { Plus, Edit, Delete, PlayCircle, PauseCircle, Settings, RefreshCw } from 'lucide-react';
import { isPermissionDeniedError } from '@/lib/api/http-client';
import type {
  AutomationRule,
  CreateAutomationRuleRequest,
} from '@/lib/api/ticket-automation-rule-api';
import {
  TicketAutomationRuleApi
} from '@/lib/api/ticket-automation-rule-api';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

const { Title, Text } = Typography;
const { TextArea } = Input;

const AutomationRulesPage: React.FC = () => {
  const { message } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.automation_rule.write);
  const loadSequence = useRef(0);
  const [rules, setRules] = useState<AutomationRule[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染空表格。
  const [listLoading, setListLoading] = useState(true);
  const [loadError, setLoadError] = useState<{ denied: boolean; detail: string } | null>(null);
  const [modalVisible, setModalVisible] = useState(false);
  const [editingRule, setEditingRule] = useState<AutomationRule | null>(null);
  // 提交中标记：Modal 的 onOk 不会自动 loading（自动 loading 是 Modal.confirm 才有的
  // 行为，见 antd Modal.js 的 handleOk —— 它只调用 onOk 后立刻 onClose）。
  // 没有这个标记时连点两次会提交两次（建两条记录 / 发两次消息）。
  const [submitBusy, setSubmitBusy] = useState(false);
  const submitLock = useRef(false);
  const [form] = Form.useForm();

  // 加载规则列表
  const loadRules = async () => {
    const sequence = ++loadSequence.current;
    setListLoading(true);
    setLoadError(null);
    try {
      const response = await TicketAutomationRuleApi.listRules();
      if (sequence === loadSequence.current) setRules(response.items);
    } catch (error) {
      if (sequence !== loadSequence.current) return;
      // 失败不能画成「暂无规则」：空表格会让用户以为系统里确实没有规则。
      setRules([]);
      setLoadError({
        denied: isPermissionDeniedError(error),
        detail: error instanceof Error ? error.message : '',
      });
    } finally {
      if (sequence === loadSequence.current) setListLoading(false);
    }
  };

  useEffect(() => {
    loadRules();
  }, []);

  // 创建规则
  const handleCreate = () => {
    setEditingRule(null);
    form.resetFields();
    form.setFieldsValue({
      name: '',
      description: '',
      priority: 1,
      isActive: true,
      conditions: [{ field: 'status', operator: 'equals', value: '' }],
      actions: [{ type: 'send_notification', config: '' }],
    });
    setModalVisible(true);
  };

  // 编辑规则
  const handleEdit = (rule: AutomationRule) => {
    setEditingRule(rule);
    form.setFieldsValue({
      name: rule.name,
      description: rule.description,
      priority: rule.priority,
      isActive: rule.isActive,
      conditions: rule.conditions.map(condition => ({
        ...condition,
        value: Array.isArray(condition.value) ? JSON.stringify(condition.value) : condition.value,
      })),
      actions: (rule.actions ?? []).map(({ type, config, ...parameters }) => ({
        type,
        config: JSON.stringify({
          ...(config && typeof config === 'object' ? config : {}),
          ...parameters,
        }),
      })),
    });
    setModalVisible(true);
  };

  // 删除规则
  const handleDelete = async (id: number) => {
    try {
      await TicketAutomationRuleApi.deleteRule(id);
      message.success('规则删除成功');
      loadRules();
    } catch (error) {
      message.error('删除失败');
    }
  };

  // 切换规则状态
  const handleToggleActive = async (rule: AutomationRule) => {
    try {
      await TicketAutomationRuleApi.updateRule(rule.id, {
        isActive: !rule.isActive,
      });
      message.success(rule.isActive ? '规则已禁用' : '规则已启用');
      loadRules();
    } catch (error) {
      message.error('操作失败');
    }
  };

  // 保存规则
  const handleSave = async () => {
    if (!canWrite || submitLock.current) return;
    submitLock.current = true;
    setSubmitBusy(true);
    try {
      const values = await form.validateFields();

      const actions: CreateAutomationRuleRequest['actions'] = [];
      for (const [index, action] of (values.actions ?? []).entries()) {
        try {
          const parameters: unknown = action.config?.trim() ? JSON.parse(action.config) : {};
          if (!parameters || typeof parameters !== 'object' || Array.isArray(parameters)) {
            throw new Error('动作参数必须是 JSON 对象');
          }
          actions.push({ ...parameters, type: action.type });
        } catch {
          message.error(`第 ${index + 1} 个动作的参数必须是 JSON 对象`);
          return;
        }
      }

      const conditions: CreateAutomationRuleRequest['conditions'] = [];
      for (const [index, condition] of (values.conditions ?? []).entries()) {
        if (condition.operator !== 'in' && condition.operator !== 'not_in') {
          conditions.push(condition);
          continue;
        }
        try {
          const list: unknown = JSON.parse(condition.value);
          if (!Array.isArray(list)) throw new Error('列表条件需要数组');
          conditions.push({ ...condition, value: list });
        } catch {
          message.error(`第 ${index + 1} 个条件的值必须是 JSON 数组`);
          return;
        }
      }

      const ruleData: CreateAutomationRuleRequest = {
        name: values.name,
        description: values.description,
        priority: values.priority ?? 1,
        isActive: values.isActive,
        conditions,
        actions,
      };

      if (editingRule) {
        await TicketAutomationRuleApi.updateRule(editingRule.id, ruleData);
        message.success('规则更新成功');
      } else {
        await TicketAutomationRuleApi.createRule(ruleData);
        message.success('规则创建成功');
      }

      setModalVisible(false);
      loadRules();
    } catch (error) {
      message.error('保存失败');
    } finally {
      submitLock.current = false;
      setSubmitBusy(false);
    }
  };

  // 表格列定义
  const columns = [
    {
      title: '规则名称',
      dataIndex: 'name',
      key: 'name',
      render: (text: string) => <span className="font-medium">{text}</span>,
    },
    {
      title: '描述',
      dataIndex: 'description',
      key: 'description',
      ellipsis: true,
      render: (text: string) => <Text type="secondary">{text || '-'}</Text>,
    },
    {
      title: '优先级',
      dataIndex: 'priority',
      key: 'priority',
      width: 100,
      render: (priority: number) => (
        <Tag color={priority >= 5 ? 'red' : priority >= 3 ? 'orange' : 'blue'}>P{priority}</Tag>
      ),
    },
    {
      title: '执行次数',
      dataIndex:'executionCount',
      key:'executionCount',
      width: 100,
      render: (count: number) => <Tag>{count || 0}</Tag>,
    },
    {
      title: '状态',
      dataIndex: 'isActive',
      key: 'isActive',
      width: 100,
      render: (active: boolean, record: AutomationRule) => (
        <Switch
          aria-label={`切换规则 ${record.name} 的启用状态`}
          checked={active}
          disabled={!canWrite}
          checkedChildren="启用"
          unCheckedChildren="禁用"
          onChange={() => handleToggleActive(record)}
        />
      ),
    },
    {
      title: '操作',
      key: 'actions',
      width: 150,
      render: (_: unknown, record: AutomationRule) => canWrite && (
        <Space>
          <Tooltip title="编辑">
            <Button aria-label="编辑" size="small" icon={<Edit size={14} />} onClick={() => handleEdit(record)} />
          </Tooltip>
          <Popconfirm
            title={`删除「${record.name}」？`}
            onConfirm={() => handleDelete(record.id)}
            okText="删除"
            okButtonProps={{ danger: true }}
            cancelText="取消"
          >
            <Tooltip title="删除">
              <Button aria-label="删除" size="small" danger icon={<Delete size={14} />} />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <div className="space-y-6">
      <Card>
        <div className="flex justify-between items-center mb-4">
          <div>
            <Title level={3} style={{ marginBottom: 4 }}>
              工单自动化规则
            </Title>
            <Text type="secondary">配置自动化规则来简化工单处理流程</Text>
          </div>
          {canWrite && !loadError && (
            <Button type="primary" icon={<Plus size={16} />} onClick={handleCreate}>
              创建规则
            </Button>
          )}
        </div>

        <Alert
          className="mb-4"
          type="info"
          showIcon
          title="条件触发自动处理工单；审批和多阶段流转请使用 BPMN 流程"
        />

        {loadError ? (
          <Alert
            type={loadError.denied ? 'warning' : 'error'}
            showIcon
            title={loadError.denied ? '没有权限查看自动化规则' : '加载自动化规则失败'}
            description={
              loadError.denied
                ? '当前角色未被授予自动化规则的读取权限。这里不是「系统里没有规则」，请联系管理员为你的角色开放规则配置权限。'
                : loadError.detail || '后端未能返回规则列表，请稍后重试。'
            }
            action={
              <Button
                size="small"
                icon={<RefreshCw size={14} />}
                onClick={loadRules}
                loading={listLoading}
              >
                重试
              </Button>
            }
          />
        ) : rules.length === 0 && !listLoading ? (
          <Alert
            type="info"
            showIcon
            title={canWrite ? "暂无自动化规则，点击上方按钮创建" : "暂无自动化规则"}
          />
        ) : (
          <Table
            columns={columns}
            dataSource={rules}
            rowKey="id"
            loading={listLoading}
            pagination={{
              pageSize: 10,
              showSizeChanger: true,
              showTotal: total => `共 ${total} 条记录`,
            }}
          />
        )}
      </Card>

      {/* 创建/编辑弹窗 */}
      <Modal
        title={editingRule ? '编辑自动化规则' : '创建自动化规则'}
        open={canWrite && modalVisible}
        confirmLoading={submitBusy}
        onOk={handleSave}
        onCancel={() => { if (!submitLock.current) setModalVisible(false); }}
        okText="保存"
        cancelText="取消"
        width={600}
      >
        <Form form={form} layout="vertical" disabled={submitBusy}>
          <Form.Item
            name="name"
            label="规则名称"
            rules={[{ required: true, message: '请输入规则名称' }]}
          >
            <Input placeholder="请输入规则名称" />
          </Form.Item>

          <Form.Item name="description" label="规则描述">
            <TextArea rows={3} placeholder="请输入规则描述" />
          </Form.Item>

          <Form.Item name="priority" label="优先级" initialValue={1} tooltip="数字越大优先级越高">
            <InputNumber min={1} max={10} />
          </Form.Item>

          <Form.Item name="isActive" label="启用状态" valuePropName="checked" initialValue={true}>
            <Switch checkedChildren="启用" unCheckedChildren="禁用" />
          </Form.Item>

          <Form.Item label="触发条件" required>
            <Form.List
              name="conditions"
              initialValue={[{ field: 'status', operator: 'equals', value: '' }]}
            >
              {(fields, { add, remove }) => (
                <>
                  {fields.map(({ key, name, ...restField }) => (
                    <Space key={key} style={{ display: 'flex', marginBottom: 8 }} align="baseline">
                      <Form.Item
                        {...restField}
                        name={[name, 'field']}
                        noStyle
                      >
                        <Select style={{ width: 120 }} placeholder="字段">
                          <Select.Option value="status">状态</Select.Option>
                          <Select.Option value="priority">优先级</Select.Option>
                          <Select.Option value="category_id">分类 ID</Select.Option>
                          <Select.Option value="department_id">部门 ID</Select.Option>
                          <Select.Option value="requester_id">申请人 ID</Select.Option>
                          <Select.Option value="assignee_id">处理人 ID</Select.Option>
                        </Select>
                      </Form.Item>
                      <Form.Item
                        {...restField}
                        name={[name, 'operator']}
                        noStyle
                      >
                        <Select style={{ width: 100 }} placeholder="操作符">
                          <Select.Option value="equals">等于</Select.Option>
                          <Select.Option value="not_equals">不等于</Select.Option>
                          <Select.Option value="contains">包含</Select.Option>
                          <Select.Option value="in">在列表中</Select.Option>
                          <Select.Option value="not_in">不在列表中</Select.Option>
                          <Select.Option value="greater_than">大于</Select.Option>
                          <Select.Option value="less_than">小于</Select.Option>
                        </Select>
                      </Form.Item>
                      <Form.Item
                        {...restField}
                        name={[name, 'value']}
                        noStyle
                      >
                        <Input placeholder="值" style={{ width: 150 }} />
                      </Form.Item>
                      <Button type="text" danger icon={<Delete size={14} />} onClick={() => remove(name)} />
                    </Space>
                  ))}
                  <Button type="dashed" onClick={() => add()} block icon={<Plus size={14} />}>
                    添加条件
                  </Button>
                </>
              )}
            </Form.List>
          </Form.Item>

          <Form.Item label="执行动作" required>
            <Form.List
              name="actions"
              initialValue={[{ type: 'send_notification', config: '' }]}
            >
              {(fields, { add, remove }) => (
                <>
                  {fields.map(({ key, name, ...restField }) => (
                    <Space key={key} style={{ display: 'flex', marginBottom: 8 }} align="baseline">
                      <Form.Item
                        {...restField}
                        name={[name, 'type']}
                        noStyle
                      >
                        <Select style={{ width: 140 }} placeholder="动作类型">
                          <Select.Option value="assign">自动分配</Select.Option>
                          <Select.Option value="send_notification">发送通知</Select.Option>
                          <Select.Option value="set_priority">设置优先级</Select.Option>
                          <Select.Option value="set_category">设置分类</Select.Option>
                          <Select.Option value="escalate">升级</Select.Option>
                          <Select.Option value="auto_assign">智能分配</Select.Option>
                        </Select>
                      </Form.Item>
                      <Form.Item
                        {...restField}
                        name={[name, 'config']}
                        noStyle
                      >
                        <Input.TextArea
                          placeholder='{"user_id": 1}'
                          style={{ width: 200 }}
                          rows={1}
                        />
                      </Form.Item>
                      <Button type="text" danger icon={<Delete size={14} />} onClick={() => remove(name)} />
                    </Space>
                  ))}
                  <Button type="dashed" onClick={() => add()} block icon={<Plus size={14} />}>
                    添加动作
                  </Button>
                </>
              )}
            </Form.List>
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
};

export default AutomationRulesPage;
