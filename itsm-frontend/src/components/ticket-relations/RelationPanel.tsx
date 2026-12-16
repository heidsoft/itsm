/**
 * 工单关联管理面板
 *
 * 2026-12-15 codex 审计 T1-01：本面板此前调用 POST|DELETE /tickets/relations
 * （后端不存在），并按「关系实体」结构渲染 GET /tickets/:id/relations 返回的
 * dto.TicketResponse[] —— 添加/删除恒 404，列表字段也全不匹配。
 * 现已收敛到后端真实契约：GET + PATCH /tickets/:id/relations，
 * 关联语义为「关联工单列表」（relatedIds），不支持 typed relation 实体。
 */

'use client';

import React, { useState } from 'react';
import {
  Card,
  List,
  Button,
  Space,
  Tag,
  Empty,
  Spin,
  Modal,
  Form,
  Input,
  Tooltip,
  Popconfirm,
  Badge,
  message,
} from 'antd';
import { Plus, Trash2, Link, GitBranch, ArrowLeftRight } from 'lucide-react';
import {
  useTicketRelationsQuery,
  useRelationStatsQuery,
  useUpdateTicketAssociationsMutation,
} from '@/lib/hooks/useTicketRelations';

export interface RelationPanelProps {
  ticketId: number;
  ticketNumber: string;
  onRelationClick?: (ticketId: number) => void;
}

export const RelationPanel: React.FC<RelationPanelProps> = ({
  ticketId,
  ticketNumber,
  onRelationClick,
}) => {
  const [modalVisible, setModalVisible] = useState(false);
  const [form] = Form.useForm();

  const { data: rawRelations, isLoading } = useTicketRelationsQuery(ticketId);
  const { data: stats } = useRelationStatsQuery(ticketId);
  const updateMutation = useUpdateTicketAssociationsMutation();

  // 后端 relatedTickets 即当前关联工单全集，PATCH 用同一集合增删。
  const relations = Array.isArray(rawRelations) ? rawRelations : [];
  const relatedIds = relations.map(r => r.id);

  const submitRelatedIds = async (next: number[], successText: string) => {
    try {
      await updateMutation.mutateAsync({ ticketId, relatedIds: next });
      message.success(successText);
      return true;
    } catch {
      // hook 已统一提示服务端错误
      return false;
    }
  };

  const handleAddRelation = async () => {
    try {
      const values = await form.validateFields();
      const targetId = Number(values.targetTicketId);
      if (!Number.isInteger(targetId) || targetId <= 0) {
        message.error('请输入有效的工单ID');
        return;
      }
      if (targetId === ticketId) {
        message.error('工单不能关联自身');
        return;
      }
      if (relatedIds.includes(targetId)) {
        message.warning('该工单已在关联列表中');
        return;
      }
      const ok = await submitRelatedIds([...relatedIds, targetId], '关联添加成功');
      if (ok) {
        setModalVisible(false);
        form.resetFields();
      }
    } catch {
      // 表单校验失败由 Form 自行提示
    }
  };

  const handleRemoveRelation = async (targetId: number) => {
    await submitRelatedIds(
      relatedIds.filter(id => id !== targetId),
      '关联已删除'
    );
  };

  const renderRelationsList = () => {
    if (isLoading) {
      return (
        <div className="flex justify-center items-center py-12">
          <Spin size="large" />
        </div>
      );
    }

    if (relations.length === 0) {
      return (
        <Empty description="暂无关联工单" image={Empty.PRESENTED_IMAGE_SIMPLE}>
          <Button type="primary" icon={<Plus />} onClick={() => setModalVisible(true)}>
            添加关联
          </Button>
        </Empty>
      );
    }

    return (
      <List
        dataSource={relations}
        renderItem={relation => (
          <List.Item
            actions={[
              <Tooltip key="view" title="查看工单">
                <Button
                  type="link"
                  size="small"
                  onClick={() => onRelationClick?.(relation.id)}
                >
                  查看
                </Button>
              </Tooltip>,
              <Popconfirm
                key="delete"
                title="确认删除此关联？"
                onConfirm={() => handleRemoveRelation(relation.id)}
                okText="确认"
                cancelText="取消"
              >
                <Button type="link" danger size="small" icon={<Trash2 />}>
                  删除
                </Button>
              </Popconfirm>,
            ]}
          >
            <List.Item.Meta
              avatar={<Tag color="cyan">相关</Tag>}
              title={
                <Space>
                  <span>#{relation.ticketNumber}</span>
                  <span>{relation.title}</span>
                  {relation.status && <Tag>{relation.status}</Tag>}
                  {relation.parentTicketId ? (
                    <Tooltip title="该工单有父工单">
                      <GitBranch size={14} />
                    </Tooltip>
                  ) : null}
                </Space>
              }
              description={relation.priority ? `优先级：${relation.priority}` : undefined}
            />
          </List.Item>
        )}
      />
    );
  };

  return (
    <Card
      title={
        <Space>
          <Link />
          <span>工单关联</span>
          <Tooltip title="父工单 / 子工单数量">
            <Space size={4}>
              <GitBranch size={13} />
              <span>{stats?.parentCount ?? 0}</span>
              <ArrowLeftRight size={13} />
              <span>{stats?.childrenCount ?? 0}</span>
            </Space>
          </Tooltip>
          {stats && stats.totalRelations > 0 && <Badge count={stats.totalRelations} showZero />}
        </Space>
      }
      extra={
        <Button
          type="primary"
          icon={<Plus />}
          onClick={() => setModalVisible(true)}
          size="small"
        >
          添加关联
        </Button>
      }
    >
      {renderRelationsList()}

      <Modal
        title={`添加关联工单（当前工单 #${ticketNumber}）`}
        open={modalVisible}
        onCancel={() => {
          setModalVisible(false);
          form.resetFields();
        }}
        onOk={handleAddRelation}
        confirmLoading={updateMutation.isPending}
      >
        <Form form={form} layout="vertical">
          <Form.Item
            label="目标工单ID"
            name="targetTicketId"
            rules={[{ required: true, message: '请输入目标工单ID' }]}
          >
            <Input type="number" placeholder="输入工单ID" addonBefore="#" />
          </Form.Item>
        </Form>
      </Modal>
    </Card>
  );
};

export default RelationPanel;
