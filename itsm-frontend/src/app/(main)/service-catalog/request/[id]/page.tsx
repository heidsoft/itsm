'use client';

/**
 * 服务目录申请页面
 */

import React, { useState, useEffect, useRef } from 'react';
import { useParams, useRouter } from 'next/navigation';
import {
  Card,
  Form,
  Input,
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
import { httpClient } from '@/lib/api/http-client';
import { useAuthStore } from '@/lib/store/auth-store';
import type { CreateServiceRequestRequest } from '@/types/service-catalog';

const { Title, Text, Paragraph } = Typography;
const { TextArea } = Input;

interface CatalogInfo {
  id: number;
  name: string;
  category?: string;
  description?: string;
  deliveryTime?: number;
}

export default function ServiceCatalogRequestPage() {
  const params = useParams();
  const router = useRouter();
  const { message } = App.useApp();
  const id = Number(params?.id);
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
  const [catalog, setCatalog] = useState<CatalogInfo | null>(null);
  const [fetching, setFetching] = useState(true);
  const [fetchError, setFetchError] = useState<string | null>(null);
  const user = useAuthStore(state => state.user);

  useEffect(() => {
    if (!id) {
      setFetching(false);
      setFetchError('服务标识无效，请返回服务目录重新选择');
      return;
    }
    setFetching(true);
    setFetchError(null);
    // 拉取服务目录详情
    httpClient
      .get<unknown>(`/api/v1/service-catalogs/${id}`)
      .then((data: unknown) => {
        const raw = data as Record<string, unknown>;
        setCatalog((raw?.data ?? raw) as CatalogInfo);
      })
      .catch(() => {
        // 兜底：列表接口
        return httpClient
          .get<unknown>('/api/v1/service-catalogs', { page: 1, size: 100 })
          .then((list: unknown) => {
            const raw = list as Record<string, unknown>;
            const items = (raw?.data as Record<string, unknown>)?.items ?? raw?.items ?? [];
            const found = (items as CatalogInfo[]).find((it) => it.id === id);
            if (found) {
              setCatalog(found);
            } else {
              setFetchError('未找到所选服务，该服务可能已下架');
            }
          });
      })
      .catch(() => setFetchError('服务信息加载失败，请稍后重试'))
      .finally(() => setFetching(false));
  }, [id]);

  useEffect(() => {
    if (user) {
      form.setFieldsValue({ requesterName: user.name, requesterEmail: user.email });
    }
  }, [form, user]);

  const onFinish = async (values: Record<string, unknown>) => {
    setActionLoading(true);
    try {
      const expireAt: Dayjs | undefined = values.expireAt as Dayjs | undefined;
      const payload: CreateServiceRequestRequest = {
        serviceId: String(id),
        requestId: requestIdRef.current,
        formData: {
          requesterName: values.requesterName as string,
          requesterEmail: values.requesterEmail as string,
          title: values.title as string,
          reason: values.reason as string,
          quantity: (values.quantity as number) || 1,
          expectedAt: values.expectedAt ? (values.expectedAt as Dayjs).toISOString() : undefined,
          costCenter: values.costCenter as string,
          dataClassification: (values.dataClassification as string) || 'internal',
          needsPublicIp: (values.needsPublicIp as boolean) || false,
          sourceIpWhitelist: values.sourceIpWhitelist
            ? (values.sourceIpWhitelist as string)
                .split(',')
                .map((s: string) => s.trim())
                .filter(Boolean)
            : undefined,
          complianceAck: !!values.complianceAck,
          expireAt: expireAt ? expireAt.toISOString() : undefined,
        },
      };

      await ServiceCatalogApi.createServiceRequest(payload);
      message.success('申请已提交，等待审批');
      try {
        router.push('/my-requests');
      } catch (navErr) {
        console.error('[nav]', navErr);
        message.error('导航失败，请稍后重试');
      }
    } catch (e: unknown) {
      message.error('提交失败：' + (e instanceof Error ? e.message : '未知错误'));
    } finally {
      setActionLoading(false);
    }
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
            action={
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
                返回服务目录
              </Button>
            }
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
                  {catalog.deliveryTime != null && catalog.deliveryTime > 0 && (
                    <Tag icon={<Clock />} color='blue'>
                      交付时长 {catalog.deliveryTime} 天
                    </Tag>
                  )}
                  {catalog.category && <Tag>{catalog.category}</Tag>}
                </Space>
              </div>
            }
            description={
              catalog.description ? (
                <div className='text-gray-600 leading-relaxed'>{catalog.description}</div>
              ) : null
            }
          />
        )}

        <Divider />

        <Form form={form} layout='vertical' onFinish={onFinish}>
          <div className='grid grid-cols-2 gap-4'>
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
            rules={[{ required: true, message: '请输入申请标题' }]}
          >
            <Input placeholder='一句话说明申请目的' maxLength={200} />
          </Form.Item>

          <Form.Item
            name='reason'
            label='申请理由'
            rules={[{ required: true, message: '请输入申请理由' }]}
          >
            <TextArea
              rows={4}
              placeholder='请详细说明申请原因、业务场景、紧急程度'
              maxLength={2000}
            />
          </Form.Item>

          <div className='grid grid-cols-2 gap-4'>
            <Form.Item name='quantity' label='数量' initialValue={1}>
              <Input type='number' min={1} max={100} />
            </Form.Item>
            <Form.Item name='expectedAt' label='期望交付时间'>
              <DatePicker showTime style={{ width: '100%' }} />
            </Form.Item>
          </div>

          <div className='grid grid-cols-2 gap-4'>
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

          <Form.Item name='needsPublicIp' valuePropName='checked'>
            <Checkbox>需要公网 IP</Checkbox>
          </Form.Item>

          <Form.Item
            name='sourceIpWhitelist'
            label='来源 IP 白名单（多个以英文逗号分隔）'
            dependencies={['needsPublicIp']}
          >
            <Input placeholder='例如 1.2.3.4, 10.0.0.0/8' />
          </Form.Item>

          <Divider />

          <Form.Item
            name='expireAt'
            label='资源过期时间（到期自动回收）'
            extra='若不填写，则按服务目录默认策略'
          >
            <DatePicker
              showTime
              style={{ width: '100%' }}
              disabledDate={d => d && d.isBefore(dayjs().startOf('day'))}
            />
          </Form.Item>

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
                disabled={!catalog || !!fetchError}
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
