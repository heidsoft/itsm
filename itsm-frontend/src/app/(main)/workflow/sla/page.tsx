'use client';

import { useCallback, useEffect, useState } from 'react';
import {
  Card,
  Table,
  Button,
  Select,
  DatePicker,
  Space,
  Tag,
  Row,
  Col,
  Statistic,
  Alert,
  Skeleton,
  Typography,
  Empty,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import type { Dayjs } from 'dayjs';
import dayjs from 'dayjs';
import Link from 'next/link';
import { AlertTriangle, CheckCircle, Clock, RefreshCw } from 'lucide-react';

import type { ProcessMetrics } from '@/lib/api/bpmn-dashboard-api';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';
import type { SLAViolation } from '@/lib/api/sla-api';
import SLAApi from '@/lib/api/sla-api';
import { isPermissionDeniedError } from '@/lib/api/http-client';
import { useAuthStore } from '@/lib/store/auth-store';
import { useI18n } from '@/lib/i18n';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { WorkflowApi } from '@/lib/api/workflow-api';

const { RangePicker } = DatePicker;
const { Text } = Typography;

type StatusFilter = 'all' | 'unresolved' | 'resolved';
type SeverityFilter = 'all' | 'critical' | 'high' | 'medium' | 'low';

interface ViolationStats {
  total: number;
  unresolved: number;
  highSeverity: number;
  resolved: number;
}

const SEVERITY_LABEL: Record<string, { text: string; color: string }> = {
  critical: { text: '严重', color: 'red' },
  high: { text: '高', color: 'orange' },
  medium: { text: '中', color: 'gold' },
  low: { text: '低', color: 'blue' },
};

const VIOLATION_TYPE_LABEL: Record<string, string> = {
  response_time: '响应超时',
  resolution_time: '解决超时',
};

export default function SLAMonitoringPage() {
  const { t } = useI18n();
  const { hasPermission } = usePermissions();
  const currentTenant = useAuthStore(s => s.currentTenant);
  // 违规数据在 /sla/violations 上要求 sla:read，而本页菜单准入码是 bpmn:read。
  // 没有 sla:read 的角色（technician / security_admin 等）不该在打开页面时先打
  // 一串注定 403 的请求，再被提示「没有权限」——直接按能力呈现。
  const canReadSla = hasPermission(PERM.sla.read);
  const tenantId = currentTenant?.id;

  const [processes, setProcesses] = useState<{ key: string; name: string }[]>([]);
  const [processesLoading, setProcessesLoading] = useState(true);
  const [processesError, setProcessesError] = useState(false);
  const [selectedProcess, setSelectedProcess] = useState<string>('');

  const [metricsLoading, setMetricsLoading] = useState(false);
  const [metricsError, setMetricsError] = useState(false);
  const [processMetrics, setProcessMetrics] = useState<ProcessMetrics | null>(null);
  const [dateRange, setDateRange] = useState<[Dayjs, Dayjs]>([dayjs().subtract(7, 'day'), dayjs()]);

  const [violations, setViolations] = useState<SLAViolation[]>([]);
  const [violationTotal, setViolationTotal] = useState(0);
  const [violationPage, setViolationPage] = useState(1);
  const [violationPageSize, setViolationPageSize] = useState(10);
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all');
  const [severityFilter, setSeverityFilter] = useState<SeverityFilter>('all');
  // 列表初值必须为 true：mount 后（有权限时）必定发起首次拉取，初值 false 会让
  // 首帧先渲染「暂无违规」再被真实数据覆盖。
  const [violationsLoading, setViolationsLoading] = useState(true);
  // 违规列表加载失败必须与「暂无违规」区分：失败被渲染成成功态空列表会误导。
  const [violationsError, setViolationsError] = useState(false);
  const [violationsDenied, setViolationsDenied] = useState(!canReadSla);
  const [stats, setStats] = useState<ViolationStats | null>(null);
  const [statsLoading, setStatsLoading] = useState(false);
  const [reloadKey, setReloadKey] = useState(0);

  const fetchProcesses = useCallback(async () => {
    setProcessesLoading(true);
    setProcessesError(false);
    try {
      const data = await WorkflowApi.getWorkflows({ page: 1, pageSize: 100 });
      const list = (data.workflows || [])
        .map(workflow => ({ key: workflow.code, name: workflow.name || workflow.code }))
        .filter(item => item.key);
      setProcesses(list);
      // 首次进入自动选中第一个流程：否则用户看到一张空指标卡，不知道要先选。
      setSelectedProcess(prev => (prev && list.some(p => p.key === prev) ? prev : (list[0]?.key ?? prev)));
    } catch {
      setProcessesError(true);
    } finally {
      setProcessesLoading(false);
    }
  }, []);

  const fetchViolations = useCallback(async () => {
    if (!canReadSla) {
      setViolations([]);
      setViolationsLoading(false);
      setViolationsDenied(true);
      return;
    }
    if (!tenantId) {
      setViolationsLoading(false);
      return;
    }
    setViolationsLoading(true);
    try {
      const data = await SLAApi.getSLAViolations({
        page: violationPage,
        pageSize: violationPageSize,
        ...(statusFilter === 'all' ? {} : { isResolved: statusFilter === 'resolved' }),
        ...(severityFilter === 'all' ? {} : { severity: severityFilter }),
      });
      setViolations(data.items ?? []);
      setViolationTotal(data.total ?? 0);
      setViolationsError(false);
      setViolationsDenied(false);
    } catch (error) {
      setViolations([]);
      setViolationTotal(0);
      setViolationsError(true);
      setViolationsDenied(isPermissionDeniedError(error));
    } finally {
      setViolationsLoading(false);
    }
  }, [canReadSla, tenantId, violationPage, violationPageSize, statusFilter, severityFilter]);

  // 统计卡要反映租户全量而非当前页。/sla/violations 每次只支持一个 severity 过滤，
  // 所以「高严重级别」拆成 critical + high 两次计数请求。
  const fetchStats = useCallback(async () => {
    if (!canReadSla || !tenantId) {
      setStats(null);
      return;
    }
    setStatsLoading(true);
    try {
      const [all, unresolved, critical, high] = await Promise.all([
        SLAApi.getSLAViolations({ page: 1, pageSize: 1 }),
        SLAApi.getSLAViolations({ page: 1, pageSize: 1, isResolved: false }),
        SLAApi.getSLAViolations({ page: 1, pageSize: 1, severity: 'critical' }),
        SLAApi.getSLAViolations({ page: 1, pageSize: 1, severity: 'high' }),
      ]);
      setStats({
        total: all.total ?? 0,
        unresolved: unresolved.total ?? 0,
        highSeverity: (critical.total ?? 0) + (high.total ?? 0),
        resolved: Math.max((all.total ?? 0) - (unresolved.total ?? 0), 0),
      });
    } catch {
      setStats(null);
    } finally {
      setStatsLoading(false);
    }
  }, [canReadSla, tenantId]);

  const fetchProcessMetrics = useCallback(async () => {
    if (!selectedProcess || !tenantId) return;
    setMetricsLoading(true);
    setMetricsError(false);
    try {
      const data = await BPMNDashboardApi.getProcessMetrics(
        selectedProcess,
        tenantId,
        dateRange[0].format('YYYY-MM-DD'),
        dateRange[1].format('YYYY-MM-DD')
      );
      setProcessMetrics(data);
    } catch {
      setProcessMetrics(null);
      setMetricsError(true);
    } finally {
      setMetricsLoading(false);
    }
  }, [selectedProcess, tenantId, dateRange]);

  useEffect(() => {
    void fetchProcesses();
  }, [fetchProcesses, reloadKey]);

  useEffect(() => {
    void fetchViolations();
  }, [fetchViolations, reloadKey]);

  // 统计独立于分页/筛选：翻页或改筛选不需要重算全量计数。
  useEffect(() => {
    void fetchStats();
  }, [fetchStats, reloadKey]);

  useEffect(() => {
    void fetchProcessMetrics();
  }, [fetchProcessMetrics]);

  const refreshAll = () => setReloadKey(key => key + 1);

  // 样本量缺失（旧后端/字段未回填）时不能当成「暂无数据」——那会把真实合规率
  // 也显示成占位符。只在字段明确为 0 时才走占位分支。
  const slaHasSamples = processMetrics ? processMetrics.slaTotalSamples !== 0 : false;

  const violationColumns: ColumnsType<SLAViolation> = [
    {
      title: '工单',
      dataIndex: 'ticketNumber',
      key: 'ticketNumber',
      width: 240,
      render: (val: string, record) => (
        <div className="min-w-0">
          <Link href={`/tickets/${record.ticketId}`} className="font-medium text-blue-600 hover:text-blue-800">
            {val || `#${record.ticketId}`}
          </Link>
          {record.ticketTitle && (
            <div className="truncate text-xs text-gray-500" title={record.ticketTitle}>
              {record.ticketTitle}
            </div>
          )}
        </div>
      ),
    },
    {
      title: 'SLA',
      dataIndex: 'slaName',
      key: 'slaName',
      width: 140,
      render: (val: string) => val || '-',
    },
    {
      title: '违规类型',
      dataIndex: 'violationType',
      key: 'violationType',
      width: 110,
      render: (val: string) => <Tag>{VIOLATION_TYPE_LABEL[val] || val || '-'}</Tag>,
    },
    {
      title: '严重级别',
      dataIndex: 'severity',
      key: 'severity',
      width: 100,
      render: (val: string) => {
        const meta = SEVERITY_LABEL[val];
        return <Tag color={meta?.color ?? 'default'}>{meta?.text ?? val ?? '-'}</Tag>;
      },
    },
    {
      title: '违规时间',
      dataIndex: 'violationTime',
      key: 'violationTime',
      width: 160,
      render: (val: string) => (val ? dayjs(val).format('YYYY-MM-DD HH:mm') : '-'),
    },
    {
      title: '说明',
      dataIndex: 'description',
      key: 'description',
      ellipsis: { showTitle: true },
      render: (val: string) => val || '-',
    },
    {
      title: '状态',
      dataIndex: 'isResolved',
      key: 'isResolved',
      width: 100,
      render: (isResolved: boolean) =>
        isResolved ? (
          <Tag color="green" icon={<CheckCircle size={14} />}>
            已处理
          </Tag>
        ) : (
          <Tag color="red" icon={<AlertTriangle size={14} />}>
            未处理
          </Tag>
        ),
    },
  ];

  return (
    <div className="p-6 space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h1 className="text-2xl font-bold">{t('workflow.sla.title') || 'BPMN SLA 监控'}</h1>
          <Text type="secondary">
            流程指标按所选日期区间统计；违规列表读取 SLA 域的实时记录，与日期筛选无关。
          </Text>
        </div>
        <Button icon={<RefreshCw size={16} />} onClick={refreshAll} loading={violationsLoading || metricsLoading}>
          {t('common.refresh') || '刷新'}
        </Button>
      </div>

      <Card
        title={t('workflow.sla.processMetrics') || '流程 SLA 指标'}
        extra={
          processesError ? (
            <Button size="small" onClick={() => void fetchProcesses()}>
              重新加载流程
            </Button>
          ) : undefined
        }
      >
        <Space wrap className="mb-4">
          <Select
            showSearch
            allowClear
            loading={processesLoading}
            placeholder={t('workflow.sla.selectProcess') || '选择流程'}
            style={{ width: 320 }}
            value={selectedProcess || undefined}
            onChange={value => setSelectedProcess(value ?? '')}
            optionFilterProp="label"
            options={processes.map(p => ({ label: `${p.name}（${p.key}）`, value: p.key }))}
            notFoundContent={processesLoading ? '加载中…' : '没有可见的流程定义'}
          />
          <RangePicker
            value={[dateRange[0], dateRange[1]]}
            allowClear={false}
            onChange={dates => {
              if (dates && dates[0] && dates[1]) {
                setDateRange([dates[0], dates[1]]);
              }
            }}
          />
        </Space>

        {processesError && (
          <Alert
            className="mb-4"
            type="warning"
            showIcon
            title="流程定义列表加载失败"
            description="流程指标暂时无法选择；SLA 违规列表不受影响。"
          />
        )}

        {!selectedProcess ? (
          <Empty description="选择流程后展示该时间区间的 SLA 指标" image={Empty.PRESENTED_IMAGE_SIMPLE} />
        ) : metricsLoading ? (
          <Skeleton active paragraph={{ rows: 2 }} />
        ) : metricsError ? (
          <Alert
            type="error"
            showIcon
            title="流程指标加载失败"
            description="失败不等于没有数据，请重试或调整日期区间。"
            action={
              <Button size="small" onClick={() => void fetchProcessMetrics()}>
                重试
              </Button>
            }
          />
        ) : processMetrics ? (
          <Row gutter={[16, 16]}>
            <Col xs={12} sm={8}>
              <Statistic
                title={t('workflow.sla.totalInstances') || '总实例数'}
                value={processMetrics.totalInstances}
              />
            </Col>
            <Col xs={12} sm={8}>
              <Statistic
                title={t('workflow.sla.runningInstances') || '进行中'}
                value={processMetrics.runningInstances}
                styles={{ content: { color: '#1890ff' } }}
              />
            </Col>
            <Col xs={12} sm={8}>
              <Statistic
                title={t('workflow.sla.completedInstances') || '已完成'}
                value={processMetrics.completedInstances}
                styles={{ content: { color: '#52c41a' } }}
              />
            </Col>
            <Col xs={12} sm={8}>
              <Statistic
                title={t('workflow.sla.completionRate') || '完成率'}
                value={processMetrics.completionRate}
                precision={1}
                suffix='%'
              />
            </Col>
            <Col xs={12} sm={8}>
              <Statistic
                title={
                  slaHasSamples
                    ? t('workflow.sla.slaComplianceRate') || 'SLA合规率'
                    : `${t('workflow.sla.slaComplianceRate') || 'SLA合规率'}（暂无数据）`
                }
                // 合规率的分母只算已完成/已终止实例。零样本时后端如实返回 0，
                // 直接画成 0% 会被读成「全员不合规」——与真实 0% 在报表上无法区分，
                // 但管理动作方向相反。用字符串占位而非数字，避免 suffix 拼出误导性的 0.0%。
                value={slaHasSamples ? processMetrics.slaComplianceRate : '—'}
                precision={slaHasSamples ? 1 : undefined}
                suffix={slaHasSamples ? '%' : undefined}
                styles={{
                  content: {
                    // 无样本时不给红/黄/绿判定色：颜色本身就是结论，样本不足时不构成结论。
                    color: !slaHasSamples
                      ? '#8c8c8c'
                      : processMetrics.slaComplianceRate >= 90
                        ? '#52c41a'
                        : processMetrics.slaComplianceRate >= 70
                          ? '#faad14'
                          : '#ff4d4f',
                  },
                }}
              />
              {slaHasSamples && (
                <p className='text-xs text-gray-500 mt-1'>
                  {processMetrics.slaCompliantSamples}/{processMetrics.slaTotalSamples}{' '}
                  个已完成实例达标
                </p>
              )}
            </Col>
            <Col xs={12} sm={8}>
              <Statistic
                title={t('workflow.sla.avgCompletionTime') || '平均完成时间'}
                value={processMetrics.avgCompletionTimeMinutes?.toFixed(1) || 0}
                suffix='分钟'
              />
            </Col>
          </Row>
        ) : null}
      </Card>

      <Card
        title={t('workflow.sla.violations') || 'SLA 违规告警'}
        extra={
          canReadSla ? (
            <Space wrap>
              <Select
                size="small"
                value={statusFilter}
                onChange={value => {
                  setStatusFilter(value);
                  setViolationPage(1);
                }}
                style={{ width: 120 }}
                options={[
                  { label: '全部状态', value: 'all' },
                  { label: '未处理', value: 'unresolved' },
                  { label: '已处理', value: 'resolved' },
                ]}
              />
              <Select
                size="small"
                value={severityFilter}
                onChange={value => {
                  setSeverityFilter(value);
                  setViolationPage(1);
                }}
                style={{ width: 130 }}
                options={[
                  { label: '全部级别', value: 'all' },
                  { label: '严重', value: 'critical' },
                  { label: '高', value: 'high' },
                  { label: '中', value: 'medium' },
                  { label: '低', value: 'low' },
                ]}
              />
              <Tag color="red">
                {violationTotal} {t('workflow.sla.items') || '项'}
              </Tag>
            </Space>
          ) : undefined
        }
      >
        {!canReadSla || violationsDenied ? (
          <Alert
            title='没有查看 SLA 违规的权限'
            description='这一页在这里看流程指标，而违规数据来自 SLA 域，需要 sla:read。请联系管理员为你的角色开通该权限；重试不会解决。'
            type='warning'
            showIcon
          />
        ) : violationsError ? (
          <Alert
            title='SLA 违规数据加载失败'
            description='请稍后重试；失败不等于没有违规，请勿据此判断系统健康。'
            type='error'
            showIcon
            action={
              <Button size='small' onClick={() => void fetchViolations()}>
                重试
              </Button>
            }
          />
        ) : violations.length === 0 && violationsLoading ? (
          // 空态必须等列表加载完成后再判定：首帧 violations 仍是空数组，
          // 直接渲染「暂无SLA违规」会把「还没拉到」误报成「系统没有违规」。
          <Skeleton active paragraph={{ rows: 3 }} />
        ) : violations.length === 0 ? (
          <Alert
            title={
              statusFilter === 'all' && severityFilter === 'all'
                ? t('workflow.sla.noViolations') || '暂无SLA违规'
                : '当前筛选条件下没有违规记录'
            }
            type='success'
            showIcon
          />
        ) : (
          <Table
            dataSource={violations}
            columns={violationColumns}
            rowKey={record => record.id}
            loading={violationsLoading}
            size='small'
            scroll={{ x: 980 }}
            pagination={{
              current: violationPage,
              pageSize: violationPageSize,
              total: violationTotal,
              showSizeChanger: true,
              pageSizeOptions: [10, 20, 50],
              showTotal: total => `共 ${total} 条违规`,
              onChange: (page, pageSize) => {
                setViolationPage(pageSize !== violationPageSize ? 1 : page);
                setViolationPageSize(pageSize);
              },
            }}
          />
        )}
      </Card>

      {canReadSla && !violationsDenied && (
        <Row gutter={[16, 16]}>
          <Col xs={12} sm={6}>
            <Card>
              <Statistic
                title='违规总数'
                value={statsLoading ? '…' : (stats?.total ?? '—')}
                prefix={<AlertTriangle size={20} />}
              />
            </Card>
          </Col>
          <Col xs={12} sm={6}>
            <Card>
              <Statistic
                title='未处理'
                value={statsLoading ? '…' : (stats?.unresolved ?? '—')}
                prefix={<AlertTriangle size={20} />}
                styles={{ content: { color: '#ff4d4f' } }}
              />
            </Card>
          </Col>
          <Col xs={12} sm={6}>
            <Card>
              <Statistic
                title='高严重级别（含严重）'
                value={statsLoading ? '…' : (stats?.highSeverity ?? '—')}
                prefix={<Clock size={20} />}
                styles={{ content: { color: '#faad14' } }}
              />
            </Card>
          </Col>
          <Col xs={12} sm={6}>
            <Card>
              <Statistic
                title='已处理'
                value={statsLoading ? '…' : (stats?.resolved ?? '—')}
                prefix={<CheckCircle size={20} />}
                styles={{ content: { color: '#52c41a' } }}
              />
            </Card>
          </Col>
        </Row>
      )}
    </div>
  );
}
