'use client';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import React, { Suspense, useEffect, useMemo, useState } from 'react';
import { App, Button, Card, Form, Input, Modal, Select, Space, Table, Tag, Typography } from 'antd';
import { Eye, PauseCircle, PlayCircle, RefreshCw, StopCircle, Rocket } from 'lucide-react';
import { useSearchParams } from 'next/navigation';

import { FilterToolbarCard } from '@/components/ui/FilterToolbarCard';
import { LoadingEmptyError } from '@/components/ui/LoadingEmptyError';
import { ManagementNotice, ManagementPageHeader } from '@/components/ui/ManagementPageHeader';
import { StatsOverview } from '@/components/ui/StatsOverview';
import { WorkflowApi } from '@/lib/api/workflow-api';
import { WorkflowInstanceDetail } from '@/components/workflow/WorkflowInstanceDetail';
import type { WorkflowDefinition } from '@/types/workflow';
import { formatDateTime } from '@/lib/formatters';

type InstanceRow = {
  id: string;
  businessKey: string;
  processDefinitionKey: string;
  /** 流程定义显示名（后端回填中文名）；缺失时展示层回退 Key */
  processDefinitionName?: string;
  status: string;
  startTime?: string;
  endTime?: string;
  /** 当前停留节点的展示名（后端 currentActivityName），运行中实例必看 */
  currentActivityName?: string;
  currentActivityId?: string;
};

const statusColorMap: Record<string, string> = {
  running: 'green',
  completed: 'blue',
  suspended: 'orange',
  terminated: 'red',
  failed: 'red',
};

const { Text } = Typography;

// 实例列表是运维监控列表：必须以服务端分页为准，不能只取前 50 条再本地切页，
// 否则第 51 条起的实例永远不可达。页长与 Table 分页器共用同一常量。
const INSTANCE_PAGE_SIZE = 10;

const EMPTY_INSTANCE_STATS = {
  total: 0,
  running: 0,
  completed: 0,
  suspended: 0,
  terminated: 0,
};

// 工作流实例状态文本映射
const statusTextMap: Record<string, string> = {
  running: '运行中',
  completed: '已完成',
  suspended: '已暂停',
  terminated: '已终止',
  failed: '失败',
};

export default function WorkflowInstancesPage() {
  return (
    <Suspense fallback={<div className="p-6 text-center text-gray-500">加载中…</div>}>
      <WorkflowInstancesContent />
    </Suspense>
  );
}

