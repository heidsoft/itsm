'use client';

import React, { Suspense, useState, useEffect, useRef, useCallback } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import {
  Card,
  Form,
  Input,
  Button,
  Space,
  Typography,
  App,
  Empty,
  Tag,
  Row,
  Col,
  Spin,
  Alert,
  DatePicker,
  Select,
  Checkbox,
  InputNumber,
} from 'antd';
import AppSelect from '@/components/ui/AppSelect';
import { useUnsavedChangesGuard } from '@/components/cmdb/useUnsavedChangesGuard';
import {
  ArrowLeft,
  Container,
  Database,
  Download,
  Monitor,
  User,
  Code,
  Globe,
  Shield,
  Boxes,
  Folder,
  Key,
  FileText,
  ChevronRight,
  Sparkles,
} from 'lucide-react';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { TicketApi } from '@/lib/api/ticket-api';
import { TicketCategoryApi } from '@/lib/api/ticket-category-api';
import { useI18n } from '@/lib/i18n';
import { httpClient, isPermissionDeniedError } from '@/lib/api/http-client';
import { CMDBApi } from '@/lib/api/cmdb-api';
import { UserApi } from '@/lib/api/user-api';
import { TicketTypeApi } from '@/lib/api/ticketTypeApi';
import type { CustomFieldDefinition } from '@/types/ticket-type';
import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';

const { Title, Text } = Typography;
const { TextArea } = Input;

type Priority = 'low' | 'medium' | 'high' | 'urgent' | 'critical';
type TicketCreateType = 'incident' | 'service_request' | 'change' | 'problem';
type RuntimeTicketType = {
  id: number;
  code: string;
  name: string;
  description: string;
  icon: string;
  color: string;
  priority: Priority;
  workflowDefinitionKey?: string;
  fields: CustomFieldDefinition[];
};

interface DepartmentOption {
  id: number;
  name: string;
}

// 图标映射
const iconMap: Record<string, React.ReactNode> = {
  Container: <Container className='w-5 h-5' />,
  Database: <Database className='w-5 h-5' />,
  Download: <Download className='w-5 h-5' />,
  Desktop: <Monitor className='w-5 h-5' />,
  User: <User className='w-5 h-5' />,
  Code: <Code className='w-5 h-5' />,
  Global: <Globe className='w-5 h-5' />,
  Safety: <Shield className='w-5 h-5' />,
  Appstore: <Boxes className='w-5 h-5' />,
  Project: <Folder className='w-5 h-5' />,
  Key: <Key className='w-5 h-5' />,
  FileText: <FileText className='w-5 h-5' />,
};

const priorityLabel = (priority: string): string => {
  switch (priority) {
    case 'critical':
      return '严重';
    case 'urgent':
      return '紧急';
    case 'high':
      return '高';
    case 'medium':
      return '中';
    case 'low':
      return '低';
    default:
      return priority;
  }
};

const inferTicketType = (selectedType: RuntimeTicketType | null): TicketCreateType => {
  if (!selectedType) {
    return 'incident';
  }

  const value = `${selectedType.id} ${selectedType.code} ${selectedType.name} ${selectedType.workflowDefinitionKey || ''}`;
  if (/change|变更|ddl|firewall|domain/i.test(value)) {
    return 'change';
  }
  if (/problem|问题/i.test(value)) {
    return 'problem';
  }
  return 'service_request';
};

