'use client';

import React, { useRef, useState, useEffect, Suspense } from 'react';
import { serverErrorMessage } from '@/lib/api/http-client';
import { useUnsavedChangesGuard } from '@/components/cmdb/useUnsavedChangesGuard';
import { useRouter, useSearchParams } from 'next/navigation';
import { ArrowLeft } from 'lucide-react';
import { Form, Input, Select, Button, Card, App, Alert, Spin } from 'antd';
import { ProblemApi } from '@/lib/api/problem-api';
import { ProblemPriority, ProblemCategoryOptions } from '@/constants/problem';
import { useI18n } from '@/lib/i18n';

const { TextArea } = Input;

const CreateProblemPageContent = () => {
  const router = useRouter();
  const { t } = useI18n();
  const searchParams = useSearchParams();
  const [form] = Form.useForm();
  // 提交动作态（表单页首帧是空表单，无列表假空态问题）
  const [actionLoading, setActionLoading] = useState(false);
  const submitting = useRef(false);
  const { markDirty, clearDirty, confirmLeave } = useUnsavedChangesGuard(router);
  const leave = () => confirmLeave(() => router.push('/problems'));
  const { message } = App.useApp();

  useEffect(() => {
    const incidentId = searchParams.get('fromIncidentId');
    const incidentTitle = searchParams.get('incidentTitle');
    const incidentDescription = searchParams.get('incidentDescription');

    if (incidentId) {
      form.setFieldsValue({
        title: `由事件 ${incidentId} 引起的问题: ${incidentTitle || ''}`,
        description: `此问题由以下事件引发：\n事件ID: ${incidentId}\n事件标题: ${
          incidentTitle || ''
        }\n事件描述: ${incidentDescription || ''}`,
      });
    }
  }, [searchParams, form]);

  const handleSubmit = async (values: {
    title: string;
    description: string;
    priority: string;
    category: string;
    rootCause?: string;
    impact?: string;
  }) => {
    if (submitting.current) return;
    submitting.current = true;
    setActionLoading(true);
    try {
      await ProblemApi.createProblem({
        title: values.title,
        description: values.description,
        priority: values.priority,
        category: values.category,
        rootCause: values.rootCause,
        impact: values.impact,
      });

      clearDirty();
      message.success(t('problems.createSuccess'));
      router.push('/problems');
    } catch (error) {
      message.error(serverErrorMessage(error, t('problems.createFailed')));
      submitting.current = false;
      setActionLoading(false);
    }
  };

  const priorityOptions = [
    { value: ProblemPriority.LOW, label: '低' },
    { value: ProblemPriority.MEDIUM, label: '中' },
    { value: ProblemPriority.HIGH, label: '高' },
    { value: ProblemPriority.CRITICAL, label: '紧急' },
  ];

  return (
    <div className="mx-auto max-w-4xl p-4 md:p-6">
      <header className="mb-8">
        <button
          onClick={leave}
          className="flex items-center text-blue-600 hover:underline mb-4"
          aria-label="返回问题列表"
        >
          <ArrowLeft className="w-5 h-5 mr-2" />
          返回问题列表
        </button>
        <h2 className="text-2xl font-semibold">新建问题</h2>
        <p className="text-gray-500 mt-1">先登记反复出现的故障或潜在隐患，调查后可补充根因和影响范围。</p>
      </header>

      <Card className="shadow-md">
        <Form
          form={form}
          layout="vertical"
          onFinish={handleSubmit}
          onValuesChange={markDirty}
          disabled={actionLoading}
          scrollToFirstError={{ focus: true }}
          initialValues={{
            priority: ProblemPriority.MEDIUM,
            category: '系统问题',
          }}
        >
          {searchParams.get('fromIncidentId') && (
            <Alert
              title={`已从事件 #${searchParams.get('fromIncidentId')} 预填内容，请核对标题和描述。`}
              type="info"
              showIcon
              className="mb-6"
            />
          )}

          <Form.Item
            label="问题标题"
            name="title"
            rules={[
              { required: true, whitespace: true, message: '请输入问题标题' },
              { min: 2, max: 200, message: '标题长度应在2-200字符之间' },
            ]}
          >
            <Input maxLength={200} showCount placeholder="例如：办公区网络每天上午间歇性中断" />
          </Form.Item>

          <Form.Item
            label="详细描述"
            name="description"
            rules={[
              { required: true, whitespace: true, message: '请输入问题详细描述' },
              { min: 10, max: 5000, message: '描述长度应在10-5000字符之间' },
            ]}
          >
            <TextArea
              name="description" rows={5} maxLength={5000} showCount
              placeholder="请提供问题的详细信息，包括影响范围、发生时间、已观察到的现象等..."
            />
          </Form.Item>

          <Form.Item
            label="优先级"
            name="priority"
            rules={[{ required: true, message: '请选择优先级' }]}
          >
            <Select placeholder="选择优先级" options={priorityOptions} />
          </Form.Item>

          <Form.Item
            label="分类"
            name="category"
            rules={[{ required: true, message: '请选择分类' }]}
          >
            <Select showSearch={{ optionFilterProp: 'label' }} notFoundContent="没有匹配的分类" placeholder="选择分类"  options={ProblemCategoryOptions} />
          </Form.Item>

          <Form.Item
            label="根本原因分析（选填）"
            name="rootCause"
            rules={[
              { max: 5000, message: '最多 5000 字' },
            ]}
          >
            <TextArea maxLength={5000} showCount rows={4} placeholder="尚未确认时可留空，确认后填写原因与验证依据" />
          </Form.Item>

          <Form.Item
            label="影响范围（选填）"
            name="impact"
            rules={[
              { max: 5000, message: '最多 5000 字' },
            ]}
          >
            <TextArea maxLength={5000} showCount rows={3} placeholder="请描述问题的影响范围，如影响哪些用户、服务或业务..." />
          </Form.Item>

          <Form.Item className="mb-0">
            <div className="flex justify-end space-x-4">
              <Button onClick={leave}>取消</Button>
              <Button type="primary" htmlType="submit" loading={actionLoading}>
                创建问题
              </Button>
            </div>
          </Form.Item>
        </Form>
      </Card>
    </div>
  );
};

const CreateProblemPage = () => {
  return (
    <Suspense
      fallback={
        <div className="flex items-center justify-center min-h-screen">
          <Spin size="large" />
        </div>
      }
    >
      <CreateProblemPageContent />
    </Suspense>
  );
};

export default CreateProblemPage;
