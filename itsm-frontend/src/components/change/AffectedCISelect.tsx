'use client';

import React from 'react';
import { Select } from 'antd';
import { useCINameSearch } from '@/components/cmdb/useCINameSearch';

interface Props {
  disabled?: boolean;
  id?: string;
  value?: string[];
  onChange?: (ids: string[]) => void;
}

export default function AffectedCISelect({ id, value, onChange, disabled }: Props) {
  const search = useCINameSearch();
  return (
    <Select<string[]>
      {...search.selectProps}
      id={id}
      disabled={disabled || undefined}
      aria-label='受影响的配置项'
      mode='multiple'
      placeholder='输入名称搜索，可选择多个配置项'
      value={value}
      onChange={ids => {
        onChange?.(ids);
        search.reset();
      }}
      labelRender={({ label, value }) => label ?? `CI #${value}`}
      options={search.items.map(item => ({
        value: String(item.id),
        label: `${item.name} · CI #${item.id}`,
      }))}
    />
  );
}
