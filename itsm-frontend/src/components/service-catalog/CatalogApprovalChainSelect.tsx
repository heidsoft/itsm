'use client';

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { Alert, Select, Space, Tag, Typography } from 'antd';
import { httpClient } from '@/lib/api/http-client';

const { Text } = Typography;

/** 审批链列表项的最小形状：管理页只关心 id / name / entityType / status。 */
interface ApprovalChainOption {
  id: number;
  name: string;
  entityType?: string;
  status?: string;
}

/** 目录绑定的失效状态 → 中文文案与颜色。 */
const BINDING_STATUS_TEXT: Record<string, { text: string; color: string }> = {
  missing: { text: '绑定的审批链已不存在', color: 'red' },
  inactive: { text: '绑定的审批链已停用', color: 'red' },
  wrong_entity_type: { text: '绑定的审批链不适用于服务请求', color: 'red' },
  cross_tenant: { text: '绑定的审批链不属于当前租户', color: 'red' },
};

export interface CatalogApprovalChainSelectProps {
  /** 当前绑定值。0 / undefined 表示使用租户默认审批策略。 */
  value?: number;
  /** 已失效绑定的状态（后端如实回显），用于给出明确提示。 */
  bindingStatus?: string;
  /** 已绑定链名称（后端如实回显），用于在链已删除时仍能说明「原来绑的是哪条」。 */
  bindingName?: string;
  onChange?: (value: number) => void;
  disabled?: boolean;
}

/**
 * 目录专属审批链选择器。
 *
 * 选项范围严格对齐后端约束：只列出本租户、entity_type=service_request、
 * status=active 的审批链。列出停用链或他类型链会让用户选到一个后端必然拒绝的
 * 值——前端能选、后端必拒，是最差的交互。
 *
 * 「使用租户默认审批策略」是显式选项（值为 0），不是空态：目录不绑定专属链
 * 时服务请求回退租户激活链，这与「未绑定」是同一种业务含义，必须能被表达与清除。
 */
export default function CatalogApprovalChainSelect({
  value,
  bindingStatus,
  bindingName,
  onChange,
  disabled,
}: CatalogApprovalChainSelectProps) {
  const [chains, setChains] = useState<ApprovalChainOption[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);

  const loadChains = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const resp = await httpClient.get<unknown>(
        '/api/v1/approval-chains?entityType=service_request&status=active&pageSize=100'
      );
      const raw = resp as { data?: unknown; items?: unknown };
      const body = (raw?.data ?? raw) as
        | { items?: ApprovalChainOption[] }
        | ApprovalChainOption[]
        | undefined;
      const items = Array.isArray(body) ? body : (body?.items ?? []);
      setChains(
        items
          .filter((c) => c && typeof c.id === 'number')
          .map((c) => ({
            id: c.id,
            name: c.name,
            entityType: c.entityType,
            status: c.status,
          }))
      );
    } catch (err) {
      // 加载失败必须显式报错，不能显示成「没有可用的审批链」——
      // 那会让管理员以为租户没配链，实际是读失败。
      setLoadError(err instanceof Error ? err.message : '审批链列表加载失败');
      setChains([]);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadChains();
  }, [loadChains]);

  const options = useMemo(() => {
    const list = chains.map((c) => ({ label: c.name, value: c.id }));
    return [{ label: '使用租户默认审批策略', value: 0 }, ...list];
  }, [chains]);

  const invalidStatus = bindingStatus && bindingStatus !== 'ok' ? BINDING_STATUS_TEXT[bindingStatus] : undefined;

  return (
    <Space direction="vertical" size={4} style={{ width: '100%' }}>
      <Select
        value={value ?? 0}
        onChange={(v) => onChange?.(Number(v))}
        loading={loading}
        disabled={disabled}
        options={options}
        style={{ width: '100%' }}
        placeholder="选择目录专属审批链"
      />
      {loadError && (
        <Alert type="error" showIcon message="审批链列表加载失败" description={loadError} />
      )}
      {invalidStatus && (
        <Alert
          type="warning"
          showIcon
          message={invalidStatus.text}
          description={
            bindingName
              ? `原绑定「${bindingName}」已失效，新提交的申请会按审批策略失败关闭，不会静默回退到其它审批链。请重新选择或清除绑定。`
              : '原绑定已失效，新提交的申请会按审批策略失败关闭，不会静默回退到其它审批链。请重新选择或清除绑定。'
          }
        />
      )}
      {!invalidStatus && bindingStatus === 'ok' && (
        <Tag color="green">已绑定目录专属审批链</Tag>
      )}
      {!bindingStatus && (
        <Text type="secondary" style={{ fontSize: 12 }}>
          未绑定目录专属链时，服务申请按租户针对服务请求的激活审批链执行；租户也没有时使用系统默认审批策略。
        </Text>
      )}
    </Space>
  );
}
