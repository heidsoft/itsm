'use client';

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { App, Alert, Button, Card, Descriptions, Form, Input, Modal, Select, Space, Table, Tag } from 'antd';
import { Diff, Download, Eye, FlaskConical, PlayCircle, RefreshCw, RotateCcw, Trash2 } from 'lucide-react';
import Link from 'next/link';
import { useSearchParams } from 'next/navigation';

import BPMNDiagramPreview from '@/components/workflow/BPMNDiagramPreview';
import { FilterToolbarCard } from '@/components/ui/FilterToolbarCard';
import { LoadingEmptyError } from '@/components/ui/LoadingEmptyError';
import { ManagementPageHeader } from '@/components/ui/ManagementPageHeader';
import { StatsOverview } from '@/components/ui/StatsOverview';
import {
  WorkflowApi,
  WorkflowAPI,
  type BpmnProcessVersion,
  type BpmnVersionChange,
  type BpmnVersionComparison,
} from '@/lib/api/workflow-api';
import { BACKEND_MAX_PAGE_SIZE } from '@/lib/api/pagination';
import { formatDateTime as formatStandardDateTime } from '@/lib/formatters';
import { compareVersionStrings } from '@/lib/version-compare';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';

// 全站时间统一为 YYYY-MM-DD HH:mm，避免 zh-CN locale 的斜杠格式与其它页并存。
const formatDateTime = (value?: string) => formatStandardDateTime(value) || '-';

const COMPATIBILITY_CONFIG: Record<
  string,
  { text: string; alertType: 'error' | 'warning' | 'success' }
> = {
  identical: { text: '无差异', alertType: 'success' },
  compatible: { text: '向后兼容', alertType: 'success' },
  risky: { text: '高风险变更', alertType: 'warning' },
  incompatible: { text: '不兼容', alertType: 'error' },
};

const CHANGE_TYPE_LABEL: Record<string, string> = {
  added: '新增',
  removed: '移除',
  modified: '修改',
};

const IMPACT_COLOR: Record<string, string> = {
  low: 'default',
  medium: 'blue',
  high: 'orange',
  critical: 'red',
};

// 差异行没有后端 ID，用变更内容本身组合作为 key，避免行错位。
const changeRowKey = (record: BpmnVersionChange) =>
  `${record.type}:${record.elementType}:${record.elementId}:${record.elementName}`;

