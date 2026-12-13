'use client';

import React, { useRef, useState, useEffect } from 'react';
import Link from 'next/link';
import {
  Card,
  Switch,
  Table,
  Button,
  Input,
  Select,
  Modal,
  Form,
  Tag,
  Space,
  Tooltip,
  Row,
  Col,
  Typography,
  Statistic,
  App,
  Alert,
  Popconfirm,
} from 'antd';
import {
  Trash2,
  Copy,
  PlayCircle,
  RefreshCw,
  Users,
  CheckCircle,
} from 'lucide-react';
import type { AutomationRule } from '@/lib/api/ticket-automation-rule-api';
import { TicketAutomationRuleApi } from '@/lib/api/ticket-automation-rule-api';
import { isPermissionDeniedError } from '@/lib/api/http-client';
import { useI18n } from '@/lib/i18n';
import { formatDateTime } from '@/lib/formatters';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

const { Title, Text } = Typography;
const WorkflowAutomationPage = () => {
  const { message } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.automation_rule.write);
  const loadSequence = useRef(0);
  const { t } = useI18n();
  const [rules, setRules] = useState<AutomationRule[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 「0 条规则」的假空态，再被真实数据覆盖。页面上的动作（测试规则等）有独立状态，不共用它。
  const [listLoading, setListLoading] = useState(true);
  const [loadError, setLoadError] = useState<{ denied: boolean; detail: string } | null>(null);
  // 测试规则弹窗（2026-10-14 接线：后端 POST /tickets/automation-rules/:id/test 早已存在）
  const [testModalOpen, setTestModalOpen] = useState(false);
  const [testRuleId, setTestRuleId] = useState<number | null>(null);
  const [testTicketId, setTestTicketId] = useState<string>('');
  const [testResult, setTestResult] = useState<{
    matched: boolean;
    actions?: string[];
    reason?: string;
    error?: string;
  } | null>(null);
  const [testing, setTesting] = useState(false);

  const openTestModal = (ruleId?: number) => {
    setTestRuleId(ruleId ?? null);
    setTestTicketId('');
    setTestResult(null);
    setTestModalOpen(true);
  };

  const runRuleTest = async () => {
    if (!canWrite || testing) return;
    if (!testRuleId) {
      message.warning('请选择要测试的规则');
      return;
    }
    const ticketId = Number(testTicketId);
    if (!Number.isSafeInteger(ticketId) || ticketId <= 0) {
      message.warning('请输入有效的正整数工单 ID');
      return;
    }
    setTesting(true);
    setTestResult(null);
    try {
      const result = await TicketAutomationRuleApi.testRule({
        ruleId: testRuleId,
        ticketId,
      });
      setTestResult(result);
    } catch (e: any) {
      message.error('测试失败：' + (e?.message || '未知错误'));
    } finally {
      setTesting(false);
    }
  };

  // 复制规则：以「副本」名重建一条（后端无 clone 端点，创建是最小可靠语义）
  const handleCopyRule = async (record: AutomationRule) => {
    try {
      await TicketAutomationRuleApi.createRule({
        name: `${record.name} 副本`,
        description: record.description,
        priority: record.priority,
        conditions: record.conditions,
        actions: record.actions,
        isActive: false,
      });
      message.success('已复制为「' + record.name + ' 副本」（默认停用，请检查后启用）');
      loadRules();
    } catch (e: any) {
      message.error('复制失败：' + (e?.message || '未知错误'));
    }
  };

  useEffect(() => {
    loadRules();
  }, []);

  const loadRules = async () => {
    const sequence = ++loadSequence.current;
    setListLoading(true);
    setLoadError(null);
    try {
      const response = await TicketAutomationRuleApi.listRules();
      if (sequence === loadSequence.current) setRules(response.items);
    } catch (error) {
      if (sequence !== loadSequence.current) return;
      // 失败不能画成「0 条规则」：统计卡加空表格会让用户以为系统里确实没有规则。
      setRules([]);
      setLoadError({
        denied: isPermissionDeniedError(error),
        detail: error instanceof Error ? error.message : '',
      });
    } finally {
      if (sequence === loadSequence.current) setListLoading(false);
    }
  };

  const handleDeleteRule = async (id: number) => {
    try {
      await TicketAutomationRuleApi.deleteRule(id);
      message.success(t('common.ruleDeleted'));
      loadRules();
    } catch (error) {
      message.error(t('common.deleteFailed'));
    }
  };

  const handleToggleRule = async (rule: AutomationRule) => {
    try {
      await TicketAutomationRuleApi.updateRule(rule.id, { isActive: !rule.isActive });
      message.success(rule.isActive ? t('common.ruleDisabled') : t('common.ruleEnabled'));
      loadRules();
    } catch (error) {
      message.error(t('common.operationFailed'));
    }
  };

  const columns = [
    {
      title: '规则名称',
      dataIndex: 'name',
      key: 'name',
      render: (name: string, record: AutomationRule) => (
        <div>
          <div className='font-medium'>{name}</div>
          <div className='text-sm text-gray-500'>{record.description}</div>
        </div>
      ),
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
      title: '状态',
      dataIndex: 'isActive',
      key: 'isActive',
      width: 100,
      render: (isActive: boolean, record: AutomationRule) => (
        <Switch aria-label={`切换规则 ${record.name} 的启用状态`} checked={isActive} disabled={!canWrite} onChange={() => handleToggleRule(record)} size='small' />
      ),
    },
    {
      title: '创建时间',
      dataIndex: 'createdAt',
      key: 'createdAt',
      width: 150,
      render: (date: string) => (
        <div className='text-sm'>{formatDateTime(date)}</div>
      ),
    },
    {
      title: '操作',
      key: 'action',
      width: 150,
      render: (_: unknown, record: AutomationRule) => canWrite && (
        <Space>
          <Tooltip title='复制'>
            <Button
              aria-label="复制"
              type='text'
              icon={<Copy className='w-4 h-4' />}
              onClick={() => handleCopyRule(record)}
            />
          </Tooltip>
          <Popconfirm
            title={`删除「${record.name}」？`}
            description='删除后规则将立即停止执行，且无法恢复。'
            okText='删除'
            okButtonProps={{ danger: true }}
            cancelText='取消'
            onConfirm={() => handleDeleteRule(record.id)}
          >
            <Tooltip title='删除'>
              <Button aria-label="删除" type='text' danger icon={<Trash2 className='w-4 h-4' />} />
            </Tooltip>
          </Popconfirm>
        </Space>
      ),
    },
  ];

  return (
    <div className='p-6'>
      {/* 页面头部 */}
      <div className='mb-6'>
        <h1 className='text-2xl font-bold text-gray-900'>工单自动化与试运行</h1>
        <p className='text-gray-600 mt-1'>查看工单自动化规则并用真实工单验证匹配结果</p>
      </div>
      {/* 全局设置 */}
      <Card className='rounded-lg shadow-sm border border-gray-200 mb-6'>
        <Row gutter={[16, 16]} align='middle'>
          <Col xs={24} sm={12}>
            <div>
              <Title level={5} className='!mb-1'>
                规则操作
              </Title>
              <Text type='secondary'>规则的启停请在各行操作，批量启停暂未提供</Text>
            </div>
          </Col>
          <Col xs={24} sm={12}>
            <Space>
              <Button icon={<RefreshCw className='w-4 h-4' />} onClick={loadRules}>
                刷新
              </Button>
              {canWrite && !loadError && (
                <Button icon={<PlayCircle className='w-4 h-4' />} type='primary' onClick={() => openTestModal()}>
                  测试规则
                </Button>
              )}
            </Space>
          </Col>
        </Row>
      </Card>

      {/* 加载失败/无权限时不渲染统计卡与表格：0 条规则和「看不到规则」是两回事 */}
      {loadError ? (
        <Alert
          type={loadError.denied ? 'warning' : 'error'}
          showIcon
          title={loadError.denied ? '没有权限查看自动化规则' : t('common.loadRulesFailed')}
          description={
            loadError.denied
              ? '当前角色未被授予自动化规则的读取权限。这里不是「系统里没有规则」，请联系管理员为你的角色开放规则配置权限。'
              : loadError.detail || '后端未能返回规则列表，请稍后重试。'
          }
          action={
            <Button
              size='small'
              icon={<RefreshCw className='w-4 h-4' />}
              onClick={loadRules}
              loading={listLoading}
            >
              重试
            </Button>
          }
        />
      ) : (
        <>
          {/* 统计信息：首次拉取未完成时不渲染，否则会把「还没拉到」画成「0 条规则」 */}
          {!listLoading && (
            <Row gutter={[16, 16]} className='mb-6'>
              <Col xs={24} sm={12} lg={6}>
                <Card className='rounded-lg shadow-sm border border-gray-200'>
                  <Statistic
                    title='规则总数'
                    value={rules.length}
                    prefix={<Users className='w-5 h-5' />}
                    styles={{ content: { color: '#1890ff' } }}
                  />
                </Card>
              </Col>
              <Col xs={24} sm={12} lg={6}>
                <Card className='rounded-lg shadow-sm border border-gray-200'>
                  <Statistic
                    title='活跃规则'
                    value={rules.filter(r => r.isActive).length}
                    prefix={<CheckCircle className='w-5 h-5' />}
                    styles={{ content: { color: '#52c41a' } }}
                  />
                </Card>
              </Col>
            </Row>
          )}

          {/* 规则管理 */}
          <Card className='rounded-lg shadow-sm border border-gray-200'>
            <div className='flex items-center justify-between mb-4'>
              <Title level={5}>自动化规则</Title>
              {canWrite && (
                <Link href="/admin/tickets/automation-rules">配置规则</Link>
              )}
            </div>
            <Table
              columns={columns}
              dataSource={rules}
              rowKey="id"
              loading={listLoading}
              pagination={false}
            />
          </Card>
        </>
      )}

      {/* 测试规则弹窗：选规则 + 填工单 ID，走后端 /tickets/automation-rules/:id/test */}
      <Modal
        title="测试自动化规则"
        open={canWrite && testModalOpen}
        onOk={runRuleTest}
        onCancel={() => { if (!testing) setTestModalOpen(false); }}
        confirmLoading={testing}
        okText="执行测试"
        cancelText="关闭"
      >
        <Form layout="vertical" disabled={testing}>
          <Form.Item label="规则" required>
            <Select
              placeholder="选择要测试的规则"
              value={testRuleId ?? undefined}
              onChange={(v) => { setTestRuleId(v); setTestResult(null); }}
              options={rules.map(r => ({ value: r.id, label: r.name }))}
              showSearch
              optionFilterProp="label"
            />
          </Form.Item>
          <Form.Item label="测试工单 ID" required tooltip="用一条真实工单验证规则条件是否命中">
            <Input
              value={testTicketId}
              onChange={(e) => { setTestTicketId(e.target.value.replace(/\D/g, '')); setTestResult(null); }}
              placeholder="例如 123"
              inputMode="numeric"
            />
          </Form.Item>
        </Form>
        {testResult && (
          <div className="mt-2">
            <Tag color={testResult.matched ? 'green' : 'orange'}>
              {testResult.matched ? '条件命中' : '未命中'}
            </Tag>
            {testResult.reason && <Text type="secondary" className="ml-2">{testResult.reason}</Text>}
            {testResult.error && <Text type="danger" className="ml-2">{testResult.error}</Text>}
            {testResult.actions && testResult.actions.length > 0 && (
              <div className="mt-2">
                <Text strong>将执行的动作：</Text>
                <div className="mt-1">
                  {testResult.actions.map((a, i) => (
                    <Tag key={i} className="mb-1">{a}</Tag>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}
      </Modal>
    </div>
  );
};

export default WorkflowAutomationPage;
