'use client';

import type { ProcessTimelineEntry } from '@/lib/api/bpmn-monitoring-api';
import React, { useState, useEffect } from 'react';
import {
  Card,
  Table,
  Button,
  Input,
  Select,
  DatePicker,
  Space,
  Tag,
  Modal,
  Spin,
  Descriptions,
  Timeline,
  App,
} from 'antd';
import {
  Search,
  RefreshCw,
  Eye,
  Filter,
  Clock,
  User,
  Activity,
} from 'lucide-react';

import type {
  ProcessAuditLog,
  QueryAuditLogsRequest,
} from '@/lib/api/bpmn-dashboard-api';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';
import { WorkflowApi } from '@/lib/api/workflow-api';
import { formatDateTime } from '@/lib/formatters';
import { useI18n } from '@/lib/i18n';

const { RangePicker } = DatePicker;

export default function AuditLogsPage() {
  const { t } = useI18n();
  const { message } = App.useApp();
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染空列表。
  const [listLoading, setListLoading] = useState(true);
  const [logs, setLogs] = useState<ProcessAuditLog[]>([]);
  const [total, setTotal] = useState(0);
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [selectedLog, setSelectedLog] = useState<ProcessAuditLog | null>(null);
  const [timelineVisible, setTimelineVisible] = useState(false);
  const [timeline, setTimeline] = useState<ProcessTimelineEntry[]>([]);
  const [timelineLoading, setTimelineLoading] = useState(false);
  // 流程定义 key → 中文显示名：详情弹窗不能直接甩英文工程标识
  const [definitionNames, setDefinitionNames] = useState<Record<string, string>>({});

  useEffect(() => {
    let alive = true;
    WorkflowApi.getWorkflows({ page: 1, pageSize: 100 })
      .then(result => {
        if (!alive) return;
        const map: Record<string, string> = {};
        for (const wf of result.workflows || []) {
          if (wf.code && wf.name) map[wf.code] = wf.name;
        }
        setDefinitionNames(map);
      })
      .catch(() => {
        // 拉取失败保持空表：详情回退显示 Key，不影响审计主流程
      });
    return () => {
      alive = false;
    };
  }, []);

  // 筛选条件
  const [filters, setFilters] = useState<QueryAuditLogsRequest>({
    page: 1,
    pageSize: 20,
  });

  const fetchLogs = async () => {
    setListLoading(true);
    try {
      // 租户由后端认证上下文收敛；前端不发送 tenantId 去猜测归属。
      const request: QueryAuditLogsRequest = {
        ...filters,
        page,
        pageSize: pageSize,
      };
      const result = await BPMNDashboardApi.queryAuditLogs(request);
      setLogs(result.items ?? []);
      setTotal(result.total);
    } catch (error) {
      console.error('Failed to fetch audit logs:', error);
      message.error('加载审计日志失败');
      setLogs([]);
      setTotal(0);
    } finally {
      setListLoading(false);
    }
  };

  useEffect(() => {
    fetchLogs();
  }, [page, pageSize, filters]);

  const fetchTimeline = async (processInstanceKey: string) => {
    setTimelineLoading(true);
    try {
      const data = await BPMNDashboardApi.getProcessTimeline(processInstanceKey);
      setTimeline(data);
      setTimelineVisible(true);
    } catch (error) {
      console.error('Failed to fetch timeline:', error);
      message.error('加载时间线失败');
    } finally {
      setTimelineLoading(false);
    }
  };

  const getActionColor = (action: string) => {
    switch (action) {
      case 'started':
      case 'activity_started':
        return 'blue';
      case 'completed':
      case 'activity_completed':
        return 'green';
      case 'assigned':
      case 'claimed':
        return 'cyan';
      case 'cancelled':
      case 'terminated':
        return 'red';
      case 'suspended':
      case 'resumed':
        return 'orange';
      case 'variable_changed':
        return 'purple';
      case 'escalated':
      case 'reassigned':
        return 'gold';
      default:
        return 'default';
    }
  };

  const getActivityTypeIcon = (type: string) => {
    return <Activity size={14} />;
  };

  const columns = [
    {
      title: t('bpmn.audit.timestamp') || '时间',
      dataIndex: 'timestamp',
      key: 'timestamp',
      width: 180,
      render: (val: string) => formatDateTime(val) || '-',
    },
    {
      title: t('bpmn.audit.action') || '操作',
      dataIndex: 'action',
      key: 'action',
      width: 120,
      render: (action: string) => (
        <Tag color={getActionColor(action)}>{action}</Tag>
      ),
    },
    {
      title: t('bpmn.audit.activityName') || '活动',
      dataIndex:'activityName',
      key:'activityName',
      width: 160,
      ellipsis: true,
      render: (name: string, record: ProcessAuditLog) => (
        <Space size={4} className="w-full min-w-0">
          {getActivityTypeIcon(record.activityType)}
          <span className="truncate">{name || record.activityId}</span>
        </Space>
      ),
    },
    {
      title: t('bpmn.audit.user') || '操作人',
      dataIndex:'userName',
      key:'userName',
      width: 120,
    },
    {
      title: t('bpmn.audit.assignee') || '受理人',
      dataIndex:'assigneeName',
      key:'assigneeName',
      width: 120,
    },
    {
      title: t('bpmn.audit.processInstance') || '流程实例',
      dataIndex:'processInstanceKey',
      key:'processInstanceKey',
      width: 220,
      // 实例 key 形如 PI-change_normal_flow-1788572798064346374，无 ellipsis 时会撞宽列把后续字段顶出可视区
      ellipsis: true,
      render: (val: string) => (
        <span className="font-mono text-xs" title={val}>{val || '-'}</span>
      ),
    },
    {
      title: t('bpmn.audit.comment') || '备注',
      dataIndex: 'comment',
      key: 'comment',
      ellipsis: true,
    },
    {
      title: t('common.actions') || '操作',
      key: 'actions',
      width: 150,
      render: (_value: unknown, record: ProcessAuditLog) => (
        <Space>
          <Button
            type="link"
            size="small"
            icon={<Eye size={14} />}
            onClick={() => setSelectedLog(record)}
          >
            {t('common.view') || '详情'}
          </Button>
          <Button
            type="link"
            size="small"
            onClick={() => fetchTimeline(record.processInstanceKey)}
          >
            {t('bpmn.audit.timeline') || '时间线'}
          </Button>
        </Space>
      ),
    },
  ];

  const actionOptions = [
    { label: '全部', value: '' },
    { label: '启动 (started)', value: 'started' },
    { label: '完成 (completed)', value: 'completed' },
    { label: '分配 (assigned)', value: 'assigned' },
    { label: '签收 (claimed)', value: 'claimed' },
    { label: '暂停 (suspended)', value: 'suspended' },
    { label: '恢复 (resumed)', value: 'resumed' },
    { label: '终止 (terminated)', value: 'terminated' },
    { label: '变量变更 (variable_changed)', value: 'variable_changed' },
  ];

  return (
    <div className="p-6 space-y-6">
      {/* Header */}
      <div className="flex justify-between items-center">
        <h1 className="text-2xl font-bold">
          {t('bpmn.audit.title') || 'BPMN审计日志'}
        </h1>
        <Button icon={<RefreshCw size={16} />} onClick={fetchLogs}>
          {t('common.refresh') || '刷新'}
        </Button>
      </div>

      {/* Filters */}
      <Card size="small">
        <Space wrap>
          <Input
            placeholder={t('bpmn.audit.processDefinitionKey') || '流程定义Key'}
            style={{ width: 200 }}
            onChange={(e) => setFilters({ ...filters, processDefinitionKey: e.target.value || undefined })}
            allowClear
          />
          <Select
            placeholder={t('bpmn.audit.action') || '操作类型'}
            style={{ width: 150 }}
            options={actionOptions}
            onChange={(val) => setFilters({ ...filters, action: val || undefined })}
            allowClear
          />
          <Input
            placeholder={t('bpmn.audit.userId') || '用户ID'}
            type="number"
            style={{ width: 100 }}
            onChange={(e) => setFilters({ ...filters, userId: e.target.value ? parseInt(e.target.value) : undefined })}
            allowClear
          />
          <RangePicker
            onChange={(dates, dateStrings) => {
              setFilters({
                ...filters,
                startTime: dateStrings[0] || undefined,
                endTime: dateStrings[1] || undefined,
              });
            }}
          />
        </Space>
      </Card>

      {/* Table */}
      <Card>
        <Table
          dataSource={logs}
          columns={columns}
          rowKey="id"
          loading={listLoading}
          scroll={{ x: 1200 }}
          pagination={{
            current: page,
            pageSize,
            total,
            showSizeChanger: true,
            showTotal: (total) => `总计 ${total} 条`,
            onChange: (p, ps) => {
              setPage(p);
              setPageSize(ps);
            },
          }}
          size="small"
        />
      </Card>

      {/* Detail Modal */}
      <Modal
        title={t('bpmn.audit.detail') || '审计日志详情'}
        open={!!selectedLog}
        onCancel={() => setSelectedLog(null)}
        footer={null}
        width={700}
      >
        {selectedLog && (
          <Descriptions column={2} bordered size="small">
            <Descriptions.Item label="时间" span={2}>
              {formatDateTime(selectedLog.timestamp) || '-'}
            </Descriptions.Item>
            <Descriptions.Item label="操作">
              <Tag color={getActionColor(selectedLog.action)}>{selectedLog.action}</Tag>
            </Descriptions.Item>
            <Descriptions.Item label="活动类型">
              {selectedLog.activityType}
            </Descriptions.Item>
            <Descriptions.Item label="活动名称" span={2}>
              {selectedLog.activityName}
            </Descriptions.Item>
            <Descriptions.Item label="操作人">
              {selectedLog.userName} (ID: {selectedLog.userId})
            </Descriptions.Item>
            <Descriptions.Item label="受理人">
              {selectedLog.assigneeName} (ID: {selectedLog.assigneeId})
            </Descriptions.Item>
            <Descriptions.Item label="流程实例Key" span={2}>
              {selectedLog.processInstanceKey}
            </Descriptions.Item>
            <Descriptions.Item label="流程定义" span={2}>
              {/* 中文名优先、Key 兜底 */}
              <span title={selectedLog.processDefinitionKey}>
                {definitionNames[selectedLog.processDefinitionKey] ||
                  selectedLog.processDefinitionKey}
              </span>
            </Descriptions.Item>
            <Descriptions.Item label="备注" span={2}>
              {selectedLog.comment || '-'}
            </Descriptions.Item>
            <Descriptions.Item label="IP地址" span={2}>
              {selectedLog.ipAddress || '-'}
            </Descriptions.Item>
            <Descriptions.Item label="变量变更前" span={2}>
              <pre className="text-xs bg-gray-50 p-2 rounded">
                {JSON.stringify(selectedLog.variablesBefore, null, 2) || '-'}
              </pre>
            </Descriptions.Item>
            <Descriptions.Item label="变量变更后" span={2}>
              <pre className="text-xs bg-gray-50 p-2 rounded">
                {JSON.stringify(selectedLog.variablesAfter, null, 2) || '-'}
              </pre>
            </Descriptions.Item>
          </Descriptions>
        )}
      </Modal>

      {/* Timeline Modal */}
      <Modal
        title={t('bpmn.audit.processTimeline') || '流程时间线'}
        open={timelineVisible}
        onCancel={() => setTimelineVisible(false)}
        footer={null}
        width={800}
      >
        {timelineLoading ? (
          <div className="flex justify-center py-8">
            <Spin />
          </div>
        ) : (
          <Timeline
            items={timeline.map((log) => ({
              color: getActionColor(log.eventType),
              children: (
                <div>
                  <Space>
                    <Tag color={getActionColor(log.eventType)}>{log.eventType}</Tag>
                    <span>{log.activityName}</span>
                  </Space>
                  <div className="text-sm text-gray-500 mt-1">
                    <Space>
                      <User size={12} /> {log.userName}
                      <Clock size={12} /> {formatDateTime(log.timestamp) || '-'}
                    </Space>
                  </div>
                </div>
              ),
            }))}
          />
        )}
      </Modal>
    </div>
  );
}
