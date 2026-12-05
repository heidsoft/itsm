import { unreadCountAfterMarkRead } from '../unread-count';

describe('unreadCountAfterMarkRead', () => {
  it('未读条目递减一次且不会变成负数', () => {
    expect(unreadCountAfterMarkRead(3, true)).toBe(2);
    expect(unreadCountAfterMarkRead(0, true)).toBe(0);
  });

  it('已读条目不再递减（铃铛与服务端计数保持同源）', () => {
    expect(unreadCountAfterMarkRead(3, false)).toBe(3);
    expect(unreadCountAfterMarkRead(0, false)).toBe(0);
  });
});
