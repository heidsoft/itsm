'use client';

import { useState } from 'react';
import { Input, Alert, Button, Card, Empty, Skeleton, Space, Typography } from 'antd';
import { BarChart3, RefreshCw } from 'lucide-react';
import type { AdvancedReportingViewProps } from './types';

const descriptions: Record<string, string> = {
  tickets: '查看工单量、处理状态和优先级分布',
  incidents: '跟踪事件数量和变化趋势',
  problems: '分析问题处理效率',
  changes: '核对已实施变更的成功率及状态分布',
  sla: '比较服务级别目标的达标和违规次数',
  'cmdb-quality': '检查配置项数据质量',
  'catalog-usage': '查看已登记服务的数量、状态和分类分布',
};

export function AdvancedReportingView({
  reports,
  loading,
  error,
  onReload,
  onOpenReport,
}: AdvancedReportingViewProps) {
  const [search, setSearch] = useState('');
  const term = search.trim().toLowerCase();
  const matches = reports.filter(report =>
    [report.name, descriptions[report.id]].some(value => value?.toLowerCase().includes(term))
  );
  return (
    <Card
      title={
        <Space>
          <BarChart3 size={18} />
          <span>业务报表</span>
        </Space>
      }
      extra={
        <Button icon={<RefreshCw size={16} />} onClick={onReload} loading={loading}>
          刷新
        </Button>
      }
    >
      {error && (
        <Alert
          type="error"
          showIcon
          title="无法加载报表目录"
          description={error}
          action={<Button onClick={onReload}>重试</Button>}
          style={{ marginBottom: 16 }}
        />
      )}
      {reports.length > 0 && (
        <Input allowClear aria-label="查找报表" className="mb-3" placeholder="按报表名称或指标查找，例如成功率"
          value={search} onChange={event => setSearch(event.target.value)} />
      )}
      {loading ? (
        <Skeleton active />
      ) : error ? null : reports.length === 0 ? (
        <Empty description="暂无可用报表" />
      ) : matches.length === 0 ? (
        <Empty description="没有匹配的报表"><Button onClick={() => setSearch('')}>清空搜索</Button></Empty>
      ) : (
        <Space orientation="vertical" size={0} style={{ width: '100%' }}>
          {matches.map(report => (
            <div
              key={report.id}
              className="flex items-center justify-between border-b border-gray-100 py-3 last:border-b-0"
            >
              <div>
                <Typography.Text strong>{report.name}</Typography.Text>
                {descriptions[report.id] && (
                  <div><Typography.Text type="secondary">{descriptions[report.id]}</Typography.Text></div>
                )}
              </div>
              {onOpenReport && (
                <Button type="link" aria-label={`查看${report.name}`} onClick={() => onOpenReport(report)}>
                  查看
                </Button>
              )}
            </div>
          ))}
        </Space>
      )}
    </Card>
  );
}
