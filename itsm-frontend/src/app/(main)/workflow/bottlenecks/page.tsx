'use client';

/**
 * BPMN 节点停留时间分析页面（任务 5）
 *
 * 对应后端 BPMNMonitoringController.GetProcessMetricsByKey
 * 端点：GET /api/v1/bpmn/monitoring/metrics/:processKey
 *
 * 展示：
 *   1. 流程指标（吞吐、成功率、平均耗时）
 *   2. 瓶颈任务列表（含新指标：WaitTimeSeconds / ProcessingTimeSeconds / P95）
 *   3. 最慢路径
 *   4. 资源约束
 *   5. 优化建议
 */

import {
  Alert,
  App,
  Button,
  Card,
  Col,
  Empty,
  Input,
  Progress,
  Row,
  Select,
  Space,
  Statistic,
  Table,
  Tag,
  Typography,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { Search, Clock, AlertTriangle, BarChart3, Zap, Rocket, RefreshCw } from 'lucide-react';
import { useEffect, useMemo, useState } from 'react';
import {
  BPMNMonitoringApi,
  type BottleneckAnalysis,
  type BottleneckTask,
} from '@/lib/api/bpmn-monitoring-api';
import { WorkflowApi } from '@/lib/api/workflow-api';
import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';

const { Title, Paragraph, Text } = Typography;

const severityColorMap: Record<string, string> = {
  low: 'green',
  medium: 'gold',
  high: 'orange',
  critical: 'red',
};

const bottleneckTypeLabel: Record<string, string> = {
  processing: '处理耗时',
  waiting: '等待耗时',
  resource: '资源受限',
};

// 严重程度、资源类型、约束类型都是后端枚举，统一映射中文，不直接回显原始值。
const severityLabel: Record<string, string> = {
  low: '低',
  medium: '中',
  high: '高',
  critical: '严重',
};

const resourceTypeLabel: Record<string, string> = {
  human: '人工',
  system: '系统',
  external: '外部',
};

const constraintTypeLabel: Record<string, string> = {
  capacity: '处理容量',
  skill: '技能匹配',
  permission: '权限',
  dependency: '外部依赖',
};

function formatSeconds(s: number): string {
  if (!s || s <= 0) return '-';
  if (s < 60) return `${s} 秒`;
  if (s < 3600) return `${(s / 60).toFixed(1)} 分`;
  if (s < 86400) return `${(s / 3600).toFixed(1)} 小时`;
  return `${(s / 86400).toFixed(1)} 天`;
}

export default function BottlenecksPage() {
  const { message } = App.useApp();
  const [processList, setProcessList] = useState<{ key: string; name: string }[]>([]);
  const [selectedProcess, setSelectedProcess] = useState<string | null>(null);
  const [keyword, setKeyword] = useState('');
  const [timeRange, setTimeRange] = useState<string>('24h');
  // 列表初值必须为 true：mount 后会发起分析请求，初值 false 会让首帧先渲染
  // 「瓶颈任务数 0」的假统计卡，再被真实数据覆盖。
  const [listLoading, setListLoading] = useState(true);
  const [analysis, setAnalysis] = useState<BottleneckAnalysis | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [processesLoading, setProcessesLoading] = useState(true);
  const [processesError, setProcessesError] = useState(false);
  const [processesReloadKey, setProcessesReloadKey] = useState(0);
  const [analysisReloadKey, setAnalysisReloadKey] = useState(0);
  const [lastAnalyzedAt, setLastAnalyzedAt] = useState<string | null>(null);

  // 加载流程列表：以流程定义为准（未运行过实例的流程也能分析），
  // 不再用 dashboard topProcesses（仅统计有实例的流程，新环境会恒空）。
  // 依赖里不能放 selectedProcess：否则每次切换流程都会重拉整个列表。
  useEffect(() => {
    let alive = true;
    setProcessesLoading(true);
    setProcessesError(false);
    WorkflowApi.getWorkflows({ page: 1, pageSize: BACKEND_MAX_PAGE_SIZE })
      .then(result => {
        if (!alive) return;
        const list = (result.workflows || [])
          .map(w => ({ key: w.code, name: w.name }))
          .filter(w => w.key);
        setProcessList(list);
        if (list.length > 0) {
          setSelectedProcess(prev => prev ?? list[0].key);
        }
      })
      .catch(() => {
        if (alive) {
          setProcessesError(true);
          message.warning('流程列表加载失败，可直接输入流程 Key 分析');
        }
      })
      .finally(() => {
        if (alive) setProcessesLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [message, processesReloadKey]);

  // 加载瓶颈分析。切换流程/时间范围时先清掉旧结果，避免新请求在途时
  // 统计卡仍显示上一个流程的数字。
  useEffect(() => {
    if (!selectedProcess) return;
    let alive = true;
    setListLoading(true);
    setAnalysis(null);
    setLoadError(null);
    BPMNMonitoringApi.getBottleneckAnalysis(selectedProcess, timeRange)
      .then(data => {
        if (!alive) return;
        setAnalysis(data);
        setLastAnalyzedAt(new Date().toLocaleTimeString('zh-CN', { hour12: false }));
      })
      .catch(() => {
        if (alive) {
          message.error('加载瓶颈分析失败');
          setLoadError('瓶颈分析请求失败，请稍后重试或调整时间范围');
        }
      })
      .finally(() => {
        if (alive) setListLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [selectedProcess, timeRange, message, analysisReloadKey]);

  const filteredProcesses = useMemo(() => {
    if (!keyword) return processList;
    const k = keyword.toLowerCase();
    return processList.filter(
      p => p.key.toLowerCase().includes(k) || p.name?.toLowerCase().includes(k)
    );
  }, [processList, keyword]);

  // 选中值不在流程定义列表里 = 用户手动输入的分析目标（草稿/历史定义）。
  const isCustomKey = !!selectedProcess && !processList.some(p => p.key === selectedProcess);
  const timeRangeLabel: Record<string, string> =
    { '1h': '最近 1 小时', '24h': '最近 24 小时', '7d': '最近 7 天', '30d': '最近 30 天' };

  const totalWait = useMemo(
    () => (analysis?.bottleneckTasks ?? []).reduce((acc, t) => acc + (t.waitTimeSeconds ?? 0), 0),
    [analysis]
  );
  const totalProcessing = useMemo(
    () => (analysis?.bottleneckTasks ?? []).reduce((acc, t) => acc + (t.processingTimeSeconds ?? 0), 0),
    [analysis]
  );

  const taskColumns: ColumnsType<BottleneckTask> = [
    {
      title: '任务',
      key: 'task',
      render: (_: unknown, t: BottleneckTask) => (
        <Space size="small" wrap>
          <Text strong>{t.taskName}</Text>
          <Tag color="default">{t.taskId}</Tag>
          <Tag color="geekblue">{bottleneckTypeLabel[t.bottleneckType] ?? t.bottleneckType}</Tag>
        </Space>
      ),
    },
    {
      title: '影响分',
      dataIndex: 'impactScore',
      key: 'impactScore',
      width: 130,
      render: (v: number) => (
        <Progress
          percent={Math.round(v)}
          size="small"
          status={v >= 80 ? 'exception' : v >= 50 ? 'active' : 'normal'}
        />
      ),
    },
    {
      title: '等待时间',
      key: 'wait',
      width: 120,
      render: (_: unknown, t: BottleneckTask) => (
        <Space size={4}>
          <Clock />
          <Text strong>{formatSeconds(t.waitTimeSeconds)}</Text>
        </Space>
      ),
    },
    {
      title: '处理时间',
      key: 'processing',
      width: 120,
      render: (_: unknown, t: BottleneckTask) => formatSeconds(t.processingTimeSeconds),
    },
    {
      title: 'P95 等待',
      key: 'p95wait',
      width: 120,
      render: (_: unknown, t: BottleneckTask) => formatSeconds(t.p95WaitTimeSeconds),
    },
    {
      title: 'P95 处理',
      key: 'p95processing',
      width: 120,
      render: (_: unknown, t: BottleneckTask) => formatSeconds(t.p95ProcessingTimeSeconds),
    },
    {
      title: '样本数',
      dataIndex: 'sampleCount',
      key: 'sampleCount',
      width: 90,
    },
    {
      title: '处理人',
      dataIndex: 'assignee',
      key: 'assignee',
      width: 110,
      render: (v: string) => v || '-',
    },
    {
      title: '队列长度',
      dataIndex: 'queueLength',
      key: 'queueLength',
      width: 90,
    },
    {
      title: '优化建议',
      dataIndex: 'recommendation',
      key: 'recommendation',
      render: (v: string) => (v ? <Text type="secondary">{v}</Text> : '-'),
    },
  ];

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <Title level={3} style={{ marginBottom: 4 }}>
            <BarChart3 style={{ marginRight: 8 }} />
            BPMN 节点停留时间分析
          </Title>
          <Paragraph type="secondary" style={{ marginBottom: 0 }}>
            分析每个 BPMN 节点的等待时间和处理时间，识别流程瓶颈。等待时间 = 节点创建到被领取；处理时间 = 领取到完成；总耗时 = 等待 + 处理。仅当节点满足「处理 P95 超过 30 分钟 / 等待 P95 超过 15 分钟 / 排队超过 10」之一时才计入瓶颈，未达阈值的节点不展示（因此秒级完成的流程会显示「暂无瓶颈任务」）。
          </Paragraph>
        </div>
        <Space size={4} className="shrink-0">
          {lastAnalyzedAt && (
            <Text type="secondary" style={{ fontSize: 12 }}>
              最近分析 {lastAnalyzedAt}
            </Text>
          )}
          <Button
            icon={<RefreshCw size={16} />}
            loading={listLoading}
            disabled={!selectedProcess}
            onClick={() => setAnalysisReloadKey(key => key + 1)}
          >
            重新分析
          </Button>
        </Space>
      </div>

      <Card>
        <Space wrap>
          <Select
            showSearch
            allowClear
            loading={processesLoading}
            placeholder="选择流程（可按名称或 Key 搜索）"
            style={{ minWidth: 360 }}
            value={selectedProcess ?? undefined}
            onChange={v => setSelectedProcess(v ?? null)}
            options={filteredProcesses.map(p => ({
              label: p.name ? `${p.name}（${p.key}）` : p.key,
              value: p.key,
            }))}
            filterOption={(input, option) =>
              (option?.label as string)?.toLowerCase().includes(input.toLowerCase())
            }
            notFoundContent={processesLoading ? '加载中…' : '没有匹配的流程定义'}
          />
          <Input
            placeholder="或输入流程 key 检索 / 直接分析"
            allowClear
            prefix={<Search />}
            value={keyword}
            onChange={e => setKeyword(e.target.value)}
            onPressEnter={() => {
              const value = keyword.trim();
              if (value) setSelectedProcess(value);
            }}
            style={{ width: 260 }}
          />
          <Select
            value={timeRange}
            onChange={setTimeRange}
            style={{ width: 150 }}
            options={[
              { label: '最近 1 小时', value: '1h' },
              { label: '最近 24 小时', value: '24h' },
              { label: '最近 7 天', value: '7d' },
              { label: '最近 30 天', value: '30d' },
            ]}
          />
          <Button
            icon={<Rocket />}
            disabled={!keyword.trim()}
            title={keyword.trim() ? `按 Key「${keyword.trim()}」分析` : '先输入流程 Key'}
            onClick={() => setSelectedProcess(keyword.trim())}
          >
            按 Key 分析
          </Button>
          {isCustomKey && <Tag color="orange">自定义 Key · 不在流程定义列表中</Tag>}
        </Space>

        {processesError && (
          <Alert
            className="mt-4"
            type="warning"
            showIcon
            title="流程定义列表加载失败"
            description="不影响按 Key 分析；也可以重试拉取列表。"
            action={
              <Button size="small" onClick={() => setProcessesReloadKey(key => key + 1)}>
                重试
              </Button>
            }
          />
        )}
      </Card>

      {!selectedProcess ? (
        <Card>
          <Empty description="请选择要分析的流程" />
        </Card>
      ) : (
        <>
          {/* 统计卡必须门控：还没拉到分析结果时渲染成「瓶颈任务数 0」会被误读成「没有瓶颈」 */}
          {!listLoading && (
          <Row gutter={[16, 16]}>
            <Col xs={24} sm={6}>
              <Card>
                <Statistic
                  title="严重程度"
                  value={
                    analysis
                      ? (severityLabel[analysis.severity] ?? analysis.severity)
                      : loadError
                        ? '加载失败'
                        : '暂无数据'
                  }
                  styles={{
                    content: {
                      color: analysis ? (severityColorMap[analysis.severity] ?? undefined) : undefined,
                    },
                  }}
                  prefix={<AlertTriangle />}
                />
              </Card>
            </Col>
            <Col xs={24} sm={6}>
              <Card>
                <Statistic
                  title="瓶颈任务数"
                  value={loadError ? '—' : (analysis?.bottleneckTasks.length ?? 0)}
                  prefix={<Zap />}
                />
              </Card>
            </Col>
            <Col xs={24} sm={6}>
              <Card>
                <Statistic
                  title="总等待时间"
                  value={loadError ? '—' : totalWait > 0 ? formatSeconds(totalWait) : '0 秒'}
                  styles={{ content: { color: '#fa8c16' } }}
                />
              </Card>
            </Col>
            <Col xs={24} sm={6}>
              <Card>
                <Statistic
                  title="总处理时间"
                  value={loadError ? '—' : totalProcessing > 0 ? formatSeconds(totalProcessing) : '0 秒'}
                  styles={{ content: { color: '#1677ff' } }}
                />
              </Card>
            </Col>
          </Row>
          )}

          {analysis?.recommendations && analysis.recommendations.length > 0 && (
            <Alert
              type={analysis.severity === 'critical' ? 'error' : 'warning'}
              showIcon
              title="系统优化建议"
              description={
                <ul style={{ marginBottom: 0, paddingLeft: 20 }}>
                  {analysis.recommendations.map((r, i) => (
                    <li key={i}>{r}</li>
                  ))}
                </ul>
              }
            />
          )}

          <Card
            title={`瓶颈任务明细 · ${selectedProcess} · ${timeRangeLabel[timeRange] ?? timeRange}`}
            loading={listLoading}
          >
            {loadError ? (
              <Alert
                type="error"
                showIcon
                title="瓶颈分析加载失败"
                description={loadError}
                action={
                  <Button size="small" onClick={() => setAnalysisReloadKey(key => key + 1)}>
                    重试
                  </Button>
                }
              />
            ) : !analysis ? (
              <Empty description="后端未返回瓶颈分析数据" />
            ) : analysis.bottleneckTasks.length === 0 ? (
              <Empty description={`${timeRangeLabel[timeRange] ?? timeRange}内没有节点达到瓶颈阈值`} />
            ) : (
              <Table<BottleneckTask>
                rowKey="taskId"
                dataSource={analysis.bottleneckTasks}
                columns={taskColumns}
                pagination={false}
                scroll={{ x: 'max-content' }}
                size="small"
              />
            )}
          </Card>

          {analysis && analysis.slowestPaths.length > 0 && (
            <Card title="最慢路径">
              <Table
                rowKey="pathId"
                dataSource={analysis.slowestPaths}
                columns={[
                  { title: '路径', dataIndex: 'pathName', key: 'pathName' },
                  {
                    title: '总耗时',
                    dataIndex: 'totalDurationSeconds',
                    key: 'totalDurationSeconds',
                    width: 120,
                    render: (value: number) => formatSeconds(value),
                  },
                  { title: '任务数', dataIndex: 'taskCount', key: 'taskCount', width: 100 },
                  {
                    title: '瓶颈任务',
                    dataIndex: 'bottleneckTasks',
                    key: 'bottleneckTasks',
                    render: (tasks: string[]) => (
                      <Space size={4} wrap>
                        {tasks.map(t => (
                          <Tag key={t} color="red">
                            {t}
                          </Tag>
                        ))}
                      </Space>
                    ),
                  },
                  { title: '优化建议', dataIndex: 'optimization', key: 'optimization' },
                ]}
                pagination={false}
                size="small"
              />
            </Card>
          )}

          {analysis && analysis.resourceConstraints.length > 0 && (
            <Card title="资源约束">
              <Table
                rowKey={r => `${r.resourceType}-${r.resourceName}`}
                dataSource={analysis.resourceConstraints}
                columns={[
                  {
                    title: '类型',
                    dataIndex: 'resourceType',
                    key: 'resourceType',
                    render: (v: string) => resourceTypeLabel[v] ?? v,
                  },
                  { title: '资源', dataIndex: 'resourceName', key: 'resourceName' },
                  {
                    title: '利用率',
                    dataIndex: 'utilization',
                    key: 'utilization',
                    render: (v: number) => (
                      <Progress
                        percent={Math.round(v)}
                        size="small"
                        status={v >= 90 ? 'exception' : v >= 70 ? 'active' : 'normal'}
                      />
                    ),
                  },
                  { title: '容量', dataIndex: 'capacity', key: 'capacity' },
                  { title: '当前负载', dataIndex: 'currentLoad', key: 'currentLoad' },
                  {
                    title: '约束',
                    dataIndex: 'constraintType',
                    key: 'constraintType',
                    render: (v: string) => (
                      <Tag color="orange">{constraintTypeLabel[v] ?? v}</Tag>
                    ),
                  },
                ]}
                pagination={false}
                size="small"
              />
            </Card>
          )}
        </>
      )}
    </div>
  );
}