function WorkflowInstancesContent() {
  const { message, modal } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.bpmn.write);
  const searchParams = useSearchParams();
  const urlWorkflowId = searchParams.get('workflowId') || searchParams.get('processDefinitionKey') || '';
  // 「查看流程实例」从业务详情跳转时会带 businessKey（如 ticket:42）+ instanceId，
  // 后端 GET /bpmn/process-instances 支持 businessKey 精确过滤，用它收敛到该单据的实例。
  const urlBusinessKey = searchParams.get('businessKey') || '';
  const urlInstanceId = searchParams.get('instanceId') || '';
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染空列表。
  const [listLoading, setListLoading] = useState(true);
  const [listError, setListError] = useState(false);
  const [instances, setInstances] = useState<InstanceRow[]>([]);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [stats, setStats] = useState(EMPTY_INSTANCE_STATS);
  const [keyword, setKeyword] = useState(urlWorkflowId);
  // 搜索框每敲一个字都直接进 loadData 会打出两次请求（实例 + 统计），且在慢网络下
  // 先发的请求可能后到，把新结果覆盖成旧结果。这里把「输入框值」与「查询值」分离：
  // keyword 立即响应输入，queryKeyword 停顿后才触发查询。
  const [queryKeyword, setQueryKeyword] = useState(urlWorkflowId);
  const loadSeqRef = React.useRef(0);
  const [status, setStatus] = useState<string | undefined>();

  useEffect(() => {
    const timer = setTimeout(() => setQueryKeyword(keyword), 300);
    return () => clearTimeout(timer);
  }, [keyword]);

  // URL 参数变化时（例如从流程设计器跳转过来）同步 keyword 并重新查询
  useEffect(() => {
    if (urlWorkflowId && urlWorkflowId !== keyword) {
      setKeyword(urlWorkflowId);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [urlWorkflowId]);

  // 详情弹窗状态
  const [detailModalVisible, setDetailModalVisible] = useState(false);
  const [selectedInstanceId, setSelectedInstanceId] = useState<string | null>(null);
  const [selectedInstanceSummary, setSelectedInstanceSummary] = useState<InstanceRow | null>(null);

  // 发起流程弹窗状态
  const [startModalVisible, setStartModalVisible] = useState(false);
  const [startSubmitting, setStartSubmitting] = useState(false);
  const [definitions, setDefinitions] = useState<WorkflowDefinition[]>([]);
  const [definitionsLoading, setDefinitionsLoading] = useState(false);
  const [startForm] = Form.useForm();

  // 默认回到第 1 页：筛选条件变化、状态操作后重拉都应从首页开始；
  // 分页器翻页时显式传入目标页，刷新按钮则保留当前页。
  const loadData = async (requestedPage = 1) => {
    const seq = ++loadSeqRef.current;
    setPage(requestedPage);
    try {
      setListLoading(true);
      const [instanceResponse, statsResponse] = await Promise.all([
        WorkflowApi.getInstances({
          workflowId: queryKeyword || undefined,
          businessKey: urlBusinessKey || undefined,
          status,
          page: requestedPage,
          pageSize: INSTANCE_PAGE_SIZE,
        }),
        WorkflowApi.getInstanceStats({
          processDefinitionKey: queryKeyword || undefined,
          status,
        }),
      ]);

      // 慢响应后到时丢弃：否则用户已经输入新关键字，列表却被旧请求的结果覆盖。
      if (seq !== loadSeqRef.current) return;

      const rows = (instanceResponse.instances || []).map(instance => ({
        id: instance.id,
        // 业务键缺失时明确显示 '-',不得用流程 Key 冒充业务键。
        businessKey: instance.businessKey || '-',
        processDefinitionKey: instance.workflowId || '-',
        processDefinitionName: instance.workflowName || undefined,
        status: String(instance.status),
        startTime: instance.startTime?.toISOString(),
        endTime: instance.endTime?.toISOString(),
        // 「这条单子卡在哪」是实例列表最高频的问题，必须带到行数据里。
        currentActivityName: instance.currentActivityName || undefined,
        currentActivityId: instance.currentActivityId || undefined,
      }));

      setInstances(rows);
      setTotal(instanceResponse.total ?? rows.length);
      setStats(statsResponse);
      setListError(false);
    } catch (error) {
      if (seq !== loadSeqRef.current) return;
      console.error('Failed to load workflow instances:', error);
      message.error('加载工作流实例失败');
      // 接口失败 ≠ 没有实例：必须显示错误态，并清掉上一次的列表与统计，
      // 避免「空列表 + 旧统计」互相矛盾，误导运维判断。
      setInstances([]);
      setTotal(0);
      setStats(EMPTY_INSTANCE_STATS);
      setListError(true);
    } finally {
      if (seq === loadSeqRef.current) setListLoading(false);
    }
  };

  const handleViewDetail = (record: InstanceRow) => {
    setSelectedInstanceId(record.id);
    setSelectedInstanceSummary(record);
    setDetailModalVisible(true);
  };

  // 打开发起流程弹窗：加载已激活的流程定义供选择
  const openStartModal = async () => {
    setStartModalVisible(true);
    setDefinitionsLoading(true);
    try {
      const { workflows } = await WorkflowApi.getWorkflows({ page: 1, pageSize: 100 });
      setDefinitions(workflows.filter(w => String(w.status) === 'active'));
    } catch {
      message.error('加载流程定义失败');
      setDefinitions([]);
    } finally {
      setDefinitionsLoading(false);
    }
  };

  // 发起流程实例：选择已激活的流程定义，填写业务键与变量后调用 startWorkflow
  const handleStartSubmit = async () => {
    try {
      const values = await startForm.validateFields();
      let variables: Record<string, unknown> | undefined;
      if (values.variables) {
        try {
          variables = JSON.parse(values.variables);
        } catch {
          message.error('流程变量必须是合法的 JSON 对象');
          return;
        }
      }
      setStartSubmitting(true);
      const instance = await WorkflowApi.startWorkflow({
        workflowId: values.processDefinitionKey,
        businessKey: values.businessKey || undefined,
        variables: variables as Record<string, unknown> | undefined,
      });
      message.success(`流程实例已启动：${instance.id}`);
      setStartModalVisible(false);
      startForm.resetFields();
      loadData();
    } catch (error) {
      // validateFields 失败时不提示；API 失败提示错误
      if (error instanceof Error) {
        message.error(`启动流程失败：${error.message}`);
      }
    } finally {
      setStartSubmitting(false);
    }
  };

  useEffect(() => {
    loadData();
  }, [queryKeyword, status, urlBusinessKey]);

  // 从业务详情带 instanceId 跳转时直接打开该实例详情，而不是只落在实例列表。
  useEffect(() => {
    if (!urlInstanceId) return;
    setSelectedInstanceId(urlInstanceId);
    setSelectedInstanceSummary(null);
    setDetailModalVisible(true);
  }, [urlInstanceId]);

  const columns = useMemo(
    () => [
      {
        title: '实例 ID',
        dataIndex: 'id',
        key: 'id',
        render: (value: string) => <span className="font-mono text-xs">{value}</span>,
        width: 180,
      },
      {
        title: '流程',
        dataIndex: 'processDefinitionKey',
        key: 'processDefinitionKey',
        width: 180,
        // 中文名优先、Key 兜底：直接展示 ticket_general_flow 这类工程标识用户看不懂。
        render: (_: string, row: InstanceRow) => (
          <span title={row.processDefinitionKey}>
            {row.processDefinitionName || row.processDefinitionKey}
          </span>
        ),
      },
      {
        title: '业务键',
        dataIndex: 'businessKey',
        key: 'businessKey',
        width: 150,
      },
      {
        title: '状态',
        dataIndex: 'status',
        key: 'status',
        width: 100,
        render: (value: string) => <Tag color={statusColorMap[value] || 'default'}>{statusTextMap[value] || value}</Tag>,
      },
      {
        // 「当前节点」放在状态后面：运维扫列表时第一眼要看到的就是这两个字段的组合
        // （是否在跑 + 卡在哪个节点）。已结束的实例没有当前节点，显示 '-' 而不是空白，
        // 空白会让用户以为数据没加载出来。
        title: '当前节点',
        dataIndex: 'currentActivityName',
        key: 'currentActivityName',
        width: 160,
        render: (value: string | undefined, record: InstanceRow) => {
          if (!value) return <Text type="secondary">-</Text>;
          // 后端在节点无 name 时会回退成原始 ID，这里透出 ID 让运维能去 XML 里定位，
          // 但用等宽弱化样式区分「这是标识符不是业务名称」。
          const looksLikeId = Boolean(record.currentActivityId) && value === record.currentActivityId;
          return looksLikeId ? (
            <Text type="secondary" className="font-mono text-xs">
              {value}
            </Text>
          ) : (
            <Text>{value}</Text>
          );
        },
      },
      {
        title: '启动时间',
        dataIndex: 'startTime',
        key: 'startTime',
        width: 180,
        render: (value: string) => formatDateTime(value) || '-',
      },
      {
        title: '结束时间',
        dataIndex: 'endTime',
        key: 'endTime',
        width: 180,
        render: (value: string) => formatDateTime(value) || '-',
      },
      {
        title: '操作',
        key: 'actions',
        width: 200,
        render: (_: unknown, record: InstanceRow) => (
          <Space size="small">
            <Button
              type="text"
              icon={<Eye className="h-4 w-4" />}
              onClick={() => handleViewDetail(record)}
              size="small"
            >
              详情
            </Button>
            {canWrite && record.status === 'running' && (
              <>
                <Button
                  type="text"
                  icon={<PauseCircle className="h-4 w-4" />}
                  onClick={() => {
                    modal.confirm({
                      title: '暂停流程实例',
                      content: `确定要暂停实例 ${record.id} 吗？暂停后待办任务将不可处理，可随时恢复。`,
                      okText: '暂停',
                      cancelText: '取消',
                      onOk: async () => {
                        try {
                          await WorkflowApi.suspendWorkflow(record.id);
                          message.success('实例已暂停');
                          loadData();
                        } catch (error) {
                          // 后端会给出可行动的原因（如「当前状态为 completed，不能暂停」），
                          // 统一文案会把它吞掉，操作员只能反复点同一个按钮。
                          message.error(`暂停实例失败：${error instanceof Error ? error.message : '请稍后重试'}`);
                        }
                      },
                    });
                  }}
                  size="small"
                >
                  暂停
                </Button>
                <Button
                  type="text"
                  danger
                  icon={<StopCircle className="h-4 w-4" />}
                  onClick={() => {
                    modal.confirm({
                      title: '终止流程实例',
                      content: `确定要终止实例 ${record.id} 吗？终止后流程不可恢复，未完成的审批链将被中断。`,
                      okText: '终止',
                      okType: 'danger',
                      cancelText: '取消',
                      onOk: async () => {
                        try {
                          await WorkflowApi.terminateWorkflow(record.id, '前端终止');
                          message.success('实例已终止');
                          loadData();
                        } catch (error) {
                          message.error(`终止实例失败：${error instanceof Error ? error.message : '请稍后重试'}`);
                        }
                      },
                    });
                  }}
                  size="small"
                >
                  终止
                </Button>
              </>
            )}
            {canWrite && record.status === 'suspended' && (
              <Button
                type="text"
                icon={<PlayCircle className="h-4 w-4" />}
                onClick={() => {
                  modal.confirm({
                    title: '恢复流程实例',
                    content: `确定要恢复实例 ${record.id} 吗？恢复后流程将继续执行。`,
                    okText: '恢复',
                    cancelText: '取消',
                    onOk: async () => {
                      try {
                        await WorkflowApi.resumeWorkflow(record.id);
                        message.success('实例已恢复');
                        loadData();
                      } catch (error) {
                        message.error(`恢复实例失败：${error instanceof Error ? error.message : '请稍后重试'}`);
                      }
                    },
                  });
                }}
                size="small"
              >
                恢复
              </Button>
            )}
          </Space>
        ),
      },
    ],
    [message, modal, canWrite]
  );

  return (
    <div className="space-y-6">
      <ManagementPageHeader
        title="工作流实例"
        description="查看流程实例的运行状态、起止时间和持续时长，支持按状态和流程筛选。"
        notice={
          <ManagementNotice
            message="本版本"
            description="支持实例列表、状态操作（暂停/恢复/终止）和详情查看，详情里可以看节点任务与执行历史。会签视图将在后续版本补充。"
          />
        }
      />

      <StatsOverview
        items={[
          { key: 'total', title: '总实例', value: stats.total, accentColor: '#1677ff' },
          { key: 'running', title: '运行中', value: stats.running, accentColor: '#52c41a' },
          { key: 'completed', title: '已完成', value: stats.completed, accentColor: '#1677ff' },
          { key: 'suspended', title: '已暂停', value: stats.suspended, accentColor: '#faad14' },
          // 「已终止」必须单列一张卡：后端 total 是各状态之和，
          // 只显示运行中/已完成/已暂停三卡时，四项加总与总实例数对不上，
          // 用户会以为统计口径有问题。terminated 是终态，与 completed 不可合并。
          { key: 'terminated', title: '已终止', value: stats.terminated, accentColor: '#ff4d4f' },
        ]}
      />

      <FilterToolbarCard
        filters={
          <>
            <Input
              placeholder="按流程 Key 搜索"
              value={keyword}
              allowClear
              onChange={event => setKeyword(event.target.value)}
              style={{ width: 250 }}
            />
            <Select
              placeholder="状态筛选"
              allowClear
              value={status}
              onChange={setStatus}
              style={{ width: 180 }}
              options={[
                { label: '运行中', value: 'running' },
                { label: '已完成', value: 'completed' },
                { label: '已暂停', value: 'suspended' },
                { label: '已终止', value: 'terminated' },
              ]}
            />
          </>
        }
        actions={
          <Space>
            {canWrite && (
              <Button type="primary" icon={<Rocket className="h-4 w-4" />} onClick={openStartModal}>
                发起流程
              </Button>
            )}
            <Button
              icon={<RefreshCw className="h-4 w-4" />}
              onClick={() => {
                void loadData(page);
              }}
            >
              刷新
            </Button>
          </Space>
        }
      />

      <Card className="rounded-xl shadow-sm">
        <LoadingEmptyError
          state={
            listLoading ? 'loading' : listError ? 'error' : instances.length === 0 ? 'empty' : 'success'
          }
          loadingText="正在加载工作流实例..."
          empty={{
            title: '暂无工作流实例',
            description: '当前筛选条件下没有实例数据。',
            actionText: '重新加载',
            onAction: () => {
              void loadData();
            },
          }}
          error={{
            title: '实例列表加载失败',
            description: '无法确认当前实例的状态，请检查网络或服务后重试；此时不应视为没有实例。',
            actionText: '重新加载实例',
            onAction: () => {
              void loadData(page);
            },
          }}
        >
          <Table
            columns={columns}
            dataSource={instances}
            rowKey="id"
            pagination={{
              current: page,
              pageSize: INSTANCE_PAGE_SIZE,
              total,
              showSizeChanger: false,
              onChange: nextPage => {
                void loadData(nextPage);
              },
            }}
            scroll={{ x: 1140 }}
          />
        </LoadingEmptyError>
      </Card>

      <Modal
        title="发起流程实例"
        open={startModalVisible}
        onCancel={() => {
          setStartModalVisible(false);
          startForm.resetFields();
        }}
        onOk={handleStartSubmit}
        confirmLoading={startSubmitting}
        okText="启动"
        cancelText="取消"
        destroyOnHidden
      >
        <Form form={startForm} layout="vertical">
          <Form.Item
            name="processDefinitionKey"
            label="流程定义"
            rules={[{ required: true, message: '请选择要发起的流程定义' }]}
          >
            <Select
              placeholder="选择已激活的流程定义"
              showSearch
              optionFilterProp="label"
              loading={definitionsLoading}
              options={definitions.map(w => ({ label: `${w.name} (${w.code})`, value: w.code }))}
              notFoundContent="没有已激活的流程定义，请先部署/激活"
            />
          </Form.Item>
          <Form.Item
            name="businessKey"
            label="业务键（可选）"
            tooltip="关联的业务单据标识，如工单号、变更号；留空将自动生成"
          >
            <Input placeholder="例如 TICKET-2026-0001" />
          </Form.Item>
          <Form.Item
            name="variables"
            label="流程变量（可选，JSON）"
            tooltip='以 JSON 对象形式传入启动变量，例如 {"priority": "high"}'
          >
            <Input.TextArea rows={4} placeholder='{"priority": "high"}' />
          </Form.Item>
        </Form>
      </Modal>

      <Modal
        title={selectedInstanceSummary ? `实例详情 · ${selectedInstanceSummary.id}` : '实例详情'}
        open={detailModalVisible}
        onCancel={() => setDetailModalVisible(false)}
        footer={null}
        destroyOnHidden
        width={900}
      >
        {selectedInstanceId && (
          <WorkflowInstanceDetail
            instanceId={selectedInstanceId}
            initialInstance={selectedInstanceSummary ? {
              id: selectedInstanceSummary.id,
              processDefinitionKey: selectedInstanceSummary.processDefinitionKey,
              processDefinitionName: selectedInstanceSummary.processDefinitionName,
              businessKey: selectedInstanceSummary.businessKey,
              status: selectedInstanceSummary.status,
              startTime: selectedInstanceSummary.startTime,
              endTime: selectedInstanceSummary.endTime,
              // 列表已经拿到当前节点，不传下去的话详情页会重新请求一次实例，
              // 而且打开瞬间看不到「卡在哪」——这正是用户在列表里点进来的原因。
              currentActivityId: selectedInstanceSummary.currentActivityId,
              currentActivityName: selectedInstanceSummary.currentActivityName,
            } : undefined}
          />
        )}
      </Modal>
    </div>
  );
}