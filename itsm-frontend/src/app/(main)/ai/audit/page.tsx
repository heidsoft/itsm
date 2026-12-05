'use client';

import React, { useState, useEffect, useCallback } from 'react';
import {
  Card,
  Table,
  Select,
  Space,
  Tag,
  Typography,
  Progress,
  Drawer,
  Descriptions,
  Empty,
  App,
  Tooltip,
  Button,
  Row,
  Col,
} from 'antd';
import { BarChart3, RefreshCw, ShieldCheck, Target } from 'lucide-react';

import {
  aiGetAuditLogs,
  aiGetEvaluation,
  aiUpdateAuditAccepted,
  type AIAuditEntry,
  type AIEvaluationReport,
} from '@/lib/api/ai-api';
import { useAuthStoreHydration } from '@/lib/store/auth-store';
import { formatDateTime } from '@/lib/formatters';

const { Title, Text } = Typography;

const SCENARIO_LABELS: Record<string, string> = {
  triage: '智能分诊',
  summarize: '工单总结',
  analyze: '根因分析',
  rag_search: '知识检索',
  chat: 'AI 对话',
  sla_forecast: 'SLA 预测',
};

const scenarioLabel = (kind: string): string => SCENARIO_LABELS[kind] ?? kind;

const pct = (v: number): string => `${Math.round(v * 100)}%`;

function decisionTag(accepted: boolean | null) {
  if (accepted === true) return <Tag color="success">已采纳</Tag>;
  if (accepted === false) return <Tag>已拒绝</Tag>;
  return <Tag>未决</Tag>;
}

const healthColor = (score: number): string => {
  if (score >= 80) return '#52c41a';
  if (score >= 60) return '#faad14';
  return '#ff4d4f';
};