export default function WorkflowVersionsPage() {
  const { message, modal } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.bpmn.write);
  const canDelete = hasPermission(PERM.bpmn.delete);
  const searchParams = useSearchParams();
  const [processKey, setProcessKey] = useState(searchParams.get('workflowId') || '');
  const [processKeyOptions, setProcessKeyOptions] = useState<{ label: string; value: string }[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染空列表。
  const [listLoading, setListLoading] = useState(true);
  // 加载失败与「真没有版本」必须分流：失败时显示空态会误导用户以为流程没有版本。
  const [listError, setListError] = useState(false);
  // 快速切换流程下拉时，前一次 listVersions 的慢响应可能后到覆盖新流程的列表。
  const loadSeqRef = useRef(0);
  const [versions, setVersions] = useState<BpmnProcessVersion[]>([]);
  const [selectedVersion, setSelectedVersion] = useState<BpmnProcessVersion | null>(null);
  const [comparison, setComparison] = useState<BpmnVersionComparison | null>(null);
  const [comparisonVisible, setComparisonVisible] = useState(false);
  const [comparingId, setComparingId] = useState<string | null>(null);
  const [testRunVersion, setTestRunVersion] = useState<BpmnProcessVersion | null>(null);
  const [testRunSubmitting, setTestRunSubmitting] = useState(false);
  const [testRunInstanceId, setTestRunInstanceId] = useState<string | null>(null);
  const [testRunForm] = Form.useForm();

  // 流程 Key 必须来自真实定义列表；硬编码清单会让新建流程在版本页不可选。
  useEffect(() => {
    let cancelled = false;
    WorkflowAPI.getWorkflows({ pageSize: BACKEND_MAX_PAGE_SIZE })
      .then(result => {
        if (cancelled) return;
        setProcessKeyOptions(
          result.workflows
            .filter(item => Boolean(item.code))
            .map(item => ({ label: `${item.name || item.code}（${item.code}）`, value: item.code }))
        );
      })
      .catch(() => {
        if (!cancelled) setProcessKeyOptions([]);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const loadVersions = useCallback(async () => {
    const seq = ++loadSeqRef.current;
    if (!processKey) {
      setVersions([]);
      setListError(false);
      setListLoading(false);
      return;
    }

    try {
      setListLoading(true);
      setListError(false);
      const result = await WorkflowAPI.listVersions(processKey);
      // 只接受最后一次请求的结果：切流程后旧响应后到不得覆盖新流程列表。
      if (seq !== loadSeqRef.current) return;
      setVersions(result);
    } catch (error) {
      if (seq !== loadSeqRef.current) return;
      console.error('Failed to load workflow versions:', error);
      message.error('加载工作流版本失败');
      setVersions([]);
      setListError(true);
    } finally {
      if (seq === loadSeqRef.current) setListLoading(false);
    }
  }, [processKey, message]);

  useEffect(() => {
    void loadVersions();
  }, [loadVersions]);

  const handleCompare = useCallback(
    async (record: BpmnProcessVersion) => {
      // 后端按 version 倒序返回，首行即最新版本。
      const newest = versions[0];
      if (!newest || newest.version === record.version) {
        message.info('当前版本已经是最新版本，无需比较。');
        return;
      }
      // base 必须是较低版本，否则后端给出的“新增/移除”方向会反过来。
      // 版本号是字符串，必须按分段数值比较（"1.9.0" < "1.10.0"），
      // 直接用 > 比字符串会把 1.10.0 判成更旧。
      const [baseVersion, targetVersion] =
        compareVersionStrings(newest.version, record.version) > 0
          ? [record.version, newest.version]
          : [newest.version, record.version];
      setComparingId(record.id);
      try {
        const result = await WorkflowAPI.compareVersions(
          record.processDefinitionKey,
          baseVersion,
          targetVersion
        );
        if (!result) {
          message.info('版本相同，无需比较。');
          return;
        }
        setComparison(result);
        setComparisonVisible(true);
      } catch {
        message.error('版本比较失败');
      } finally {
        setComparingId(null);
      }
    },
    [message, versions]
  );

  // 试运行 = 用该版本启动一个真实实例，验证节点、受理人与分支是否符合预期。
  // 官方业务流由工单/服务目录自动起流，手工入口只保留在设计阶段，避免在实例页
  // 制造绕过业务单据的孤儿实例。
  const handleTestRun = async () => {
    if (!testRunVersion) return;
    let values: { businessKey?: string; variables?: string };
    try {
      values = await testRunForm.validateFields();
    } catch {
      return;
    }
    let variables: Record<string, unknown> | undefined;
    if (values.variables?.trim()) {
      try {
        const parsed = JSON.parse(values.variables);
        if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
          throw new Error('not an object');
        }
        variables = parsed as Record<string, unknown>;
      } catch {
        message.error('流程变量必须是合法的 JSON 对象');
        return;
      }
    }
    setTestRunSubmitting(true);
    try {
      const instance = await WorkflowApi.startWorkflow({
        workflowId: testRunVersion.processDefinitionKey,
        processVersion: testRunVersion.version,
        businessKey: values.businessKey?.trim() || undefined,
        variables,
      });
      setTestRunInstanceId(instance.id);
      message.success(`已按 v${testRunVersion.version} 启动试运行实例`);
    } catch (error) {
      message.error(`试运行失败：${error instanceof Error ? error.message : '请稍后重试'}`);
    } finally {
      setTestRunSubmitting(false);
    }
  };

  const closeTestRun = () => {
    setTestRunVersion(null);
    setTestRunInstanceId(null);
    testRunForm.resetFields();
  };

  const columns = useMemo(
    () => [
      {
        title: '版本',
        dataIndex: 'version',
        key: 'version',
        render: (value: string) => <span className="font-mono text-sm">v{value}</span>,
      },
      {
        title: '名称',
        dataIndex: 'name',
        key: 'name',
      },
      {
        title: '状态',
        dataIndex: 'isActive',
        key: 'isActive',
        render: (value: boolean) => (value ? <Tag color="green">已激活</Tag> : <Tag>未激活</Tag>),
      },
      {
        title: '创建时间',
        dataIndex: 'createdAt',
        key: 'createdAt',
        render: (value: string) => formatDateTime(value),
      },
      {
        title: '更新时间',
        dataIndex: 'updatedAt',
        key: 'updatedAt',
        render: (value: string) => formatDateTime(value),
      },
      {
        title: '操作',
        key: 'actions',
        render: (_: unknown, record: BpmnProcessVersion) => (
          <Space>
            <Button
              type="text"
              icon={<Eye className="h-4 w-4" />}
              aria-label={`查看版本 v${record.version} 详情`}
              onClick={() => setSelectedVersion(record)}
            />
            {canWrite && (
              <Button
                type="text"
                icon={<FlaskConical className="h-4 w-4" />}
                aria-label={`试运行版本 v${record.version}`}
                disabled={!record.isActive}
                title={
                  record.isActive
                    ? '用此版本启动一个真实实例进行验证'
                    : '只有已激活版本可试运行，请先激活该版本'
                }
                onClick={() => {
                  setTestRunInstanceId(null);
                  testRunForm.resetFields();
                  setTestRunVersion(record);
                }}
              />
            )}
            {canWrite && (
              <Button
                type="text"
                icon={<PlayCircle className="h-4 w-4" />}
                aria-label={`激活版本 v${record.version}`}
                disabled={record.isActive}
                onClick={() => {
                  modal.confirm({
                    title: '激活版本',
                    content: `确定要激活版本 v${record.version} 吗？激活后新发起的流程实例将使用该版本。`,
                    okText: '激活',
                    cancelText: '取消',
                    onOk: async () => {
                      try {
                        await WorkflowAPI.activateVersion(record.processDefinitionKey, record.version);
                        message.success(`已激活版本 v${record.version}`);
                        await loadVersions();
                      } catch {
                        message.error('激活版本失败');
                      }
                    },
                  });
                }}
              />
            )}
            {canWrite && (
              <Button
                type="text"
                icon={<RotateCcw className="h-4 w-4" />}
                aria-label={`回滚到版本 v${record.version}`}
                onClick={() => {
                  modal.confirm({
                    title: '回滚版本',
                    content: `确定要回滚到版本 v${record.version} 吗？回滚将替换当前生效的流程定义。`,
                    okText: '回滚',
                    okType: 'danger',
                    cancelText: '取消',
                    onOk: async () => {
                      try {
                        await WorkflowAPI.rollbackVersion(
                          record.processDefinitionKey,
                          record.version,
                          '前端回滚'
                        );
                        message.success(`已回滚到版本 v${record.version}`);
                        await loadVersions();
                      } catch {
                        message.error('回滚版本失败');
                      }
                    },
                  });
                }}
              />
            )}
            <Button
              type="text"
              icon={<Diff className="h-4 w-4" />}
              aria-label={`比较版本 v${record.version} 与最新版本`}
              loading={comparingId === record.id}
              onClick={() => void handleCompare(record)}
            />
            {canDelete && (
              <Button
                type="text"
                danger
                icon={<Trash2 className="h-4 w-4" />}
                aria-label={`删除版本 v${record.version}`}
                disabled={record.isActive}
                onClick={() => {
                  modal.confirm({
                    title: '删除版本',
                    content: `确定要删除版本 v${record.version}（${record.name}）吗？删除后不可恢复。`,
                    okText: '删除',
                    okType: 'danger',
                    cancelText: '取消',
                    onOk: async () => {
                      try {
                        await WorkflowAPI.deleteVersion(record.processDefinitionKey, record.version);
                        message.success(`已删除版本 v${record.version}`);
                        await loadVersions();
                      } catch {
                        message.error('删除版本失败');
                      }
                    },
                  });
                }}
              />
            )}
          </Space>
        ),
      },
    ],
    [canDelete, canWrite, comparingId, handleCompare, loadVersions, message, modal]
  );

  const activeCount = versions.filter(item => item.isActive).length;

  return (
    <div className="space-y-6">
      <ManagementPageHeader
        title="流程版本"
        description="查看流程的历史版本和当前激活版本，支持版本激活、回滚和比较；可用「试运行」按指定版本启动实例，验证节点、受理人与分支。"
      />

      <StatsOverview
        items={[
          // 未选流程时 versions 恒为空：显示 0 会被读成「系统里没有版本」，
          // 实际是「尚未选择流程」。用占位符表达真实语义（2026-12-05 实测）。
          { key: 'count', title: '总版本数', value: processKey ? versions.length : '—', accentColor: '#1677ff' },
          { key: 'active', title: '激活版本', value: processKey ? activeCount : '—', accentColor: '#52c41a' },
          {
            key: 'inactive',
            title: '未激活',
            value: processKey ? versions.length - activeCount : '—',
            accentColor: '#faad14',
          },
        ]}
        columns={{ xs: 24, sm: 12, lg: 8 }}
      />

      <FilterToolbarCard
        filters={
          <Select
            value={processKey || undefined}
            placeholder="选择流程"
            showSearch
            allowClear
            optionFilterProp="label"
            style={{ width: 320 }}
            onChange={value => setProcessKey(value || '')}
            options={processKeyOptions}
            notFoundContent={processKeyOptions.length ? undefined : '暂无流程定义'}
          />
        }
        actions={
          <>
            <Button icon={<RefreshCw className="h-4 w-4" />} onClick={loadVersions}>
              刷新
            </Button>
            <Button icon={<Download className="h-4 w-4" />} disabled>
              导出版本
            </Button>
          </>
        }
      />

      <Card className="rounded-xl shadow-sm">
        <LoadingEmptyError
          state={
            listLoading ? 'loading' : listError ? 'error' : versions.length === 0 ? 'empty' : 'success'
          }
          loadingText="正在加载工作流版本..."
          empty={{
            title: processKey ? '未找到版本数据' : '请先选择流程',
            description: processKey
              ? '当前流程还没有可显示的版本记录。'
              : '版本页需要先确定一个流程。',
            actionText: processKey ? '重新加载' : undefined,
            onAction: processKey ? loadVersions : undefined,
            showAction: Boolean(processKey),
          }}
          error={{
            title: '版本加载失败',
            description: '无法加载工作流版本，请检查网络或服务状态后重试。',
            actionText: '重新加载',
            onAction: loadVersions,
            showRetry: true,
          }}
        >
          <Table columns={columns} dataSource={versions} rowKey="id" pagination={{ pageSize: 10 }} />
        </LoadingEmptyError>
      </Card>

      <Modal
        title={selectedVersion ? `版本详情 · v${selectedVersion.version}` : '版本详情'}
        open={!!selectedVersion}
        onCancel={() => setSelectedVersion(null)}
        footer={null}
        width={860}
        destroyOnHidden
      >
        {selectedVersion && (
          <div className="space-y-4">
            <Descriptions column={2} bordered size="small">
              <Descriptions.Item label="流程" span={2}>
                {/* 中文名优先、Key 兜底：直接展示英文工程标识用户看不懂 */}
                <span title={selectedVersion.processDefinitionKey}>
                  {processKeyOptions.find(opt => opt.value === selectedVersion.processDefinitionKey)
                    ?.label || selectedVersion.processDefinitionKey}
                </span>
              </Descriptions.Item>
              <Descriptions.Item label="版本">v{selectedVersion.version}</Descriptions.Item>
              <Descriptions.Item label="状态">
                <Tag color={selectedVersion.isActive ? 'green' : 'default'}>
                  {selectedVersion.isActive ? '已激活' : '未激活'}
                </Tag>
              </Descriptions.Item>
              <Descriptions.Item label="名称" span={2}>
                {selectedVersion.name}
              </Descriptions.Item>
              <Descriptions.Item label="说明" span={2}>
                {selectedVersion.description || '-'}
              </Descriptions.Item>
              <Descriptions.Item label="创建时间">
                {formatDateTime(selectedVersion.createdAt)}
              </Descriptions.Item>
              <Descriptions.Item label="更新时间">
                {formatDateTime(selectedVersion.updatedAt)}
              </Descriptions.Item>
            </Descriptions>

            <div>
              <div className="mb-2 text-sm font-medium">流程预览</div>
              <BPMNDiagramPreview xml={selectedVersion.bpmnXml} height={380} />
            </div>
          </div>
        )}
      </Modal>

      <Modal
        title={testRunVersion ? `试运行 v${testRunVersion.version} · ${testRunVersion.name}` : '试运行'}
        open={!!testRunVersion}
        onCancel={closeTestRun}
        onOk={handleTestRun}
        okText="启动试运行"
        cancelText="取消"
        confirmLoading={testRunSubmitting}
        footer={testRunInstanceId ? null : undefined}
        destroyOnHidden
      >
        {testRunInstanceId ? (
          <Alert
            type="success"
            showIcon
            title="试运行已启动"
            description={
              <span>
                实例会在流程实例与待办中真实存在，验证完成后请到实例页终止或推进它。
                <br />
                <Link
                  href={`/workflow/instances?processDefinitionKey=${encodeURIComponent(
                    testRunVersion?.processDefinitionKey || ''
                  )}&instanceId=${encodeURIComponent(testRunInstanceId)}`}
                  onClick={closeTestRun}
                >
                  打开实例 {testRunInstanceId}
                </Link>
              </span>
            }
          />
        ) : (
          <div className="space-y-4">
            <Alert
              type="warning"
              showIcon
              title="试运行会创建真实实例"
              description="该实例会写入流程实例与待办列表，用于验证此版本的节点、受理人与分支；验证完成后请在实例页终止它。"
            />
            <Form form={testRunForm} layout="vertical">
              <Form.Item
                name="businessKey"
                label="业务键（可选）"
                tooltip="留空会自动生成；建议用 TEST- 前缀，便于在实例列表里识别试运行数据"
              >
                <Input placeholder="例如 TEST-CHANGE-001" />
              </Form.Item>
              <Form.Item
                name="variables"
                label="流程变量（可选，JSON）"
                tooltip='以 JSON 对象形式传入启动变量，例如 {"priority": "high"}'
              >
                <Input.TextArea rows={4} placeholder='{"priority": "high"}' />
              </Form.Item>
            </Form>
          </div>
        )}
      </Modal>

      <Modal
        title={
          comparison
            ? `版本比较 · v${comparison.baseVersion?.version ?? '-'} → v${comparison.targetVersion?.version ?? '-'}`
            : '版本比较结果'
        }
        open={comparisonVisible}
        onCancel={() => setComparisonVisible(false)}
        footer={null}
        width={860}
        destroyOnHidden
      >
        {comparison && (
          <div className="space-y-4">
            <Alert
              type={COMPATIBILITY_CONFIG[comparison.compatibility]?.alertType || 'warning'}
              showIcon
              title={
                COMPATIBILITY_CONFIG[comparison.compatibility]?.text ||
                `兼容性：${comparison.compatibility || '未知'}`
              }
              description={
                comparison.breakingChanges.length > 0
                  ? `存在 ${comparison.breakingChanges.length} 项破坏性变更，运行中的流程实例可能受影响。`
                  : '未发现破坏性变更。'
              }
            />

            {comparison.breakingChanges.length > 0 && (
              <div>
                <div className="mb-2 text-sm font-medium">破坏性变更</div>
                <ul className="list-disc space-y-1 pl-5 text-sm">
                  {comparison.breakingChanges.map((item, index) => (
                    <li key={`${item}-${index}`}>{item}</li>
                  ))}
                </ul>
              </div>
            )}

            <div>
              <div className="mb-2 text-sm font-medium">变更明细</div>
              <Table<BpmnVersionChange>
                size="small"
                rowKey={changeRowKey}
                dataSource={comparison.changes}
                pagination={false}
                locale={{ emptyText: '两个版本之间没有检测到结构变更。' }}
                columns={[
                  {
                    title: '类型',
                    dataIndex: 'type',
                    width: 80,
                    render: (value: string) => CHANGE_TYPE_LABEL[value] || value,
                  },
                  { title: '元素类型', dataIndex: 'elementType', width: 120 },
                  {
                    title: '元素',
                    dataIndex: 'elementName',
                    render: (value: string, record) => (
                      <span>
                        {value || '-'}
                        <span className="ml-1 font-mono text-xs text-gray-400">
                          {record.elementId}
                        </span>
                      </span>
                    ),
                  },
                  { title: '说明', dataIndex: 'description', ellipsis: true },
                  {
                    title: '影响',
                    dataIndex: 'impact',
                    width: 90,
                    render: (value: string) => (
                      <Tag color={IMPACT_COLOR[value] || 'default'}>{value || '-'}</Tag>
                    ),
                  },
                ]}
              />
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
}
