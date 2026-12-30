'use client';

/**
 * 服务请求分派/转派履约责任人弹窗（共享组件）。
 *
 * 为什么抽成共享组件：履约队列列表页与履约详情页都能发起分派，两处各写一份
 * 会漂移——候选过滤口径、履约角色词表、提交后刷新行为一旦不同步，就会出现
 * 「列表能分派、详情不能」或「详情能分派、列表报错」这类操作断点。组件把
 * 弹窗 UI、候选加载与提交逻辑收敛到一处，两个页面只负责传目标单据。
 *
 * 权限口径与后端 handlers/service_request/service.go::canOperateServiceRequest
 * 一致：管理角色（admin/super_admin）可管理全租户已分派请求，其余人仅能分派
 * 自己受理的单据。数据可见性由后端 DataScope 决定，这里只判定操作资格，
 * 不放宽列表/详情读面。
 *
 * 履约角色词表与后端 Service.Assign 的目标资格校验同源（agent/technician/
 * admin/super_admin，主角色或 m2m 附加角色均可）。候选名单只从后端用户列表
 * 读取，前端过滤只是提前收敛交互，后端仍会独立复核同租户/活跃/履约角色。
 */

import React, { useCallback, useEffect, useState } from 'react';
import { App, Modal, Select, Input } from 'antd';

import { ServiceRequestApi } from '@/lib/api/';
import { UserApi } from '@/lib/api/user-api';
import type { User } from '@/lib/api/user-api';
import type { ServiceRequest } from '@/lib/api/service-request-api';

/**
 * 可被分派为履约责任人的角色词表。
 *
 * 与后端 Service.Assign 的目标资格校验同源（主角色或 m2m 附加角色均可）。
 * 这里只做交互层收敛，后端仍独立复核——前端过滤不是授权边界。
 */
export const ASSIGNABLE_ROLES: ReadonlySet<string> = new Set([
  'agent',
  'technician',
  'admin',
  'super_admin',
]);

/** 候选过滤：活跃 + 非当前受理人 + 具备履约角色。 */
export function isAssignableUser(user: User, currentProcessorId?: number | null): boolean {
  if (!user.active) return false;
  if (currentProcessorId != null && user.id === currentProcessorId) return false;
  return (
    ASSIGNABLE_ROLES.has(user.role) ||
    (user.roleNames ?? []).some(name => ASSIGNABLE_ROLES.has(name))
  );
}

export interface ServiceRequestAssignModalProps {
  /** 目标服务请求；null 表示弹窗关闭。 */
  target: ServiceRequest | null;
  /** 关闭回调（提交成功后也会被调用）。 */
  onClose: () => void;
  /** 提交成功回调（父组件据此刷新列表/详情）。 */
  onAssigned?: (serviceRequestId: number) => void;
}

export const ServiceRequestAssignModal: React.FC<ServiceRequestAssignModalProps> = ({
  target,
  onClose,
  onAssigned,
}) => {
  const { message } = App.useApp();
  const [candidates, setCandidates] = useState<User[]>([]);
  const [assigneeId, setAssigneeId] = useState<number | undefined>(undefined);
  const [reason, setReason] = useState('');
  const [loadingCandidates, setLoadingCandidates] = useState(false);
  const [assigning, setAssigning] = useState(false);

  const loadCandidates = useCallback(async (currentProcessorId?: number | null) => {
    setLoadingCandidates(true);
    try {
      const resp = await UserApi.getUsers({ page: 1, pageSize: 100 });
      setCandidates((resp.items ?? []).filter(u => isAssignableUser(u, currentProcessorId)));
    } catch {
      // 候选加载失败必须显式告知并清空候选，绝不能把「加载失败」显示成
      // 「没有可分派的人」——用户会误以为该租户无人可履约。
      setCandidates([]);
      message.error('加载可分派人员失败，请刷新后重试');
    } finally {
      setLoadingCandidates(false);
    }
  }, [message]);

  useEffect(() => {
    if (!target) {
      setCandidates([]);
      setAssigneeId(undefined);
      setReason('');
      return;
    }
    void loadCandidates(target.processorId);
  }, [target, loadCandidates]);

  const handleAssign = async () => {
    if (!target || !assigneeId) return;
    // 重入守卫：连点「确认分派」只发一次请求，后端版本 CAS 保证唯一责任人。
    if (assigning) return;
    setAssigning(true);
    try {
      await ServiceRequestApi.assignServiceRequest(target.id, {
        assigneeId,
        reason,
      });
      message.success('已分派履约责任人');
      onAssigned?.(target.id);
      onClose();
    } catch (e: unknown) {
      // 后端文案原样透出（如「已归属他人的单据不可抢单」「并发分派已有赢家」），
      // 不替换成无信息量的兜底文案。
      message.error(e instanceof Error ? e.message : '分派失败，请刷新后重试');
    } finally {
      setAssigning(false);
    }
  };

  return (
    <Modal
      open={target !== null}
      title="分派履约责任人"
      okText="确认分派"
      cancelText="取消"
      confirmLoading={assigning}
      okButtonProps={{ disabled: !assigneeId }}
      onOk={handleAssign}
      onCancel={onClose}
      destroyOnHidden
    >
      <div className="space-y-3 py-2">
        <div>
          <div className="mb-1 text-sm text-gray-600">
            服务请求 #{target?.id} · {target?.title}
          </div>
          <div className="text-xs text-gray-500">
            当前受理人：{target?.processorId ? `用户 #${target.processorId}` : '待受理'}
          </div>
        </div>
        <div>
          <label className="mb-1 block text-sm font-medium">执行人</label>
          <Select
            aria-label="执行人"
            className="w-full"
            placeholder="选择同租户具备履约资格的执行人"
            loading={loadingCandidates}
            value={assigneeId}
            onChange={setAssigneeId}
            options={candidates.map(u => ({
              value: u.id,
              label: `${u.name || u.username}（${u.username}）`,
            }))}
          />
        </div>
        <div>
          <label className="mb-1 block text-sm font-medium">分派说明（可选）</label>
          <Input.TextArea
            rows={2}
            maxLength={500}
            value={reason}
            onChange={e => setReason(e.target.value)}
            placeholder="例如：转交技术员完成 VPN 权限开通"
          />
        </div>
      </div>
    </Modal>
  );
};

export default ServiceRequestAssignModal;
