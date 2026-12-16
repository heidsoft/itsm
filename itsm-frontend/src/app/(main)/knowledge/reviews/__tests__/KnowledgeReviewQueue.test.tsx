import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@/lib/test-utils';
import { KnowledgeBaseApi } from '@/lib/api/knowledge-base-api';
import { ApiRequestError } from '@/lib/api/http-client';
import KnowledgeReviewListPage from '../page';

jest.mock('next/navigation', () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
}));
jest.mock('@/lib/store/auth-store', () => ({
  useAuthStore: () => ({ currentTenant: { id: 7 }, user: { id: 3 } }),
}));
const mockWrite = jest.fn();
jest.mock('@/lib/hooks/use-permissions', () => ({
  usePermissions: () => ({ hasPermission: mockWrite }),
}));
jest.mock('@/components/layout/PageContainer', () => ({
  PageContainer: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}));
jest.mock('@/lib/api/knowledge-base-api', () => ({
  KnowledgeBaseApi: { getArticles: jest.fn(), approveReview: jest.fn(), rejectReview: jest.fn() },
}));

const list = KnowledgeBaseApi.getArticles as jest.Mock;
const approve = KnowledgeBaseApi.approveReview as jest.Mock;
const reject = KnowledgeBaseApi.rejectReview as jest.Mock;
const item = {
  id: 15,
  title: '连接池恢复步骤',
  content: '完整正文',
  author: '作者甲',
  reviewStatus: 'under_review',
  isAuthor: false,
  updatedAt: '2026-12-16T10:30:00.123456Z',
};

beforeEach(() => {
  window.history.replaceState(null, '', '/knowledge/reviews');
  list.mockReset().mockResolvedValue({ items: [item], total: 21 });
  mockWrite.mockReturnValue(true);
  approve.mockReset();
  reject.mockReset();
});

it('按评审阶段向服务端请求当前页，显示全量总数和真实作者', async () => {
  window.history.replaceState(null, '', '?page=2&pageSize=10');
  render(<KnowledgeReviewListPage />);
  expect(await screen.findByText('作者甲')).toBeVisible();
  expect(list).toHaveBeenCalledWith({ page: 2, pageSize: 10, reviewStatus: 'under_review' });
  expect(screen.getByText('共 21 条记录')).toBeVisible();
});

it.each([
  [true, true],
  [false, false],
])('作者或只读用户无审批操作 author=%s write=%s', async (isAuthor, write) => {
  mockWrite.mockReturnValue(write);
  list.mockResolvedValue({ items: [{ ...item, isAuthor }], total: 1 });
  render(<KnowledgeReviewListPage />);
  await screen.findByText(item.title);
  expect(screen.queryByText('批准')).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: /查\s*看/ }));
  expect(await screen.findByRole('dialog')).toBeInTheDocument();
  expect(screen.queryByText('批准发布')).toBeNull();
});

it('双击批准只提交一次原始版本，成功后刷新待审队列', async () => {
  approve.mockResolvedValue({});
  list
    .mockResolvedValueOnce({ items: [item], total: 1 })
    .mockResolvedValue({ items: [], total: 0 });
  render(<KnowledgeReviewListPage />);
  fireEvent.click(await screen.findByRole('button', { name: /批\s*准/ }));
  const dialog = within(await screen.findByRole('dialog'));
  const submit = dialog.getByRole('button', { name: /批\s*准/ });
  fireEvent.click(submit);
  fireEvent.click(submit);
  await screen.findByText('暂没有待审核的文章');
  expect(approve).toHaveBeenCalledTimes(1);
  expect(approve).toHaveBeenCalledWith('15', undefined, item.updatedAt);
});

it('驳回必须填写理由，服务失败时保留意见', async () => {
  reject.mockRejectedValue(new ApiRequestError('不可用', 503));
  render(<KnowledgeReviewListPage />);
  fireEvent.click(await screen.findByRole('button', { name: /拒\s*绝/ }));
  const dialog = within(await screen.findByRole('dialog'));
  const submit = dialog.getByRole('button', { name: /拒\s*绝/ });
  fireEvent.click(submit);
  expect(reject).not.toHaveBeenCalled();
  fireEvent.change(dialog.getByRole('textbox'), { target: { value: ' 补充验证步骤 ' } });
  fireEvent.click(submit);
  await waitFor(() => expect(reject).toHaveBeenCalledWith('15', '补充验证步骤', item.updatedAt));
  await screen.findByText(/意见已保留/);
  expect(dialog.getByRole('textbox')).toHaveValue(' 补充验证步骤 ');
});

it('读取出错可刷新，不能显示空队列', async () => {
  list.mockRejectedValueOnce(new ApiRequestError('不可用', 503));
  render(<KnowledgeReviewListPage />);
  await screen.findByText(/无法读取评审列表/);
  expect(screen.queryByText('暂没有待审核的文章')).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: /刷\s*新/ }));
  expect(await screen.findByText(item.title)).toBeVisible();
});
