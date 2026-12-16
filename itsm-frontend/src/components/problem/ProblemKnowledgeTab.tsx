'use client';

/**
 * 问题详情「知识沉淀」Tab（2026-10-22 沉淀闭环落地）
 *
 * 数据源：
 *   - POST /api/v1/problems/:id/knowledge 沉淀（draft，发布须过知识评审流）
 *   - GET  /api/v1/problems/:id/knowledge 反查（含草稿，创建时间倒序）
 *
 * 渲染红线：
 *   - 沉淀产物恒为 draft，必须如实标注「草稿」——沉淀降低的是记录成本，不是审核成本，
 *     不能把 draft 渲染成已发布；
 *   - 422（问题既无根因也无解决方案）要原样呈现后端理由，这是质量门不是流程绊脚石；
 *   - 403/503 分别呈现「无知识库写权限」与「沉淀能力未装配」，不静默假成功；
 *   - 空列表用 Empty 明示「尚未沉淀」，不用 null/undefined 蒙混。
 */

import React, { useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useAuthStore } from '@/lib/store/auth-store';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { ReviewStatusColors, ReviewStatusLabels } from '@/constants/knowledge';
import {
  Alert,
  Button,
  Empty,
  Form,
  Input,
  List,
  Modal,
  Select,
  Tag,
  Typography,
  message,
} from 'antd';
import { BookOpen, Plus } from 'lucide-react';
import dayjs from 'dayjs';
import { useRouter } from 'next/navigation';
import { ProblemApi, type PromoteProblemKnowledgeRequest } from '@/lib/api/problem-api';
import { ApiRequestError } from '@/lib/api/http-client';

const { Text } = Typography;

export interface ProblemKnowledgeTabProps {
  problemId: number;
}

/** 错误码 → 人话。与后端契约一一对应，新增码时同步。 */
function describePromoteError(err: unknown): string {
  if (err instanceof ApiRequestError) {
    if (err.status === 422 || err.code === 4220) {
      return '问题尚无根因或解决方案，沉淀为知识没有可复用价值（请先补充根因或解决方案）';
    }
    if (err.status === 403 || err.code === 2003) {
      return '没有知识库写权限（knowledge:write），无法沉淀';
    }
    if (err.status === 503 || err.code === 5003) {
      return '知识沉淀能力未装配，请联系管理员';
    }
    if (err.status === 404 || err.code === 4004) {
      return '问题不存在或不属于当前租户';
    }
  }
  return '沉淀失败，请稍后重试';
}

export const ProblemKnowledgeTab: React.FC<ProblemKnowledgeTabProps> = ({ problemId }) => {
  const { user, currentTenant } = useAuthStore();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  if (!tenantId || !user?.id || !Number.isSafeInteger(problemId) || problemId <= 0) {
    return <Alert type='warning' title='无法确认当前问题或租户，请重新打开问题详情' />;
  }
  return (
    <ProblemArticles
      key={[tenantId, user.id, problemId].join('/')}
      problemId={problemId}
      tenantId={tenantId}
      actorId={user.id}
    />
  );
};

