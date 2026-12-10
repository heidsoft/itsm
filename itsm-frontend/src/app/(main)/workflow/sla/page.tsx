'use client';

import React, { useState, useEffect } from 'react';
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
} from 'antd';
import type { Dayjs } from 'dayjs';
import dayjs from 'dayjs';
import { AlertTriangle, CheckCircle, Clock, RefreshCw } from 'lucide-react';

import type { SLAViolation, ProcessMetrics } from '@/lib/api/bpmn-dashboard-api';
import BPMNDashboardApi from '@/lib/api/bpmn-dashboard-api';
import { isPermissionDeniedError } from '@/lib/api/http-client';
import { useAuthStore } from '@/lib/store/auth-store';
import { useI18n } from '@/lib/i18n';
import { WorkflowApi } from '@/lib/api/workflow-api';

const { RangePicker } = DatePicker;

export default function SLAMonitoringPage() {
  const { t } = useI18n();
  const currentTenant = useAuthStore(s => s.currentTenant);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 「违规总数 0」的假统计卡与空表格，再被真实数据覆盖。
  const [listLoading, setListLoading] = useState(true);
  const [violations, setViolations] = useState<SLAViolation[]>([]);
  // 违规列表加载失败必须与「暂无违规」区分：2026-10-14 修复前失败被渲染成成功态空列表
  const [violationsError, setViolationsError] = useState(false);
  // 失败要分两种：无权限（本菜单的准入码是 bpmn:read，而违规数据在
  // /api/v1/sla/violations 上要求 sla:read——technician / security_admin 这类
  // 角色持 bpmn:read 不持 sla:read）与真失败。前者重试多少次都不会好，
  // 提示里必须说清是权限问题，否则用户只会反复点「刷新」。
  const [violationsDenied, setViolationsDenied] = useState(false);
  const [selectedProcess, setSelectedProcess] = useState<string>('');
  const [processes, setProcesses] = useState<{ key: string; name: string }[]>([]);
  const [processMetrics, setProcessMetrics] = useState<ProcessMetrics | null>(null);
  const [dateRange, setDateRange] = useState<[Dayjs, Dayjs]>([dayjs().subtract(7, 'day'), dayjs()]);

  // 页面用 currentTenant 是否已水合作为「等登录后再取数」的门槛。
  const tenantId = currentTenant?.id;

  const fetchProcesses = async () => {
    try {
      const data = await WorkflowApi.getWorkflows({ page: 1, pageSize: 100 });
      setProcesses(
        data.workflows.map(workflow => ({
          key: workflow.code,
          name: workflow.name || workflow.code,
        }))
      );
    } catch (error) {
      console.error('Failed to fetch processes:', error);
    }
  };

  const fetchViolations = async () => {
    if (!tenantId) {
      setListLoading(false);
      return;
    }
    setListLoading(true);
    try {
      const data = await BPMNDashboardApi.getSLAViolations(tenantId);
      setViolations(data);
      setViolationsError(false);
      setViolationsDenied(false);
    } catch (error) {
      console.error('Failed to fetch violations:', error);
      setViolations([]);
      setViolationsError(true);
      setViolationsDenied(isPermissionDeniedError(error));
    } finally {
      setListLoading(false);
    }
  };

  const fetchProcessMetrics = async () => {
    if (!selectedProcess || !tenantId) return;
    setListLoading(true);
    try {
      const data = await BPMNDashboardApi.getProcessMetrics(
        selectedProcess,
        tenantId,
        dateRange[0].format('YYYY-MM-DD'),
        dateRange[1].format('YYYY-MM-DD')
      );
      setProcessMetrics(data);
    } catch (error) {
      console.error('Failed to fetch process metrics:', error);
    } finally {
      setListLoading(false);
    }
  };

  useEffect(() => {
    fetchProcesses();
    fetchViolations();
  }, []);

  useEffect(() => {
    if (selectedProcess) {
      fetchProcessMetrics();
    }
  }, [selectedProcess, dateRange]);

  const VIOLATION_TYPE_LABEL: Record<string, string> = {
    response_time: '响应超时',
    resolution_time: '解决超时',
  };

  const severityColor = (severity: string) => {
    switch (severity) {
      case 'critical':
        return 'red';
      case 'high':
        return 'orange';
      case 'medium':
        return 'gold';
      case 'low':
        return 'blue';
      default:
        return 'default';
    }
  };

  // 样本量缺失（旧后端/字段未回填）时不能当成「暂无数据」——那会把真实合规率
  // 也显示成占位符。只在字段明确为 0 时才走占位分支。
  const slaHasSamples = processMetrics?.slaTotalSamples !== 0;

  const violationColumns = [
    {
      title: '工单',
      dataIndex: 'ticketNumber',
      key: 'ticketNumber',
      width: 220,
      render: (val: string, record: SLAViolation) => (
        <div className="min-w-0">
          <div className="font-medium">{val || `#${record.ticketId}`}</div>
          {record.ticketTitle && (
            <div className="truncate text-xs text-gray-500">{record.ticketTitle}</div>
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
      render: (val: string) => <Tag color={severityColor(val)}>{val || '-'}</Tag>,
    },
    {
      title: '违规时间',
      dataIndex: 'violationTime',
      key: 'violationTime',
      width: 160,
      render: (val: string) => (val ? dayjs(val).format('YYYY-MM-DD HH:mm') : '-'),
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
    <div className='p-6 space-y-6'>
      {/* Header */}
      <div className='flex justify-between items-center'>
        <h1 className='text-2xl font-bold'>{t('workflow.sla.title') || 'BPMN SLA监控'}</h1>
        <Button
          icon={<RefreshCw size={16} />}
          onClick={() => {
            fetchViolations();
            fetchProcessMetrics();
          }}
        >
          {t('common.refresh') || '刷新'}
        </Button>
      </div>

      {/* Process Metrics */}
      <Card title={t('workflow.sla.processMetrics') || '流程SLA指标'}>
        <Space wrap className='mb-4'>
          <Select
            placeholder={t('workflow.sla.selectProcess') || '选择流程'}
            style={{ width: 250 }}
            value={selectedProcess || undefined}
            onChange={setSelectedProcess}
            options={processes.map(p => ({ label: p.name, value: p.key }))}
            allowClear
          />
          <RangePicker
            value={[dateRange[0], dateRange[1]]}
            onChange={dates => {
              if (dates && dates[0] && dates[1]) {
                setDateRange([dates[0], dates[1]]);
              }
            }}
          />
        </Space>

        {selectedProcess && processMetrics && (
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
        )}
      </Card>

      {/* SLA Violations */}
      <Card
        title={t('workflow.sla.violations') || 'SLA违规告警'}
        extra={
          <Tag color='red'>
            {violations.length} {t('workflow.sla.items') || '项'}
          </Tag>
        }
      >
        {violationsError ? (
          <Alert
            title={violationsDenied ? '没有查看 SLA 违规的权限' : 'SLA 违规数据加载失败'}
            description={
              violationsDenied
                ? '这一页在这里看流程指标，而违规数据来自 SLA 域，需要 sla:read。请联系管理员为你的角色开通该权限；重试不会解决。'
                : '请稍后重试；失败不等于没有违规，请勿据此判断系统健康。'
            }
            type={violationsDenied ? 'warning' : 'error'}
            showIcon
          />
        ) : violations.length === 0 ? (
          // 空态必须等列表加载完成后再判定：首帧 violations 仍是空数组，
          // 直接渲染「暂无SLA违规」会把「还没拉到」误报成「系统没有违规」。
          listLoading ? (
            <Skeleton active paragraph={{ rows: 3 }} />
          ) : (
            <Alert title={t('workflow.sla.noViolations') || '暂无SLA违规'} type='success' showIcon />
          )
        ) : (
          <Table
            dataSource={violations}
            columns={violationColumns}
            rowKey={record => record.id}
            loading={listLoading}
            pagination={false}
            size='small'
          />
        )}
      </Card>

      {/* SLA Status Summary */}
      {/* 统计卡必须门控：还没拉到数据时渲染成「未处理 0」会被误读成「没有违规」 */}
      {!listLoading && (
      <Row gutter={[16, 16]}>
        <Col xs={24} sm={8}>
          <Card>
            <Statistic
              title="未处理"
              value={violations.filter(v => !v.isResolved).length}
              prefix={<AlertTriangle size={20} />}
              styles={{ content: { color: '#ff4d4f' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={8}>
          <Card>
            <Statistic
              title="高严重级别"
              value={violations.filter(v => v.severity === 'critical' || v.severity === 'high').length}
              prefix={<Clock size={20} />}
              styles={{ content: { color: '#faad14' } }}
            />
          </Card>
        </Col>
        <Col xs={24} sm={8}>
          <Card>
            <Statistic
              title="已处理"
              value={violations.filter(v => v.isResolved).length}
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
