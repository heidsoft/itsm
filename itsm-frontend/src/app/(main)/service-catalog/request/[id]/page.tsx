'use client';

/**
 * 服务目录申请页面
 */

import React, { useState, useEffect, useRef, useMemo } from 'react';
import { useParams, useRouter } from 'next/navigation';
import {
  Card,
  Form,
  Input,
  InputNumber,
  Button,
  Space,
  App,
  Typography,
  Breadcrumb,
  Checkbox,
  DatePicker,
  Select,
  Spin,
  Alert,
  Tag,
  Divider,
} from 'antd';
import { ArrowLeft, Clock, Send } from 'lucide-react';
import type { Dayjs } from 'dayjs';
import dayjs from 'dayjs';
import { ServiceCatalogApi } from '@/lib/api/service-catalog-api';
import type { ServiceItem } from '@/types/service-catalog';
import { useAuthStore } from '@/lib/store/auth-store';
import type { CreateServiceRequestRequest, ServiceRequestPriority } from '@/types/service-catalog';
import {
  buildCatalogFormRules,
  extractCustomFormData,
  parseCatalogFormSchema,
} from '@/lib/utils/form-schema';

const { Title, Text, Paragraph } = Typography;
const { TextArea } = Input;

function parseWhitelist(value?: string) {
  return value?.split(/[,，\n]/).map(item => item.trim()).filter(Boolean) ?? [];
}

/**
 * 优先级选项 —— 取值与后端 `oneof=low medium high critical urgent` 严格一致。
 *
 * 优先级不是装饰性字段：后端审批链步骤可配 `condition_priorities`，按申请
 * 自身的优先级决定该层是否适用（如「紧急件加审」）。表单不提供优先级选择，
 * 用户永远只能提交缺省 medium，条件加审层在真实路径上永不触发。
 */
const PRIORITY_OPTIONS: Array<{ label: string; value: ServiceRequestPriority }> = [
  { label: '低 (low)', value: 'low' },
  { label: '中 (medium)', value: 'medium' },
  { label: '高 (high)', value: 'high' },
  { label: '紧急 (critical)', value: 'critical' },
  { label: '加急 (urgent)', value: 'urgent' },
];

export default function ServiceCatalogRequestPage() {
  const id = Number(useParams()?.id);
  return <RequestForm key={id} id={id} />;
}

