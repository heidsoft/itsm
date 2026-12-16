// 工作流设计器主组件
// Workflow Designer Main Component

'use client';

import { getDefaultBPMNXML } from '@/lib/workflow/default-bpmn-xml';
import React, { useState, useEffect, useCallback, useMemo, useRef } from 'react';
import { Layout, Tabs, Form, Modal, Tag, Button, Space, Typography, Switch, App } from 'antd';
import { useRouter, useSearchParams } from 'next/navigation';
import { History, AlertTriangle, CheckCircle, XCircle, Bug, GitCompare } from 'lucide-react';
import { WorkflowAPI } from '@/lib/api/workflow-api';
import { BPMNAIApi } from '@/lib/api/bpmn-ai-api';
import { UserApi } from '@/lib/api/user-api';
import { loadDirectory } from '@/lib/api/load-directory';
import { usePermissions } from '@/lib/hooks/use-permissions';
import { PERM } from '@/lib/permissions';
import { RoleAPI } from '@/lib/api/role-api';
import { GroupAPI } from '@/lib/api/group-api';
import { ApiRequestError } from '@/lib/api/http-client';
import { useI18n } from '@/lib/i18n/useI18n';

import { WorkflowDesignerContext } from './WorkflowContext';
import WorkflowToolbar from './WorkflowToolbar';
import WorkflowCanvas, { getBpmnDesignerApi } from './WorkflowCanvas';
import WorkflowNodeInspector from './WorkflowNodeInspector';
import WorkflowProperties from './WorkflowProperties';
import WorkflowNewModal from './WorkflowNewModal';
import WorkflowVersionModal from './WorkflowVersionModal';
import WorkflowSettingsModal from './WorkflowSettingsModal';
import WorkflowMetadataModal from './WorkflowMetadataModal';
import WorkflowAIModal from './WorkflowAIModal';
import BPMNDiagramPreview from '../BPMNDiagramPreview';

import type { BpmnNodeSelection } from '../BPMNDesigner';
import type { WorkflowDefinition, WorkflowVersion, ApprovalConfig } from './WorkflowTypes';
import {
  mergeLintIssues,
  validationUnavailableIssue,
  isValidationUnavailable,
  type ValidationIssue,
} from './workflowValidation';

const { Content } = Layout;
const { Text, Title } = Typography;

// 版本预览弹窗标题（本地双语常量，只此组件使用，不入全局 translations——
// 后者被并行会话高频认领，零散词条易造成共享文件冲突）。
const VERSION_PREVIEW_TITLE: Record<string, (v: string) => string> = {
  'zh-CN': (v) => `版本 ${v} 预览`,
  'en-US': (v) => `Version ${v} preview`,
};
const VERSION_PREVIEW_TITLE_EMPTY: Record<string, string> = {
  'zh-CN': '版本预览',
  'en-US': 'Version preview',
};

interface WorkflowDesignerProps {
  workflowId?: string;
  initialXML?: string;
}