function CreateTicketPageContent() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const { message, modal } = App.useApp();
  const { t } = useI18n();
  const { hasPermission } = usePermissions();
  const canReadUsers = hasPermission(PERM.user.read);
  const canReadDepartments = hasPermission(PERM.department.read);
  const canReadCIs = hasPermission(PERM.cmdb.read);
  const [form] = Form.useForm();
  // 与 CMDB 新建/编辑页同一套守卫：站内链接、浏览器后退、关闭标签页三通道拦截。
  // 工单表单字段多（类型切换还会重置一部分），误关一次的成本很高。
  const { markDirty, clearDirty, handleCancel, confirmLeave } = useUnsavedChangesGuard(router);
  // 提交动作态（表单页首帧是空表单，无列表假空态问题）
  const [actionLoading, setActionLoading] = useState(false);
  // 提交同步锁：双击/连击时阻断重复建单。actionLoading 是 React state，
  // 置位异步且按钮 loading 生效前第二次 click 已进入 handler；用 ref 在
  // await 之前同步置位，才是真正挡住同一会话重复提交的闸门。
  // 失败/校验不通过必须复位，成功保持锁定直到路由跳转卸载组件。
  const submittingRef = useRef(false);
  const [ticketTypes, setTicketTypes] = useState<RuntimeTicketType[]>([]);
  const [ticketTypesLoading, setTicketTypesLoading] = useState(true);
  const [ticketTypesError, setTicketTypesError] = useState<string | null>(null);

  // 选中的工单类型
  const [selectedType, setSelectedType] = useState<RuntimeTicketType | null>(null);
  const [referenceOptions, setReferenceOptions] = useState<
    Record<'user' | 'department' | 'ci', { label: string; value: number }[]>
  >({ user: [], department: [], ci: [] });
  // 分类筛选
  // AI 分类建议
  const [aiSuggestions, setAiSuggestions] = useState<{
    category?: string;
    priority?: string;
    urgency?: string;
    confidence?: number;
    reasoning?: string;
  } | null>(null);
  const [aiLoading, setAiLoading] = useState(false);
  const [aiError, setAiError] = useState<string | null>(null);
  // 分类下拉选项：从后端 TicketCategory 主数据动态拉取，避免前后端分类词表零重合
  const [categoryOptions, setCategoryOptions] = useState<{ label: string; value: string }[]>([]);
  // AI triage 返回的分类是**英文 code**（network/database/…），而下拉选项的 value
  // 是分类**名称**（网络故障/数据库问题/…）。缺这张 code→name 映射时，AI 建议
  // 永远匹配不上下拉项，分类字段不会被回填（2026-10-25 浏览器实测）。
  const [categoryNameByCode, setCategoryNameByCode] = useState<Record<string, string>>({});
  const [categoryLoading, setCategoryLoading] = useState(false);
  const [categoryError, setCategoryError] = useState<{ denied: boolean; detail: string } | null>(
    null
  );

  useEffect(() => {
    let cancelled = false;
    TicketTypeApi.list({ status: 'active', page: 1, pageSize: 100 })
      .then(result => {
        if (cancelled) return;
        setTicketTypes(
          result.items.map(type => ({
            id: type.id,
            code: type.code,
            name: type.name,
            description: type.description ?? '',
            icon: type.icon ?? 'FileText',
            color: type.color ?? '#1677ff',
            priority: type.defaultPriority ?? 'medium',
            workflowDefinitionKey: type.workflowDefinitionKey,
            fields: type.customFields.filter(field => field.visible !== false),
          }))
        );
      })
      .catch(error => {
        if (!cancelled)
          setTicketTypesError(error instanceof Error ? error.message : '工单类型加载失败');
      })
      .finally(() => {
        if (!cancelled) setTicketTypesLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    let active = true;
    setReferenceOptions({ user: [], department: [], ci: [] });
    void Promise.allSettled([
      canReadUsers ? UserApi.getUsers({ page: 1, pageSize: BACKEND_MAX_PAGE_SIZE, status: 'active' }) : null,
      canReadDepartments
        ? httpClient.get<DepartmentOption[]>('/api/v1/departments', { page: 1, pageSize: BACKEND_MAX_PAGE_SIZE })
        : null,
      canReadCIs ? CMDBApi.getAllCIs({}, 200) : null,
    ]).then(([users, departments, cis]) => {
      if (!active) return;
      setReferenceOptions({
        user: users.status === 'fulfilled'
          ? (users.value?.items ?? []).map(item => ({ label: item.name ?? item.username, value: item.id }))
          : [],
        department: departments.status === 'fulfilled' && Array.isArray(departments.value)
          ? departments.value.map(item => ({ label: item.name, value: item.id }))
          : [],
        ci: cis.status === 'fulfilled'
          ? (cis.value ?? []).map(item => ({ label: item.name, value: item.id }))
          : [],
      });
    });
    return () => { active = false; };
  }, [canReadUsers, canReadDepartments, canReadCIs]);

  // 分类是建单旅程的主数据依赖：读取失败（含 403）必须让用户看见。
  // 只 console.error 会让下拉静默变空，用户以为系统里没有分类。
  const loadCategories = useCallback(async () => {
    setCategoryLoading(true);
    setCategoryError(null);
    try {
      const res = await TicketCategoryApi.getCategories({ isActive: true, pageSize: BACKEND_MAX_PAGE_SIZE });
      const active = res.items.filter(c => c.isActive !== false);
      setCategoryOptions(active.map(c => ({ label: c.name, value: c.name })));
      // 同时记录 code → name，供 AI triage 把英文分类 slug 翻译成下拉可选值
      setCategoryNameByCode(
        active.reduce<Record<string, string>>((acc, c) => {
          if (c.code) acc[c.code] = c.name;
          return acc;
        }, {})
      );
    } catch (e) {
      setCategoryOptions([]);
      setCategoryNameByCode({});
      setCategoryError({
        denied: isPermissionDeniedError(e),
        detail: e instanceof Error ? e.message : '',
      });
    } finally {
      setCategoryLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadCategories();
  }, [loadCategories]);

  // AI 调查面板等入口的预填：只填标题/描述，不自动提交（用户仍需选类型并显式提交）。
  // searchParams 在 Suspense 边界内读取（外层 default export 已包裹）。
  useEffect(() => {
    const prefillTitle = searchParams.get('prefillTitle');
    const prefillDescription = searchParams.get('prefillDescription');
    if (prefillTitle || prefillDescription) {
      form.setFieldsValue({
        title: prefillTitle ?? undefined,
        description: prefillDescription ?? undefined,
      });
    }
  }, [searchParams, form]);

  // 过滤后的类型列表（后端已按 sortOrder 排序，前端不再做分类筛选）
  const filteredTypes = ticketTypes;

  // 跟踪上一次选中类型的动态字段名，切换类型时清理残留值
  const prevFieldNames = useRef<string[]>([]);

  // 选中类型时自动设置优先级并重置动态字段
  useEffect(() => {
    // 清理上一个类型遗留在 form store 中的动态字段值
    if (prevFieldNames.current.length > 0) {
      form.resetFields(prevFieldNames.current);
    }
    prevFieldNames.current = selectedType?.fields.map(f => f.name) ?? [];
    if (selectedType) {
      form.setFieldValue('priority', selectedType.priority);
    }
  }, [selectedType, form]);

  const handleSubmit = async () => {
    // 同步闸门：必须在任何 await 之前判定并置位。双击时两次 click 会连续进入，
    // 若只用 actionLoading state，第二次仍读到 false 而重复建单（P0：重复工单）。
    if (submittingRef.current) return;
    submittingRef.current = true;
    try {
      const values = await form.validateFields();
      setActionLoading(true);

      // 构建描述：基础描述 + 预设字段
      let description = values.description || '';

      // 如果有预设字段，添加到描述中
      if (selectedType?.fields && selectedType.fields.length > 0) {
        const fieldDetails = selectedType.fields
          .map(field => {
            const value = values[field.name];
            if (value) {
              const optionLabel = field.options?.find(opt => opt.value === value)?.label || value;
              return `${field.label}: ${optionLabel}`;
            }
            return null;
          })
          .filter(Boolean)
          .join('\n');

        if (fieldDetails) {
          description = `[${selectedType.name}]\n${fieldDetails}\n\n---\n${description}`;
        }
      }

      if (Array.from(description).length > 5000) {
        message.warning('详细描述和补充信息合计超过 5000 字，请精简后提交');
        form.scrollToField('description', { focus: true });
        return;
      }
      // 检查描述长度
      if (description.length < 10) {
        message.warning('描述至少需要10个字符，请详细描述问题');
        setActionLoading(false);
        submittingRef.current = false;
        return;
      }

      // 构建 title：如果没有选择类型，使用表单中的 title；否则使用类型名称
      const title = values.title || (selectedType ? `${selectedType.name}请求` : '新建工单');
      // 构建 priority：如果没有选择类型，使用表单中的 priority；否则使用预设优先级
      const priority = values.priority || (selectedType ? selectedType.priority : 'medium');

      // field.name 已经是 schema 存储 key（snake_case），直接透传，
      // 不再做驼峰转换避免与后端 schema 不一致。
      const created = await TicketApi.createTicket({
        title: title,
        description: description,
        priority: priority,
        type: inferTicketType(selectedType),
        ticketTypeId: selectedType?.id,
        category: values.category || undefined,
        formFields: selectedType
          ? selectedType.fields?.reduce<Record<string, unknown>>((fields, field) => {
              const value = values[field.name];
              if (value === undefined || value === null || value === '') {
                return fields;
              }
              // 日期 / 日期时间统一转为字符串，其它原始类型（number/boolean/string）直接透传
              let normalized: unknown = value;
              if (
                field.type === 'date' &&
                typeof value === 'object' &&
                value &&
                typeof (value as { format?: unknown }).format === 'function'
              ) {
                normalized = (value as { format: (fmt: string) => string }).format('YYYY-MM-DD');
              } else if (
                field.type === 'datetime' &&
                typeof value === 'object' &&
                value &&
                typeof (value as { toISOString?: unknown }).toISOString === 'function'
              ) {
                normalized = (value as { toISOString: () => string }).toISOString();
              }
              fields[field.name] = normalized;
              return fields;
            }, {})
          : undefined,
      });

      message.success('工单创建成功');
      // 已落库，跳转不应再被「未保存」守卫拦截。
      clearDirty();
      try {
        router.push(`/tickets/${created.id}`);
      } catch (navErr) {
        console.error('[nav]', navErr);
        message.error('导航失败，请稍后重试');
      }
    } catch (e: unknown) {
      if (e && typeof e === 'object' && 'errorFields' in e && Array.isArray(e.errorFields)) {
        const first = e.errorFields[0];
        if (first) form.scrollToField(first.name, { focus: true });
        // 校验失败同样是可重试路径：必须放行重试，否则补填后点击被
        // submittingRef 闸门永久吞掉（用户被锁死，无任何提示）。
        submittingRef.current = false;
        return;
      }
      const errorObj = e as { message?: string; error?: { message?: string } };
      const errorMsg =
        errorObj?.message || errorObj?.error?.message || '创建工单失败，请检查输入或重新登录';
      message.error(errorMsg);
      // 校验/建单失败：放行重试，否则用户被永久锁死。
      submittingRef.current = false;
    } finally {
      setActionLoading(false);
    }
  };

  // AI 智能分类
  //
  // 只校验 AI 真正需要的字段（标题/描述），**不得**调用 form.validateFields()：
  // 那会连带校验当前工单类型的全部必填动态字段（账号类型/目标系统/用户名…），
  // 校验不通过时抛出异常被下面的 catch 吞掉，界面弹出「AI 分类服务暂时不可用」——
  // 把「表单还没填完」误报成「服务故障」，用户和运维都会被带偏（2026-10-25 实测）。
  const handleAITriage = async () => {
    const values = form.getFieldsValue(['title', 'description', 'category', 'priority']) as {
      title?: string;
      description?: string;
      category?: string;
      priority?: string;
    };

    const title = (values.title || (selectedType ? `${selectedType.name}请求` : '')).trim();
    const description = (values.description || '').trim();

    if (!title) {
      // 只标红标题本身，不牵连其它必填项
      form.setFields([{ name: 'title', errors: ['请先填写标题，AI 需要它才能判断分类'] }]);
      message.warning('请先填写标题');
      return;
    }

    setAiLoading(true);
    setAiError(null);

    try {
      const response = await httpClient.post<any>('/api/v1/ai/triage', {
        title,
        description,
        category: values.category,
        priority: values.priority,
      });

      if (!response?.suggestions) {
        setAiError('AI 未返回分类建议，请补充描述后重试');
        return;
      }

      const suggestion = response.suggestions;
      setAiSuggestions(suggestion);

      // 分类回填：AI 给的是 code（network），下拉 value 是 name（网络故障），
      // 必须经 code→name 映射后再判断是否可选，否则建议会被静默丢弃。
      const categoryName =
        categoryNameByCode[suggestion.category] ??
        (categoryOptions.some(o => o.value === suggestion.category) ? suggestion.category : undefined);

      const applied: string[] = [];
      if (categoryName) {
        form.setFieldValue('category', categoryName);
        applied.push(`分类「${categoryName}」`);
      }
      if (suggestion.priority) {
        form.setFieldValue('priority', suggestion.priority);
        applied.push(`优先级「${priorityLabel(suggestion.priority)}」`);
      }

      // 成功提示必须反映**实际回填了什么**，不能无条件报成功：
      // 分类匹配不上时只说分类没回填，避免用户以为已生效。
      if (applied.length > 0) {
        message.success(`AI 建议已应用：${applied.join('、')}`);
      }
      if (!categoryName && suggestion.category) {
        message.warning(
          `AI 建议分类「${suggestion.category}」不在当前分类主数据中，未自动回填，请手动选择`
        );
      }
    } catch (e: unknown) {
      console.error('AI triage error:', e);
      // 区分「服务不可用」与「请求被拒」：只有网络/5xx 才是服务问题
      const status = (e as { status?: number })?.status;
      setAiError(
        status && status >= 400 && status < 500
          ? 'AI 分类请求被拒绝，请刷新页面后重试'
          : 'AI 分类服务暂时不可用，请稍后重试'
      );
    } finally {
      setAiLoading(false);
    }
  };

  const changeType = (next: RuntimeTicketType | null) => {
    if (selectedType?.id === next?.id || actionLoading) return;
    const apply = () => {
      setSelectedType(next);
      markDirty();
    };
    const edited = selectedType?.fields.some(field => form.isFieldTouched(field.name));
    if (!edited) return apply();
    modal.confirm({
      title: next ? `切换为「${next.name}」？` : '清除工单类型？',
      content: `「${selectedType?.name}」的补充信息将被清空，标题和详细描述会保留。`,
      okText: next ? '确认切换' : '确认清除',
      okButtonProps: { danger: true },
      cancelText: '继续填写',
      onOk: apply,
    });
  };

  // 渲染类型选择卡片
  const renderTypeCard = (type: RuntimeTicketType) => {
    const isSelected = selectedType?.id === type.id;

    return (
      <Card
        key={type.id}
        size='small'
        hoverable
        role='button'
        tabIndex={0}
        aria-label={`选择${type.name}`}
        aria-pressed={isSelected}
        onClick={() => changeType(type)}
        onKeyDown={event => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            changeType(type);
          }
        }}
        style={{
          borderColor: isSelected ? type.color : '#d9d9d9',
          backgroundColor: isSelected ? `${type.color}10` : '#fff',
          cursor: 'pointer',
        }}
        className='transition-colors focus-visible:outline-2 focus-visible:outline-blue-600'
      >
        <div className='flex items-center gap-3'>
          <div
            style={{
              color: type.color,
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
            }}
          >
            {iconMap[type.icon] || <FileText className='w-5 h-5' />}
          </div>
          <div style={{ flex: 1 }}>
            <div className='font-medium'>{type.name}</div>
            <Text type='secondary' className='text-xs'>
              {type.description}
            </Text>
          </div>
          {isSelected && <ChevronRight className='w-4 h-4' style={{ color: type.color }} />}
        </div>
      </Card>
    );
  };

  return (
    <div className='max-w-6xl mx-auto p-4 md:p-6' role='main' aria-label='创建工单页面'>
      <Space orientation='vertical' size={16} style={{ width: '100%' }}>
        {/* 页面头部 */}
        <Card>
          <Space align='center' style={{ width: '100%' }}>
            <Button
              icon={<ArrowLeft className='w-4 h-4' />}
              onClick={handleCancel}
              aria-label='返回上一页'
            >
              返回
            </Button>
            <div style={{ flex: 1 }}>
              <Title level={4} style={{ marginBottom: 4 }}>
                新建工单
              </Title>
              <Text type='secondary'>可直接填写通用工单。选择工单类型后，请补充该类型所需的信息。</Text>
            </div>
          </Space>
        </Card>

        <Row gutter={[16, 16]}>
          {/* 左侧：类型选择 */}
          <Col xs={24} md={10}>
            <Card
              title={
                <Space>
                  <span>选择工单类型</span>
                  <Tag color='blue'>{filteredTypes.length} 种</Tag>
                </Space>
              }
              styles={{ body: { padding: '12px' } }}
              aria-label='工单类型选择区域'
            >
              {/* 类型列表 */}
              <div
                style={{
                  maxHeight: 500,
                  overflowY: 'auto',
                }}
                role='group'
                aria-label='可用工单类型列表'
              >
                <Space
                  orientation='vertical'
                  style={{ width: '100%' }}
                  size={8}
                  role='presentation'
                >
                  {ticketTypesLoading ? (
                    <Spin />
                  ) : ticketTypesError ? (
                    <Alert type='error' showIcon title={ticketTypesError} />
                  ) : filteredTypes.length === 0 ? (
                    <Empty description='暂无已启用的工单类型' />
                  ) : (
                    filteredTypes.map(type => renderTypeCard(type))
                  )}
                </Space>
              </div>
            </Card>
          </Col>

          {/* 右侧：表单 */}
          <Col xs={24} md={14}>
            <Form
              form={form}
              layout='vertical'
              aria-label='工单表单'
              requiredMark='optional'
              onValuesChange={markDirty}
            >
              {/* 已选类型提示 */}
              {selectedType && (
                <Card
                  style={{
                    marginBottom: 16,
                    borderColor: selectedType.color,
                    background: `${selectedType.color}08`,
                  }}
                  role='region'
                  aria-label={`已选工单类型：${selectedType.name}`}
                >
                  <Space orientation='vertical' style={{ width: '100%' }}>
                    <Space>
                      <div style={{ color: selectedType.color }} aria-hidden='true'>
                        {iconMap[selectedType.icon] || <FileText className='w-5 h-5' />}
                      </div>
                      <div style={{ flex: 1 }}>
                        <div className='font-medium'>{selectedType.name}</div>
                        <Text type='secondary'>{selectedType.description}</Text>
                      </div>
                      <Button
                        type='link'
                        size='small'
                        onClick={() => changeType(null)}
                        aria-label='清除工单类型'
                      >
                        清除类型
                      </Button>
                    </Space>
                    {/* 关联的工作流信息 */}
                    {selectedType.workflowDefinitionKey && (
                      <div
                        style={{
                          marginTop: 8,
                          padding: '8px 12px',
                          background: '#fff',
                          borderRadius: 4,
                          border: `1px solid ${selectedType.color}30`,
                        }}
                      >
                        <Space>
                          <Tag
                            color={
                              selectedType.priority === 'critical'
                                ? 'magenta'
                                : selectedType.priority === 'urgent'
                                  ? 'red'
                                  : selectedType.priority === 'high'
                                    ? 'orange'
                                    : 'blue'
                            }
                          >
                            {priorityLabel(selectedType.priority)}
                          </Tag>
                          <Text type='secondary'>审批流程: </Text>
                          <Text strong>{selectedType.workflowDefinitionKey}</Text>
                        </Space>
                      </div>
                    )}
                  </Space>
                </Card>
              )}

              {/* 基础表单：始终显示标题、描述、优先级、分类 */}
              <Card
                key="basic-form"
                title='工单信息'
                style={{ marginBottom: 16 }}
                aria-label='基础工单信息表单'
                data-testid='ticket-form'
              >
                <Form.Item
                  name='title'
                  label='标题'
                  rules={[
                    { required: true, whitespace: true, message: '请输入标题' },
                    { min: 2, message: '标题至少需要2个字符' },
                  ]}
                >
                  <Input
                    placeholder={selectedType ? `简述${selectedType.name}的具体需求` : '例如：VPN 无法连接'}
                    maxLength={200}
                    showCount
                    aria-required='true'
                    data-testid='ticket-title-input'
                  />
                </Form.Item>

                <Form.Item
                  name='description'
                  label='详细描述'
                  rules={[
                    { required: true, whitespace: true, message: '请输入描述（至少10个字符）' },
                    { min: 10, message: '描述至少需要10个字符' },
                  ]}
                  extra='至少 10 个字。请写清现象、影响范围和期望结果，避免填写密码或密钥。'
                >
                  <TextArea
                    rows={6}
                    maxLength={5000}
                    showCount
                    placeholder='例如：今天上午开始，销售部无法连接 VPN，重启客户端后仍报错。'
                    aria-required='true'
                    data-testid='ticket-description-input'
                  />
                </Form.Item>

                <Row gutter={[16, 16]}>
                  <Col xs={24} sm={12}>
                    <Form.Item
                      name='priority'
                      label='优先级'
                      initialValue={selectedType?.priority || 'medium'}
                      rules={[{ required: true }]}
                    >
                      <AppSelect
                        allowClear
                        options={[
                          { label: '低', value: 'low' },
                          { label: '中', value: 'medium' },
                          { label: '高', value: 'high' },
                          { label: '紧急', value: 'urgent' },
                          { label: '严重', value: 'critical' },
                        ]}
                        placeholder='选择优先级'
                        aria-label='选择工单优先级'
                      />
                    </Form.Item>
                  </Col>
                  <Col xs={24} sm={12}>
                    <Form.Item
                      name='category'
                      label='分类'
                      extra={
                        categoryError ? (
                          <Space orientation='vertical' size={2}>
                            <Text type='warning'>
                              {categoryError.denied
                                ? '当前账号没有「查看工单分类」权限，分类留空仍可提交。请联系管理员为所属角色开放该权限。'
                                : `工单分类加载失败：${categoryError.detail || '后端未返回分类数据'}`}
                            </Text>
                            <Button
                              type='link'
                              size='small'
                              style={{ height: 'auto', padding: 0 }}
                              onClick={loadCategories}
                              disabled={categoryLoading}
                            >
                              重试加载分类
                            </Button>
                          </Space>
                        ) : null
                      }
                    >
                      <AppSelect
                        allowClear
                        disabled={categoryLoading || Boolean(categoryError)}
                        notFoundContent={categoryOptions.length ? '没有匹配的分类' : '暂无可选分类'}
                        loading={categoryLoading}
                        options={categoryOptions}
                        placeholder={
                          categoryLoading
                            ? '加载分类中…'
                            : categoryError
                              ? '分类暂不可用'
                              : '选择分类'
                        }
                        aria-label='选择工单分类'
                      />
                    </Form.Item>
                  </Col>
                </Row>
              </Card>

              {/* 自定义字段表单：如果工单类型有自定义字段，额外显示 */}
              {selectedType?.fields && selectedType.fields.length > 0 && (
                <Card
                  key={selectedType.id}
                  title={`${selectedType.name} - 补充信息`}
                  style={{ marginBottom: 16 }}
                  aria-label={`${selectedType.name} 自定义表单`}
                >
                  <Alert
                    type='info'
                    showIcon
                    className='mb-4'
                    title='以下是该工单类型需要的额外信息'
                  />
                  <Row gutter={[16, 0]}>
                    {selectedType.fields.map(field => (
                      <Col span={24} key={field.name}>
                        <Form.Item
                          name={field.name}
                          label={field.label}
                          initialValue={field.defaultValue}
                          valuePropName={
                            ['boolean', 'checkbox'].includes(field.type) ? 'checked' : 'value'
                          }
                          rules={
                            field.required
                              ? [{ required: true, message: `请填写${field.label}` }]
                              : []
                          }
                        >
                          {field.type === 'textarea' ? (
                            <TextArea
                              rows={3}
                              disabled={field.readonly}
                              placeholder={field.placeholder}
                              aria-label={field.label}
                            />
                          ) : field.type === 'select' ? (
                            <AppSelect
                              disabled={field.readonly}
                              placeholder={field.placeholder || `请选择${field.label}`}
                              options={field.options}
                              aria-label={field.label}
                            />
                          ) : field.type === 'multi_select' ? (
                            <Select
                              disabled={field.readonly}
                              mode='multiple'
                              options={field.options}
                              placeholder={field.placeholder}
                            />
                          ) : field.type === 'radio' ? (
                            <Select
                              disabled={field.readonly}
                              options={field.options}
                              placeholder={field.placeholder}
                            />
                          ) : field.type === 'number' ? (
                            <InputNumber
                              disabled={field.readonly}
                              style={{ width: '100%' }}
                              placeholder={field.placeholder}
                            />
                          ) : field.type === 'date' ? (
                            <DatePicker
                              disabled={field.readonly}
                              style={{ width: '100%' }}
                              aria-label={field.label}
                              placeholder={field.placeholder || `请选择${field.label}`}
                            />
                          ) : field.type === 'datetime' ? (
                            <DatePicker
                              disabled={field.readonly}
                              showTime
                              style={{ width: '100%' }}
                            />
                          ) : ['boolean', 'checkbox'].includes(field.type) ? (
                            <Checkbox disabled={field.readonly}>{field.placeholder}</Checkbox>
                          ) : [
                              'user',
                              'user_picker',
                              'department',
                              'department_picker',
                              'ci',
                            ].includes(field.type) ? (
                            <Select
                              disabled={field.readonly}
                              showSearch
                              optionFilterProp='label'
                              options={
                                referenceOptions[
                                  field.type === 'ci'
                                    ? 'ci'
                                    : field.type.startsWith('department')
                                      ? 'department'
                                      : 'user'
                                ]
                              }
                              placeholder={field.placeholder}
                            />
                          ) : (
                            <Input
                              disabled={field.readonly}
                              placeholder={field.placeholder}
                              aria-label={field.label}
                            />
                          )}
                        </Form.Item>
                      </Col>
                    ))}
                  </Row>
                </Card>
              )}

              {/* AI 智能分类区域
                  放在提交按钮之前：它是「填表辅助」而不是「提交后动作」。
                  原先排在取消/创建工单之后，用户看到按钮就以为表单结束，
                  而且它要回填的「分类」字段在很上方，操作与结果分处两屏。 */}
              <Card
                size='small'
                className='mt-4'
                title={
                  <span className='flex items-center gap-2'>
                    <Sparkles className='w-4 h-4 text-yellow-500' />
                    AI 辅助分类
                  </span>
                }
              >
                <Spin spinning={aiLoading}>
                  {aiError && <Alert title={aiError} type='warning' showIcon className='mb-2' />}
                  {aiSuggestions ? (
                    <div className='space-y-2'>
                      <div className='flex flex-wrap gap-2'>
                        {aiSuggestions.category && (
                          <Tag color='blue'>
                            分类: {categoryNameByCode[aiSuggestions.category] ?? aiSuggestions.category}
                          </Tag>
                        )}
                        {aiSuggestions.priority && (
                          <Tag
                            color={
                              ['urgent', 'critical'].includes(aiSuggestions.priority) ? 'red' : 'orange'
                            }
                          >
                            优先级: {priorityLabel(aiSuggestions.priority)}
                          </Tag>
                        )}
                        {aiSuggestions.urgency && (
                          <Tag color='purple'>紧急度: {priorityLabel(aiSuggestions.urgency)}</Tag>
                        )}
                      </div>
                      {aiSuggestions.reasoning && (
                        <Text type='secondary' className='text-sm'>
                          {aiSuggestions.reasoning}
                        </Text>
                      )}
                      {aiSuggestions.confidence && (
                        <Text type='secondary' className='text-xs'>
                          置信度: {Math.round(aiSuggestions.confidence * 100)}%
                        </Text>
                      )}
                    </div>
                  ) : (
                    <Text type='secondary'>获取AI智能分类建议</Text>
                  )}
                </Spin>
                <Button
                  type='default'
                  icon={<Sparkles className='w-4 h-4' />}
                  onClick={handleAITriage}
                  loading={aiLoading}
                  className='mt-2'
                  block
                >
                  获取 AI 建议
                </Button>
              </Card>

              <div
                className='mt-4 flex flex-col-reverse gap-3 sm:flex-row sm:justify-end'
                role='group'
                aria-label='表单操作按钮'
              >
                <Button
                  onClick={() => {
                    // 程序化跳转不经过守卫的站内链接/后退通道，显式包一层。
                    confirmLeave(() => {
                      try {
                        router.push('/tickets');
                      } catch (navErr) {
                        console.error('[nav]', navErr);
                        message.error('导航失败，请稍后重试');
                      }
                    });
                  }}
                  size='large'
                  aria-label='取消创建，返回工单列表'
                >
                  {t('common.cancel')}
                </Button>
                <Button
                  type='primary'
                  onClick={handleSubmit}
                  loading={actionLoading}
                  size='large'
                  aria-busy={actionLoading}
                  data-testid='ticket-submit-button'
                >
                  创建工单
                </Button>
              </div>
            </Form>
          </Col>
        </Row>
      </Space>
    </div>
  );
}

// useSearchParams 要求 Suspense 边界（Next.js App Router CSR bailout），与
// tickets 列表页同构：内容组件读参数，default export 包裹。
export default function CreateTicketPage() {
  return (
    <Suspense
      fallback={
        <div style={{ padding: 48, textAlign: 'center' }}>
          <Spin />
        </div>
      }
    >
      <CreateTicketPageContent />
    </Suspense>
  );
}
