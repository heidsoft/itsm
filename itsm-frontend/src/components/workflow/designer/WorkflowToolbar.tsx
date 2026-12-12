// 工作流设计器工具栏
// Workflow Designer Toolbar Component

'use client';

import React from 'react';
import type { MenuProps } from 'antd';
import { Button, Space, Tag, Breadcrumb, Popconfirm, Dropdown, Tooltip } from 'antd';
import { Save, Download, Settings, History, Bug, Rocket, PlayCircle, CloudUpload, Bot } from 'lucide-react';
import Link from 'next/link';
import { useI18n } from '@/lib/i18n/useI18n';
import type { WorkflowDefinition } from './WorkflowTypes';

interface WorkflowToolbarProps {
  workflow: WorkflowDefinition | null;
  saving: boolean;
  deploying: boolean;
  hasChanges?: boolean;
  onSave: () => void;
  onSaveAndDeploy: () => void;
  onDeploy: () => void;
  currentXML: string;
  /** 画布无法序列化时禁用保存/部署，避免把旧 XML 当最新内容提交 */
  serializeBlocked?: boolean;
  onValidate?: () => void;
  validationIssues?: any[];
  onAIClick?: (tab: 'generate' | 'optimize' | 'compliance') => void;
  onTabChange?: (key: string) => void;
}

export default function WorkflowToolbar({
  workflow,
  saving,
  deploying,
  hasChanges = false,
  onSave,
  onSaveAndDeploy,
  onDeploy,
  currentXML,
  serializeBlocked = false,
  onValidate,
  validationIssues = [],
  onAIClick,
  onTabChange,
}: WorkflowToolbarProps) {
  const { t } = useI18n();

  const saveBeforeDeploy = workflow?.status !== 'active' || hasChanges;
  const blocked = !workflow || serializeBlocked || saving || deploying;
  const deployLabel = t(saveBeforeDeploy
    ? 'workflow.designer.toolbarSaveDeploy'
    : 'workflow.designer.toolbarRedeploy');

  // 导出XML
  const handleExportXML = () => {
    if (!currentXML) return;
    const blob = new Blob([currentXML], { type: 'application/xml' });
    const url = URL.createObjectURL(blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = `${workflow?.name || 'workflow'}.bpmn`;
    link.click();
    URL.revokeObjectURL(url);
  };

  // 更多操作菜单
  const moreMenuItems: MenuProps['items'] = [
    {
      key: 'export',
      icon: <Download />,
      label: t('workflow.designer.toolbarExportBpmn'),
      disabled: !currentXML || serializeBlocked,
      onClick: handleExportXML
    },
    {
      key: 'history',
      icon: <History />,
      label: t('workflow.designer.toolbarVersionHistory'),
      onClick: () => onTabChange?.('versions')
    },
    {
      key: 'settings',
      icon: <Settings />,
      label: t('workflow.designer.toolbarProcessSettings'),
      onClick: () => onTabChange?.('config')
    },
    {
      type: 'divider'
    },
    {
      key: 'validate',
      icon: <Bug />,
      label: (
        <Space>
          {t('workflow.designer.toolbarValidate')}
          {validationIssues.length > 0 && (
            <Tag color={validationIssues.some(i => i.type === 'error') ? 'error' : 'warning'}>
              {validationIssues.length}
            </Tag>
          )}
        </Space>
      ),
      onClick: onValidate
    }
  ];

  // AI操作菜单
  const aiMenuItems: MenuProps['items'] = [
    {
      key: 'generate',
      icon: <Rocket />,
      label: t('workflow.designer.toolbarAIGenerate'),
      onClick: () => onAIClick?.('generate')
    },
    {
      key: 'optimize',
      icon: <Bot />,
      label: t('workflow.designer.toolbarAIOptimize'),
      onClick: () => onAIClick?.('optimize')
    },
    {
      key: 'check',
      icon: <Bug />,
      label: t('workflow.designer.toolbarAICheck'),
      onClick: () => onAIClick?.('compliance')
    }
  ];

  return (
    <div className="bg-white border-b border-gray-200 px-3 sm:px-6 py-3 flex flex-wrap gap-2 justify-between items-center">
      <div className="flex flex-wrap items-center gap-2">
        <Breadcrumb
          items={[
            {
              title: <Link href="/admin/workflows">{t('workflow.designer.toolbarBreadcrumb')}</Link>,
            },
            {
              title: workflow?.name || t('workflow.designer.toolbarNewWorkflow'),
            },
          ]}
        />

        {workflow?.version && (
          <Tag color="blue">v{workflow.version}</Tag>
        )}

        {workflow?.status && (
          <Tag color={workflow.status === 'active' ? 'success' : 'default'}>
            {workflow.status === 'active' ? t('workflow.designer.toolbarDeployed') : t('workflow.designer.toolbarDraft')}
          </Tag>
        )}

        {hasChanges && (
          <Tag color="warning">{t('workflow.designer.toolbarUnsaved')}</Tag>
        )}

        {serializeBlocked && (
          <Tag color="error">流程序列化异常，保存已阻断</Tag>
        )}
      </div>

      <Space wrap>
        <Dropdown trigger={['click']} menu={{ items: aiMenuItems }} placement="bottomRight">
          <Tooltip title={t('workflow.designer.toolbarAITooltip')}>
            <Button icon={<Bot />}>
              {t('workflow.designer.toolbarAI')}
            </Button>
          </Tooltip>
        </Dropdown>

        <Dropdown trigger={['click']} menu={{ items: moreMenuItems }} placement="bottomRight">
          <Button>
            {t('workflow.designer.toolbarMore')}
          </Button>
        </Dropdown>

        <Button
          icon={<Save />}
          loading={saving}
          disabled={blocked}
          onClick={() => onSave()}
        >
          {t('workflow.designer.toolbarSave')}
        </Button>

        <Popconfirm
          title={t('workflow.designer.deployTitle', {
            name: workflow?.name || t('workflow.designer.unnamedWorkflow'),
          })}
          description={t(saveBeforeDeploy
            ? 'workflow.designer.deployChanges'
            : 'workflow.designer.deploySaved', { version: workflow?.version || '' })}
          okText={t('workflow.designer.confirmDeploy')}
          cancelText={t('workflow.designer.keepEditing')}
          disabled={blocked}
          onConfirm={() => {
            if (blocked) return;
            return saveBeforeDeploy ? onSaveAndDeploy() : onDeploy();
          }}
        >
          <Button
            type="primary"
            icon={saveBeforeDeploy ? <CloudUpload /> : <PlayCircle />}
            loading={deploying}
            disabled={blocked}
          >
            {deployLabel}
          </Button>
        </Popconfirm>
      </Space>
    </div>
  );
}