const AIAuditConsole: React.FC = () => {
  const { message } = App.useApp();
  useAuthStoreHydration();

  const [report, setReport] = useState<AIEvaluationReport | null>(null);
  const [evalLoading, setEvalLoading] = useState(false);
  const [logs, setLogs] = useState<AIAuditEntry[]>([]);
  const [logsLoading, setLogsLoading] = useState(false);
  const [kindFilter, setKindFilter] = useState<string>('');
  const [pagination, setPagination] = useState({ current: 1, pageSize: 20, total: 0 });
  const [detail, setDetail] = useState<AIAuditEntry | null>(null);
  const [flipPending, setFlipPending] = useState(false);

  const fetchEvaluation = useCallback(async () => {
    setEvalLoading(true);
    try {
      setReport(await aiGetEvaluation(30));
    } catch (e) {
      message.error(`加载 AI 评估失败：${(e as Error).message}`);
    } finally {
      setEvalLoading(false);
    }
  }, [message]);

  const fetchLogs = useCallback(
    async (page: number, pageSize: number, kind: string) => {
      setLogsLoading(true);
      try {
        const res = await aiGetAuditLogs({ page, pageSize, kind: kind || undefined, days: 90 });
        // 信封五键由后端单一所有者给出，这里不再用 ?? / || 猜第二套缺省：
        // 静默回退会让页码与真实读数分家。
        setLogs(res.items);
        setPagination({ current: res.page, pageSize: res.pageSize, total: res.total });
      } catch (e) {
        message.error(`加载 AI 审计日志失败：${(e as Error).message}`);
      } finally {
        setLogsLoading(false);
      }
    },
    [message]
  );

  useEffect(() => {
    fetchEvaluation();
    fetchLogs(1, 20, '');
  }, [fetchEvaluation, fetchLogs]);

  const handleKindChange = (kind: string) => {
    setKindFilter(kind);
    fetchLogs(1, pagination.pageSize, kind);
  };

  const columns = [
    {
      title: '时间',
      dataIndex: 'createdAt',
      key: 'createdAt',
      width: 170,
      render: (v: string) => formatDateTime(v),
    },
    {
      title: '场景',
      dataIndex: 'scenario',
      key: 'scenario',
      width: 110,
      render: (v: string) => <Tag color="geekblue">{scenarioLabel(v)}</Tag>,
    },
    {
      title: '输入引用',
      dataIndex: 'inputRef',
      key: 'inputRef',
      ellipsis: true,
      render: (v: string) => v || '-',
    },
    {
      title: '模型',
      dataIndex: 'model',
      key: 'model',
      width: 130,
      ellipsis: true,
      render: (v: string) => v || '-',
    },
    {
      title: '策略版本',
      dataIndex: 'promptVersion',
      key: 'promptVersion',
      width: 110,
      render: (v: string) => (v ? <Tag>{v}</Tag> : '-'),
    },
    {
      title: '可信度',
      dataIndex: 'confidence',
      key: 'confidence',
      width: 110,
      render: (v: number) => pct(v ?? 0),
    },
    {
      title: '采纳',
      dataIndex: 'accepted',
      key: 'accepted',
      width: 80,
      render: decisionTag,
    },
    {
      title: '操作',
      key: 'action',
      width: 90,
      fixed: 'right' as const,
      render: (_: unknown, record: AIAuditEntry) => (
        <a onClick={() => setDetail(record)}>详情</a>
      ),
    },
  ];

  return (
    <div className="space-y-6">
      <Space orientation="vertical" size={16} style={{ width: '100%' }}>
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            flexWrap: 'wrap',
            gap: 12,
            width: '100%',
          }}
        >
          <Space align="center">
            <ShieldCheck size={22} color="#1677ff" />
            <Title level={4} style={{ margin: 0 }}>
              AI 评估与审计控制台
            </Title>
          </Space>
          <Space wrap>
            <Select
              style={{ width: 160 }}
              placeholder="全部场景"
              allowClear
              value={kindFilter || undefined}
              onChange={handleKindChange}
              options={Object.entries(SCENARIO_LABELS).map(([k, label]) => ({
                value: k,
                label,
              }))}
            />
            <a
              style={{ display: 'inline-flex', alignItems: 'center', gap: 4, whiteSpace: 'nowrap' }}
              onClick={() => { fetchEvaluation(); fetchLogs(1, pagination.pageSize, kindFilter); }}
            >
              <RefreshCw size={16} /> 刷新
            </a>
          </Space>
        </div>

        {/* 评估总览 */}
        <Card title="评估总览（近 30 天）" loading={evalLoading} extra={<BarChart3 size={16} />}>
          {report?.hasData ? (
            <Row gutter={[24, 16]} align="middle">
              <Col xs={24} sm={8} md={6} lg={5} style={{ textAlign: 'center' }}>
                {report.healthScore != null ? (
                  <Progress
                    type="dashboard"
                    percent={Math.round(report.healthScore)}
                    strokeColor={healthColor(report.healthScore)}
                    format={(p) => `${p}`}
                  />
                ) : (
                  <Text type="secondary">数据不足，至少需要 {report.minHealthDecisions} 条已决样本</Text>
                )}
                <div>
                  <Text strong>健康分</Text>
                </div>
              </Col>
              <Col xs={24} sm={16} md={18} lg={19}>
                <Descriptions column={{ xs: 1, sm: 2, lg: 3 }} size="small" colon={false}>
                  <Descriptions.Item label="反馈样本">
                    <Text strong>{report.totalFeedback}</Text>
                  </Descriptions.Item>
                  <Descriptions.Item label="有用率">
                    <Text strong>{pct(report.usefulRate)}</Text>
                  </Descriptions.Item>
                  <Descriptions.Item label="建议采纳率">
                    <Text strong>{report.acceptedRate == null ? '暂无决策' : pct(report.acceptedRate)}</Text>
                  </Descriptions.Item>
                  <Descriptions.Item label="人工决策">
                    采纳 {report.acceptedCount} · 拒绝 {report.rejectedCount} · 未决 {report.pendingCount}
                  </Descriptions.Item>
                  <Descriptions.Item label="平均置信度">
                    <Text strong>{pct(report.avgConfidence)}</Text>
                  </Descriptions.Item>
                  <Descriptions.Item label="模型调用次数">
                    <Text strong>{report.platform.llmCallCount} 次</Text>
                  </Descriptions.Item>
                  <Descriptions.Item label="调用成功率">
                    <Text strong>{pct(report.platform.successRate)}</Text>
                  </Descriptions.Item>
                  <Descriptions.Item label="平均响应时间">
                    <Text strong>{Math.round(report.platform.avgLatencyMs)} ms</Text>
                  </Descriptions.Item>
                </Descriptions>
              </Col>
            </Row>
          ) : (
            <Empty description="暂无 AI 评估数据" />
          )}
        </Card>

        {/* 按场景 + 置信度校准：xl 以下上下堆叠，避免两列被挤成不同宽度 */}
        {report?.hasData && (
          <Row gutter={[16, 16]} align="stretch">
            <Col xs={24} xl={12}>
              <Card title="按场景评估" style={{ height: '100%' }}>
                <Table
                  size="small"
                  rowKey="kind"
                  dataSource={report.byScenario}
                  pagination={false}
                  scroll={{ x: 450 }}
                  tableLayout="fixed"
                  columns={[
                    { title: '场景', dataIndex: 'kind', width: 100, render: (v: string) => scenarioLabel(v) },
                    { title: '样本数', dataIndex: 'count', width: 70 },
                    {
                      title: '有用率',
                      dataIndex: 'usefulRate',
                      width: 110,
                      render: (v: number) => (
                        <Progress percent={Math.round(v * 100)} size="small" strokeColor={v >= 0.6 ? '#52c41a' : '#faad14'} />
                      ),
                    },
                    {
                      title: '采纳率',
                      dataIndex: 'acceptedRate',
                      width: 85,
                      render: (v: number | null) => (v == null ? '暂无决策' : pct(v)),
                    },
                    {
                      title: '平均置信度',
                      dataIndex: 'avgConfidence',
                      width: 85,
                      render: (v: number) => pct(v),
                    },
                  ]}
                />
              </Card>
            </Col>
            <Col xs={24} xl={12}>
              <Card
                title={
                  <Space>
                    <Target size={16} />
                    置信度校准（高置信 ≠ 高有用）
                  </Space>
                }
                style={{ height: '100%' }}
              >
                <Table
                  size="small"
                  rowKey="bucket"
                  dataSource={report.confidenceCalibration}
                  pagination={false}
                  scroll={{ x: 390 }}
                  tableLayout="fixed"
                  columns={[
                    { title: '置信区间', dataIndex: 'bucket', width: 100 },
                    { title: '样本数', dataIndex: 'count', width: 70 },
                    {
                      title: '实际有用率',
                      dataIndex: 'usefulRate',
                      width: 130,
                      render: (v: number, r: { calibrationError: number; count: number }) =>
                        r.count > 0 ? (
                          <Progress
                            percent={Math.round(v * 100)}
                            size="small"
                            strokeColor={r.calibrationError <= 0.15 ? '#52c41a' : '#ff4d4f'}
                          />
                        ) : (
                          '-'
                        ),
                    },
                    {
                      title: '校准偏差',
                      dataIndex: 'calibrationError',
                      width: 90,
                      render: (v: number, r: { count: number }) =>
                        r.count > 0 ? (
                          <Tooltip title="|实际有用率 - 置信度中点|，越小代表置信度越可信">
                            <Tag color={v <= 0.15 ? 'green' : v <= 0.3 ? 'orange' : 'red'}>
                              {Math.round(v * 100)}%
                            </Tag>
                          </Tooltip>
                        ) : (
                          '-'
                        ),
                    },
                  ]}
                />
              </Card>
            </Col>
          </Row>
        )}

        {/* 审计日志 */}
        <Card title={`AI 审计日志（近 90 天，共 ${pagination.total} 条）`}>
          <Table
            rowKey="id"
            size="middle"
            loading={logsLoading}
            dataSource={logs}
            columns={columns}
            scroll={{ x: 900 }}
            tableLayout="fixed"
            pagination={{
              current: pagination.current,
              pageSize: pagination.pageSize,
              total: pagination.total,
              showSizeChanger: true,
              showTotal: (t) => `共 ${t} 条`,
              onChange: (page, pageSize) => fetchLogs(page, pageSize, kindFilter),
            }}
            locale={{ emptyText: '暂无 AI 审计记录' }}
          />
        </Card>
      </Space>

      {/* 审计详情 */}
      <Drawer
        title={`AI 审计详情 · ${detail ? scenarioLabel(detail.scenario) : ''}`}
        open={!!detail}
        onClose={() => setDetail(null)}
        size={520}
      >
        {detail && (
          <Descriptions column={1} size="small" bordered>
            <Descriptions.Item label="请求 ID">{detail.requestId}</Descriptions.Item>
            <Descriptions.Item label="时间">
              {formatDateTime(detail.createdAt)}
            </Descriptions.Item>
            <Descriptions.Item label="场景">{scenarioLabel(detail.scenario)}</Descriptions.Item>
            <Descriptions.Item label="输入引用">{detail.inputRef || '-'}</Descriptions.Item>
            <Descriptions.Item label="模型">{detail.model || '-'}</Descriptions.Item>
            <Descriptions.Item label="策略版本">{detail.promptVersion || '-'}</Descriptions.Item>
            <Descriptions.Item label="可信度">{pct(detail.confidence)}</Descriptions.Item>
            <Descriptions.Item label="采纳结果">
              {decisionTag(detail.accepted)}
            </Descriptions.Item>
            <Descriptions.Item label="操作">
              <Space>
                <Button
                  size="small"
                  type={detail.accepted ? 'default' : 'primary'}
                  disabled={detail.accepted === true || flipPending}
                  onClick={async () => {
                    if (!detail) return;
                    setFlipPending(true);
                    try {
                      await aiUpdateAuditAccepted(detail.id, true);
                      setLogs(prev => prev.map(e => (
                        e.id === detail.id ? { ...e, accepted: true } : e
                      )));
                      setDetail({ ...detail, accepted: true });
                      void fetchEvaluation();
                      message.success(`AI 审计 ${detail.id} 已标记采纳`);
                    } catch (err) {
                      message.error((err as Error).message ?? '采纳失败');
                    } finally {
                      setFlipPending(false);
                    }
                  }}
                >
                  采纳
                </Button>
                <Button
                  size="small"
                  danger
                  disabled={detail.accepted === false || flipPending}
                  onClick={async () => {
                    if (!detail) return;
                    setFlipPending(true);
                    try {
                      await aiUpdateAuditAccepted(detail.id, false);
                      setLogs(prev => prev.map(e => (
                        e.id === detail.id ? { ...e, accepted: false } : e
                      )));
                      setDetail({ ...detail, accepted: false });
                      void fetchEvaluation();
                      message.success(`AI 审计 ${detail.id} 已标记拒绝`);
                    } catch (err) {
                      message.error((err as Error).message ?? '拒绝失败');
                    } finally {
                      setFlipPending(false);
                    }
                  }}
                >
                  拒绝
                </Button>
              </Space>
            </Descriptions.Item>
            <Descriptions.Item label="建议内容">
              <pre style={{ margin: 0, whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12 }}>
                {detail.suggestion ? JSON.stringify(detail.suggestion, null, 2) : '-'}
              </pre>
            </Descriptions.Item>
            <Descriptions.Item label="原始备注">
              <pre style={{ margin: 0, whiteSpace: 'pre-wrap', wordBreak: 'break-all', fontSize: 12 }}>
                {detail.notes || '-'}
              </pre>
            </Descriptions.Item>
          </Descriptions>
        )}
      </Drawer>
    </div>
  );
};

export default AIAuditConsole;
