'use client';

import React, { useState, useRef } from 'react';
import {
  Button,
  Card,
  Form,
  Input,
  Select,
  Space,
  Row,
  Col,
  App,
  Typography,
  Divider,
  Tag,
} from 'antd';
import { ArrowLeft, Sparkles } from 'lucide-react';
import { useRouter } from 'next/navigation';
import { IncidentAPI } from '@/lib/api/incident-api';
import { IncidentCategoryOptions } from '@/constants/taxonomy';
import { useQuery } from '@tanstack/react-query';
import { useDebounce } from '@/lib/component-utils';
import { useAuthStore } from '@/lib/store/auth-store';
import { useUnsavedChangesGuard } from '@/components/cmdb/useUnsavedChangesGuard';
import { useCINameSearch } from '@/components/cmdb/useCINameSearch';
import { isPermissionDeniedError } from '@/lib/api/http-client';
import { UserApi } from '@/lib/api/user-api';
import { useErrorHandler } from '@/lib/hooks/useErrorHandler';
import { AIApi, type TriageResult, type RagAnswer } from '@/lib/api/ai-api';
import { notify } from '@/lib/notify';

const { Title, Text } = Typography;
const { TextArea } = Input;

// AI 建议回填白名单：只接受与表单选项一致的取值，避免写入无效枚举
const PRIORITY_VALUES = ['critical', 'high', 'medium', 'low'];
const CATEGORY_VALUES = IncidentCategoryOptions.map(option => option.value);

// AI 建议标签的展示文案。此前标签直接打印枚举值，界面出现
// 「优先级：high」「分类：hardware」这类英文标识，与下方中文下拉自相矛盾。
const PRIORITY_LABELS: Record<string, string> = {
  critical: '紧急',
  high: '高',
  medium: '中',
  low: '低',
};
const CATEGORY_LABELS: Record<string, string> = IncidentCategoryOptions.reduce<
  Record<string, string>
>((acc, option) => {
  acc[option.value] = option.label;
  return acc;
}, {});

const labelOf = (map: Record<string, string>, value: string): string => map[value] ?? value;

// 表单值类型定义
interface IncidentFormValues {
  title: string;
  description: string;
  priority: 'critical' | 'high' | 'medium' | 'low';
  source: 'manual' | 'monitoring' | 'system' | 'user';
  category?: string;
  impact?: 'critical' | 'high' | 'medium' | 'low';
  urgency?: 'critical' | 'high' | 'medium' | 'low';
  assignedTo?: number;
}

