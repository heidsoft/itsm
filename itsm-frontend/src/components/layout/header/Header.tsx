'use client';

import React, { useState, useEffect, useCallback, useRef } from 'react';
import { Layout, Button, Tooltip, Badge, Dropdown, message, Breadcrumb } from 'antd';
import { PanelLeftClose, PanelLeftOpen, Bell, Bot, Globe, Home, Moon, Sun } from 'lucide-react';
import { useTheme } from '@/lib/design-system/theme';
import { useRouter, usePathname } from 'next/navigation';
import { useAuthStore, useAuthStoreHydration } from '@/lib/store/auth-store';
import { PERM } from '@/lib/permissions';
import { AuthService } from '@/lib/services/auth-service';
import { DESIGN } from '@/design-system/tokens';
import { useI18n } from '@/lib/i18n';
import {
  TicketNotificationApi,
  toTicketNotification,
  type TicketNotification,
  type UserNotification,
} from '@/lib/api/ticket-notification-api';
import type { GlobalSearchResponse } from '@/lib/api/global-search-api';
import { notificationWS } from '@/lib/services/notification-ws';
import { unreadCountAfterMarkRead } from '@/lib/notifications/unread-count';
import { isGlobalSearchShortcut } from '@/lib/shortcuts/global-search-shortcut';
import { UserMenuDropdown } from './UserMenuDropdown';
import { NotificationDrawer } from './NotificationDrawer';
import { GlobalSearch, SearchInput } from './GlobalSearch';
import { buildBreadcrumb, useBuildBreadcrumb } from './breadcrumb-utils';
import { useCapabilities } from '@/lib/hooks/useCapabilities';
import { AI_ASSISTANT_PATH, shouldShowAIAssistant } from './ai-assistant-visibility';
import styles from './Header.module.css';

const { Header: AntHeader } = Layout;

// 常量定义
const NOTIFICATION_REFRESH_INTERVAL_MS = 30000; // 30秒
const NOTIFICATION_PAGE_SIZE = 10;

interface HeaderProps {
  collapsed: boolean;
  onCollapse: (collapsed: boolean) => void;
  title?: string;
  breadcrumb?: Array<{ title: string; href?: string }>;
  showBackButton?: boolean;
  extra?: React.ReactNode;
  showBreadcrumb?: boolean;
}

