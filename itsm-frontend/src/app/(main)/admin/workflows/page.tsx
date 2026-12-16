'use client';

import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { loadDirectory } from '@/lib/api/load-directory';

import { getDefaultBPMNXML } from '@/lib/workflow/default-bpmn-xml';
import { serverErrorMessage } from '@/lib/api/http-client';
import {
  Pause,
  Play,
  AlertCircle,
  GitBranch,
  Users,
  Settings,
  CheckCircle,
  Edit,
  Eye,
  Trash2,
  Search,
  Plus,
  FileText,
  MoreHorizontal,
  Copy,
} from 'lucide-react';
import React, { useState, useEffect, useRef } from 'react';
import { useRouter } from 'next/navigation';
import {
  Card,
  Table,
  Button,
  Input,
  Select,
  Space,
  Typography,
  Tag,
  Modal,
  Form,
  Row,
  Col,
  Statistic,
  Tooltip,
  Popconfirm,
  Alert,
  App,
  Empty,
  Dropdown,
} from 'antd';
import type { MenuProps } from 'antd';
import { WorkflowAPI } from '@/lib/api/workflow-api';
import { WorkflowType } from '@/types/workflow';
import BPMNDiagramPreview from '@/components/workflow/BPMNDiagramPreview';
import WorkflowTemplateCatalog from '@/components/workflow/WorkflowTemplateCatalog';
const { Title, Text } = Typography;

// 工作流状态枚举
const WORKFLOW_STATUS = {
  ACTIVE: 'active',
  INACTIVE: 'inactive',
  DRAFT: 'draft',
} as const;

// 工作流类型枚举
const WORKFLOW_TYPES = {
  TICKET: 'ticket',
  INCIDENT: 'incident',
  SERVICE_REQUEST: 'service_request',
  CHANGE: 'change',
  PROBLEM: 'problem',
  APPROVAL: 'approval',
} as const;

// 工作流数据类型（id 使用 process key，与后端 BPMN 路由契约一致）
interface Workflow {
  id: string;
  name: string;
  description: string;
  type: string;
  status: string;
  version: string;
  createdBy: string;
  createdAt: string;
  lastModified: string;
}

// 工作流类型配置
const WORKFLOW_TYPE_CONFIG = {
  [WORKFLOW_TYPES.TICKET]: {
    label: '工单流程',
    color: 'cyan',
    icon: <FileText className='w-3 h-3' />,
  },
  [WORKFLOW_TYPES.INCIDENT]: {
    label: '事件管理',
    color: 'red',
    icon: <AlertCircle className='w-3 h-3' />,
  },
  [WORKFLOW_TYPES.SERVICE_REQUEST]: {
    label: '服务请求',
    color: 'blue',
    icon: <Users className='w-3 h-3' />,
  },
  [WORKFLOW_TYPES.CHANGE]: {
    label: '变更管理',
    color: 'orange',
    icon: <GitBranch className='w-3 h-3' />,
  },
  [WORKFLOW_TYPES.PROBLEM]: {
    label: '问题管理',
    color: 'purple',
    icon: <Settings className='w-3 h-3' />,
  },
  [WORKFLOW_TYPES.APPROVAL]: {
    label: '审批流程',
    color: 'green',
    icon: <CheckCircle className='w-3 h-3' />,
  },
};

// 工作流状态配置
const STATUS_CONFIG = {
  [WORKFLOW_STATUS.ACTIVE]: {
    label: '已启用',
    color: 'success',
    icon: <Play className='w-3 h-3' />,
  },
  [WORKFLOW_STATUS.INACTIVE]: {
    label: '已停用',
    color: 'default',
    icon: <Pause className='w-3 h-3' />,
  },
  [WORKFLOW_STATUS.DRAFT]: {
    label: '草稿',
    color: 'processing',
    icon: <Edit className='w-3 h-3' />,
  },
};

const versionKey = (workflow: Workflow) => JSON.stringify([workflow.id, workflow.version]);
const designerUrl = (workflow: Pick<Workflow, 'id' | 'version'>) =>
  `/workflow/designer?id=${encodeURIComponent(workflow.id)}&version=${encodeURIComponent(workflow.version)}`;