export default function CreateIncidentPage() {
  const router = useRouter();
  const [form] = Form.useForm();
  // 提交动作态（表单页首帧是空表单，无列表假空态问题）
  const [actionLoading, setActionLoading] = useState(false);
  const { message } = App.useApp();
  const submitting = useRef(false);
  const { markDirty, clearDirty, confirmLeave } = useUnsavedChangesGuard(router);
  const leave = () => confirmLeave(() => router.push('/incidents'));
  const { currentTenant, user } = useAuthStore();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  const [peopleOpen, setPeopleOpen] = useState(false);
  const [person, setPerson] = useState('');
  const ci = useCINameSearch();
  const personTerm = useDebounce(person.trim(), 300);
  const people = useQuery({
    queryKey: ['incident-assignees', tenantId, user?.id, personTerm],
    queryFn: () => UserApi.getUsers({ page: 1, pageSize: 50, search: personTerm || undefined }),
    enabled: Boolean(tenantId && user?.id && peopleOpen && personTerm === person.trim()),
    retry: false,
  });
  const searchingPeople = personTerm !== person.trim() || people.isFetching;
  const appendCI = (id: number) => {
    const item = ci.items.find(entry => entry.id === id);
    if (!item) return;
    const description = form.getFieldValue('description') || '';
    const line = `受影响配置项：${item.name}`;
    if (description.split('\n').includes(line)) {
      message.info('该配置项已写入描述');
      return;
    }
    const next = [description, line].filter(Boolean).join('\n');
    if (next.length > 5000) {
      message.warning('描述最多 5000 字，请缩短后再添加');
      return;
    }
    form.setFieldValue('description', next);
    markDirty();
    ci.reset();
  };
  const { handleError } = useErrorHandler();

  // AI 智能辅助：分类建议 + 相似历史事件
  // 说明：AI 建议一律「显式采纳」，不自动回填表单，避免用户不知情被改写输入
  const [aiLoading, setAiLoading] = useState(false);
  const [aiSuggestion, setAiSuggestion] = useState<TriageResult | null>(null);
  const [historyNotice, setHistoryNotice] = useState('');
  const [similarIncidents, setSimilarIncidents] = useState<RagAnswer[]>([]);

  /**
   * AI 智能分析：并行请求分类建议与相似历史事件。
   * 两项独立降级——任一失败不影响另一项，避免用户产生「AI 整体不可用」的错觉。
   */
  const handleAIAnalyze = async () => {
    const title: string = form.getFieldValue('title') || '';
    const description: string = form.getFieldValue('description') || '';

    if (!title.trim() && !description.trim()) {
      notify.warning('请先填写事件标题或描述，AI 才能据此给出建议');
      return;
    }

    setAiLoading(true);
    setAiSuggestion(null);
    setSimilarIncidents([]);
    setHistoryNotice('');

    const [triageRes, similarRes] = await Promise.allSettled([
      AIApi.triage(title, description),
      AIApi.similarIncidents(title.trim() || description.trim(), 3),
    ]);

    if (title !== (form.getFieldValue('title') || '') || description !== (form.getFieldValue('description') || '')) {
      setAiLoading(false);
      setHistoryNotice('内容已变更，请重新获取建议。');
      return;
    }
    let hasResult = false;
    if (triageRes.status === 'fulfilled' && triageRes.value) {
      setAiSuggestion(triageRes.value);
      hasResult = true;
    }
    if (similarRes.status === 'rejected') {
      setHistoryNotice(isPermissionDeniedError(similarRes.reason)
        ? '没有查看历史事件的权限。'
        : '历史事件检索暂时不可用，请稍后重试。');
    } else if (similarRes.value.incidents.length === 0) {
      setHistoryNotice('未找到匹配的历史事件。');
    } else {
      setSimilarIncidents(similarRes.value.incidents);
      hasResult = true;
    }

    setAiLoading(false);

    if (!hasResult && triageRes.status === 'rejected') {
      notify.aiUnavailable('AI 智能分析');
    }
  };

  /** 采纳 AI 建议：仅回填白名单内且有值的字段，并明确告知采纳了哪些 */
  const handleApplySuggestion = () => {
    if (!aiSuggestion) return;

    const patch: Record<string, unknown> = {};
    const applied: string[] = [];

    if (aiSuggestion.priority && PRIORITY_VALUES.includes(aiSuggestion.priority)) {
      patch.priority = aiSuggestion.priority;
      applied.push('优先级');
    }
    if (aiSuggestion.urgency && PRIORITY_VALUES.includes(aiSuggestion.urgency)) {
      patch.urgency = aiSuggestion.urgency;
      applied.push('紧急度');
    }
    if (aiSuggestion.category && CATEGORY_VALUES.includes(aiSuggestion.category)) {
      patch.category = aiSuggestion.category;
      applied.push('分类');
    }

    if (applied.length === 0) {
      notify.warning('AI 建议的字段与当前表单选项不匹配，请手动选择');
      return;
    }

    form.setFieldsValue(patch);
    markDirty();
    notify.success(`已采纳 ${applied.join('、')}，你仍可手动调整`);
  };

  const handleSubmit = async (values: IncidentFormValues) => {
    if (submitting.current) return;
    submitting.current = true;
    setActionLoading(true);
    try {
      await IncidentAPI.createIncident({
        title: values.title,
        description: values.description,
        priority: values.priority,
        source: values.source || 'manual',
        type: 'incident',
        category: values.category,
        impact: values.impact,
        urgency: values.urgency,
        assigneeId: values.assignedTo,
      });
      clearDirty();
      message.success('事件创建成功');
      router.push('/incidents');
    } catch (error) {
      handleError(error, 'createIncident', '创建失败，请重试');
      submitting.current = false;
      setActionLoading(false);
    }
  };

  return (
    <div className='mx-auto min-h-screen max-w-6xl p-4 md:p-6'>
      {/* 返回按钮 */}
      <div className='mb-6'>
        <Button
          type='link'
          icon={<ArrowLeft />}
          disabled={actionLoading}
          onClick={leave}
          style={{ paddingLeft: 0 }}
        >
          返回列表
        </Button>
      </div>

      {/* 页面标题 */}
      <div className='mb-6'>
        <Title level={2} style={{ marginBottom: 4 }}>
          创建事件
        </Title>
        <Text type='secondary'>先描述故障现象和影响范围，再选择优先级。负责人可以稍后指派。</Text>
      </div>

      <Row gutter={[24, 16]}>
        {/* 左侧表单 */}
        <Col xs={24} lg={16}>
          <Card>
            <Form
              form={form}
              data-testid='incident-create-form'
              layout='vertical'
              onFinish={handleSubmit}
              onValuesChange={changed => {
                markDirty();
                if ('title' in changed || 'description' in changed) {
                  setAiSuggestion(null);
                  setSimilarIncidents([]);
                  setHistoryNotice('');
                }
              }}
              disabled={actionLoading}
              scrollToFirstError={{ focus: true }}
              initialValues={{
                priority: 'medium',
                impact: 'medium',
                urgency: 'medium',
                source: 'manual',
              }}
            >
              <Form.Item
                name='title'
                label='事件标题'
                rules={[{ required: true, whitespace: true, message: '请输入事件标题' }]}
              >
                <Input
                  placeholder='例如：华东办公室无法连接 VPN'
                  maxLength={200}
                  showCount
                  data-testid='incident-title-input'
                />
              </Form.Item>

              <Form.Item
                name='description'
                label='详细描述'
                rules={[{ required: true, whitespace: true, message: '请输入事件描述' }]}
              >
                <TextArea
                  rows={5}
                  maxLength={5000}
                  showCount
                  placeholder='请写明发生时间、受影响的系统和用户、错误提示及已尝试的处理方法'
                  data-testid='incident-description-input'
                />
              </Form.Item>

              {/* AI 智能辅助：分类建议 + 相似历史事件 */}
              <div className='mb-4'>
                <Button
                  icon={<Sparkles />}
                  onClick={handleAIAnalyze}
                  loading={aiLoading}
                  data-testid='incident-ai-analyze-btn'
                >
                  {aiLoading ? 'AI 分析中…' : '获取 AI 建议'}
                </Button>
                <Text type='secondary' className='ml-2' style={{ fontSize: 12 }}>
                  根据标题与描述推荐优先级/分类，并按标题关键词检索历史事件，标题为空时使用描述
                </Text>
              </div>

              {aiSuggestion && (
                <Card
                  size='small'
                  className='mb-4'
                  title={
                    <Space>
                      <Sparkles size={14} />
                      <span>AI 分类建议</span>
                      <Tag color='blue'>
                        置信度{' '}
                        {Math.round(
                          aiSuggestion.confidence > 1
                            ? aiSuggestion.confidence
                            : aiSuggestion.confidence * 100
                        )}
                        %
                      </Tag>
                    </Space>
                  }
                  extra={
                    <Button
                      type='link'
                      size='small'
                      onClick={handleApplySuggestion}
                      data-testid='incident-ai-apply-btn'
                    >
                      采纳建议
                    </Button>
                  }
                >
                  <Space orientation='vertical' size={4} style={{ width: '100%' }}>
                    <Space wrap size={4}>
                      {aiSuggestion.priority && (
                        <Tag color='red'>
                          优先级：{labelOf(PRIORITY_LABELS, aiSuggestion.priority)}
                        </Tag>
                      )}
                      {aiSuggestion.urgency && (
                        <Tag color='orange'>
                          紧急度：{labelOf(PRIORITY_LABELS, aiSuggestion.urgency)}
                        </Tag>
                      )}
                      {aiSuggestion.category && (
                        <Tag color='purple'>
                          分类：{labelOf(CATEGORY_LABELS, aiSuggestion.category)}
                        </Tag>
                      )}
                    </Space>
                    {aiSuggestion.explanation && (
                      <Text type='secondary' style={{ fontSize: 12 }}>
                        依据：{aiSuggestion.explanation}
                      </Text>
                    )}
                    <Text type='secondary' style={{ fontSize: 12 }}>
                      建议仅供参考，需你点击「采纳建议」后才会写入表单。
                    </Text>
                  </Space>
                </Card>
              )}

              {historyNotice && <p role="status" className="mb-4 text-sm text-gray-600">{historyNotice}</p>}
              {similarIncidents.length > 0 && (
                <Card size='small' className='mb-4' title='关键词匹配的历史事件'>
                  <Space orientation='vertical' size={8} style={{ width: '100%' }}>
                    {similarIncidents.map(item => (
                      <div
                        key={`${item.objectType}-${item.id}`}
                        style={{
                          borderLeft: '3px solid #d9d9d9',
                          paddingLeft: 8,
                        }}
                      >
                        <Space size={6} wrap>
                          <a
                            href={`/incidents/${item.id}`}
                            target='_blank'
                            rel='noopener noreferrer'
                            style={{ fontWeight: 500 }}
                          >
                            {item.title || `事件 #${item.id}`}
                          </a>
                          {typeof item.score === 'number' && (
                            <Tag>匹配度 {Math.round(item.score * 100)}%</Tag>
                          )}
                          {item.authorityLevel !== undefined && (
                            <Tag color={item.authorityLevel >= 20 ? 'green' : 'default'}>
                              {item.authorityLevel >= 30
                                ? '唯一真相源'
                                : item.authorityLevel >= 20
                                  ? '官方标准'
                                  : item.authorityLevel >= 10
                                    ? '部门推荐'
                                    : '普通'}
                            </Tag>
                          )}
                        </Space>
                        {item.snippet && (
                          <div
                            style={{
                              color: 'rgba(0,0,0,0.45)',
                              fontSize: 12,
                              marginTop: 2,
                            }}
                          >
                            {item.snippet}
                          </div>
                        )}
                      </div>
                    ))}
                  </Space>
                </Card>
              )}

              <Row gutter={16}>
                <Col xs={24} sm={12}>
                  <Form.Item name='priority' label='优先级' rules={[{ required: true }]}>
                    <Select
                      options={[
                        { value: 'critical', label: '紧急' },
                        { value: 'high', label: '高' },
                        { value: 'medium', label: '中' },
                        { value: 'low', label: '低' },
                      ]}
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} sm={12}>
                  <Form.Item name='source' label='事件来源' rules={[{ required: true }]}>
                    <Select
                      options={[
                        { value: 'manual', label: '手动创建' },
                        { value: 'monitoring', label: '监控告警' },
                        { value: 'system', label: '系统' },
                        { value: 'user', label: '用户' },
                      ]}
                    />
                  </Form.Item>
                </Col>
              </Row>
              <Row gutter={16}>
                <Col xs={24} sm={12}>
                  <Form.Item name='category' label='事件分类'>
                    <Select
                      allowClear
                      showSearch={{ optionFilterProp: 'label' }}
                      placeholder='输入分类名称或从列表选择'
                      options={IncidentCategoryOptions}
                      notFoundContent='没有匹配的分类'
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} sm={12}>
                  <Form.Item
                    name='assignedTo'
                    label='负责人'
                    extra={
                      people.isError && !searchingPeople ? (
                        <span role='alert'>
                          {isPermissionDeniedError(people.error)
                            ? '无权查看人员目录，可暂不指派。'
                            : '负责人列表加载失败，可暂不指派，重新展开可重试。'}
                        </span>
                      ) : undefined
                    }
                  >
                    <Select
                      allowClear
                      aria-label='负责人'
                      placeholder='搜索姓名或账号（可选）'
                      onOpenChange={open => {
                        setPeopleOpen(open);
                        if (!open) setPerson('');
                      }}
                      showSearch={{ filterOption: false, onSearch: setPerson }}
                      loading={searchingPeople}
                      notFoundContent={
                        searchingPeople
                          ? '正在搜索…'
                          : people.isError
                            ? '人员目录不可用'
                            : '没有匹配的人员'
                      }
                      options={
                        searchingPeople
                          ? []
                          : people.data?.items.map(person => ({
                              value: person.id,
                              label: person.name
                                ? `${person.name}（${person.username}）`
                                : person.username,
                            }))
                      }
                    />
                  </Form.Item>
                </Col>
              </Row>
              <Divider>影响评估</Divider>
              <Row gutter={16}>
                <Col xs={24} sm={12}>
                  <Form.Item name='impact' label='影响范围' rules={[{ required: true }]}>
                    <Select
                      options={[
                        { value: 'critical', label: '全局' },
                        { value: 'high', label: '部门级' },
                        { value: 'medium', label: '团队级' },
                        { value: 'low', label: '个人' },
                      ]}
                    />
                  </Form.Item>
                </Col>
                <Col xs={24} sm={12}>
                  <Form.Item name='urgency' label='紧急程度' rules={[{ required: true }]}>
                    <Select
                      options={[
                        { value: 'critical', label: '紧急' },
                        { value: 'high', label: '高' },
                        { value: 'medium', label: '中' },
                        { value: 'low', label: '低' },
                      ]}
                    />
                  </Form.Item>
                </Col>
              </Row>

              <Form.Item label='查找配置项' extra='选择后将名称写入详细描述，不会建立 CMDB 关联。'>
                <Select<number>
                  aria-label='查找配置项'
                  value={null}
                  placeholder='输入配置项名称，选择后写入描述'
                  {...ci.selectProps}
                  onSelect={appendCI}
                  options={ci.items.map(item => ({ value: item.id, label: item.name }))}
                />
              </Form.Item>
              <Divider />

              <Form.Item className='!mb-0'>
                <Space>
                  <Button
                    type='primary'
                    htmlType='submit'
                    loading={actionLoading}
                    data-testid='incident-submit-button'
                  >
                    创建事件
                  </Button>
                  <Button disabled={actionLoading} onClick={leave}>
                    取消
                  </Button>
                </Space>
              </Form.Item>
            </Form>
          </Card>
        </Col>

        {/* 右侧信息 */}
        <Col xs={24} lg={8}>
          <Card title='创建提示' className='mb-4'>
            <Space orientation='vertical' className='w-full'>
              <div>
                <Text strong>优先级说明</Text>
                <ul className='mt-2 text-sm text-gray-600'>
                  <li>🔴 紧急：系统完全不可用</li>
                  <li>🟠 高：核心功能受影响</li>
                  <li>🔵 中：非核心功能受影响</li>
                  <li>🟢 低：轻微问题</li>
                </ul>
              </div>
              <Divider className='!my-2' />
              <div>
                <Text strong>提交前检查</Text>
                <p className='mt-2 text-sm'>
                  影响范围指受影响的人群，紧急程度指恢复服务的时限。请在描述中注明已知的初步原因，避免填写密码或密钥。
                </p>
              </div>
            </Space>
          </Card>
        </Col>
      </Row>
    </div>
  );
}
