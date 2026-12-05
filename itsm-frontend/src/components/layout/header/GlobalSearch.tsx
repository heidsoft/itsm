'use client';

import React, { useState, useEffect, useCallback, useRef } from 'react';
import { Input, Modal, List, Spin } from 'antd';
import type { InputRef } from 'antd';
import { Search, Ticket, Menu } from 'lucide-react';
import { useRouter } from 'next/navigation';
import {
  globalSearch,
  type GlobalSearchResponse,
  type SearchResult,
} from '@/lib/api/global-search-api';
import { useUserMenusQuery } from '@/lib/hooks/useUserMenusQuery';
import { flattenMenuItems, searchMenus, type MenuSearchHit } from '@/lib/search/menu-search';
import { DESIGN } from '@/design-system/tokens';
import styles from './Header.module.css';
import { useRecentVisitStore } from '@/lib/store/recent-visit-store';

interface GlobalSearchProps {
  open: boolean;
  onClose: () => void;
  initialKeyword?: string;
  initialResults?: GlobalSearchResponse | null;
}

export const GlobalSearch: React.FC<GlobalSearchProps> = ({
  open,
  onClose,
  initialKeyword = '',
  initialResults = null,
}) => {
  const router = useRouter();
  const searchInputRef = useRef<InputRef>(null);
  const [searchValue, setSearchValue] = useState('');
  const [searchResults, setSearchResults] = useState<GlobalSearchResponse | null>(initialResults);
  const [isSearching, setIsSearching] = useState(false);

  // 菜单页名索引：后端搜索只覆盖五个业务域，页面名搜不到。
  // 复用 /api/v1/auth/menus 的权限过滤结果（服务端已完成权限码过滤、
  // MSP 门控与父项回填），前端不再二次判定，避免两套权限逻辑漂移。
  const { data: userMenus } = useUserMenusQuery();
  const menuHits = React.useMemo(() => {
    if (!userMenus) return [];
    return flattenMenuItems([...(userMenus.main ?? []), ...(userMenus.admin ?? [])]);
  }, [userMenus]);

  const handleSearch = useCallback(async (value: string) => {
    const keyword = value.trim();
    if (!keyword) {
      setSearchResults(null);
      return;
    }

    setIsSearching(true);
    try {
      const results = await globalSearch(keyword);
      setSearchResults(results);
    } catch (error) {
      console.error('Search failed:', error);
      setSearchResults({ results: [], total: 0 });
    } finally {
      setIsSearching(false);
    }
  }, []);

  // 菜单命中与业务命中分开算：两者的跳转目标不同
  // （菜单跳页面，业务对象跳 /域/详情）。
  const matchedMenus = React.useMemo(
    () => searchMenus(menuHits, searchValue),
    [menuHits, searchValue]
  );
  const businessResults = searchResults?.results ?? [];
  const hasAnyResult = matchedMenus.length > 0 || businessResults.length > 0;

  useEffect(() => {
    if (!open) {
      setSearchValue('');
      setSearchResults(null);
      return;
    }

    setSearchValue(initialKeyword);
    setSearchResults(initialResults);

    if (initialKeyword.trim() && !initialResults) {
      void handleSearch(initialKeyword);
    }
  }, [handleSearch, initialKeyword, initialResults, open]);

  useEffect(() => {
    if (!open) return;

    const focusTimer = window.setTimeout(() => {
      searchInputRef.current?.focus();
    }, 0);

    return () => window.clearTimeout(focusTimer);
  }, [open]);

  // Ctrl+K 快捷键由 Header 单点注册（见 lib/shortcuts/global-search-shortcut.ts）。
  // 此处原有一个「只 preventDefault、不 open」的 window 监听，与 Header 的注册竞争
  // 并吞掉默认行为，已移除（缺陷 O6-B）。

  // 最近访问：弹窗打开且用户还没输入关键词时展示，作为可直接点击的跳转入口。
  // 此前这块区域只写「输入关键词搜索...」，而 RecentVisitTracker 一直在记录却
  // 没有任何消费方——写有读无的闭环缺口。
  const recentVisits = useRecentVisitStore(state => state.visits);
  const showRecent = open && !searchValue.trim() && recentVisits.length > 0;

  const handleItemClick = (item: SearchResult) => {
    const pathMap: Record<string, string> = {
      ticket: 'tickets',
      incident: 'incidents',
      problem: 'problems',
      change: 'changes',
      knowledge: 'knowledge',
    };
    const basePath = pathMap[item.type] || item.type;
    router.push(`/${basePath}/${item.id}`);
    onClose();
  };

  const handleRecentClick = (path: string) => {
    router.push(path);
    onClose();
  };

  // 菜单命中跳转：菜单 path 已是站内路径，直接 push。
  const handleMenuClick = (hit: MenuSearchHit) => {
    router.push(hit.path);
    onClose();
  };

  return (
    <Modal
      title={
        <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
          <Search size={18} style={{ color: DESIGN.colors.accent }} />
          <span>全局搜索</span>
        </div>
      }
      open={open}
      onCancel={onClose}
      footer={null}
      width={560}
      centered
      destroyOnHidden
      focusable={{ focusTriggerAfterClose: false }}
    >
      <div style={{ padding: '0 20px' }}>
        <Input
          ref={searchInputRef}
          className={styles.globalSearchModalInput}
          placeholder='搜索工单、事件...'
          prefix={<Search size={16} style={{ color: DESIGN.colors.textMuted }} />}
          value={searchValue}
          onChange={e => setSearchValue(e.target.value)}
          onPressEnter={() => handleSearch(searchValue)}
          suffix={isSearching ? <Spin size='small' /> : null}
          style={{
            width: '100%',
            height: 40,
            borderRadius: DESIGN.radius.md,
            marginBottom: 16,
          }}
          autoFocus
        />
      </div>

      {hasAnyResult ? (
        <div style={{ padding: '0 20px' }}>
          {matchedMenus.length > 0 && (
            <List
              header={<strong>页面</strong>}
              dataSource={matchedMenus}
              renderItem={(hit: MenuSearchHit) => (
                <List.Item>
                  <List.Item.Meta
                    avatar={<Menu size={16} style={{ color: DESIGN.colors.accent }} />}
                    title={<a onClick={() => handleMenuClick(hit)}>{hit.title}</a>}
                    description={hit.breadcrumb}
                  />
                </List.Item>
              )}
            />
          )}
          {businessResults.length > 0 && (
            <List
              header={<strong>业务数据</strong>}
              dataSource={businessResults}
              renderItem={(item: SearchResult) => (
                <List.Item>
                  <List.Item.Meta
                    avatar={<Ticket size={16} style={{ color: DESIGN.colors.accent }} />}
                    title={<a onClick={() => handleItemClick(item)}>{item.title}</a>}
                    description={item.status}
                  />
                </List.Item>
              )}
            />
          )}
        </div>
      ) : searchResults && !isSearching ? (
        <div style={{ padding: 40, textAlign: 'center', color: DESIGN.colors.textMuted }}>
          未找到结果
        </div>
      ) : showRecent ? (
        <div style={{ padding: '0 20px 12px' }}>
          <List
            header={<strong>最近访问</strong>}
            dataSource={recentVisits}
            renderItem={visit => (
              <List.Item>
                <List.Item.Meta
                  title={<a onClick={() => handleRecentClick(visit.path)}>{visit.title}</a>}
                  description={visit.path}
                />
              </List.Item>
            )}
          />
        </div>
      ) : (
        <div style={{ padding: 40, textAlign: 'center', color: DESIGN.colors.textMuted }}>
          输入关键词搜索...
        </div>
      )}
    </Modal>
  );
};