const WorkflowManagement = () => {
  const { message, modal } = App.useApp();
  const { hasPermission } = usePermissions();
  const canWrite = hasPermission(PERM.bpmn.write);
  const canDelete = hasPermission(PERM.bpmn.delete);
  const listRequest = useRef(0);
  const [listFailed, setListFailed] = useState(false);
  const router = useRouter();
  const [workflows, setWorkflows] = useState<Workflow[]>([]);
  const [searchTerm, setSearchTerm] = useState('');
  const [debouncedSearchTerm, setDebouncedSearchTerm] = useState('');
  const [typeFilter, setTypeFilter] = useState('all');
  const [statusFilter, setStatusFilter] = useState('all');
  const [showCreateModal, setShowCreateModal] = useState(false);
  const [showDetailModal, setShowDetailModal] = useState(false);
  const [selectedWorkflow, setSelectedWorkflow] = useState<Workflow | null>(null);
  const [detailXml, setDetailXml] = useState('');
  const [detailXmlLoading, setDetailXmlLoading] = useState(false);
  const [detailXmlError, setDetailXmlError] = useState('');
  const [selectedRowKeys, setSelectedRowKeys] = useState<React.Key[]>([]);
  // 列表初值必须为 true：mount 必定发起首次拉取，初值 false 会让首帧先渲染
  // 「工作流总数 0」的假统计卡与空表格，再被真实数据覆盖。
  const [listLoading, setListLoading] = useState(true);
  // 复制/删除/批量删除/保存是提交动作，不应与列表加载共用一个标志：
  // 共用会让「保存中」把整个表格也转圈，反之亦然。
  const [actionLoading, setActionLoading] = useState(false);
  const [form] = Form.useForm();
  const detailXmlRequestRef = useRef(0);

  // 加载工作流数据
  const loadWorkflows = async () => {
    const seq = ++listRequest.current;
    setListFailed(false);
    setListLoading(true);
    try {
      const rows = await loadDirectory(async (page, pageSize) => {
        const { workflows, total } = await WorkflowAPI.getWorkflows({ page, pageSize });
        return { items: workflows, total };
      });
      if (seq !== listRequest.current) return;
      const workflowList: Workflow[] = rows.map(w => ({
        id: w.id || w.code || '',
        name: w.name || w.code || '',
        description: w.description || '',
        type: w.category || 'ticket',
        status: w.status || 'draft',
        // 版本号原样透传（"1.0.0"/"1.1.0"），它是启用/停用/删除/详情的寻址键；
        // 任何兜底默认值都会让写操作打到错误的版本行上。
        version: w.version || '',
        createdBy: w.createdByName || '',
        createdAt: w.createdAt instanceof Date ? w.createdAt.toISOString() : w.createdAt || '',
        lastModified:
          w.updatedAt instanceof Date
            ? w.updatedAt.toISOString()
            : w.updatedAt || w.createdAt || '',
      }));
      setWorkflows(workflowList);
      const available = new Set(
        workflowList.filter(w => w.status !== WORKFLOW_STATUS.ACTIVE).map(versionKey)
      );
      setSelectedRowKeys(keys => keys.filter(key => available.has(String(key))));
    } catch (error) {
      if (seq !== listRequest.current) return;
      setListFailed(true);
      message.error('加载工作流数据失败');
    } finally {
      if (seq === listRequest.current) setListLoading(false);
    }
  };

  useEffect(() => {
    loadWorkflows();
  }, []);

  // 搜索输入防抖（300ms）
  useEffect(() => {
    const timer = setTimeout(() => setDebouncedSearchTerm(searchTerm), 300);
    return () => clearTimeout(timer);
  }, [searchTerm]);

  // 统计信息
  const stats = {
    total: workflows.length,
    active: workflows.filter(w => w.status === WORKFLOW_STATUS.ACTIVE).length,
    draft: workflows.filter(w => w.status === WORKFLOW_STATUS.DRAFT).length,
    inactive: workflows.filter(w => w.status === WORKFLOW_STATUS.INACTIVE).length,
  };

  // 获取所有工作流类型
  const workflowTypes = Array.from(new Set(workflows.map(workflow => workflow.type)));

  // 过滤工作流
  const filteredWorkflows = workflows.filter(workflow => {
    const matchesSearch =
      workflow.name.toLowerCase().includes(debouncedSearchTerm.toLowerCase()) ||
      workflow.description.toLowerCase().includes(debouncedSearchTerm.toLowerCase());
    const matchesType = typeFilter === 'all' || workflow.type === typeFilter;
    const matchesStatus = statusFilter === 'all' || workflow.status === statusFilter;

    return matchesSearch && matchesType && matchesStatus;
  });

  // 处理工作流状态切换
  const handleStatusToggle = async (workflow: Workflow) => {
    if (actionLoading || !canWrite) return;
    const newStatus =
      workflow.status === WORKFLOW_STATUS.ACTIVE
        ? WORKFLOW_STATUS.INACTIVE
        : WORKFLOW_STATUS.ACTIVE;

    try {
      setActionLoading(true);
      // 后端按 (key, version) 精确定位版本，必须回传列表里的真实版本号。
      if (newStatus === WORKFLOW_STATUS.ACTIVE) {
        await WorkflowAPI.activateWorkflow(workflow.id, workflow.version);
      } else {
        await WorkflowAPI.deactivateWorkflow(workflow.id, workflow.version);
      }

      setWorkflows(prev =>
        prev.map(w => {
          if (versionKey(w) === versionKey(workflow)) {
            return { ...w, status: newStatus };
          }
          return w;
        })
      );
      setSelectedRowKeys(keys => keys.filter(key => key !== versionKey(workflow)));
      message.success('工作流状态已更新');
    } catch (error) {
      console.error('Failed to toggle workflow status:', error);
      message.error('更新状态失败');
    } finally {
      setActionLoading(false);
    }
  };

  // 处理工作流复制（调用后端 clone 接口，保留 bpmnXml）
  const handleDuplicate = async (workflow: Workflow) => {
    try {
      setActionLoading(true);
      await WorkflowAPI.cloneProcessDefinition(
        workflow.id,
        {
          newKey: `${workflow.id}_copy_${Date.now()}`,
          newName: `${workflow.name} (副本)`,
        },
        workflow.version
      );
      message.success('工作流已复制');
      loadWorkflows();
    } catch (error) {
      console.error('Failed to duplicate workflow:', error);
      message.error('复制工作流失败');
    } finally {
      setActionLoading(false);
    }
  };

  // 处理工作流删除（id 为 process key，version 为列表返回的真实版本）
  const handleDelete = async (workflow: Workflow) => {
    try {
      setActionLoading(true);
      await WorkflowAPI.deleteWorkflow(workflow.id, workflow.version);
      message.success('工作流已删除');
      loadWorkflows();
    } catch (error) {
      console.error('Failed to delete workflow:', error);
      message.error('删除工作流失败');
    } finally {
      setActionLoading(false);
    }
  };

  const selectedVersions = workflows.filter(w => selectedRowKeys.includes(versionKey(w)));
  const handleBatchDelete = async () => {
    if (actionLoading || !canDelete || !selectedVersions.length) return;
    setActionLoading(true);
    try {
      const results = await Promise.allSettled(
        selectedVersions.map(w => WorkflowAPI.deleteWorkflow(w.id, w.version))
      );
      const failed = selectedVersions.filter((_, i) => results[i].status === 'rejected');
      setSelectedRowKeys(failed.map(versionKey));
      if (failed.length) {
        modal.warning({
          title: `已删除 ${results.length - failed.length} 个版本，${failed.length} 个失败`,
          content: (
            <div>
              请核对权限及实例引用后重试。
              {failed.map(w => (
                <p key={versionKey(w)}>
                  {w.name}（{w.id}）v{w.version}
                </p>
              ))}
            </div>
          ),
        });
      } else {
        message.success(`已删除 ${results.length} 个流程版本`);
      }
      await loadWorkflows();
    } finally {
      setActionLoading(false);
    }
  };

  // 查看详情
  const handleViewDetail = (workflow: Workflow) => {
    setSelectedWorkflow(workflow);
    setShowDetailModal(true);

    // 列表接口不返回 BPMN XML，预览按需用详情接口取当前定义；
    // 快速连续打开两个详情时只接受最后一次请求的结果。
    //
    // 必须带上该行的版本号：列表返回的是同一 key 的**全部版本行**，
    // 不带 version 时后端只查 is_latest=true → 非最新版本必然 404。
    const requestId = ++detailXmlRequestRef.current;
    setDetailXml('');
    setDetailXmlError('');
    setDetailXmlLoading(true);
    WorkflowAPI.getWorkflow(workflow.id, workflow.version)
      .then(definition => {
        if (requestId !== detailXmlRequestRef.current) return;
        setDetailXml(definition.bpmnXml || '');
      })
      .catch(() => {
        if (requestId === detailXmlRequestRef.current)
          setDetailXmlError('加载流程定义失败，无法预览');
      })
      .finally(() => {
        if (requestId === detailXmlRequestRef.current) setDetailXmlLoading(false);
      });
  };

  // 保存工作流（创建或更新走真实 API）
  const handleSave = async () => {
    try {
      const values = await form.validateFields();
      setActionLoading(true);

      if (selectedWorkflow) {
        await WorkflowAPI.updateWorkflow(
          selectedWorkflow.id,
          {
            name: values.name,
            description: values.description,
            category: values.type,
          },
          selectedWorkflow.version
        );
        message.success('工作流更新成功');
      } else {
        const created = await WorkflowAPI.createWorkflow({
          bpmnXml: getDefaultBPMNXML(),
          name: values.name,
          description: values.description,
          type: (values.type as WorkflowType) ?? WorkflowType.APPROVAL,
        });
        message.success('工作流创建成功');

        if (created.id) {
          modal.confirm({
            title: '是否立即进入设计器编排流程？',
            content: '工作流已创建为草稿，需要在设计器中编排节点后才能启用。',
            okText: '进入设计器',
            cancelText: '稍后再说',
            onOk: () => {
              router.push(designerUrl(created));
            },
          });
        }
      }

      setShowCreateModal(false);
      setSelectedWorkflow(null);
      form.resetFields();
      loadWorkflows();
    } catch (error) {
      message.error(serverErrorMessage(error, '保存工作流失败，请重试'));
    } finally {
      setActionLoading(false);
    }
  };

  // 行选择配置
  const rowSelection = {
    selectedRowKeys,
    onChange: (keys: React.Key[]) => setSelectedRowKeys(keys),
    getCheckboxProps: (record: Workflow) => ({
      disabled: actionLoading || record.status === WORKFLOW_STATUS.ACTIVE,
    }),
  };

  // 表格列定义
  const columns = [
    {
      title: '工作流信息',
      dataIndex: 'name',
      key: 'name',
      width: 360,
      render: (_: unknown, record: Workflow) => (
        <div>
          <div className='flex items-center gap-2'>
            <Text strong>{record.name}</Text>
            <Tag color='blue'>v{record.version}</Tag>
          </div>
          {record.description && (
            <Text type='secondary' className='text-sm block mt-1'>
              {record.description}
            </Text>
          )}
          {record.createdBy && (
            <div className='text-xs text-gray-500 mt-1'>创建者: {record.createdBy}</div>
          )}
        </div>
      ),
    },
    {
      title: '类型',
      dataIndex: 'type',
      key: 'type',
      align: 'center' as const,
      width: 110,
      render: (type: string) => {
        const config = WORKFLOW_TYPE_CONFIG[type as keyof typeof WORKFLOW_TYPE_CONFIG];
        if (!config) return <Tag>{type}</Tag>;
        return (
          <Tag color={config.color} icon={config.icon}>
            {config.label}
          </Tag>
        );
      },
    },
    {
      title: '状态',
      dataIndex: 'status',
      key: 'status',
      align: 'center' as const,
      width: 100,
      render: (status: string) => {
        const config = STATUS_CONFIG[status as keyof typeof STATUS_CONFIG];
        if (!config) return <Tag>{status}</Tag>;
        return (
          <Tag color={config.color} icon={config.icon}>
            {config.label}
          </Tag>
        );
      },
    },
    {
      title: '最后修改',
      dataIndex: 'lastModified',
      key: 'lastModified',
      align: 'center' as const,
      width: 160,
      render: (date: unknown) => {
        if (!date) return <span className='text-gray-400'>-</span>;
        const dateStr = String(date);
        const datePart = dateStr.includes('T')
          ? dateStr.split('T')[0]
          : dateStr.split(' ')[0] || dateStr;
        const timePart = dateStr.includes('T')
          ? (dateStr.split('T')[1] || '').split(/[+Z]/)[0]
          : dateStr.split(' ')[1] || '';
        return (
          <div className='text-center'>
            <div className='text-sm'>{datePart}</div>
            {timePart && <div className='text-xs text-gray-500'>{timePart}</div>}
          </div>
        );
      },
    },
    {
      title: '操作',
      key: 'actions',
      align: 'center' as const,
      width: 180,
      fixed: 'right' as const,
      render: (_: unknown, record: Workflow) => {
        const isDraft = record.status === WORKFLOW_STATUS.DRAFT;
        const moreItems: MenuProps['items'] = [
          {
            key: 'view',
            label: '查看详情',
            icon: <Eye className='w-4 h-4' />,
            onClick: () => handleViewDetail(record),
          },
          {
            key: 'edit',
            disabled: !canWrite,
            label: '编辑元数据',
            icon: <Edit className='w-4 h-4' />,
            onClick: () => {
              setSelectedWorkflow(record);
              form.setFieldsValue(record);
              setShowCreateModal(true);
            },
          },
          {
            key: 'duplicate',
            disabled: !canWrite,
            label: '复制',
            icon: <Copy className='w-4 h-4' />,
            onClick: () => handleDuplicate(record),
          },
          { type: 'divider' },
          {
            key: 'delete',
            disabled: !canDelete,
            label: '删除',
            icon: <Trash2 className='w-4 h-4' />,
            danger: true,
            onClick: () => {
              modal.confirm({
                title: '确定要删除这个工作流吗？',
                content: `将删除流程定义「${record.name}」v${record.version}，删除后无法恢复。`,
                okText: '确定删除',
                cancelText: '取消',
                okType: 'danger',
                onOk: () => handleDelete(record),
              });
            },
          },
        ];
        return (
          <Space>
            {canWrite && (
              <>
                <Tooltip title='设计流程'>
                  <Button
                    aria-label='设计流程'
                    type='text'
                    icon={<GitBranch className='w-4 h-4' />}
                    onClick={() => router.push(designerUrl(record))}
                  />
                </Tooltip>
                <Tooltip
                  // 置灰必须说明原因：草稿行不能启用是有前置条件的
                  // （要先在设计器里编排节点），只写「启用」会让用户以为按钮坏了。
                  title={
                    record.status === WORKFLOW_STATUS.ACTIVE
                      ? '停用'
                      : isDraft
                        ? '草稿需先在设计器中编排节点后才能启用'
                        : '启用'
                  }
                >
                  <Button
                    aria-label={record.status === WORKFLOW_STATUS.ACTIVE ? '停用' : '启用'}
                    type='text'
                    icon={
                      record.status === WORKFLOW_STATUS.ACTIVE ? (
                        <Pause className='w-4 h-4' />
                      ) : (
                        <Play className='w-4 h-4' />
                      )
                    }
                    disabled={isDraft || actionLoading}
                    onClick={() => handleStatusToggle(record)}
                  />
                </Tooltip>
              </>
            )}
            <Dropdown menu={{ items: moreItems }} trigger={['click']}>
              <Tooltip title='更多'>
                <Button
                  type='text'
                  aria-label='更多操作'
                  icon={<MoreHorizontal className='w-4 h-4' />}
                />
              </Tooltip>
            </Dropdown>
          </Space>
        );
      },
    },
  ];

  return (
    <div className='space-y-6'>
      {/* 页面标题 */}
      <div>
        <Title level={2} className='!mb-2'>
          <GitBranch className='inline-block w-6 h-6 mr-2' />
          工作流配置
        </Title>
        <Text type='secondary'>设计和管理业务流程，配置审批节点和自动化规则</Text>
      </div>

      {canWrite && <WorkflowTemplateCatalog />}

      {/* 统计卡片 */}
      {/* 统计卡片必须门控：还没拉到数据时渲染成「工作流总数 0」会被误读成「没有工作流」 */}
      {!listLoading && !listFailed && (
        <Row gutter={[16, 16]}>
          <Col xs={24} sm={8}>
            <Card className='enterprise-card'>
              <Statistic
                title='工作流总数'
                value={stats.total}
                prefix={<GitBranch className='w-5 h-5' />}
                styles={{ content: { color: '#1890ff' } }}
              />
            </Card>
          </Col>
          <Col xs={24} sm={8}>
            <Card className='enterprise-card'>
              <Statistic
                title='已启用'
                value={stats.active}
                prefix={<Play className='w-5 h-5' />}
                styles={{ content: { color: '#52c41a' } }}
              />
            </Card>
          </Col>
          <Col xs={24} sm={8}>
            <Card className='enterprise-card'>
              <Statistic
                title='草稿'
                value={stats.draft}
                prefix={<Edit className='w-5 h-5' />}
                styles={{ content: { color: '#722ed1' } }}
              />
            </Card>
          </Col>
        </Row>
      )}

      {/* 搜索和过滤 */}
      <Card>
        <Row gutter={[16, 16]} align='middle'>
          <Col xs={24} md={8}>
            <Input
              placeholder='搜索工作流名称或描述...'
              prefix={<Search className='w-4 h-4 text-gray-400' />}
              value={searchTerm}
              onChange={e => setSearchTerm(e.target.value)}
              allowClear
            />
          </Col>
          <Col xs={24} md={4}>
            <Select
              placeholder='工作流类型'
              value={typeFilter}
              onChange={setTypeFilter}
              style={{ width: '100%' }}
              options={[
                { value: 'all', label: '全部类型' },
                ...Object.entries(WORKFLOW_TYPE_CONFIG).map(([key, config]) => ({
                  value: key,
                  label: config.label,
                })),
              ]}
            />
          </Col>
          <Col xs={24} md={4}>
            <Select
              placeholder='状态'
              value={statusFilter}
              onChange={setStatusFilter}
              style={{ width: '100%' }}
              options={[
                { value: 'all', label: '全部状态' },
                ...Object.entries(STATUS_CONFIG).map(([key, config]) => ({
                  value: key,
                  label: config.label,
                })),
              ]}
            />
          </Col>
          <Col xs={24} md={8} className='text-right'>
            <Space>
              {canDelete && selectedRowKeys.length > 0 && (
                <Popconfirm
                  title={`确认删除 ${selectedVersions.length} 个流程版本？此操作无法撤销。`}
                  description={
                    <div className='max-h-48 overflow-auto'>
                      {selectedVersions.map(w => (
                        <p key={versionKey(w)}>
                          {w.name}（{w.id}）v{w.version}
                        </p>
                      ))}
                    </div>
                  }
                  onConfirm={handleBatchDelete}
                  okText='确定删除'
                  cancelText='取消'
                  okType='danger'
                >
                  <Button danger loading={actionLoading} icon={<Trash2 className='w-4 h-4' />}>
                    批量删除 ({selectedRowKeys.length})
                  </Button>
                </Popconfirm>
              )}
              <Button
                icon={<Settings className='w-4 h-4' />}
                onClick={() => router.push('/admin/process-routing')}
              >
                绑定规则
              </Button>
              {canWrite && (
                <Button
                  type='primary'
                  icon={<Plus className='w-4 h-4' />}
                  onClick={() => {
                    setSelectedWorkflow(null);
                    form.resetFields();
                    setShowCreateModal(true);
                  }}
                >
                  创建工作流
                </Button>
              )}
            </Space>
          </Col>
        </Row>
      </Card>

      {/* 工作流列表 */}
      <Card className='enterprise-card'>
        {listFailed ? (
          <Alert
            type='error'
            title='未能完整加载工作流'
            action={<Button onClick={loadWorkflows}>重试</Button>}
          />
        ) : filteredWorkflows.length === 0 && !listLoading ? (
          <Empty
            description={canWrite ? '暂无匹配的工作流，可调整筛选或创建流程' : '暂无匹配的工作流'}
          />
        ) : (
          <Table
            columns={columns}
            dataSource={filteredWorkflows}
            rowKey={versionKey}
            rowSelection={canDelete ? rowSelection : undefined}
            loading={listLoading}
            scroll={{ x: 1200 }}
            pagination={{
              total: filteredWorkflows.length,
              pageSize: 10,
              showSizeChanger: true,
              showQuickJumper: true,
              showTotal: total => `共 ${total} 条记录`,
            }}
            className='enterprise-table'
          />
        )}
      </Card>

      {/* 创建/编辑模态框 */}
      <Modal
        title={
          <span>
            <GitBranch className='w-4 h-4 mr-2' />
            {selectedWorkflow ? '编辑工作流' : '创建工作流'}
          </span>
        }
        open={showCreateModal}
        onOk={handleSave}
        onCancel={() => {
          setShowCreateModal(false);
          setSelectedWorkflow(null);
          form.resetFields();
        }}
        width={600}
        confirmLoading={actionLoading}
        okText='保存'
        cancelText='取消'
      >
        <Form form={form} layout='vertical' className='mt-4'>
          <Row gutter={16}>
            <Col span={12}>
              <Form.Item
                label='工作流名称'
                name='name'
                rules={[{ required: true, message: '请输入工作流名称' }]}
              >
                <Input placeholder='请输入工作流名称' />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item
                label='工作流类型'
                name='type'
                rules={[{ required: true, message: '请选择工作流类型' }]}
              >
                <Select
                  placeholder='选择工作流类型'
                  options={Object.entries(WORKFLOW_TYPE_CONFIG).map(([key, config]) => ({
                    value: key,
                    label: config.label,
                  }))}
                />
              </Form.Item>
            </Col>
          </Row>
          <Form.Item
            label='描述'
            name='description'
            rules={[{ required: true, message: '请输入工作流描述' }]}
          >
            <Input.TextArea rows={3} placeholder='请输入工作流描述' />
          </Form.Item>
        </Form>
      </Modal>

      {/* 详情模态框 */}
      <Modal
        title={
          <div className='flex items-center gap-2'>
            <Eye className='w-5 h-5' />
            <span>工作流详情</span>
          </div>
        }
        open={showDetailModal}
        onCancel={() => setShowDetailModal(false)}
        width={800}
        destroyOnHidden
        footer={[
          <Button key='close' onClick={() => setShowDetailModal(false)}>
            关闭
          </Button>,
        ]}
      >
        {selectedWorkflow && (
          <div className='space-y-6'>
            <div>
              <Title level={4}>{selectedWorkflow.name}</Title>
              <Text type='secondary'>{selectedWorkflow.description}</Text>
            </div>

            <div>
              <Title level={5}>基本信息</Title>
              <Row gutter={[16, 8]}>
                <Col span={12}>
                  <Text strong>工作流类型：</Text>
                  <Tag
                    color={
                      WORKFLOW_TYPE_CONFIG[
                        selectedWorkflow.type as keyof typeof WORKFLOW_TYPE_CONFIG
                      ]?.color
                    }
                    icon={
                      WORKFLOW_TYPE_CONFIG[
                        selectedWorkflow.type as keyof typeof WORKFLOW_TYPE_CONFIG
                      ]?.icon
                    }
                  >
                    {
                      WORKFLOW_TYPE_CONFIG[
                        selectedWorkflow.type as keyof typeof WORKFLOW_TYPE_CONFIG
                      ]?.label
                    }
                  </Tag>
                </Col>
                <Col span={12}>
                  <Text strong>当前状态：</Text>
                  <Tag
                    color={
                      STATUS_CONFIG[selectedWorkflow.status as keyof typeof STATUS_CONFIG]?.color
                    }
                    icon={
                      STATUS_CONFIG[selectedWorkflow.status as keyof typeof STATUS_CONFIG]?.icon
                    }
                  >
                    {STATUS_CONFIG[selectedWorkflow.status as keyof typeof STATUS_CONFIG]?.label}
                  </Tag>
                </Col>
                <Col span={12}>
                  <Text strong>版本：</Text>
                  <Text>v{selectedWorkflow.version}</Text>
                </Col>
                <Col span={12}>
                  <Text strong>流程标识：</Text>
                  <Text copyable>{selectedWorkflow.id}</Text>
                </Col>
                <Col span={12}>
                  <Text strong>创建时间：</Text>
                  <Text>{selectedWorkflow.createdAt || '-'}</Text>
                </Col>
                <Col span={12}>
                  <Text strong>最后修改：</Text>
                  <Text>{selectedWorkflow.lastModified || '-'}</Text>
                </Col>
              </Row>
            </div>

            <div>
              <Title level={5}>流程预览</Title>
              {detailXmlLoading ? (
                <div className='flex h-[320px] items-center justify-center rounded border border-dashed border-gray-200'>
                  <Text type='secondary'>正在加载流程定义...</Text>
                </div>
              ) : detailXmlError ? (
                <Text type='danger'>{detailXmlError}</Text>
              ) : (
                <BPMNDiagramPreview xml={detailXml} height={320} />
              )}
            </div>

            <div className='mt-6'>
              {canWrite && (
                <Button
                  type='primary'
                  icon={<GitBranch />}
                  onClick={() => {
                    router.push(designerUrl(selectedWorkflow));
                    setShowDetailModal(false);
                  }}
                >
                  打开工作流设计器
                </Button>
              )}
            </div>
          </div>
        )}
      </Modal>
    </div>
  );
};

export default WorkflowManagement;
