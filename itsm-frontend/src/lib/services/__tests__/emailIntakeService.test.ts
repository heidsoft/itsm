/**
 * EmailIntakeService 值班确认回执 API 契约（QA-0303 / r81 CI 修复）。
 *
 * r79 在 emailIntakeService.ts 新增三个回执方法（acknowledgements /
 * acknowledgeAcknowledgement / declineAcknowledgement）却未补对应测试，
 * 触发 Source/Test Coverage Guard 红。本文件逐项锁定真实 URL / 动词 / 请求体：
 * 服务端乐观锁要求 ack/decline 必须带 expectedVersion、decline 必须带 reason，
 * 任一项被省略都会被后端 400/409 拒绝——所以这些是判别性断言，不是空壳。
 */
import { emailIntakeService } from '../emailIntakeService';
import { httpClient } from '@/lib/api/http-client';

jest.mock('@/lib/api/http-client', () => ({
  httpClient: {
    get: jest.fn(),
    post: jest.fn(),
    put: jest.fn(),
    delete: jest.fn(),
  },
}));

const mockGet = httpClient.get as jest.Mock;
const mockPost = httpClient.post as jest.Mock;

const ON_CALL = '/api/v1/on-call';

describe('EmailIntakeService 值班确认回执契约', () => {
  beforeEach(() => {
    jest.clearAllMocks();
  });

  describe('acknowledgements', () => {
    it('无参时不发送 status/assigneeId（避免后端收到 status=undefined）', async () => {
      mockGet.mockResolvedValueOnce({ items: [], total: 0 });
      await emailIntakeService.acknowledgements();
      expect(mockGet).toHaveBeenCalledWith(`${ON_CALL}/acknowledgements`, undefined);
    });

    it('按 status 与 assigneeId 过滤，参数原样透传', async () => {
      mockGet.mockResolvedValueOnce({ items: [], total: 0 });
      await emailIntakeService.acknowledgements('pending', 42);
      expect(mockGet).toHaveBeenCalledWith(`${ON_CALL}/acknowledgements`, {
        status: 'pending',
        assigneeId: 42,
      });
    });

    it('assigneeId=0 视为未指定（后端把 0 当「全部」）', async () => {
      mockGet.mockResolvedValueOnce({ items: [], total: 0 });
      await emailIntakeService.acknowledgements(undefined, 0);
      expect(mockGet).toHaveBeenCalledWith(`${ON_CALL}/acknowledgements`, undefined);
    });
  });

  describe('acknowledgeAcknowledgement', () => {
    it('POST /:id/ack 且请求体必须带 expectedVersion', async () => {
      const ack = { id: 7, status: 'acknowledged', version: 2 };
      mockPost.mockResolvedValueOnce(ack);
      await expect(emailIntakeService.acknowledgeAcknowledgement(7, 1)).resolves.toEqual(ack);
      expect(mockPost).toHaveBeenCalledWith(`${ON_CALL}/acknowledgements/7/ack`, {
        expectedVersion: 1,
      });
    });
  });

  describe('declineAcknowledgement', () => {
    it('POST /:id/decline 且请求体必须带 expectedVersion 与 reason', async () => {
      const ack = { id: 9, status: 'declined', version: 2 };
      mockPost.mockResolvedValueOnce(ack);
      await expect(
        emailIntakeService.declineAcknowledgement(9, 1, '已转他人处理')
      ).resolves.toEqual(ack);
      expect(mockPost).toHaveBeenCalledWith(`${ON_CALL}/acknowledgements/9/decline`, {
        expectedVersion: 1,
        reason: '已转他人处理',
      });
    });
  });
});
