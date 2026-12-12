'use client';

import React, { useEffect, useState } from 'react';
import { Card, Descriptions, Tag, Button, Alert, Spin, Empty } from 'antd';
import { useParams, useRouter } from 'next/navigation';
import { ServiceCatalogApi } from '@/lib/api/service-catalog-api';
import type { ServiceItem } from '@/types/service-catalog';
import { useI18n } from '@/lib/i18n';

// 服务目录状态映射
const serviceStatusMap: Record<string, { text: string; color: string }> = {
  published: { text: '已发布', color: 'green' },
  draft: { text: '草稿', color: 'default' },
  retired: { text: '已停用', color: 'default' },
  archived: { text: '已归档', color: 'gray' },
};

export default function ServiceDetailPage() {
  const params = useParams();
  const router = useRouter();
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const { t } = useI18n();
  const [service, setService] = useState<ServiceItem | null>(null);
  const [loading, setLoading] = useState(true);

  const serviceId = params.id as string;

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setFailed(false);
    ServiceCatalogApi.getService(serviceId)
      .then(data => { if (!cancelled) setService(data); })
      .catch(() => { if (!cancelled) setFailed(true); })
      .finally(() => { if (!cancelled) setLoading(false); });
    return () => { cancelled = true; };
  }, [serviceId, attempt]);

  if (failed) {
    return <Alert type="error" showIcon title="无法加载服务详情，请检查访问权限或重试"
      action={<div className="flex gap-2">
        <Button onClick={() => setAttempt(n => n + 1)}>重新加载</Button>
        <Button onClick={() => router.push('/service-catalog')}>返回目录</Button>
      </div>} />;
  }

  if (loading) {
    return <Spin className="flex justify-center py-12" />;
  }

  if (!service || service.id !== serviceId) {
    return <Empty description={t('service.notFound')} />;
  }

  return (
    <div className="p-6">
      <Card>
        <Descriptions title={service.name} bordered column={{ xs: 1, sm: 2 }}>
          <Descriptions.Item label={t('ticketDetail.labelCategory')}>{service.category}</Descriptions.Item>
          <Descriptions.Item label={t('ticketDetail.labelStatus')}>
            <Tag color={serviceStatusMap[service.status]?.color || 'default'}>{serviceStatusMap[service.status]?.text || service.status}</Tag>
          </Descriptions.Item>
          <Descriptions.Item label={t('ticketDetail.labelDescription')} span="filled">
            {service.shortDescription}
          </Descriptions.Item>
          <Descriptions.Item label="审批要求">
            {service.requiresApproval ? '提交后需审批' : '无需审批'}
          </Descriptions.Item>
          <Descriptions.Item label={t('service.deliveryTime')}>
            {service.deliveryDays != null ? `${service.deliveryDays} 天` : '未配置'}
          </Descriptions.Item>
        </Descriptions>

        <div className="mt-6 flex gap-4">
          <Button
            type="primary"
            disabled={service.status !== 'published'}
            onClick={() => router.push(`/service-catalog/request/${serviceId}`)}
          >
            {t('service.request')}
          </Button>
          <Button onClick={() => router.push('/service-catalog')}>{t('common.back')}</Button>
        </div>
      </Card>
    </div>
  );
}
