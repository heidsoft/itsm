'use client';

import React, { useRef, useState, useEffect } from 'react';
import { serverErrorMessage } from '@/lib/api/http-client';
import { useUnsavedChangesGuard } from '@/components/cmdb/useUnsavedChangesGuard';
import { useRouter, useParams } from 'next/navigation';
import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Form,
  Input,
  Row,
  Select,
  Space,
  Typography,
} from 'antd';
import { ArrowLeft, Lock, Save } from 'lucide-react';
import dayjs, { type Dayjs } from 'dayjs';
import { AppDateRangePicker } from '@/components/ui/AppDatePicker';
import AffectedCISelect from '@/components/change/AffectedCISelect';
import { ChangeApi, type ChangeRequest, type Change } from '@/lib/api/change-api';
import { useI18n } from '@/lib/i18n';

const { Title, Text } = Typography;
const { TextArea } = Input;

interface ChangeFormValues {
  title: string;
  description: string;
  justification: string;
  type: ChangeRequest['type'];
  priority: ChangeRequest['priority'];
  impactScope: ChangeRequest['impactScope'];
  riskLevel: ChangeRequest['riskLevel'];
  plannedRange?: [Dayjs, Dayjs];
  affectedCis?: string[];
  implementationPlan: string;
  rollbackPlan: string;
}

const TYPE_OPTIONS: Array<{ value: ChangeRequest['type']; label: string; hint?: string }> = [
  { value: 'normal', label: '普通变更', hint: '标准审批流程' },
  { value: 'standard', label: '标准变更', hint: '预授权、低风险' },
  { value: 'emergency', label: '紧急变更', hint: '走应急审批' },
];

const PRIORITY_OPTIONS: Array<{ value: ChangeRequest['priority']; label: string }> = [
  { value: 'critical', label: '紧急' },
  { value: 'high', label: '高' },
  { value: 'medium', label: '中' },
  { value: 'low', label: '低' },
];

const IMPACT_OPTIONS: Array<{ value: ChangeRequest['impactScope']; label: string }> = [
  { value: 'high', label: '高（影响核心业务）' },
  { value: 'medium', label: '中（影响部分业务或用户）' },
  { value: 'low', label: '低（影响较小或无影响）' },
];

const RISK_OPTIONS: Array<{ value: ChangeRequest['riskLevel']; label: string }> = [
  { value: 'high', label: '高' },
  { value: 'medium', label: '中' },
  { value: 'low', label: '低' },
];

// 不允许编辑的状态（已审批通过/实施中/已完成/已关闭）。
// 这些字面量必须逐字等于后端返回值（实施中是 in_progress，不存在 implementing）；
// 拼错不会报错，只会让只读守卫静默失效。
const READONLY_STATUSES: string[] = ['approved', 'in_progress', 'completed', 'closed'];

