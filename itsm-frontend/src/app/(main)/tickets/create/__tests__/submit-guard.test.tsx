import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { App } from 'antd';
import { httpClient } from '@/lib/api/http-client';
import { CMDBApi } from '@/lib/api/cmdb-api';
import { TicketCategoryApi } from '@/lib/api/ticket-category-api';
import { TicketTypeApi } from '@/lib/api/ticketTypeApi';
import { TicketApi } from '@/lib/api/ticket-api';
import CreateTicketPage from '../page';

jest.mock('next/navigation', () => {
  const searchParams = new URLSearchParams();
  return {
    useRouter: () => ({ push: jest.fn(), replace: jest.fn(), back: jest.fn() }),
    useSearchParams: () => searchParams,
  };
});

jest.mock('@/lib/api/ticketTypeApi', () => ({ TicketTypeApi: { list: jest.fn() } }));
jest.mock('@/lib/api/cmdb-api', () => ({ CMDBApi: { getAllCIs: jest.fn() } }));
jest.mock('@/lib/api/ticket-category-api', () => ({ TicketCategoryApi: { getCategories: jest.fn() } }));
jest.mock('@/lib/api/ticket-api', () => ({ TicketApi: { createTicket: jest.fn() } }));
jest.mock('@/lib/api/http-client', () => ({
  ...jest.requireActual('@/lib/api/http-client'),
  httpClient: { get: jest.fn(), post: jest.fn() },
}));

const mockedCategoryApi = TicketCategoryApi as jest.Mocked<typeof TicketCategoryApi>;
const mockedTypeApi = TicketTypeApi as jest.Mocked<typeof TicketTypeApi>;
const mockedHttp = httpClient as jest.Mocked<typeof httpClient>;
const mockedCmdb = CMDBApi as jest.Mocked<typeof CMDBApi>;
const mockedCreate = TicketApi.createTicket as jest.MockedFunction<typeof TicketApi.createTicket>;

function renderPage() {
  return render(
    <App>
      <CreateTicketPage />
    </App>,
  );
}

async function fillRequiredFields() {
  await userEvent.type(screen.getByTestId('ticket-title-input'), 'VPN 无法连接');
  await userEvent.type(
    screen.getByTestId('ticket-description-input'),
    '上海办公室全员无法连接 VPN，影响远程办公，请尽快排查。',
  );
}

describe('CreateTicketPage 提交双击幂等守卫', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    mockedTypeApi.list.mockResolvedValue({ items: [] } as never);
    mockedCmdb.getAllCIs.mockResolvedValue([] as never);
    mockedCategoryApi.getCategories.mockResolvedValue({ items: [] } as never);
    mockedHttp.get.mockImplementation((url: string) =>
      Promise.resolve(url.includes('/users') ? { items: [] } : []),
    );
    // 慢速创建：放大双击竞态窗口，确保两次点击都能在第一次 resolve 前进入 handler。
    mockedCreate.mockImplementation(
      () => new Promise((resolve) => setTimeout(() => resolve({ id: 1 } as never), 300)),
    );
  });

  it('双击「创建工单」只落一笔，不产生重复工单', async () => {
    renderPage();
    await fillRequiredFields();

    const submit = screen.getByTestId('ticket-submit-button');
    // dblclick 在同一事件循环内派发两次 click，正是 P0 双击场景。
    await userEvent.click(submit);
    await userEvent.click(submit);

    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1));
    // 等待在途请求结束，确认没有第二次延迟触发。
    await new Promise((r) => setTimeout(r, 500));
    expect(mockedCreate).toHaveBeenCalledTimes(1);
  });

  it('创建失败后允许再次提交（守卫正确复位，不把用户锁死）', async () => {
    mockedCreate
      .mockRejectedValueOnce(new Error('后端故障') as never)
      .mockResolvedValueOnce({ id: 2 } as never);

    renderPage();
    await fillRequiredFields();

    const submit = screen.getByTestId('ticket-submit-button');
    await userEvent.click(submit);
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(1));

    // 第一次失败后守卫必须复位，用户重试应真正发起第二次请求。
    await userEvent.click(submit);
    await waitFor(() => expect(mockedCreate).toHaveBeenCalledTimes(2));
  });

  it('必填校验失败后补填再提交应成功（校验失败分支必须复位守卫）', async () => {
    mockedCreate.mockResolvedValueOnce({ id: 3 } as never);

    renderPage();

    const submit = screen.getByTestId('ticket-submit-button');
    // 第一次提交：description 留空 → validateFields 抛 errorFields → 走校验失败分支。
    await userEvent.type(screen.getByTestId('ticket-title-input'), 'VPN 无法连接');
    await userEvent.click(submit);
    await waitFor(() => expect(mockedCreate).not.toHaveBeenCalled());

    // 用户补填漏掉的必填项后重试：守卫必须已复位，请求必须真正发出。
    // 若校验失败分支忘记复位 submittingRef，这次点击会被闸门静默吞掉（P0：表单永久锁死）。
    await userEvent.type(
      screen.getByTestId('ticket-description-input'),
      '上海办公室全员无法连接 VPN，影响远程办公，请尽快排查。',
    );
    await userEvent.click(submit);
    await waitFor(
      () => expect(mockedCreate).toHaveBeenCalledTimes(1),
      { timeout: 3000 },
    );
  });
});
