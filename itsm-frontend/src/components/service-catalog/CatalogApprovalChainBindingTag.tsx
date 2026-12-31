'use client';

import React from 'react';
import { Tag, Tooltip, Typography } from 'antd';

const { Text } = Typography;

/** 失效绑定的状态 → 中文文案与颜色。与后端 ApprovalChainBinding* 常量同口径。 */
const INVALID_STATUS: Record<string, { text: string; color: string }> = {
  missing: { text: '审批链已不存在', color: 'red' },
  inactive: { text: '审批链已停用', color: 'red' },
  wrong_entity_type: { text: '审批链类型不匹配', color: 'red' },
  cross_tenant: { text: '审批链跨租户', color: 'red' },
};

export interface CatalogApprovalChainBindingTagProps {
  catalog: {
    approvalChainId?: number;
    approvalChainStatus?: string;
    approvalChainName?: string;
  };
}

/**
 * 目录审批链绑定状态的只读展示。
 *
 * 三态必须分清，不能都显示成「租户默认」：
 *   - 未绑定：目录没有专属链，服务申请按租户激活链 / 系统默认策略执行。
 *   - 已绑定有效：显示链名，管理员知道这个目录走哪条链。
 *   - 绑定失效：显示红色失效标记。静默显示成「未绑定」或「租户默认」都会让
 *     管理员以为配置已清掉，实际运行时是失败关闭——两者行为完全不同。
 */
export default function CatalogApprovalChainBindingTag({
  catalog,
}: CatalogApprovalChainBindingTagProps) {
  const chainId = catalog.approvalChainId ?? 0;
  const status = catalog.approvalChainStatus ?? '';

  if (chainId <= 0) {
    return <Text type="secondary">租户默认</Text>;
  }

  if (status && status !== 'ok') {
    const meta = INVALID_STATUS[status] ?? { text: `审批链绑定失效（${status}）`, color: 'red' };
    return (
      <Tooltip
        title={
          catalog.approvalChainName
            ? `原绑定「${catalog.approvalChainName}」已失效，新申请会失败关闭，不会静默回退到其它审批链`
            : '原绑定已失效，新申请会失败关闭，不会静默回退到其它审批链'
        }
      >
        <Tag color={meta.color}>{meta.text}</Tag>
      </Tooltip>
    );
  }

  return (
    <Tooltip title={catalog.approvalChainName ? `审批链：${catalog.approvalChainName}` : '目录专属审批链'}>
      <Tag color="blue">{catalog.approvalChainName || `审批链 #${chainId}`}</Tag>
    </Tooltip>
  );
}