// 独立的搜索框组件（用于 Header 右侧）
interface SearchInputProps {
  value: string;
  onChange: (value: string) => void;
  onSearch: (value: string) => void;
  onOpen?: () => void;
}

export const SearchInput: React.FC<SearchInputProps> = ({ value, onChange, onSearch, onOpen }) => {
  return (
    <Input
      className={styles.headerSearchInput}
      placeholder='搜索...'
      prefix={<Search size={14} style={{ color: DESIGN.colors.textMuted }} />}
      suffix={
        <kbd
          style={{
            fontSize: 11,
            padding: '1px 5px',
            borderRadius: 3,
            background: DESIGN.colors.bgSubtle,
            border: `1px solid ${DESIGN.colors.border}`,
            color: DESIGN.colors.textMuted,
            lineHeight: 1.4,
          }}
        >
          Ctrl K
        </kbd>
      }
      value={value}
      onChange={e => onChange(e.target.value)}
      onPressEnter={() => onSearch(value)}
      onClick={onOpen}
      style={{
        width: 180,
        height: 32,
        minHeight: 32,
        padding: '0 10px',
        display: 'inline-flex',
        alignItems: 'center',
        borderRadius: DESIGN.radius.md,
        border: `1px solid ${DESIGN.colors.border}`,
        background: DESIGN.colors.bgSubtle,
        fontSize: 13,
      }}
    />
  );
};
