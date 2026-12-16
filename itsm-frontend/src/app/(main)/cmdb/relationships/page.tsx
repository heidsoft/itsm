'use client';

import React from 'react';
import { Alert, Button, Card, Empty, Select, Spin } from 'antd';
import CIRelationshipManager from '@/components/cmdb/CIRelationshipManager';
import { ManagementPageHeader } from '@/components/ui/ManagementPageHeader';
import { useCIsQuery } from '@/lib/hooks/useCMDB';
import { useDebounce } from '@/lib/component-utils';
import { useAuthStore } from '@/lib/store/auth-store';

type CiOption = { value: number; label: string; name: string };

export default function RelationshipsPage() {
  const { user, currentTenant } = useAuthStore();
  return <RelationshipWorkspace key={`${currentTenant?.id ?? user?.tenantId}:${user?.id}`} />;
}

function RelationshipWorkspace() {
  const [input, setInput] = React.useState('');
  const search = useDebounce(input.trim(), 300);
  const cisQuery = useCIsQuery({ page: 1, pageSize: 100, search: search || undefined });
  const [selection, setSelection] = React.useState<CiOption>();
  const options = (cisQuery.data?.items ?? []).map(ci => ({
    value: ci.id,
    name: ci.name,
    label: `${ci.name} (#${ci.id})`,
  }));
  const loading = cisQuery.isPending || search !== input.trim();

  // 搜索候选时保留当前关系视图，只有明确选中后才切换根节点。
  const first = options[0];
  React.useEffect(() => {
    if (!selection && !input && !search && first) setSelection(first);
  }, [selection, input, search, first]);

  return (
    <div className='space-y-6 p-6'>
      <ManagementPageHeader
        title='CI 关系管理'
        description='按配置项查看出入向关系，维护依赖、承载、包含等关系。'
      />
      <Card title='选择根配置项'>
        <Select
          className='w-full max-w-lg'
          aria-label='选择根配置项'
          placeholder='输入配置项名称、资产标签或序列号搜索'
          labelInValue
          showSearch={{ filterOption: false, onSearch: setInput }}
          value={selection}
          loading={loading}
          options={loading || cisQuery.isError ? [] : options}
          notFoundContent={loading ? '正在查询…' : '未找到匹配的配置项'}
          onChange={option => {
            setSelection(options.find(ci => ci.value === option.value));
            setInput('');
          }}
          onOpenChange={open => {
            if (!open) setInput('');
          }}
        />
        {cisQuery.isError ? (
          <Alert
            type='error'
            title='加载配置项失败'
            action={<Button onClick={() => cisQuery.refetch()}>重试</Button>}
          />
        ) : (
          (cisQuery.data?.total ?? 0) > options.length && (
            <p className='mt-2 text-sm text-gray-500'>
              共 {cisQuery.data?.total} 项，显示前 {options.length} 项，请输入关键词缩小范围。
            </p>
          )
        )}
        <div className='mt-4'>
          {selection ? (
            <CIRelationshipManager
              key={selection.value}
              ciId={selection.value}
              ciName={selection.name}
            />
          ) : loading ? (
            <Spin />
          ) : (
            !cisQuery.isError && <Empty description='暂无匹配的配置项' />
          )}
        </div>
      </Card>
    </div>
  );
}