const EditChangePage: React.FC = () => {
  const router = useRouter();
  const params = useParams();
  const id = params?.id as string;
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<ChangeFormValues>();
  // 提交动作态（数据加载由 fetching 负责）
  const [actionLoading, setActionLoading] = useState(false);
  const submitting = useRef(false);
  const { markDirty, clearDirty, confirmLeave } = useUnsavedChangesGuard(router);
  const leave = () => confirmLeave(() => router.push(`/changes/${id}`));
  const [fetching, setFetching] = useState(false);
  const [changeData, setChangeData] = useState<Change | null>(null);
  const [isReadonly, setIsReadonly] = useState(false);

  const locked = changeData?.status !== 'draft';

  // Fetch change data
  useEffect(() => {
    if (!id) return;

    let active = true;
    const fetchChange = async () => {
      setFetching(true);
      try {
        const resp = await ChangeApi.getChange(Number(id));
        if (!active) return;
        const data = resp;
        setChangeData(data);

        // 状态守卫：已审批/实施中/已完成的变更不允许编辑
        setIsReadonly(READONLY_STATUSES.includes(data.status));

        // 解析计划时间
        const plannedRange: [Dayjs, Dayjs] | undefined =
          data.plannedStartDate && data.plannedEndDate
            ? [dayjs(data.plannedStartDate), dayjs(data.plannedEndDate)]
            : undefined;

        form.setFieldsValue({
          title: data.title,
          description: data.description,
          justification: data.justification,
          type: data.type,
          priority: data.priority,
          impactScope: data.impactScope,
          riskLevel: data.riskLevel,
          plannedRange,
          affectedCis: data.affectedCis ?? [],
          implementationPlan: data.implementationPlan,
          rollbackPlan: data.rollbackPlan,
        });
      } catch (error) {
        if (!active) return;
        message.error(t('changes.getFailed') || '加载变更详情失败');
        router.push('/changes');
      } finally {
        if (active) setFetching(false);
      }
    };

    void fetchChange();
    return () => { active = false; };
  }, [id, form, router, message, t]);

  const handleSubmit = async (values: ChangeFormValues) => {
    if (!id || isReadonly || fetching || !changeData) return;

    if (submitting.current) return;
    submitting.current = true;
    setActionLoading(true);
    try {
      const [start, end] = values.plannedRange ?? [];
      const payload: Partial<ChangeRequest> = {
        title: values.title.trim(),
        description: values.description.trim(),
        plannedStartDate: start?.toISOString(),
        plannedEndDate: end?.toISOString(),
      };
      if (!locked) {
        payload.justification = values.justification.trim();
        payload.type = values.type;
        payload.priority = values.priority;
        payload.impactScope = values.impactScope;
        payload.riskLevel = values.riskLevel;
        payload.implementationPlan = values.implementationPlan.trim();
        payload.rollbackPlan = values.rollbackPlan.trim();
        payload.affectedCis = values.affectedCis ?? [];
      }

      await ChangeApi.updateChange(Number(id), payload);
      clearDirty();
      message.success(t('common.operationSuccess') || '变更更新成功');
      router.push(`/changes/${id}`);
    } catch (err) {
      message.error(serverErrorMessage(err, '变更更新失败，已保留填写内容，请重试'));
      submitting.current = false;
      setActionLoading(false);
    }
  };

  const validateRange = (_: unknown, value?: [Dayjs, Dayjs]) => {
    if (!value || !value[0] || !value[1]) return Promise.resolve();
    if (!value[1].isAfter(value[0], 'minute')) {
      return Promise.reject(new Error('结束时间必须晚于开始时间'));
    }
    return Promise.resolve();
  };

  return (
    <div className="mx-auto max-w-4xl p-4 md:p-6">
      <div className="mb-6">
        <Button
          type="link"
          icon={<ArrowLeft size={16} />}
          onClick={leave}
          className="!px-0"
        >
          返回变更详情
        </Button>
        <Title level={2} className="!mb-1 !mt-2">
          编辑变更请求 #{id}
        </Title>
        <Text type="secondary">修改 IT 基础设施或服务变更请求</Text>
      </div>

      {locked && changeData && !isReadonly && (
        <Alert type="info" showIcon className="mb-4"
          title="当前可修改标题、描述和计划时间。调整风险、配置项或实施方案前，请先退回草稿。" />
      )}
      {/* 状态守卫提示 */}
      {isReadonly && (
        <Alert
          type="warning"
          showIcon
          icon={<Lock />}
          title="该变更已进入不可编辑状态"
          description="已审批通过、实施中或已完成的变更不允许修改。如需修改，请发起变更申请。"
          className="mb-4"
          action={
            <Button size="small" onClick={() => router.push(`/changes/${id}`)}>
              返回详情
            </Button>
          }
        />
      )}

      <Card className="shadow-sm rounded-lg" loading={fetching}>
        <Form<ChangeFormValues>
          form={form}
          layout="vertical"
          onFinish={handleSubmit}
          onValuesChange={markDirty}
          disabled={actionLoading || isReadonly || !changeData}
          scrollToFirstError={{ focus: true }}
        >
          <Form.Item
            label="变更标题"
            name="title"
            rules={[
              { required: true, whitespace: true, message: '请输入变更标题' },
              { max: 200, message: '标题不超过 200 字' },
            ]}
          >
            <Input placeholder="简要描述变更内容" allowClear />
          </Form.Item>

          <Form.Item
            label="详细描述"
            name="description"
            rules={[{ required: true, whitespace: true, message: '请填写详细描述' }]}
          >
            <TextArea
              rows={4}
              placeholder="请详细说明变更的目的、范围和内容..."
              showCount
              maxLength={2000}
            />
          </Form.Item>

          <Form.Item
            label="变更理由"
            name="justification"
            tooltip="解释为什么需要此变更，例如关联的问题或业务需求"
            rules={locked ? [] : [{ required: true, whitespace: true, message: '请填写变更理由' }]}
          >
            <TextArea
              disabled={locked || actionLoading}
              rows={3}
              placeholder="例如：解决问题 PRB-XXXXX，满足新业务需求等"
              showCount
              maxLength={1000}
            />
          </Form.Item>

          <Row gutter={16}>
            <Col xs={24} md={12}>
              <Form.Item
                label="变更类型"
                name="type"
                rules={locked ? [] : [{ required: true, message: '请选择变更类型' }]}
              >
                <Select
                  disabled={locked || actionLoading}
                  options={TYPE_OPTIONS.map(o => ({
                    value: o.value,
                    label: (
                      <span>
                        {o.label}
                        {o.hint && (
                          <Text type="secondary" className="ml-2 text-xs">
                            {o.hint}
                          </Text>
                        )}
                      </span>
                    ),
                  }))}
                />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item
                label="优先级"
                name="priority"
                rules={locked ? [] : [{ required: true, message: '请选择优先级' }]}
              >
                <Select disabled={locked || actionLoading} options={PRIORITY_OPTIONS} />
              </Form.Item>
            </Col>
          </Row>

          <Row gutter={16}>
            <Col xs={24} md={12}>
              <Form.Item
                label="影响范围"
                name="impactScope"
                rules={locked ? [] : [{ required: true, message: '请选择影响范围' }]}
              >
                <Select disabled={locked || actionLoading} options={IMPACT_OPTIONS} />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item
                label="风险等级"
                name="riskLevel"
                rules={locked ? [] : [{ required: true, message: '请选择风险等级' }]}
              >
                <Select disabled={locked || actionLoading} options={RISK_OPTIONS} />
              </Form.Item>
            </Col>
          </Row>

          <Form.Item
            label="计划实施时间"
            name="plannedRange"
            extra="按本地时间填写，结束时间须晚于开始时间。"
            rules={[{ validator: validateRange }]}
          >
            <AppDateRangePicker
              presets={[]}
              allowClear={!changeData?.plannedStartDate && !changeData?.plannedEndDate}
              allowEmpty={isReadonly || actionLoading || !changeData ? [true, true] : [false, false]}
              showTime={{ format: 'HH:mm' }}
              disabledDate={(current: Dayjs) => !!current && current.isBefore(dayjs().startOf('day'))}
              placeholder={['开始时间', '结束时间']}
            />
          </Form.Item>

          <Form.Item
            label="受影响的配置项"
            name="affectedCis"
            extra="选择 CMDB 中的配置项，供变更影响分析使用。"
          >
            <AffectedCISelect disabled={locked || actionLoading} />
          </Form.Item>

          <Form.Item
            label="实施计划"
            name="implementationPlan"
            rules={locked ? [] : [{ required: true, whitespace: true, message: '请填写实施计划' }]}
          >
            <TextArea
              disabled={locked || actionLoading}
              rows={5}
              placeholder="按顺序列出准备工作、实施步骤和验证方法"
              showCount
              maxLength={3000}
            />
          </Form.Item>

          <Form.Item
            label="回滚计划"
            name="rollbackPlan"
            tooltip="变更失败时如何回退"
            rules={locked ? [] : [{ required: true, whitespace: true, message: '请填写回滚计划' }]}
          >
            <TextArea
              disabled={locked || actionLoading}
              rows={5}
              placeholder="写明回滚触发条件、恢复步骤和验证方法"
              showCount
              maxLength={3000}
            />
          </Form.Item>

          <Form.Item className="!mb-0 mt-4">
            <Space className="w-full justify-end">
              <Button onClick={leave} disabled={actionLoading}>
                {isReadonly ? '返回详情' : '取消'}
              </Button>
              {!isReadonly && (
                <Button type="primary" htmlType="submit" loading={actionLoading} icon={<Save size={16} />}>
                  保存修改
                </Button>
              )}
            </Space>
          </Form.Item>
        </Form>
      </Card>
    </div>
  );
};

export default EditChangePage;
