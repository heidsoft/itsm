'use client';

import React, { useRef, useState } from 'react';
import { serverErrorMessage } from '@/lib/api/http-client';
import { useUnsavedChangesGuard } from '@/components/cmdb/useUnsavedChangesGuard';
import { useRouter } from 'next/navigation';
import {
  App,
  Button,
  Card,
  Col,
  DatePicker,
  Form,
  Input,
  Row,
  Select,
  Space,
  Typography,
} from 'antd';
import { ArrowLeft } from 'lucide-react';
import dayjs, { type Dayjs } from 'dayjs';
import AffectedCISelect from '@/components/change/AffectedCISelect';
import { ChangeApi, type ChangeRequest } from '@/lib/api/change-api';
import { useI18n } from '@/lib/i18n';

const { Title, Text } = Typography;
const { TextArea } = Input;

// 表单值类型：DatePicker 用 Dayjs，affectedCis 用配置项 ID 字符串数组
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

const CreateChangePage: React.FC = () => {
  const router = useRouter();
  const { t } = useI18n();
  const { message } = App.useApp();
  const [form] = Form.useForm<ChangeFormValues>();
  // 提交动作态（表单页首帧是空表单，无列表假空态问题）
  const [actionLoading, setActionLoading] = useState(false);
  const submitting = useRef(false);
  const { markDirty, clearDirty, confirmLeave } = useUnsavedChangesGuard(router);
  const leave = () => confirmLeave(() => router.push('/changes'));

  const handleSubmit = async (values: ChangeFormValues) => {
    if (submitting.current) return;
    submitting.current = true;
    setActionLoading(true);
    try {
      const [start, end] = values.plannedRange ?? [];
      const payload: ChangeRequest = {
        title: values.title.trim(),
        description: values.description.trim(),
        justification: values.justification.trim(),
        type: values.type,
        priority: values.priority,
        impactScope: values.impactScope,
        riskLevel: values.riskLevel,
        plannedStartDate: start ? start.toISOString() : undefined,
        plannedEndDate: end ? end.toISOString() : undefined,
        implementationPlan: values.implementationPlan.trim(),
        rollbackPlan: values.rollbackPlan.trim(),
        affectedCis: values.affectedCis ?? [],
        relatedTickets: [],
      };

      await ChangeApi.createChange(payload);
      clearDirty();
      message.success(t('changes.createSuccess'));
      router.push('/changes');
    } catch (err) {
      message.error(serverErrorMessage(err, t('changes.createFailed')));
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
          返回变更列表
        </Button>
        <Title level={2} className="!mb-1 !mt-2">
          新建变更请求
        </Title>
        <Text type="secondary">保存后为草稿。请在变更详情中核对实施计划和回滚方案，再提交审批。</Text>
      </div>

      <Card className="shadow-sm rounded-lg">
        <Form<ChangeFormValues>
          form={form}
          data-testid="change-create-form"
          layout="vertical"
          initialValues={{
            type: 'normal',
            priority: 'medium',
            impactScope: 'medium',
            riskLevel: 'medium',
          }}
          onFinish={handleSubmit}
          onValuesChange={markDirty}
          disabled={actionLoading}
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
            <Input
              placeholder="简要描述变更内容"
              allowClear
              data-testid="change-title-input"
            />
          </Form.Item>

          <Form.Item
            label="详细描述"
            name="description"
            rules={[{ required: true, whitespace: true, message: '请填写详细描述' }]}
          >
            <TextArea
              data-testid="change-description-input"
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
            rules={[{ required: true, whitespace: true, message: '请填写变更理由' }]}
          >
            <TextArea
              data-testid="change-justification-input"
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
                rules={[{ required: true, message: '请选择变更类型' }]}
              >
                <Select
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
                rules={[{ required: true, message: '请选择优先级' }]}
              >
                <Select options={PRIORITY_OPTIONS} />
              </Form.Item>
            </Col>
          </Row>

          <Row gutter={16}>
            <Col xs={24} md={12}>
              <Form.Item
                label="影响范围"
                name="impactScope"
                rules={[{ required: true, message: '请选择影响范围' }]}
              >
                <Select options={IMPACT_OPTIONS} />
              </Form.Item>
            </Col>
            <Col xs={24} md={12}>
              <Form.Item
                label="风险等级"
                name="riskLevel"
                rules={[{ required: true, message: '请选择风险等级' }]}
              >
                <Select options={RISK_OPTIONS} />
              </Form.Item>
            </Col>
          </Row>

          <Form.Item
            label="计划实施时间"
            name="plannedRange"
            extra="按本地时间填写，结束时间须晚于开始时间。"
            rules={[{ validator: validateRange }]}
          >
            <DatePicker.RangePicker
              allowEmpty={[actionLoading, actionLoading]}
              showTime={{ format: 'HH:mm' }}
              format="YYYY-MM-DD HH:mm"
              disabledDate={current => !!current && current.isBefore(dayjs().startOf('day'))}
              placeholder={['开始时间', '结束时间']}
              className="w-full"
            />
          </Form.Item>

          <Form.Item
            label="受影响的配置项"
            name="affectedCis"
            extra="选择 CMDB 中的配置项，供变更影响分析使用。"
          >
            <AffectedCISelect />
          </Form.Item>

          <Form.Item
            label="实施计划"
            name="implementationPlan"
            rules={[{ required: true, whitespace: true, message: '请填写实施计划' }]}
          >
            <TextArea
              data-testid="change-implementation-input"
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
            rules={[{ required: true, whitespace: true, message: '请填写回滚计划' }]}
          >
            <TextArea
              data-testid="change-rollback-input"
              rows={5}
              placeholder="写明回滚触发条件、恢复步骤和验证方法"
              showCount
              maxLength={3000}
            />
          </Form.Item>

          <Form.Item className="!mb-0 mt-4">
            <Space className="w-full justify-end">
              <Button onClick={leave} disabled={actionLoading}>
                取消
              </Button>
              <Button
                type="primary"
                htmlType="submit"
                loading={actionLoading}
                data-testid="change-submit-button"
              >
                保存变更草稿
              </Button>
            </Space>
          </Form.Item>
        </Form>
      </Card>
    </div>
  );
};

export default CreateChangePage;