function ProblemArticles({
  problemId,
  tenantId,
  actorId,
}: ProblemKnowledgeTabProps & {
  tenantId: number | string;
  actorId: number | string;
}) {
  const router = useRouter();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.knowledge.write);
  const [modalOpen, setModalOpen] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const submittingRef = useRef(false);
  const [form] = Form.useForm<PromoteProblemKnowledgeRequest>();
  const lookup = useQuery({
    queryKey: ['problem-knowledge', tenantId, actorId, problemId],
    queryFn: () => ProblemApi.listProblemKnowledge(problemId),
    retry: false,
    staleTime: 0,
  });
  const articles = lookup.data?.items ?? [];
  const status = lookup.error instanceof ApiRequestError ? lookup.error.status : undefined;
  const loadError = lookup.isError
    ? status === 404
      ? '问题不存在或不属于当前租户'
      : status === 403
        ? '没有知识库读取权限'
        : status === 503
          ? '知识沉淀服务暂不可用'
          : '沉淀知识读取失败'
    : null;
  const handlePromote = async () => {
    if (!canWrite || submittingRef.current) return;
    submittingRef.current = true;
    setSubmitting(true);
    try {
      const values = await form.validateFields();
      // 全字段可选：空值用问题单内容兜底，空对象即可触发全兜底路径。
      const payload: PromoteProblemKnowledgeRequest = {};
      if (values.title?.trim()) payload.title = values.title.trim();
      if (values.category?.trim()) payload.category = values.category.trim();
      payload.tags = (values.tags ?? []).map(t => t.trim()).filter(t => t.length > 0);
      const created = await ProblemApi.promoteProblemKnowledge(problemId, payload);
      message.success(
        `已沉淀为知识草稿《${created.title}》，请打开文章提交评审，由其他评审人批准发布`
      );
      setModalOpen(false);
      form.resetFields();
      await lookup.refetch();
    } catch (err) {
      if (!(err && typeof err === 'object' && 'errorFields' in err))
        message.error(describePromoteError(err));
    } finally {
      submittingRef.current = false;
      setSubmitting(false);
    }
  };

  return (
    <div data-testid='problem-knowledge-tab'>
      <div style={{ marginBottom: 12, display: 'flex', justifyContent: 'space-between' }}>
        <Text type='secondary'>
          把问题的现象 / 根因 / 临时措施 / 解决方案沉淀为知识草稿（含草稿，创建时间倒序）
        </Text>
        {canWrite && !loadError && (
          <Button
            type='primary'
            icon={<Plus size={14} />}
            onClick={() => setModalOpen(true)}
            data-testid='promote-knowledge-button'
          >
            沉淀为知识
          </Button>
        )}
      </div>

      {loadError && (
        <Alert
          type='error'
          showIcon
          title={loadError}
          action={
            <Button onClick={() => void lookup.refetch()} loading={lookup.isFetching}>
              重试
            </Button>
          }
          style={{ marginBottom: 12 }}
        />
      )}

      {/* 反查失败时只呈现 Alert，不渲染空列表——「读取失败」与「尚未沉淀」同屏自相矛盾，
          会把「读不到」误导成「没有沉淀」。 */}
      {!loadError && (
        <List
          loading={lookup.isFetching}
          dataSource={articles}
          locale={{
            emptyText: <Empty description='尚未沉淀知识' image={Empty.PRESENTED_IMAGE_SIMPLE} />,
          }}
          renderItem={article => (
            <List.Item
              data-testid='problem-knowledge-item'
              actions={[
                <Button
                  key='open'
                  type='link'
                  onClick={() => router.push(`/knowledge/articles/${article.id}`)}
                >
                  查看
                </Button>,
              ]}
            >
              <List.Item.Meta
                title={
                  <span>
                    <BookOpen size={14} className='inline mr-1' />
                    {article.title}
                    {article.status === 'published' ? (
                      <Tag color='green' style={{ marginLeft: 8 }}>
                        已发布
                      </Tag>
                    ) : (
                      <Tag
                        color={ReviewStatusColors[article.reviewStatus]}
                        style={{ marginLeft: 8 }}
                      >
                        {article.reviewStatus === 'approved'
                          ? '已通过，未发布'
                          : ReviewStatusLabels[article.reviewStatus]}
                      </Tag>
                    )}
                  </span>
                }
                description={
                  <span>
                    {dayjs(article.createdAt).format('YYYY-MM-DD HH:mm')}
                    {article.tags.length > 0 && (
                      <span style={{ marginLeft: 12 }}>
                        {article.tags.map(tag => (
                          <Tag key={tag}>{tag}</Tag>
                        ))}
                      </span>
                    )}
                  </span>
                }
              />
            </List.Item>
          )}
        />
      )}

      <Modal
        title='沉淀为知识'
        open={modalOpen}
        onOk={handlePromote}
        confirmLoading={submitting}
        onCancel={() => {
          if (submittingRef.current) return;
          setModalOpen(false);
          form.resetFields();
        }}
        okText='沉淀'
        destroyOnHidden
      >
        <Alert
          type='info'
          showIcon
          title='内容将按「问题现象 / 根因分析 / 临时措施 / 解决方案」自动组装；产物为草稿，发布须过知识评审流。'
          style={{ marginBottom: 16 }}
        />
        <Form form={form} layout='vertical'>
          <Form.Item name='title' label='标题（可选）'>
            <Input placeholder='留空则使用问题标题' maxLength={200} />
          </Form.Item>
          <Form.Item name='category' label='分类（可选）'>
            <Input placeholder='留空则为「故障排查」' maxLength={64} />
          </Form.Item>
          <Form.Item name='tags' label='标签（可选）'>
            <Select
              mode='tags'
              placeholder='留空仅带自动标签「问题沉淀」与问题编号'
              tokenSeparators={[',', '，']}
            />
          </Form.Item>
        </Form>
      </Modal>
    </div>
  );
}

export default ProblemKnowledgeTab;
