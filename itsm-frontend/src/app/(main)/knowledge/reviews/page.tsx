'use client';

import React, { useState, useRef, Suspense } from 'react';
import {
  Card,
  Table,
  Tag,
  Button,
  Space,
  Select,
  App,
  Modal,
  Descriptions,
  Divider,
  Empty,
  Typography,
  Alert,
  Spin,
} from 'antd';
import { Eye, Clock, AlertCircle, CheckCircle, XCircle } from 'lucide-react';
import { useSearchParams } from 'next/navigation';
import { useQueryClient } from '@tanstack/react-query';
import {
  useApprovalScope,
  useKnowledgeQueue,
  useQueuePagination,
  useClampQueuePage,
} from '@/lib/hooks/use-approval-queues';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { ApiRequestError } from '@/lib/api/http-client';
import { PageContainer } from '@/components/layout/PageContainer';
import { SafeContent } from '@/components/common/SafeContent';
import { KnowledgeBaseApi } from '@/lib/api/knowledge-base-api';
import dayjs from 'dayjs';
import type { ColumnsType } from 'antd/es/table';
import { KnowledgeReviewStatus } from '@/types/knowledge-base';

type ArticleItem = Awaited<ReturnType<typeof KnowledgeBaseApi.getArticles>>['items'][number];

const { Text, Paragraph } = Typography;

// 状态标签映射：权威来源是后端 reviewStatus（KnowledgeReviewStatus 枚举）。
//
// 这里原先用的是前端自造的 ArticleStatus，而**后端文章实体上不存在 status 字段**
// （只有 is_published 布尔），导致本页过滤条件永远命中不到任何数据 ——
// 页面看着正常，实际上恒为空。改为读真实 review_status 后才真正可用。
const statusTagMap: Record<string, { color: string; text: string; icon?: React.ReactNode }> = {
  [KnowledgeReviewStatus.DRAFT]: { color: 'default', text: '草稿' },
  [KnowledgeReviewStatus.UNDER_REVIEW]: { color: 'orange', text: '待审核', icon: <Clock /> },
  [KnowledgeReviewStatus.APPROVED]: { color: 'green', text: '已通过', icon: <CheckCircle /> },
  [KnowledgeReviewStatus.REJECTED]: { color: 'red', text: '已驳回', icon: <XCircle /> },
};

/** 是否处于评审中（唯一允许 approve/reject 的状态）。 */
const isPendingReview = (reviewStatus?: string): boolean =>
  reviewStatus === KnowledgeReviewStatus.UNDER_REVIEW;

export default function KnowledgeReviewListPage() {
  return (
    <Suspense fallback={<Spin />}>
      <ReviewQueue />
    </Suspense>
  );
}

function ReviewQueue() {
  const scope = useApprovalScope();
  if (!scope[0] || !scope[1])
    return <Alert type='warning' title='请登录并选择租户后查看评审队列' />;
  return <ScopedQueue key={scope.join('/')} tenantId={scope[0]} actorId={scope[1]} />;
}

