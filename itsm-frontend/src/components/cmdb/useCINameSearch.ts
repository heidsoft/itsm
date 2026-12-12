'use client';

import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { CMDBApi } from '@/lib/api/cmdb-api';
import { isPermissionDeniedError } from '@/lib/api/http-client';
import { useDebounce } from '@/lib/component-utils';
import { useAuthStore } from '@/lib/store/auth-store';

// 表单内按需查找。输入新词后立即隐藏上一轮结果，避免在防抖期间选错配置项。
export function useCINameSearch() {
  const { currentTenant, user } = useAuthStore();
  const tenantId = currentTenant?.id ?? user?.tenantId;
  const [text, setText] = useState('');
  const term = useDebounce(text.trim(), 300);
  const ready = Boolean(tenantId && user?.id);
  const query = useQuery({
    queryKey: ['cmdb', 'ci-name-search', tenantId, user?.id, term],
    queryFn: () => CMDBApi.getCIs({ search: term }),
    enabled: ready && Boolean(term) && term === text.trim(),
    retry: false,
  });
  const loading = text.trim() !== term || query.isFetching;
  const items = !ready || loading || !term || query.isError ? [] : (query.data?.items ?? []);
  let empty = '没有匹配的配置项';
  if (!ready) empty = '当前会话不可用';
  else if (!text.trim()) empty = '请输入配置项名称';
  else if (loading) empty = '正在搜索…';
  else if (query.isError)
    empty = isPermissionDeniedError(query.error) ? '无权查看配置项' : '配置项查询失败，请稍后重试';
  return {
    items,
    reset: () => setText(''),
    selectProps: {
      showSearch: { searchValue: text, onSearch: setText, filterOption: false as const },
      loading,
      notFoundContent: empty,
    },
  };
}