// 内部组件
function WorkflowDesignerInner({ workflowId }: { workflowId?: string }) {
  const router = useRouter();
  const { hasPermission } = usePermissions();
  const canReadUsers = hasPermission(PERM.user.read);
  const canReadRoles = hasPermission(PERM.role.read);
  const canReadGroups = hasPermission(PERM.group.read);
  const searchParams = useSearchParams();
  const { message, modal } = App.useApp();
  const { t, language } = useI18n();

  const [form] = Form.useForm();
  const [metadataForm] = Form.useForm();

  // 状态
  const [workflow, setWorkflow] = useState<WorkflowDefinition | null>(null);
  const [currentXML, setCurrentXML] = useState('');
  const [hasChanges, setHasChanges] = useState(false);
  const [activeTab, setActiveTab] = useState('designer');
  const [saving, setSaving] = useState(false);
  const [deploying, setDeploying] = useState(false);
  const [approvalConfig, setApprovalConfig] = useState<ApprovalConfig>({
    requireApproval: true,
    approvalType: 'sequential',
    approvers: [],
    // 审批组是节点级。详见 WorkflowNodeInspector 节点面板的「候选组」字段。
    autoApproveRoles: [],
    escalationRules: [],
  });
  const [workflowVersions, setWorkflowVersions] = useState<WorkflowVersion[]>([]);
  const [userList, setUserList] = useState<{ id: number; name: string; username: string }[]>([]);
  const [roleList, setRoleList] = useState<{ id: number; name: string; code: string }[]>([]);
  const [groupList, setGroupList] = useState<{ id: number; name: string; description?: string; memberCount?: number }[]>([]);
  const [loadingUsers, setLoadingUsers] = useState(false);
  const [loadingRoles, setLoadingRoles] = useState(false);
  const [loadingGroups, setLoadingGroups] = useState(false);

  // 画布选中状态 - 驱动 WorkflowNodeInspector
  const [selectedNode, setSelectedNode] = useState<BpmnNodeSelection | null>(null);
  // 画布无法序列化时禁止保存：此时任何缓存的 XML 都不可信
  const [serializeError, setSerializeError] = useState<string | null>(null);

  // 校验相关状态
  const [validationIssues, setValidationIssues] = useState<ValidationIssue[]>([]);
  const [showValidationPanel, setShowValidationPanel] = useState(false);
  const [validating, setValidating] = useState(false);
  const [autoValidate, setAutoValidate] = useState(true); // 保存前自动校验
  // 部署/保存部署的重入守卫：必须在 await 校验之前用 ref 同步置位。
  // React state 异步渲染挡不住同一帧双击；校验存在网络 await 窗口，
  // 期间按钮的 deploying/saving 仍为 false，双击会触发两次发布。
  const deployInFlightRef = useRef(false);
  // 切换流程时，前一次的加载慢响应可能后到覆盖新流程的数据。
  // 定义与版本列表各自独立计数，避免彼此 ++ 导致对方响应被误判过期。
  const workflowSeqRef = useRef(0);
  const workflowVersionsSeqRef = useRef(0);

  // 版本对比相关状态
  const [showVersionCompare, setShowVersionCompare] = useState(false);
  const [compareVersions, setCompareVersions] = useState<{ version1?: WorkflowVersion; version2?: WorkflowVersion }>({});

  // 版本只读预览（「查看」按钮专用）。与「切换到此版本」分离：
  // 切换会改动画布（currentXML），预览不动画布，只展示该版本的历史内容。
  const [previewVersion, setPreviewVersion] = useState<WorkflowVersion | null>(null);

  // AI模态框状态
  const [showAIModal, setShowAIModal] = useState(false);
  const [aiModalTab, setAiModalTab] = useState<'generate' | 'optimize' | 'compliance'>('generate');

  const handleSelectionChange = useCallback((selection: BpmnNodeSelection | null) => {
    setSelectedNode(selection);
  }, []);

  // 通过模块级 _apiRef 拿到 BPMNDesigner 的命令式 API，修改节点属性
  const handleUpdateNodeProperties = useCallback(
    (elementId: string, properties: Record<string, unknown>) => {
      const api = getBpmnDesignerApi();
      if (!api) {
        message.warning(t('workflow.designer.designerNotReady'));
        return false;
      }
      // 写入后由画布回读真实值刷新面板。这里不能把请求补丁合并进快照，
      // 否则被 moddle 丢弃的属性也会显示成“已保存”。
      return api.updateElementProperties(elementId, properties);
    },
    [message, t]
  );

  const handleRefreshSelection = useCallback(() => {
    getBpmnDesignerApi()?.resyncSelection();
  }, []);

  /**
   * 取画布当前真实 XML。返回 null 表示无法序列化，调用方必须放弃保存，
   * 不能回退到 state 里缓存的旧 XML —— 那会把用户的编辑静默丢掉。
   */
  const resolveLiveXml = useCallback(async (): Promise<string | null> => {
    const api = getBpmnDesignerApi();
    if (!api) {
      message.warning(t('workflow.designer.designerNotReady'));
      return null;
    }
    const xml = await api.getXML();
    if (!xml) {
      message.error('流程无法序列化，已阻止保存，请先处理画布上的属性错误');
    }
    return xml;
  }, [message, t]);

  // 弹窗状态
  const [showNewWorkflowModal, setShowNewWorkflowModal] = useState(false);
  const [showVersionModal, setShowVersionModal] = useState(false);
  const [showSettingsModal, setShowSettingsModal] = useState(false);
  const [showMetadataModal, setShowMetadataModal] = useState(false);

  // 加载用户列表
  const loadUserList = async () => {
    setLoadingUsers(true);
    try {
      const entries = await loadDirectory((page, pageSize) => UserApi.getUsers({ page, pageSize }));
      const users = entries.map(u => ({
        id: u.id,
        name: u.name || u.username || t('workflow.designer.unknownUser'),
        username: u.username,
      }));
      setUserList(users);
    } catch (error) {
      console.error('加载用户列表失败:', error);
      message.error(t('workflow.designer.loadUserListFailed'));
    } finally {
      setLoadingUsers(false);
    }
  };

  // 加载角色列表
  const loadRoleList = async () => {
    setLoadingRoles(true);
    try {
      const entries = await loadDirectory((page, pageSize) => RoleAPI.getRoles({ page, pageSize }));
      const roles = entries.map(r => ({
        id: r.id,
        name: r.name || r.code || t('workflow.designer.unknownRole'),
        code: r.code ?? '',
      }));
      setRoleList(roles);
    } catch (error) {
      console.error('加载角色列表失败:', error);
      message.error(t('workflow.designer.loadRoleListFailed'));
    } finally {
      setLoadingRoles(false);
    }
  };

  // 加载审批组列表
  const loadGroupList = async () => {
    setLoadingGroups(true);
    try {
      const entries = await loadDirectory((page, pageSize) => GroupAPI.getGroups({ page, pageSize }));
      const groups = entries.map(g => ({
        id: g.id,
        name: g.name || t('workflow.designer.unnamedGroup'),
        description: g.description,
        memberCount: Array.isArray(g.members) ? g.members.length : undefined,
      }));
      setGroupList(groups);
    } catch (error) {
      console.error('加载审批组列表失败:', error);
      message.error(t('workflow.designer.loadApprovalGroupsFailed'));
    } finally {
      setLoadingGroups(false);
    }
  };

  // 加载工作流
  const loadWorkflow = async (id: string, version?: string) => {
    if (id === 'new' || !id) return;
    const seq = ++workflowSeqRef.current;

    try {
      const response = (await WorkflowAPI.getProcessDefinition(id, version)) as any;
      if (seq !== workflowSeqRef.current) return;

      if (!response || (!response.key && !response.id && !response.name)) {
        message.error(t('workflow.designer.loadWorkflowNotFound'));
        router.push('/admin/workflows');
        return;
      }

      let xmlContent = '';
      if (response.bpmnXml) {
        try {
          if (
            response.bpmnXml.trim().startsWith('<?xml') ||
            response.bpmnXml.trim().startsWith('<bpmn:definitions')
          ) {
            xmlContent = response.bpmnXml;
          } else {
            xmlContent = atob(response.bpmnXml);
          }
        } catch (e) {
          console.warn('XML Base64 decode failed, using raw content', e);
          xmlContent = response.bpmnXml;
        }
      }

      // 无 DI 的 BPMN 仍是有效业务定义，绝不能用默认模板覆盖（否则下一次保存
      // 会破坏原流程）。但也不能警告"无法编辑"：BPMNDesigner 在
      // import.parse.complete(1500) 会用 bpmnAutoLayout.ensureBpmnDI 注入 DI，
      // 导入后立即 saveXML 回填父组件，所以画布可渲染、可编辑，保存即固化坐标。
      // 这里只如实提示"已自动布局"，把原始 XML 原样交给画布。
      if (xmlContent && !xmlContent.includes('<bpmndi:BPMNDiagram')) {
        message.warning(t('workflow.designer.missingDIAutoLayout'));
      }

	  const workflowData: WorkflowDefinition = {
		id: response.code || response.key || response.id,
        name: response.name || t('workflow.designer.unnamedWorkflow'),
        description: response.description || '',
        version: (response.version || '1').toString(),
        category: response.category || response.type || 'general',
		status: response.status === 'active' || response.isActive ? 'active' : 'inactive',
        xml: xmlContent,
        createdAt: response.createdAt || new Date().toISOString(),
        updatedAt: response.updatedAt || new Date().toISOString(),
        createdBy: t('workflow.designer.system'),
        tags: [],
        approvalConfig: response.approvalConfig ?? {
          requireApproval: true, approvalType: 'sequential', approvers: [], autoApproveRoles: [], escalationRules: [],
        },
        variables: [],
        slaConfig: response.slaConfig ?? {
          responseTimeHours: 24,
          resolutionTimeHours: 72,
          businessHoursOnly: true,
          excludeWeekends: true,
          excludeHolidays: true,
        },
      };

      // 二次校验：XML 解码等同步步骤后仍需确认请求未过期。
      if (seq !== workflowSeqRef.current) return;
      if (!xmlContent.trim()) {
        message.error(t('workflow.designer.loadWorkflowFailed'));
        router.push('/admin/workflows');
        return;
      }
      setApprovalConfig(workflowData.approvalConfig!);
      setWorkflow(workflowData);
      setCurrentXML(xmlContent);
      setHasChanges(false);
    } catch (error) {
      if (seq !== workflowSeqRef.current) return;
      console.error('加载工作流失败:', error);
      message.error(t('workflow.designer.loadWorkflowFailed'));
      // 加载失败时不能留在空白画布：页面标题会显示"新工作流设计"，
      // 用户会以为在编辑原流程，点保存则新建一份定义。
      router.push('/admin/workflows');
    }
  };

  // 加载工作流版本
  const loadWorkflowVersions = useCallback(
    async (id: string) => {
      if (id === 'new') return;
      const seq = ++workflowVersionsSeqRef.current;

      try {
        const versions = await WorkflowAPI.listVersions(id);
        if (seq !== workflowVersionsSeqRef.current) return;
        setWorkflowVersions(
          versions.map(version => ({
            id: version.id,
            version: String(version.version),
            status: version.isActive ? 'active' : 'draft',
            createdAt: version.createdAt,
            createdBy: version.createdBy || t('workflow.designer.system'),
            changeLog: version.changeLog,
            xml: version.bpmnXml,
          }))
        );
      } catch (error) {
        if (seq !== workflowVersionsSeqRef.current) return;
        console.error('加载工作流版本失败:', error);
        // 失败必须清空：保留上一个流程的版本列表会显示为当前流程的版本。
        setWorkflowVersions([]);
        message.warning(t('workflow.designer.loadWorkflowVersionsFailed'));
      }
    },
    [t, message]
  );

  // 初始化加载
  useEffect(() => {
    if (canReadUsers) void loadUserList();
    if (canReadRoles) void loadRoleList();
    if (canReadGroups) void loadGroupList();
  }, [canReadUsers, canReadRoles, canReadGroups]);

  // 仅当流程或版本变化时重新加载。路由对象变化不应覆盖编辑中的画布。
  const requestedId = workflowId || searchParams?.get('id');
  const requestedVersion = searchParams?.get('version') || undefined;
  useEffect(() => {
    const id = requestedId;
    if (id && id !== 'new') {
      setWorkflow(null);
      setCurrentXML('');
      loadWorkflow(id, requestedVersion);
      loadWorkflowVersions(id);
    } else {
      setShowNewWorkflowModal(true);
    }
    return () => {
      workflowSeqRef.current++;
      workflowVersionsSeqRef.current++;
    };
  }, [requestedId, requestedVersion]);

  // 更新工作流
  const updateWorkflow = (updates: Partial<WorkflowDefinition>) => {
    setWorkflow(prev => (prev ? { ...prev, ...updates } : null));
  };

  const updateApproval = (config: ApprovalConfig) => {
    setApprovalConfig(config);
    updateWorkflow({ approvalConfig: config });
    setHasChanges(true);
  };

  // 更新 SLA 配置
  const updateSLAConfig = (config: Partial<NonNullable<WorkflowDefinition['slaConfig']>>) => {
    setHasChanges(true);
    setWorkflow(prev =>
      prev
        ? {
            ...prev,
            slaConfig: prev.slaConfig
              ? { ...prev.slaConfig, ...config }
              : {
                  responseTimeHours: 24,
                  resolutionTimeHours: 72,
                  businessHoursOnly: true,
                  excludeWeekends: true,
                  excludeHolidays: true,
                  ...config,
                },
          }
        : null
    );
  };

  // 流程校验
  //
  // 返回值的语义必须让调用方能区分「校验通过」与「校验没跑成」：
  // 部署/发布门禁用 issues.some(type==='error') 判定，因此任何校验自身失败
  // （设计器未就绪、本地校验抛错、后端 lint 不可用）都必须返回一条 error issue，
  // 绝不能 return []——空数组会被当成「通过」，让破坏性流程绕过门禁上线。
  const validateWorkflow = useCallback(
    async (showSuccessMessage = false): Promise<ValidationIssue[]> => {
      const api = getBpmnDesignerApi();
      if (!api) {
        message.warning(t('workflow.designer.designerNotReady'));
        const blocked = [validationUnavailableIssue(t('workflow.designer.validationUnavailable'))];
        setValidationIssues(blocked);
        setShowValidationPanel(true);
        return blocked;
      }

      setValidating(true);
      try {
        const localIssues = (await api.validate()) as ValidationIssue[];

        // 本地规则只覆盖画布结构；taskPurpose、审批拒绝策略等语义规则由后端
        // lint 统一裁决，这里合并结果，避免设计器把后端 warning 显示成“通过”。
        const xml = await api.getXML();
        let issues = localIssues;
        let unavailable = false;
        if (xml) {
          try {
            const lint = await BPMNAIApi.lintBPMN(xml);
            issues = mergeLintIssues(localIssues, lint.issues);
          } catch (error) {
            console.error('后端流程校验失败:', error);
            // 语义规则由后端唯一裁决；后端不可用时不能仅提示 info 就放行部署，
            // 必须升级为阻断性 error，否则 taskPurpose 等违规流程可绕过门禁。
            const rejectedInput = error instanceof ApiRequestError &&
              [400, 401, 403, 422].includes(error.status ?? 0);
            unavailable = !rejectedInput;
            issues = [
              ...localIssues,
              rejectedInput
                ? { type: 'error', category: 'backend', message: error.message }
                : validationUnavailableIssue(t('workflow.designer.validationBackendUnavailableBlocked')),
            ];
          }
        }

        setValidationIssues(issues);

        const errorCount = issues.filter(i => i.type === 'error').length;
        const warningCount = issues.filter(i => i.type === 'warning').length;

        if (unavailable) {
          if (showSuccessMessage) {
            message.error(t('workflow.designer.validationUnavailable'));
          }
          setShowValidationPanel(true);
          return issues;
        }

        if (issues.length > 0) {
          if (showSuccessMessage) {
            if (errorCount > 0) {
              message.error(t('workflow.designer.validationErrorsFound', { errorCount, warningCount }));
            } else if (warningCount > 0) {
              message.warning(t('workflow.designer.validationWarningsFound', { warningCount }));
            } else {
              message.success(t('workflow.designer.validationPassed'));
            }
          }
          if (errorCount > 0) {
            setShowValidationPanel(true);
          }
          return issues;
        }

        if (showSuccessMessage) {
          message.success(t('workflow.designer.validationPassedNoIssue'));
        }
        setShowValidationPanel(false);
        return [];
      } catch (error) {
        console.error('校验失败:', error);
        message.error(t('workflow.designer.validationFailed'));
        // 本地校验整体失败同样是「校验没跑成」，返回阻断 issue 而非空数组。
        const blocked = [validationUnavailableIssue(t('workflow.designer.validationUnavailable'))];
        setValidationIssues(blocked);
        setShowValidationPanel(true);
        return blocked;
      } finally {
        setValidating(false);
      }
    },
    [message, t]
  );

  // 保存工作流
  const handleSave = async () => {
    if (!workflow || saving || deploying) return;

    const xml = await resolveLiveXml();
    if (!xml) return;

    // 自动校验
    if (autoValidate) {
      const issues = await validateWorkflow();
      const hasErrors = issues.some((i: ValidationIssue) => i.type === 'error');
      if (hasErrors) {
        modal.confirm({
          title: t('workflow.designer.saveConfirmTitle'),
          content: t('workflow.designer.saveConfirmContent'),
          okText: t('workflow.designer.saveConfirmContinue'),
          cancelText: t('common.cancel'),
          onOk: async () => {
            await doSave(xml);
          }
        });
        return;
      }
    }

    await doSave(xml);
  };

  // 执行保存
  const doSave = async (xml: string) => {
    if (!workflow) return;

    setSaving(true);
    try {
      if (workflow.id === 'new') {
        const response = (await WorkflowAPI.createProcessDefinition({
          code: workflow.id === 'new' ? `process_${Date.now()}` : workflow.id,
          name: workflow.name,
          description: workflow.description,
          category: workflow.category,
          type: workflow.category,
          bpmnXml: xml,
          approvalConfig,
          slaConfig: workflow.slaConfig,
        } as any)) as any;

		updateWorkflow({
		  id: response.code || response.key || response.id,
          version: response.version || '1.0.0',
          status: 'draft',
        });

        message.success(t('workflow.designer.workflowCreated'));
      } else {
        const response = (await WorkflowAPI.updateProcessDefinition(
          workflow.id,
          {
            name: workflow.name,
            description: workflow.description,
            category: workflow.category,
            bpmnXml: xml,
            approvalConfig: approvalConfig,
            slaConfig: workflow.slaConfig,
          } as any,
          workflow.version
        )) as any;

        updateWorkflow({
          version: response.version || workflow.version,
        });

        message.success(t('workflow.designer.workflowUpdated'));
      }

      setCurrentXML(xml);
      setHasChanges(false);
      // 重新加载版本列表
      if (workflow.id !== 'new') {
        loadWorkflowVersions(workflow.id);
      }
    } catch (error) {
      console.error('保存工作流失败:', error);
      message.error(t('workflow.designer.saveFailed', { message: (error as Error).message }));
    } finally {
      setSaving(false);
    }
  };

  // 部署工作流
  const handleDeploy = useCallback(async () => {
    if (!workflow || !currentXML) return;
    // 同步置位，挡住校验 await 窗口内的重复点击（state loading 来不及生效）。
    if (deployInFlightRef.current) return;
    deployInFlightRef.current = true;

    // 部署前必须校验
    const issues = await validateWorkflow(true);
    if (isValidationUnavailable(issues)) {
      message.error(t('workflow.designer.validationUnavailable'));
      deployInFlightRef.current = false;
      return;
    }
    const hasErrors = issues.some((i: ValidationIssue) => i.type === 'error');
    if (hasErrors) {
      message.error(t('workflow.designer.deployErrorTitle'));
      setShowValidationPanel(true);
      deployInFlightRef.current = false;
      return;
    }

    setDeploying(true);
    try {
      await WorkflowAPI.deployProcessDefinition(workflow.id, workflow.version);
      message.success(t('workflow.designer.deploySuccess'));
      updateWorkflow({ status: 'active' });
      void loadWorkflowVersions(workflow.id);
    } catch (error: any) {
      console.error('部署失败:', error);
      message.error(t('workflow.designer.deployFailed') + ': ' + (error?.message || ''));
    } finally {
      setDeploying(false);
      deployInFlightRef.current = false;
    }
  }, [workflow, currentXML, message, t, loadWorkflowVersions, validateWorkflow]);

  // 保存并部署
  const handleSaveAndDeploy = async () => {
    if (!workflow) return;
    // 与 handleDeploy 共用同一把锁：两个入口都可能触发发布，必须互相排斥。
    if (deployInFlightRef.current) return;
    deployInFlightRef.current = true;

    const xml = await resolveLiveXml();
    if (!xml) {
      deployInFlightRef.current = false;
      return;
    }

    // 先校验
    const issues = await validateWorkflow(true);
    if (isValidationUnavailable(issues)) {
      message.error(t('workflow.designer.validationUnavailable'));
      deployInFlightRef.current = false;
      return;
    }
    const hasErrors = issues.some((i: ValidationIssue) => i.type === 'error');
    if (hasErrors) {
      message.error(t('workflow.designer.deployErrorTitle'));
      setShowValidationPanel(true);
      deployInFlightRef.current = false;
      return;
    }

    setSaving(true);
    setDeploying(true);
    try {
      const currentVersion = workflow.version || '1.0.0';

      if (workflow.id === 'new') {
        const createData = {
          name: workflow.name,
          description: workflow.description || '',
          category: workflow.category || 'general',
          bpmnXml: xml,
          approvalConfig,
          slaConfig: workflow.slaConfig,
          code: `process_${Date.now()}`,
          type: workflow.category || 'general',
        };

        const response = (await WorkflowAPI.createAndPublishProcessDefinition(createData as any)) as any;

        if (!response) {
          throw new Error(t('workflow.designer.createEmptyResponse'));
        }

        const newVersion = response.version || '1.0.0';
		const newKey = response.code || response.key || response.id;

        if (!newKey) {
          throw new Error(t('workflow.designer.createMissingId'));
        }

        updateWorkflow({
          id: newKey,
          version: newVersion,
          status: 'active',
        });

        message.success(t('workflow.designer.workflowCreatedAndDeployed'));
      } else {
        const updateData = {
          name: workflow.name,
          description: workflow.description || '',
          category: workflow.category || 'general',
          bpmnXml: xml,
          approvalConfig: approvalConfig,
          slaConfig: workflow.slaConfig,
        };

        await WorkflowAPI.publishProcessDefinition(workflow.id, currentVersion, updateData);

        updateWorkflow({ status: 'active' });
        message.success(t('workflow.designer.workflowSavedAndDeployed'));
      }

      setCurrentXML(xml);
      setHasChanges(false);
      // 重新加载版本列表
      if (workflow.id !== 'new') {
        loadWorkflowVersions(workflow.id);
      }
    } catch (error) {
      console.error('保存并部署失败:', error);
      const errorMsg = error instanceof Error ? error.message : String(error);
      message.error(t('workflow.designer.saveAndDeployFailed', { message: errorMsg }));
    } finally {
      setSaving(false);
      setDeploying(false);
      deployInFlightRef.current = false;
    }
  };

  // 切换版本
  // 只读预览某个版本：不改动画布，只打开预览弹窗。
  // 「查看」按钮必须走这里——若复用切换逻辑，点当前版本时 XML 相同，
  // 用户看不到任何变化（零反馈）；且查看历史版本会意外把画布换掉。
  const handlePreviewVersion = (version: WorkflowVersion) => {
    setPreviewVersion(version);
  };

  const handleSwitchVersion = async (versionId: string) => {
    const selected = workflowVersions.find(v => v.id === versionId);
    if (!workflow || !selected || selected.version === workflow.version || saving || deploying) return;
    if (hasChanges && !await modal.confirm({
      title: `切换到 v${selected.version}？`,
      content: '切换会丢弃当前版本尚未保存的修改。',
      okText: '切换版本', cancelText: '继续编辑',
    })) return;
    const params = new URLSearchParams(searchParams?.toString());
    params.set('id', workflow.id);
    params.set('version', selected.version);
    params.delete('key');
    router.replace(`/workflow/designer?${params.toString()}`);
  };

  // 创建版本
  const handleCreateVersion = async () => {
    if (!workflow) return;

    try {
	  await WorkflowAPI.createWorkflowVersion({
		processDefinitionKey: workflow.id,
		name: workflow.name,
		description: workflow.description,
		bpmnXml: currentXML,
		changeLog: t('workflow.designer.versionChangeLog'),
	  });
	  await loadWorkflowVersions(workflow.id);

      message.success(t('workflow.designer.versionCreated'));
      setShowVersionModal(false);
    } catch (error) {
      console.error('创建版本失败:', error);
      message.error(t('workflow.designer.versionCreateFailed'));
    }
  };

  // 对比版本
  const handleCompareVersions = (version1: WorkflowVersion, version2: WorkflowVersion) => {
    setCompareVersions({ version1, version2 });
    setShowVersionCompare(true);
  };

  // 跳转到问题元素
  const jumpToIssue = (issue: ValidationIssue) => {
    if (!issue.elementId) return;

    const api = getBpmnDesignerApi();
    if (!api) return;

    // 切换到设计器标签后再定位，否则画布可能尚未挂载。
    setActiveTab('designer');
    if (api.selectElement(issue.elementId)) {
      message.info(t('workflow.designer.elementLocatedWithName', { name: issue.elementName || issue.elementId }));
    } else {
      message.warning(t('workflow.designer.elementLocateFailed', { name: issue.elementName || issue.elementId }));
    }
  };

  // Tab 切换
  const handleTabChange = (key: string) => {
    setActiveTab(key);
    if (key === 'validation') {
      void validateWorkflow();
    }
  };

  // 未保存离开拦截：浏览器刷新/关闭时
  useEffect(() => {
    const handler = (e: BeforeUnloadEvent) => {
      if (hasChanges) {
        e.preventDefault();
        e.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', handler);
    return () => window.removeEventListener('beforeunload', handler);
  }, [hasChanges]);

  // 提供给子组件的值
  const contextValue = useMemo(
    () => ({
      workflow,
      setWorkflow,
      currentXML,
      setCurrentXML,
      hasChanges,
      setHasChanges,
      activeTab,
      setActiveTab,
      saving,
      setSaving,
      deploying,
      setDeploying,
      approvalConfig,
      setApprovalConfig,
      workflowVersions,
      setWorkflowVersions,
      userList,
      setUserList,
      roleList,
      setRoleList,
      groupList,
      setGroupList,
      loadingUsers,
      setLoadingUsers,
      loadingRoles,
      setLoadingRoles,
      loadingGroups,
      setLoadingGroups,
      updateWorkflow,
      updateSLAConfig,
      addWorkflowVersion: () => {},
      // 弹窗状态
      showNewWorkflowModal,
      setShowNewWorkflowModal,
      showVersionModal,
      setShowVersionModal,
      showSettingsModal,
      setShowSettingsModal,
      showMetadataModal,
      setShowMetadataModal,
      metadataForm,
      // 操作
      handleSwitchVersion,
    }),
    [
      workflow,
      currentXML,
      hasChanges,
      activeTab,
      saving,
      deploying,
      approvalConfig,
      workflowVersions,
      userList,
      roleList,
      groupList,
      loadingUsers,
      loadingRoles,
      loadingGroups,
      showNewWorkflowModal,
      showVersionModal,
      showSettingsModal,
      showMetadataModal,
      metadataForm,
    ]
  );

  return (
    <WorkflowDesignerContext.Provider value={contextValue}>
      {/* D51：根容器高度必须扣除全局 chrome（sticky Header 56 + main-content
          上下 padding 12/16×2 + footer 48 = 128 移动 / 136 桌面）。
          用 h-screen（100vh）会让文档比视口高约 136px，页面滚动后
          sticky Header 遮住本页 Tabs（「版本管理」「流程配置」不可点击）。 */}
      <Layout className="h-[calc(100vh-128px)] md:h-[calc(100vh-136px)]">
        {/* 工具栏 */}
        <WorkflowToolbar
          workflow={workflow}
          saving={saving}
          deploying={deploying}
          hasChanges={hasChanges}
          onSave={handleSave}
          onSaveAndDeploy={handleSaveAndDeploy}
          onDeploy={handleDeploy}
          currentXML={currentXML}
          serializeBlocked={!!serializeError}
          onValidate={validateWorkflow}
          validationIssues={validationIssues}
          onAIClick={(tab) => {
            setAiModalTab(tab);
            setShowAIModal(true);
          }}
          onTabChange={handleTabChange}
        />

        <Content className="p-4 md:p-6 bg-gray-50 overflow-hidden">
          <Tabs
            className="workflow-designer-tabs"
            activeKey={activeTab}
            onChange={handleTabChange}
            size="small"
            items={[
              {
                key: 'designer',
                label: t('workflow.designer.tabDesigner'),
                children: (
                  <div className="flex flex-col md:flex-row gap-2 md:gap-4 h-full">
                    <div className="flex-1 min-w-0 min-h-[300px] md:min-h-0">
                      <WorkflowCanvas
                        currentXML={currentXML}
                        onSave={handleSave}
                        onChange={xml => {
                          setCurrentXML(xml);
                          setHasChanges(true);
                        }}
                        onSelectionChange={handleSelectionChange}
                        onSerializeError={setSerializeError}
                      />
                    </div>
                    <div className="w-full md:w-80 shrink-0 overflow-y-auto bg-white rounded-lg shadow-sm border border-gray-200">
                      {/* key 绑定节点 id：切换选中节点时强制 remount，
                          否则 useDebouncedCommit 的 300ms timer 仍携带旧节点 id，
                          且 externalValue 相同时不重置 localValue，会把 A 的未提交值
                          延迟写入 B、或让 B 输入框残留 A 的脏值。 */}
                      <WorkflowNodeInspector
                        key={selectedNode?.id ?? '__none__'}
                        selection={selectedNode}
                        onUpdateProperties={handleUpdateNodeProperties}
                        onRefresh={handleRefreshSelection}
                      />
                    </div>
                  </div>
                ),
              },
              {
                key: 'versions',
                label: t('workflow.designer.tabVersions'),
                children: (
                  <WorkflowProperties
                    mode="versions"
                    workflow={workflow}
                    approvalConfig={approvalConfig}
                    setApprovalConfig={updateApproval}
                    workflowVersions={workflowVersions}
                    userList={userList}
                    roleList={roleList}
                    groupList={groupList}
                    loadingUsers={loadingUsers}
                    loadingRoles={loadingRoles}
                    loadingGroups={loadingGroups}
                    onSwitchVersion={handleSwitchVersion}
                    onPreviewVersion={handlePreviewVersion}
                    onShowVersionModal={() => setShowVersionModal(true)}
                  />
                ),
              },
              {
                key: 'config',
                label: t('workflow.designer.tabConfig'),
                children: (
                  <WorkflowProperties
                    mode="config"
                    workflow={workflow}
                    approvalConfig={approvalConfig}
                    setApprovalConfig={updateApproval}
                    workflowVersions={workflowVersions}
                    userList={userList}
                    roleList={roleList}
                    groupList={groupList}
                    loadingUsers={loadingUsers}
                    loadingRoles={loadingRoles}
                    loadingGroups={loadingGroups}
                    onUpdateSLA={updateSLAConfig}
                  />
                ),
              },
              {
                key: 'validation',
                label: (
                  <span>
                    {t('workflow.designer.tabValidation')}
                    {validationIssues.length > 0 && (
                      <Tag color={validationIssues.some(i => i.type === 'error') ? 'error' : 'warning'} className="ml-1">
                        {validationIssues.length}
                      </Tag>
                    )}
                  </span>
                ),
                children: (
                  <div className="bg-white rounded-lg shadow-sm border border-gray-200 p-6 h-full overflow-y-auto">
                    <div className="mb-4">
                      <Space>
                        <Button 
                          type="primary" 
                          icon={<Bug />} 
                          onClick={() => validateWorkflow(true)}
                          loading={validating}
                        >
                          {t('workflow.designer.validationRevalidate')}
                        </Button>
                        <Switch 
                          aria-label="自动校验"
                          checked={autoValidate} 
                          onChange={setAutoValidate} 
                          checkedChildren={t('workflow.designer.validationAutoOn')}
                          unCheckedChildren={t('workflow.designer.validationAutoOff')}
                        />
                      </Space>
                    </div>

                    {validating ? (
                      <div className="text-center py-12">
                        <Text type="secondary">{t('workflow.designer.validationRunning')}</Text>
                      </div>
                    ) : validationIssues.length === 0 ? (
                      <div className="text-center py-12">
                        <CheckCircle className="text-4xl text-green-500 mb-2" />
                        <Title level={4}>{t('workflow.designer.validationPassTitle')}</Title>
                        <Text type="secondary">{t('workflow.designer.validationPassDesc')}</Text>
                      </div>
                    ) : (
                      <div className="divide-y divide-gray-100">
                        {validationIssues.map(item => (
                          <div
                            key={`${item.elementId || 'process'}-${item.message}`}
                            className="cursor-pointer hover:bg-gray-50 transition-colors"
                            onClick={() => item.elementId && jumpToIssue(item)}
                          >
                            <div className="flex gap-3 px-4 py-3">
                              <div className="pt-1">
                                {
                                item.type === 'error' ? (
                                  <XCircle className="text-red-500 text-xl" />
                                ) : item.type === 'warning' ? (
                                  <AlertTriangle className="text-yellow-500 text-xl" />
                                ) : (
                                  <CheckCircle className="text-blue-500 text-xl" />
                                )
                                }
                              </div>
                              <div className="min-w-0 flex-1">
                                <Space wrap>
                                  <Text>{item.message}</Text>
                                  {item.elementId && (
                                    <Tag color="blue">
                                      {item.elementType?.replace('bpmn:', '') || t('workflow.designer.elementTypePrefix')}: {item.elementName || item.elementId}
                                    </Tag>
                                  )}
                                </Space>
                                {item.elementId && (
                                  <div>
                                    <Text type="secondary" className="text-xs">
                                      {t('workflow.designer.validationClickToLocate')}
                                    </Text>
                                  </div>
                                )}
                              </div>
                            </div>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                ),
              },
            ]}
          />
        </Content>

        {/* 弹窗组件 */}
        <WorkflowNewModal
          visible={showNewWorkflowModal}
          onClose={() => {
            setShowNewWorkflowModal(false);
            if (!workflow) {
              router.push('/admin/workflows');
            }
          }}
          onSelectTemplate={templateWorkflow => {
            if (templateWorkflow.approvalConfig) setApprovalConfig(templateWorkflow.approvalConfig);
            setWorkflow(templateWorkflow);
            setCurrentXML(templateWorkflow.xml);
            setShowNewWorkflowModal(false);
          }}
          onCreateCustom={values => {
            const newWorkflow: WorkflowDefinition = {
              id: 'new',
              name: values.name,
              description: values.description || '',
              version: '1.0.0',
              category: 'custom',
              status: 'draft',
              xml: getDefaultBPMNXML(),
              createdAt: new Date().toISOString(),
              updatedAt: new Date().toISOString(),
              createdBy: t('workflow.designer.currentUser'),
              tags: [],
              approvalConfig: approvalConfig,
              variables: [],
              slaConfig: {
                responseTimeHours: values.slaResponse || 24,
                resolutionTimeHours: values.slaResolution || 72,
                businessHoursOnly: true,
                excludeWeekends: true,
                excludeHolidays: true,
              },
            };
            setWorkflow(newWorkflow);
            setCurrentXML(newWorkflow.xml);
            setShowNewWorkflowModal(false);
          }}
        />

        <WorkflowVersionModal
          visible={showVersionModal}
          onClose={() => setShowVersionModal(false)}
          onCreate={handleCreateVersion}
          workflow={workflow}
        />

        <WorkflowSettingsModal
          visible={showSettingsModal}
          onClose={() => setShowSettingsModal(false)}
          onSave={async () => {
            try {
              const values = await form.validateFields();
              if (values.approvalConfig) updateApproval({ ...approvalConfig, ...values.approvalConfig });
              if (values.slaConfig) updateSLAConfig(values.slaConfig);
              message.success(t('workflow.designer.settingsSaved'));
              setShowSettingsModal(false);
            } catch (error) {
              console.error('保存设置失败:', error);
              message.error(t('workflow.designer.settingsSaveFailed'));
            }
          }}
          form={form}
        />

        <WorkflowMetadataModal
          visible={showMetadataModal}
          onClose={() => setShowMetadataModal(false)}
          onSave={values => {
            updateWorkflow({
              name: values.name,
              description: values.description,
              category: values.category,
            });
            setShowMetadataModal(false);
          }}
          form={metadataForm}
        />

        {/* 版本只读预览弹窗（「查看」按钮） */}
        <Modal
          title={
            previewVersion
              ? (VERSION_PREVIEW_TITLE[language] ?? VERSION_PREVIEW_TITLE['zh-CN'])(previewVersion.version)
              : (VERSION_PREVIEW_TITLE_EMPTY[language] ?? VERSION_PREVIEW_TITLE_EMPTY['zh-CN'])
          }
          open={previewVersion !== null}
          onCancel={() => setPreviewVersion(null)}
          width={900}
          footer={null}
        >
          {previewVersion && (
            <div>
              <div className="mb-4 flex flex-wrap gap-2">
                <Tag color="blue">
                  {t('workflow.designer.versionCompareVersion', { version: previewVersion.version })}
                </Tag>
                <Tag>{previewVersion.status}</Tag>
                {previewVersion.changeLog && <Tag color="green">{previewVersion.changeLog}</Tag>}
              </div>
              <BPMNDiagramPreview xml={previewVersion.xml} height={320} />
              <div className="mt-4 h-[200px] overflow-y-auto rounded-lg border border-gray-200 bg-gray-50 p-4 font-mono text-xs whitespace-pre-wrap">
                {previewVersion.xml}
              </div>
            </div>
          )}
        </Modal>

        {/* 版本对比弹窗 */}
        <Modal
          title={t('workflow.designer.versionCompareTitle')}
          open={showVersionCompare}
          onCancel={() => setShowVersionCompare(false)}
          width={900}
          footer={null}
        >
          {compareVersions.version1 && compareVersions.version2 ? (
            <div>
              <div className="mb-4 flex justify-between">
                <Tag color="blue">{t('workflow.designer.versionCompareVersion', { version: compareVersions.version1.version })}</Tag>
                <span className="mx-2">VS</span>
                <Tag color="green">{t('workflow.designer.versionCompareVersion', { version: compareVersions.version2.version })}</Tag>
              </div>
              <div className="grid grid-cols-2 gap-4">
                <BPMNDiagramPreview
                  xml={compareVersions.version1.xml}
                  height={280}
                  label={t('workflow.designer.versionCompareVersion', { version: compareVersions.version1.version })}
                />
                <BPMNDiagramPreview
                  xml={compareVersions.version2.xml}
                  height={280}
                  label={t('workflow.designer.versionCompareVersion', { version: compareVersions.version2.version })}
                />
              </div>
              <div className="mt-4 grid grid-cols-2 gap-4">
                <div className="h-[200px] overflow-y-auto rounded-lg border border-gray-200 bg-gray-50 p-4 font-mono text-xs whitespace-pre-wrap">
                  {compareVersions.version1.xml}
                </div>
                <div className="h-[200px] overflow-y-auto rounded-lg border border-gray-200 bg-gray-50 p-4 font-mono text-xs whitespace-pre-wrap">
                  {compareVersions.version2.xml}
                </div>
              </div>
            </div>
          ) : (
            <div className="text-center py-12">
              <GitCompare className="text-4xl text-gray-400 mb-2" />
              <Text type="secondary">{t('workflow.designer.versionComparePrompt')}</Text>
            </div>
          )}
        </Modal>

        {/* AI辅助模态框 */}
        <WorkflowAIModal
          visible={showAIModal}
          initialTab={aiModalTab}
          onClose={() => setShowAIModal(false)}
          currentXML={currentXML}
          workflowName={workflow?.name}
          onApplyGeneratedProcess={(xml) => {
            setCurrentXML(xml);
            setHasChanges(true);
          }}
        />
      </Layout>
    </WorkflowDesignerContext.Provider>
  );
}

// 主入口组件
export default function WorkflowDesigner({ workflowId }: WorkflowDesignerProps) {
  return <WorkflowDesignerInner workflowId={workflowId} />;
}