function ScopedQueue({
  tenantId,
  actorId,
}: {
  tenantId?: number | string;
  actorId?: number | string;
}) {
  const { message } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.knowledge.write);
  const canReview = (article: ArticleItem | null) =>
    canWrite && article?.isAuthor === false && isPendingReview(article.reviewStatus);
  const params = useSearchParams();
  const requested = params.get('reviewStatus');
  const statusFilter =
    Object.values(KnowledgeReviewStatus).find(v => v === requested) ??
    KnowledgeReviewStatus.UNDER_REVIEW;
  const { page, pageSize, changePage } = useQueuePagination();
  const client = useQueryClient();
  const queueKey = ['knowledge-reviews', tenantId, actorId] as const;
  const queue = useKnowledgeQueue(page, pageSize, statusFilter);
  const articles = queue.data?.items ?? [];
  const total = queue.data?.total ?? 0;
  const listLoading = queue.isPending || queue.isFetching;
  useClampQueuePage(page, pageSize, listLoading || queue.isError ? undefined : total, changePage);

  const [detailModalVisible, setDetailModalVisible] = useState(false);
  const [reviewModalVisible, setReviewModalVisible] = useState(false);
  const [selectedArticle, setSelectedArticle] = useState<ArticleItem | null>(null);
  const [reviewAction, setReviewAction] = useState<'approve' | 'reject'>('approve');
  const [reviewComment, setReviewComment] = useState('');
  const [submitting, setSubmitting] = useState(false);

  const inFlight = useRef(false);
  const handleReview = async () => {
    if (!selectedArticle || !canReview(selectedArticle) || inFlight.current) return;
    if (!selectedArticle.updatedAt) {
      message.error('文章缺少版本信息，请刷新列表');
      return;
    }
    const comment = reviewComment.trim();
    if (reviewAction === 'reject' && !comment) {
      message.error('驳回必须填写评审意见');
      return;
    }
    inFlight.current = true;
    setSubmitting(true);
    try {
      const id = String(selectedArticle.id);
      // 此前调用的 /review/decision 后端从未注册（断链），改为按动作打真实端点。
      if (reviewAction === 'approve') {
        await KnowledgeBaseApi.approveReview(id, comment || undefined, selectedArticle.updatedAt);
      } else {
        await KnowledgeBaseApi.rejectReview(id, comment, selectedArticle.updatedAt);
      }
      message.success(reviewAction === 'approve' ? '已批准并发布' : '已驳回');
      setReviewModalVisible(false);
      setSelectedArticle(null);
      setReviewComment('');
      await Promise.all([
        client.invalidateQueries({ queryKey: queueKey }),
        client.invalidateQueries({ queryKey: ['problem-knowledge', tenantId, actorId] }),
      ]);
    } catch (error: unknown) {
      if (error instanceof ApiRequestError && error.status === 409) {
        message.warning('文章或评审状态已变化，请重新查看后再评审');
        setReviewModalVisible(false);
        setSelectedArticle(null);
        setReviewComment('');
        await client.invalidateQueries({ queryKey: queueKey });
      } else {
        message.error(
          error instanceof ApiRequestError && error.status === 403
            ? '无权评审这篇文章'
            : '评审提交失败，意见已保留，请重试'
        );
      }
    } finally {
      inFlight.current = false;
      setSubmitting(false);
    }
  };

  const getStatusTag = (status: string) => {
    const config = statusTagMap[status] || { color: 'default', text: status };
    return (
      <Tag icon={config.icon} color={config.color}>
        {config.text}
      </Tag>
    );
  };

  const columns: ColumnsType<ArticleItem> = [
    {
      title: '标题',
      dataIndex: 'title',
      key: 'title',
      render: (title: string, record) => (
        <div>
          <Text strong>{title}</Text>
          {record.summary && (
            <Paragraph type='secondary' ellipsis={{ rows: 1 }} className='text-xs mt-1'>
              {record.summary}
            </Paragraph>
          )}
        </div>
      ),
    },
    {
      title: '分类',
      dataIndex: 'category',
      key: 'category',
      width: 120,
    },
    {
      title: '作者',
      dataIndex: 'author',
      key: 'author',
      width: 120,
    },
    {
      title: '评审状态',
      dataIndex: 'reviewStatus',
      key: 'reviewStatus',
      width: 100,
      render: (reviewStatus: string) => getStatusTag(reviewStatus),
    },
    {
      title: '更新时间',
      dataIndex: 'updatedAt',
      key: 'updatedAt',
      width: 180,
      render: (date: string) => (date ? dayjs(date).format('YYYY-MM-DD HH:mm') : '-'),
    },
    {
      title: '操作',
      key: 'action',
      width: 180,
      render: (_, record) => (
        <Space>
          <Button
            type='link'
            icon={<Eye />}
            onClick={() => {
              setSelectedArticle(record);
              setDetailModalVisible(true);
            }}
          >
            查看
          </Button>
          {record.isAuthor && isPendingReview(record.reviewStatus) && (
            <Text type='secondary'>等待他人评审</Text>
          )}
          {canReview(record) && (
            <>
              <Button
                type='link'
                icon={<CheckCircle />}
                onClick={() => {
                  setSelectedArticle(record);
                  setReviewAction('approve');
                  setReviewModalVisible(true);
                }}
              >
                批准
              </Button>
              <Button
                type='link'
                danger
                icon={<XCircle />}
                onClick={() => {
                  setSelectedArticle(record);
                  setReviewAction('reject');
                  setReviewModalVisible(true);
                }}
              >
                拒绝
              </Button>
            </>
          )}
        </Space>
      ),
    },
  ];

  const statusOptions: Array<{ value: KnowledgeReviewStatus; label: string }> = [
    { value: KnowledgeReviewStatus.UNDER_REVIEW, label: '待审核' },
    { value: KnowledgeReviewStatus.APPROVED, label: '已通过' },
    { value: KnowledgeReviewStatus.REJECTED, label: '已驳回' },
    { value: KnowledgeReviewStatus.DRAFT, label: '草稿' },
  ];

  return (
    <PageContainer title='知识库审核' description='审核待发布的知识文章'>
      <Card className='shadow-sm rounded-lg'>
        <div className='mb-4'>
          <Space wrap>
            <Select
              placeholder='状态筛选'
              value={statusFilter}
              aria-label='评审状态'
              onChange={value => changePage(1, pageSize, value)}
              options={statusOptions}
              style={{ width: 150 }}
            />
            <Button onClick={() => void queue.refetch()} loading={queue.isFetching}>
              刷新
            </Button>
          </Space>
        </div>

        {queue.isError ? (
          <Alert
            type='error'
            showIcon
            title={
              queue.error instanceof ApiRequestError && queue.error.status === 403
                ? '没有查看知识文章的权限'
                : '无法读取评审列表，请刷新重试'
            }
          />
        ) : articles.length > 0 || listLoading ? (
          <Table
            columns={columns}
            dataSource={articles}
            rowKey='id'
            loading={listLoading}
            pagination={{
              current: page,
              pageSize: pageSize,
              total,
              showSizeChanger: true,
              showQuickJumper: true,
              showTotal: total => `共 ${total} 条记录`,
              onChange: (p, ps) => {
                changePage(ps === pageSize ? p : 1, ps);
              },
            }}
          />
        ) : (
          <Empty
            image={Empty.PRESENTED_IMAGE_SIMPLE}
            description={
              isPendingReview(statusFilter) || !statusFilter
                ? '暂没有待审核的文章'
                : '没有找到符合条件的文章'
            }
          />
        )}
      </Card>

      {/* 文章详情弹窗 */}
      <Modal
        title='文章详情'
        open={detailModalVisible}
        onCancel={() => {
          setDetailModalVisible(false);
          setSelectedArticle(null);
        }}
        footer={[
          <Button key='close' onClick={() => setDetailModalVisible(false)}>
            关闭
          </Button>,
          canReview(selectedArticle) && (
            <Button
              key='reject'
              danger
              onClick={() => {
                setDetailModalVisible(false);
                setReviewAction('reject');
                setReviewModalVisible(true);
              }}
            >
              拒绝
            </Button>
          ),
          canReview(selectedArticle) && (
            <Button
              key='approve'
              type='primary'
              onClick={() => {
                setDetailModalVisible(false);
                setReviewAction('approve');
                setReviewModalVisible(true);
              }}
            >
              批准发布
            </Button>
          ),
        ]}
        width={800}
      >
        {selectedArticle && (
          <div>
            <Descriptions column={2} bordered size='small'>
              <Descriptions.Item label='标题' span={2}>
                {selectedArticle.title}
              </Descriptions.Item>
              <Descriptions.Item label='分类'>{selectedArticle.category || '-'}</Descriptions.Item>
              <Descriptions.Item label='评审状态'>
                {getStatusTag(selectedArticle.reviewStatus ?? KnowledgeReviewStatus.DRAFT)}
              </Descriptions.Item>
              <Descriptions.Item label='作者'>{selectedArticle.author || '-'}</Descriptions.Item>
              <Descriptions.Item label='更新时间'>
                {selectedArticle.updatedAt
                  ? dayjs(selectedArticle.updatedAt).format('YYYY-MM-DD HH:mm')
                  : '-'}
              </Descriptions.Item>
            </Descriptions>

            {selectedArticle.summary && (
              <>
                <Divider>摘要</Divider>
                <Paragraph>{selectedArticle.summary}</Paragraph>
              </>
            )}

            {selectedArticle.content && (
              <>
                <Divider>内容预览</Divider>
                <SafeContent
                  className='prose max-w-none'
                  sanitizeHtml
                  content={selectedArticle.content}
                />
              </>
            )}

            {selectedArticle.tags && selectedArticle.tags.length > 0 && (
              <>
                <Divider>标签</Divider>
                <Space>
                  {selectedArticle.tags.map((tag, idx) => (
                    <Tag key={idx}>{tag}</Tag>
                  ))}
                </Space>
              </>
            )}
          </div>
        )}
      </Modal>

      {/* 审核弹窗 */}
      <Modal
        title={
          <Space>
            <AlertCircle style={{ color: reviewAction === 'approve' ? '#52c41a' : '#ff4d4f' }} />
            {reviewAction === 'approve' ? '批准发布' : '拒绝发布'}
          </Space>
        }
        open={reviewModalVisible}
        onOk={handleReview}
        cancelButtonProps={{ disabled: submitting }}
        onCancel={() => {
          if (inFlight.current) return;
          setReviewModalVisible(false);
          setSelectedArticle(null);
          setReviewComment('');
        }}
        okText={reviewAction === 'approve' ? '批准' : '拒绝'}
        okButtonProps={{ danger: reviewAction === 'reject', loading: submitting }}
        cancelText='取消'
      >
        <div className='py-4'>
          <div className='max-h-72 overflow-auto mb-4 border border-gray-200 rounded p-3'>
            <SafeContent sanitizeHtml content={selectedArticle?.content ?? ''} />
          </div>
          <p className='mb-4'>
            确定要{reviewAction === 'approve' ? '批准' : '拒绝'}发布文章 &quot;
            <Text strong>{selectedArticle?.title}</Text>&quot; 吗？
          </p>
          <div>
            <Text type='secondary' className='mb-2 block'>
              {reviewAction === 'reject' ? '驳回意见（必填）' : '评审意见（可选）'}
            </Text>
            <textarea
              className='w-full border rounded p-2 min-h-[80px]'
              placeholder='请输入审核意见...'
              value={reviewComment}
              onChange={e => setReviewComment(e.target.value)}
            />
          </div>
        </div>
      </Modal>
    </PageContainer>
  );
}
