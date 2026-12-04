/**
 * 顶栏铃铛未读数只应在「这条通知此前确实是未读」时递减。
 *
 * 点击抽屉里已经读过的条目仍会调用 markNotificationRead（服务端幂等），
 * 但旧实现无条件 `count - 1`，于是铃铛与服务端 /unread-count 越点越不一致。
 */
export function unreadCountAfterMarkRead(current: number, wasUnread: boolean): number {
  if (!wasUnread) return current;
  return Math.max(0, current - 1);
}