function RequestForm({ id }: { id: number }) {
  const router = useRouter();
  const { message } = App.useApp();
  const [attempt, setAttempt] = useState(0);
  const locked = useRef(false);
  const [form] = Form.useForm();
  // 提交幂等键：一次提交会话内保持稳定。双击/网络重试携带同一个 requestId，
  // 服务端按 (租户, 申请人, requestId) 去重，避免重复提交导致重复开机器/重复计费。
  // 失败时不重置（重试必须复用同一键），成功跳转后组件卸载自然失效。
  const requestIdRef = useRef<string>('');
  if (!requestIdRef.current) {
    requestIdRef.current =
      typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function'
        ? crypto.randomUUID()
        : `${Date.now()}-${Math.random().toString(36).slice(2)}`;
  }
  // 提交动作态（数据加载由 fetching 负责）。
  const [actionLoading, setActionLoading] = useState(false);
  const [catalog, setCatalog] = useState<ServiceItem | null>(null);
  const [fetching, setFetching] = useState(true);
  const [fetchError, setFetchError] = useState<string | null>(null);
  const user = useAuthStore(state => state.user);
  // 目录 formSchema 解析：空/旧目录返回 null，页面保持原有通用字段不变；
  // 损坏的 schema 显式告警，不静默提交缺失自定义字段的申请。
  const parsedSchema = useMemo(() => parseCatalogFormSchema(catalog?.formSchema), [catalog?.formSchema]);

  useEffect(() => {
    if (!Number.isSafeInteger(id) || id <= 0) {
      setFetching(false);
      setFetchError('服务标识无效，请返回服务目录重新选择');
      return;
    }
    setFetching(true);
    setFetchError(null);
    let cancelled = false;
    ServiceCatalogApi.getService(String(id))
      .then(item => {
        if (cancelled) return;
        if (item.status !== 'published' || item.id !== String(id)) {
          setFetchError('所选服务当前不可申请，请返回目录选择其他服务');
          return;
        }
        setCatalog(item);
      })
      .catch(() => {
        if (!cancelled) setFetchError('无法加载服务详情，请检查访问权限或重试');
      })
      .finally(() => {
        if (!cancelled) setFetching(false);
      });
    return () => { cancelled = true; };
  }, [id, attempt]);

  useEffect(() => {
    if (user) {
      form.setFieldsValue({ requesterName: user.name, requesterEmail: user.email });
    }
  }, [form, user]);

  const onFinish = async (values: Record<string, unknown>) => {
    if (locked.current || !catalog || fetchError) return;
    locked.current = true;
    setActionLoading(true);
    try {
      const expireAt: Dayjs | undefined = values.expireAt as Dayjs | undefined;
      // 优先级走顶层字段：后端 CreateServiceRequestRequest 优先读顶层 priority，
      // 仅在顶层缺失时才回退读 formData.priority。放在顶层避免与自定义表单
      // 字段同名时被 formData 覆盖。
      const priority = (values.priority as ServiceRequestPriority) || 'medium';
      const payload: CreateServiceRequestRequest = {
        serviceId: String(id),
        requestId: requestIdRef.current,
        priority,
        formData: {
          requesterName: values.requesterName as string,
          requesterEmail: values.requesterEmail as string,
          title: values.title as string,
          reason: values.reason as string,
          quantity: values.quantity as number,
          expectedAt: values.expectedAt ? (values.expectedAt as Dayjs).toISOString() : undefined,
          costCenter: values.costCenter as string,
          dataClassification: (values.dataClassification as string) || 'internal',
          needsPublicIp: (values.needsPublicIp as boolean) || false,
          sourceIpWhitelist: values.needsPublicIp
            ? parseWhitelist(values.sourceIpWhitelist as string)
            : undefined,
          complianceAck: !!values.complianceAck,
          expireAt: expireAt ? expireAt.toISOString() : undefined,
          ...extractCustomFormData(values, parsedSchema.schema),
        },
      };

      await ServiceCatalogApi.createServiceRequest(payload);
    } catch (e: unknown) {
      locked.current = false;
      setActionLoading(false);
      message.error(e instanceof Error ? e.message : '提交失败，请检查申请内容后重试');
      return;
    }
    message.success('申请已提交，可在“我的请求”查看进度');
    router.push('/my-requests');
  };

  if (fetching) {
    return (
      <div className='flex items-center justify-center min-h-[400px]'>
        <Spin size='large' />
      </div>
    );
  }

  return (
    <div className='max-w-3xl mx-auto p-6'>
      <Breadcrumb
        items={[{ title: '服务目录', href: '/service-catalog' }, { title: '提交申请' }]}
        className='mb-4'
      />
      <Card>
        <Space className='mb-4'>
          <Button
            icon={<ArrowLeft />}
            onClick={() => {
              try {
                router.push('/service-catalog');
              } catch (navErr) {
                console.error('[nav]', navErr);
                message.error('导航失败，请稍后重试');
              }
            }}
          >
            返回
          </Button>
          <Title level={3} style={{ margin: 0 }}>
            申请服务
          </Title>
        </Space>

        {fetchError && (
          <Alert
            type='error'
            showIcon
            className='mb-4'
            title={fetchError}
            action={Number.isSafeInteger(id) && id > 0 && (
              <Button onClick={() => setAttempt(n => n + 1)}>重新加载</Button>
            )}
          />
        )}

        {parsedSchema.errors.length > 0 && (
          <Alert
            type='warning'
            showIcon
            className='mb-4'
            title='该服务的申请表单配置无效，请联系管理员修正后再提交'
            description={parsedSchema.errors.join('；')}
          />
        )}

        {catalog && (
          <Alert
            type='info'
            showIcon
            className='mb-4'
            title={
              <div className='flex items-center justify-between gap-3 flex-wrap'>
                <Text strong className='!text-base'>
                  {catalog.name}
                </Text>
                <Space size={4} wrap>
                  {catalog.deliveryDays != null && catalog.deliveryDays > 0 && (
                    <Tag icon={<Clock />} color='blue'>
                      交付时长 {catalog.deliveryDays} 天
                    </Tag>
                  )}
                  <Tag>{catalog.requiresApproval ? '提交后需审批' : '无需审批'}</Tag>
                  {catalog.category && <Tag>{catalog.category}</Tag>}
                </Space>
              </div>
            }
            description={
              catalog.fullDescription ? (
                <div className='text-gray-600 leading-relaxed'>{catalog.fullDescription}</div>
              ) : null
            }
          />
        )}

        <Divider />

        <Form form={form} layout='vertical' onFinish={onFinish} scrollToFirstError
          disabled={actionLoading || !catalog}>
          <div className='grid grid-cols-1 sm:grid-cols-2 gap-4'>
            <Form.Item name='requesterName' label='申请人'>
              <Input disabled placeholder='当前登录用户' />
            </Form.Item>
            <Form.Item name='requesterEmail' label='联系邮箱'>
              <Input disabled placeholder='当前用户邮箱' />
            </Form.Item>
          </div>
          <Form.Item
            name='title'
            label='申请标题'
            rules={[{ required: true, whitespace: true, message: '请输入申请标题' }]}
          >
            <Input placeholder='一句话说明申请目的' maxLength={200} />
          </Form.Item>

          <Form.Item
            name='reason'
            label='申请理由'
            rules={[
              { required: true, whitespace: true, message: '请输入申请理由' },
              { max: 2000, message: '申请理由不能超过 2000 个字符' },
            ]}
          >
            <TextArea
              rows={4}
              placeholder='请详细说明申请原因、业务场景、紧急程度'
              maxLength={2000}
              showCount
            />
          </Form.Item>

          <div className='grid grid-cols-1 sm:grid-cols-2 gap-4'>
            <Form.Item name='quantity' label='数量' initialValue={1}
              rules={[{ required: true, type: 'integer', min: 1, max: 100, message: '请输入 1 到 100 之间的整数' }]}>
              <InputNumber className="w-full" />
            </Form.Item>
            <Form.Item name='expectedAt' label='期望交付时间'>
              <DatePicker showTime style={{ width: '100%' }} />
            </Form.Item>
          </div>

          <div className='grid grid-cols-1 sm:grid-cols-2 gap-4'>
            <Form.Item name='costCenter' label='成本中心'>
              <Input placeholder='例如 CC-1001' />
            </Form.Item>
            <Form.Item name='dataClassification' label='数据分级' initialValue='internal'>
              <Select
                options={[
                  { label: '公开 (public)', value: 'public' },
                  { label: '内部 (internal)', value: 'internal' },
                  { label: '机密 (confidential)', value: 'confidential' },
                  { label: '绝密 (restricted)', value: 'restricted' },
                ]}
              />
            </Form.Item>
          </div>

          <Form.Item
            name='priority'
            label='优先级'
            initialValue='medium'
            extra='优先级决定审批链中的条件审批层是否适用（如「紧急件加审」）。'
          >
            <Select options={PRIORITY_OPTIONS} />
          </Form.Item>

          <Form.Item name='needsPublicIp' valuePropName='checked'>
            <Checkbox>需要公网 IP</Checkbox>
          </Form.Item>

          <Form.Item noStyle dependencies={['needsPublicIp']}>
            {({ getFieldValue }) => getFieldValue('needsPublicIp') && (
              <Form.Item name="sourceIpWhitelist" label="来源 IP 白名单" required
                extra="多个地址或网段可用中文或英文逗号分隔"
                rules={[{ validator: (_, value) => parseWhitelist(value).length
                  ? Promise.resolve() : Promise.reject(new Error('请填写至少一个来源 IP 或网段')) }]}>
                <Input placeholder="例如 192.0.2.1，198.51.100.0/24" />
              </Form.Item>
            )}
          </Form.Item>

          <Form.Item
            name="expireAt"
            label="资源过期时间"
            extra="请选择晚于当前时间的日期和时间"
            rules={[
              { required: true, message: '请选择资源过期时间' },
              { validator: (_, value?: Dayjs) => !value || value.isAfter(dayjs())
                ? Promise.resolve() : Promise.reject(new Error('过期时间必须晚于当前时间')) },
            ]}
          >
            <DatePicker
              showTime
              style={{ width: '100%' }}
              disabledDate={d => d && d.isBefore(dayjs().startOf('day'))}
            />
          </Form.Item>

          {parsedSchema.schema && parsedSchema.schema.fields.length > 0 && (
            <>
              <Divider>自定义申请字段</Divider>
              {parsedSchema.schema.fields.map(field => (
                <Form.Item
                  key={field.key}
                  name={field.key}
                  label={field.label}
                  rules={buildCatalogFormRules(field)}
                >
                  {field.type === 'text' && (
                    <Input
                      placeholder={field.placeholder}
                      maxLength={field.maxLength}
                    />
                  )}
                  {field.type === 'textarea' && (
                    <TextArea
                      rows={3}
                      placeholder={field.placeholder}
                      maxLength={field.maxLength}
                      showCount
                    />
                  )}
                  {field.type === 'number' && (
                    <InputNumber
                      className='w-full'
                      placeholder={field.placeholder}
                      min={field.min}
                      max={field.max}
                    />
                  )}
                  {field.type === 'select' && (
                    <Select
                      placeholder={field.placeholder || `请选择${field.label}`}
                      allowClear
                      options={(field.options || []).map(opt => ({ label: opt, value: opt }))}
                    />
                  )}
                  {field.type === 'date' && (
                    <DatePicker style={{ width: '100%' }} placeholder={field.placeholder} />
                  )}
                </Form.Item>
              ))}
            </>
          )}

          <Form.Item
            name='complianceAck'
            valuePropName='checked'
            rules={[
              {
                validator: (_, value) =>
                  value
                    ? Promise.resolve()
                    : Promise.reject(new Error('请确认已知悉相关合规与安全要求')),
              },
            ]}
          >
            <Checkbox>
              我已知悉本服务的合规要求与安全策略，并承诺仅将资源用于申请所述的合法业务场景
            </Checkbox>
          </Form.Item>

          <Form.Item>
            <Space>
              <Button
                type='primary'
                htmlType='submit'
                icon={<Send />}
                loading={actionLoading}
                disabled={actionLoading || !catalog || !!fetchError}
              >
                提交申请
              </Button>
              <Button
                onClick={() => {
                  try {
                    router.push('/service-catalog');
                  } catch (navErr) {
                    console.error('[nav]', navErr);
                    message.error('导航失败，请稍后重试');
                  }
                }}
              >
                取消
              </Button>
            </Space>
          </Form.Item>
        </Form>
      </Card>
    </div>
  );
}