export const Header: React.FC<HeaderProps> = ({
  collapsed,
  onCollapse,
  breadcrumb,
  showBreadcrumb = false,
}) => {
  const router = useRouter();
  const pathname = usePathname();
  const { user, hasPermission, isAdmin } = useAuthStore();
  const { isDark, toggleTheme } = useTheme();
  const { language, changeLanguage } = useI18n();
  useAuthStoreHydration();

  // 顶栏「AI 助手」与侧栏 AI 能力页统一受 ai capability 门控（统一可见性）：
  // 权限码管「这个人能不能用」，capability 管「这个部署形态有没有」，两者取交集。
  // 能力矩阵加载中按 fail-closed 隐藏，避免先闪一下再消失。
  const { capabilities, isLoading: capabilitiesLoading } = useCapabilities();
  const showAIAssistant = shouldShowAIAssistant({
    capabilities,
    capabilitiesLoading,
    permissionGranted: hasPermission(PERM.ai.read) || isAdmin(),
  });

  // 动态菜单驱动的面包屑：与 Sidebar 共享 useUserMenusQuery 缓存，
  // 未传入自定义 breadcrumb 时优先用 hook 版（带菜单 label），失败时回退到 segment 兜底
  const dynamicBreadcrumb = useBuildBreadcrumb(pathname || '');

  // UI 状态
  const [notificationsOpen, setNotificationsOpen] = useState(false);
  const [userMenuOpen, setUserMenuOpen] = useState(false);
  const [searchModalVisible, setSearchModalVisible] = useState(false);
  const [searchValue, setSearchValue] = useState('');
  const [searchResults, setSearchResults] = useState<GlobalSearchResponse | null>(null);
  const [isClient, setIsClient] = useState(false);
  const suppressSearchOpenRef = useRef(false);

  // 通知状态
  const [notifications, setNotifications] = useState<TicketNotification[]>([]);
  const [notificationsLoading, setNotificationsLoading] = useState(false);
  // badge 计数使用服务端权威值（/unread-count），而非当前页列表推导，
  // 避免只统计本页导致的计数偏差
  const [unreadCount, setUnreadCount] = useState(0);

  useEffect(() => {
    setIsClient(true);
  }, []);

  // 加载通知
  const loadNotifications = useCallback(async () => {
    if (!user?.id) return;
    setNotificationsLoading(true);
    try {
      const [response, unread] = await Promise.all([
        TicketNotificationApi.getUserNotifications({
          page: 1,
          pageSize: NOTIFICATION_PAGE_SIZE,
        }),
        TicketNotificationApi.getUnreadCount().catch(() => null),
      ]);
      setNotifications(response.items.map(toTicketNotification));
      if (unread && typeof unread.count === 'number') setUnreadCount(unread.count);
    } catch (error) {
      console.error('Failed to load notifications:', error);
    } finally {
      setNotificationsLoading(false);
    }
  }, [user?.id]);

  // 初始化通知和WebSocket
  // 凭证只在 httpOnly cookie 里，会话端点确认后（user.id 存在）即可直接发起请求
  useEffect(() => {
    if (user?.id) {
      loadNotifications();
      notificationWS.acquire(user.id).catch(() => {
        // WebSocket server not available, ignore silently
      });

      const unsubscribe = notificationWS.onNotification((notification: UserNotification) => {
        const normalized = toTicketNotification(notification);
        setNotifications(prev => [normalized, ...prev]);
        if (!notification.read) setUnreadCount(prev => prev + 1);
        message.info(normalized.content);
      });

      return () => {
        unsubscribe();
        notificationWS.release();
      };
    }
  }, [user?.id, loadNotifications]);

  // 定期刷新通知
  useEffect(() => {
    if (!user?.id) return;
    const interval = setInterval(loadNotifications, NOTIFICATION_REFRESH_INTERVAL_MS);
    return () => clearInterval(interval);
  }, [user?.id, loadNotifications]);

  // Ctrl+K 快捷键打开全局搜索。
  // 单点注册：这是全站唯一打开搜索弹窗的入口（GlobalShortcutProvider 与
  // GlobalSearch 内的重复监听已移除，见缺陷 O6-B）。判定走共享函数，
  // 大小写归一化，Shift+K / CapsLock 也能命中。
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (isGlobalSearchShortcut(e)) {
        e.preventDefault();
        setSearchModalVisible(true);
      }
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, []);

  // 登出处理
  const handleLogout = () => {
    AuthService.logout(); // calls backend to clear httpOnly cookies + clears store
    // Use hard navigation to ensure middleware re-checks auth state
    window.location.href = '/login';
  };

  // 搜索处理
  const handleSearch = async (value: string) => {
    const keyword = value.trim();
    if (keyword) {
      setSearchValue(keyword);
      setSearchResults(null);
      setSearchModalVisible(true);
    }
  };

  const handleOpenSearch = () => {
    if (suppressSearchOpenRef.current) return;
    setSearchModalVisible(true);
  };

  const handleCloseSearch = () => {
    suppressSearchOpenRef.current = true;
    setSearchModalVisible(false);

    window.setTimeout(() => {
      suppressSearchOpenRef.current = false;
    }, 1500);
  };

  // 标记已读：服务端幂等，但铃铛只能在「此前确实未读」时递减。
  // 抽屉里点击已读条目仍会重新确认一次，却不再把服务端权威计数越点越小。
  const markAsRead = useCallback(async (id: number) => {
    const wasUnread = notifications.find(n => n.id === id)?.status !== 'read';
    try {
      await TicketNotificationApi.markNotificationRead(id);
      setNotifications(prev =>
        prev.map(n => (n.id === id ? { ...n, status: 'read' as const } : n))
      );
      setUnreadCount(prev => unreadCountAfterMarkRead(prev, wasUnread));
    } catch (error) {
      console.error('Failed to mark notification as read:', error);
    }
  }, [notifications]);

  const markAllAsRead = useCallback(async () => {
    try {
      await TicketNotificationApi.markAllNotificationsRead();
      setNotifications(prev => prev.map(n => ({ ...n, status: 'read' as const })));
      setUnreadCount(0);
    } catch (error) {
      console.error('Failed to mark all notifications as read:', error);
    }
  }, []);

  // 语言切换菜单
  const languageItems = [
    {
      key: 'zh-CN',
      label: (
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span style={{ fontSize: 14 }}>中</span>
          <span>中文</span>
          {language === 'zh-CN' && <span style={{ color: DESIGN.colors.accent }}>✓</span>}
        </div>
      ),
      onClick: () => changeLanguage('zh-CN'),
    },
    {
      key: 'en-US',
      label: (
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span style={{ fontSize: 14 }}>En</span>
          <span>English</span>
          {language === 'en-US' && <span style={{ color: DESIGN.colors.accent }}>✓</span>}
        </div>
      ),
      onClick: () => changeLanguage('en-US'),
    },
  ];

  return (
    <AntHeader className={styles.header} style={{ background: DESIGN.colors.surface }}>
      {/* 主行：面包屑/收缩按钮 + 右侧工具 */}
      <div className={styles.mainRow}>
        {/* 左侧：收缩按钮 + 面包屑 */}
        <div className={styles.left}>
          <Button
            type="text"
            icon={collapsed ? <PanelLeftOpen size={18} /> : <PanelLeftClose size={18} />}
            onClick={() => onCollapse(!collapsed)}
            aria-label={collapsed ? '展开侧边栏' : '收起侧边栏'}
            title={collapsed ? '展开侧边栏' : '收起侧边栏'}
            className={styles.collapseButton}
            style={{
              width: 36,
              height: 36,
              borderRadius: DESIGN.radius.md,
              flexShrink: 0,
            }}
          />
          {showBreadcrumb && (() => {
            const items = breadcrumb || (dynamicBreadcrumb.length > 1 ? dynamicBreadcrumb : buildBreadcrumb(pathname || ''));
            // Hide breadcrumb on root/dashboard (single item with no navigation value)
            if (items.length <= 1 && (pathname === '/' || pathname === '/dashboard')) return null;
            return (
              <div className={styles.breadcrumb} role="navigation" aria-label="面包屑导航">
                <Breadcrumb items={items} separator="/" />
              </div>
            );
          })()}
        </div>

        {/* 右侧 */}
        <div className={styles.right}>
          {/* 搜索 */}
          <SearchInput
            value={searchValue}
            onChange={value => {
              setSearchValue(value);
              setSearchResults(null);
            }}
            onSearch={handleSearch}
            onOpen={handleOpenSearch}
          />

          {/* AI 助手入口：权限码与 ai capability 双重门控，与侧栏 AI 页同一可见性口径 */}
          {showAIAssistant ? (
            <Tooltip title="AI 助手">
              <Button
                type="text"
                className={styles.actionButton}
                onClick={() => router.push(AI_ASSISTANT_PATH)}
                aria-label="AI 助手"
                title="AI 助手"
              >
                <Bot size={18} />
              </Button>
            </Tooltip>
          ) : null}

          {/* 通知 */}
          <Tooltip title="通知中心">
            <Badge count={unreadCount} size="small" offset={[-2, 2]}>
              <Button
                type="text"
                className={`${styles.actionButton} ${styles.notificationButton}${notificationsOpen ? ` ${styles.active}` : ''}`}
                onClick={() => setNotificationsOpen(true)}
                aria-label="通知中心"
                title="通知中心"
              >
                <Bell size={18} />
              </Button>
            </Badge>
          </Tooltip>

          {/* 主题切换 */}
          <Tooltip title={isDark ? '切换到亮色' : '切换到暗色'}>
            <Button
              type="text"
              className={styles.actionButton}
              onClick={toggleTheme}
              aria-label={isDark ? '切换到亮色' : '切换到暗色'}
              title={isDark ? '切换到亮色' : '切换到暗色'}
            >
              {isDark ? <Sun size={18} /> : <Moon size={18} />}
            </Button>
          </Tooltip>

          {/* 语言切换 */}
          <Dropdown menu={{ items: languageItems }} placement="bottomRight" trigger={['click']}>
            <Tooltip title={language === 'zh-CN' ? '切换语言' : 'Switch Language'}>
              <Button
                type="text"
                className={styles.actionButton}
                aria-label={language === 'zh-CN' ? '切换语言' : 'Switch Language'}
                title={language === 'zh-CN' ? '切换语言' : 'Switch Language'}
              >
                <Globe size={18} />
              </Button>
            </Tooltip>
          </Dropdown>

          {/* 用户菜单 */}
          {isClient && (
            <UserMenuDropdown
              open={userMenuOpen}
              onOpenChange={setUserMenuOpen}
              onLogout={handleLogout}
            />
          )}
        </div>
      </div>

      {/* 通知抽屉 */}
      <NotificationDrawer
        open={notificationsOpen}
        onClose={() => setNotificationsOpen(false)}
        notifications={notifications}
        unreadCount={unreadCount}
        onMarkAsRead={markAsRead}
        onMarkAllAsRead={markAllAsRead}
        onViewAll={() => {
          setNotificationsOpen(false);
          router.push('/notifications');
        }}
        loading={notificationsLoading}
      />

      {/* 全局搜索 */}
      <GlobalSearch
        open={searchModalVisible}
        onClose={handleCloseSearch}
        initialKeyword={searchValue}
        initialResults={searchResults}
      />
    </AntHeader>
  );
};
