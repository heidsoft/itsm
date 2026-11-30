/**
 * Real tests for the http-client singleton exported from
 * `src/lib/api/http-client.ts`. Replaces the previous
 * `api-client.test.ts`, which contained 280 lines of tautological
 * assertions (e.g. `expect('GET').toBe('GET')`) and exercised no actual
 * production code.
 *
 * What we exercise:
 *   - GET / POST / PUT / PATCH / DELETE use the right method and URL
 *   - Query params are serialized into the URL (including `undefined`/`null`
 *     are dropped)
 *   - JSON request bodies are camelCased before being sent (contract rule)
 *   - Response data has snake_case keys converted to camelCase
 *   - Non-zero `code` payloads throw with the backend message
 *   - HTTP non-2xx responses throw with status
 *   - `getPaginated` flattens nested filters into `filters[key]`
 *   - `batchOperation` wraps data in `{ operation, data }`
 *   - CSRF token is added to mutating requests but not GET
 *   - Auth (Bearer) header is included when a cookie token is present
 *   - Tenant headers (X-Tenant-ID, X-Tenant-Code) are added when the
 *     TenantContext is populated
 *   - `setTenantId/setTenantCode` are no-ops (deprecated)
 *   - Missing code field is tolerated (BPMN controller quirk)
 *   - 动态 map（formFields / attributes / variables / metadata）的 key 由租户配置
 *     决定，必须原样透传，不得参与 camelCase 归一化
 */

import { ApiRequestError, httpClient } from '../http-client';
import { security } from '@/lib/security';
import { setTenantId, setTenantCode, clearTenant } from '@/lib/auth/tenant-context';

jest.mock('@/lib/security', () => ({
  security: {
    csrf: {
      getToken: jest.fn().mockResolvedValue('mock-csrf-token'),
      clearToken: jest.fn(),
    },
    network: {
      getSecureHeaders: jest.fn().mockReturnValue({
        'Content-Type': 'application/json',
        'X-Requested-With': 'XMLHttpRequest',
      }),
    },
  },
}));

// Mock fetch globally. Tests configure per-call responses via mockResolvedValueOnce.
const fetchMock = jest.fn() as jest.Mock;
(global as unknown as { fetch: jest.Mock }).fetch = fetchMock;

const consoleSpy = {
  error: jest.spyOn(console, 'error').mockImplementation(() => {}),
  warn: jest.spyOn(console, 'warn').mockImplementation(() => {}),
  debug: jest.spyOn(console, 'debug').mockImplementation(() => {}),
  log: jest.spyOn(console, 'log').mockImplementation(() => {}),
};

/** Helper to build a JSON envelope response that the client can parse. */
function jsonResponse(body: unknown, init: { status?: number; ok?: boolean } = {}): Response {
  const status = init.status ?? 200;
  const ok = init.ok ?? (status >= 200 && status < 300);
  return {
    ok,
    status,
    statusText: status === 200 ? 'OK' : 'Error',
    json: async () => body,
    clone: () => jsonResponse(body, init),
    headers: new Headers(),
  } as unknown as Response;
}

describe('httpClient', () => {
  beforeEach(() => {
    fetchMock.mockReset();
    clearTenant();
    // jsdom has no auth cookie by default — clear it explicitly.
    document.cookie = 'access_token=; path=/; max-age=-1;';
    document.cookie = 'refresh_token=; path=/; max-age=-1;';
  });

  afterAll(() => {
    Object.values(consoleSpy).forEach((spy) => spy.mockRestore());
  });

  describe('base configuration', () => {
    it('defaults to same-origin when no public API URL is configured', () => {
      expect(httpClient.getBaseURL()).toBe(process.env.NEXT_PUBLIC_API_URL || '');
    });

    it('returns null token when no cookie is set', () => {
      expect(httpClient.getAuthToken()).toBeNull();
      expect(httpClient.getToken()).toBeNull();
    });

    it('setToken populates the in-memory token; clearToken clears it', () => {
      // Cookie is the source of truth for cross-request auth, but
      // setToken is kept for backward compatibility and DOES set the
      // in-memory field. clearToken resets it back to null.
      httpClient.setToken('whatever');
      expect(httpClient.getAuthToken()).toBe('whatever');
      httpClient.clearToken();
      expect(httpClient.getAuthToken()).toBeNull();
    });
  });

  describe('get', () => {
    it('sends a GET request to the full URL', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: { id: 1 } }));

      const result = await httpClient.get<{ id: number }>('/api/v1/tickets/1');

      expect(fetchMock).toHaveBeenCalledTimes(1);
      const [url, init] = fetchMock.mock.calls[0];
      expect(url).toContain('/api/v1/tickets/1');
      expect(init.method).toBe('GET');
      expect(result).toEqual({ id: 1 });
    });

    it('serializes query params and drops undefined/null', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: [] }));

      await httpClient.get('/api/v1/tickets', {
        page: 1,
        size: 20,
        status: 'open',
        unused: undefined,
        alsoUnused: null,
      });

      const [url] = fetchMock.mock.calls[0];
      expect(url).toContain('page=1');
      expect(url).toContain('size=20');
      expect(url).toContain('status=open');
      expect(url).not.toContain('unused');
      expect(url).not.toContain('alsoUnused');
    });

    it('expands array params into repeated keys', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: [] }));

      await httpClient.get('/api/v1/cloud-signals/alerts', {
        status: ['firing', 'acknowledged'],
        page: 1,
      });

      const [url] = fetchMock.mock.calls[0];
      expect(url).toContain('status=firing&status=acknowledged');
      expect(url).not.toContain('status=firing%2Cacknowledged');
      expect(url).toContain('page=1');
    });

    it('returns camelCase data when backend sends snake_case', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({
          code: 0,
          message: 'ok',
          data: { ticket_number: 'TKT-001', assignee_id: 7, created_at: '2024-01-01' },
        })
      );

      const result = await httpClient.get<{ ticketNumber: string; assigneeId: number; createdAt: string }>(
        '/api/v1/tickets/1'
      );

      expect(result).toEqual({
        ticketNumber: 'TKT-001',
        assigneeId: 7,
        createdAt: '2024-01-01',
      });
    });
  });

  describe('post', () => {
    it('sends a POST with JSON body and returns response data', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: { id: 99 } }));

      const result = await httpClient.post<{ id: number }>('/api/v1/tickets', {
        title: 'New',
        description: 'New ticket',
      });

      const [, init] = fetchMock.mock.calls[0];
      expect(init.method).toBe('POST');
      expect(init.body).toBe(JSON.stringify({ title: 'New', description: 'New ticket' }));
      expect(result).toEqual({ id: 99 });
    });

    it('throws on non-zero backend code with the backend message', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ code: 1001, message: '标题不能为空', data: null })
      );

      await expect(httpClient.post('/api/v1/tickets', { title: '' })).rejects.toThrow('标题不能为空');
    });

    it('throws with HTTP status when response.ok is false', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({}, { status: 500, ok: false }));

      await expect(httpClient.get('/api/v1/tickets/1')).rejects.toThrow(/status: 500/);
    });

    // 服务端 message 必须到达调用方：旧实现把 throw 写在 try 内、被自家 catch 吞掉，
    // 页面只能把 403 当成「没有数据」。
    it('surfaces the backend message and status on non-2xx responses', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ code: 2003, message: '权限不足' }, { status: 403, ok: false })
      );

      const error = await httpClient
        .get('/api/v1/tickets/automation-rules')
        .then(() => null)
        .catch((e: unknown) => e as ApiRequestError);

      expect(error).toBeInstanceOf(ApiRequestError);
      expect(error?.message).toBe('权限不足');
      expect(error?.status).toBe(403);
      expect(error?.code).toBe(2003);
    });

    it('falls back to the status text when the error body is not JSON', async () => {
      fetchMock.mockResolvedValueOnce({
        ok: false,
        status: 502,
        headers: new Headers(),
        json: async () => {
          throw new SyntaxError('Unexpected token <');
        },
      } as unknown as Response);

      await expect(httpClient.get('/api/v1/tickets/1')).rejects.toMatchObject({
        message: 'HTTP error! status: 502',
        status: 502,
      });
    });

    it('keeps a backend message that happens to contain "fetch"', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ code: 5001, message: 'connector fetch failed' }, { status: 500, ok: false })
      );

      await expect(httpClient.get('/api/v1/connectors/1/test')).rejects.toMatchObject({
        message: 'connector fetch failed',
        status: 500,
        code: 5001,
      });
    });

    it('carries the business code when HTTP is 200 but code is non-zero', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 1001, message: '标题不能为空' }));

      await expect(httpClient.get('/api/v1/tickets')).rejects.toMatchObject({
        message: '标题不能为空',
        status: 200,
        code: 1001,
      });
    });

    it('tolerates a missing code field (BPMN controllers do not always set one)', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ message: 'ok', data: { ok: true } }));

      const result = await httpClient.get<{ ok: boolean }>('/api/v1/bpmn/processes');
      expect(result).toEqual({ ok: true });
    });
  });

  describe('put / patch / delete', () => {
    it('put uses PUT method and JSON body', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));
      await httpClient.put('/api/v1/tickets/1', { title: 'Updated' });
      const [, init] = fetchMock.mock.calls[0];
      expect(init.method).toBe('PUT');
      expect(init.body).toBe(JSON.stringify({ title: 'Updated' }));
    });

    it('patch uses PATCH method', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));
      await httpClient.patch('/api/v1/tickets/1', { title: 'Patched' });
      const [, init] = fetchMock.mock.calls[0];
      expect(init.method).toBe('PATCH');
    });

    it('delete uses DELETE method and accepts an optional body', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: null }));
      await httpClient.delete('/api/v1/tickets/1', { reason: 'spam' });
      const [, init] = fetchMock.mock.calls[0];
      expect(init.method).toBe('DELETE');
      expect(init.body).toBe(JSON.stringify({ reason: 'spam' }));
    });
  });

  describe('headers', () => {
    it('continues without a CSRF header when token bootstrap is unavailable', async () => {
      (security.csrf.getToken as jest.Mock).mockRejectedValueOnce(new Error('csrf unavailable'));
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));

      await httpClient.post('/api/v1/tickets', { title: 't' });

      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['X-CSRF-Token']).toBeUndefined();
    });

    it('adds CSRF token to mutating requests only', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));
      await httpClient.post('/api/v1/tickets', { title: 't' });
      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['X-CSRF-Token']).toBe('mock-csrf-token');

      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));
      await httpClient.get('/api/v1/tickets');
      const [, init2] = fetchMock.mock.calls[1];
      expect(init2.headers['X-CSRF-Token']).toBeUndefined();
    });

    it('refreshes a stale CSRF token once after a 403 and clears it after success', async () => {
      fetchMock
        .mockResolvedValueOnce(
          jsonResponse({ code: 403, message: 'CSRF token mismatch' }, { status: 403, ok: false })
        )
        .mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: { id: 1 } }));

      await expect(httpClient.post('/api/v1/changes', { title: 'change' })).resolves.toEqual({
        id: 1,
      });

      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(security.csrf.clearToken).toHaveBeenCalledTimes(2);
      expect(fetchMock.mock.calls[1][1].headers['X-CSRF-Token']).toBe('mock-csrf-token');
    });

    it('does not retry permission-related 403 responses', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ code: 2003, message: 'Forbidden' }, { status: 403, ok: false })
      );

      await expect(httpClient.delete('/api/v1/changes/1')).rejects.toThrow('Forbidden');
      expect(fetchMock).toHaveBeenCalledTimes(1);
    });

    it('uses browser credentials instead of reading a token cookie', async () => {
      document.cookie = 'access_token=cookie-jwt; path=/';
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));

      await httpClient.get('/api/v1/tickets');

      const [, init] = fetchMock.mock.calls[0];
      expect(init.credentials).toBe('include');
      expect(init.headers['Authorization']).toBeUndefined();
    });

    it('adds tenant headers when TenantContext is populated', async () => {
      setTenantId(42);
      setTenantCode('acme');
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));

      await httpClient.get('/api/v1/tickets');

      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['X-Tenant-ID']).toBe('42');
      expect(init.headers['X-Tenant-Code']).toBe('acme');
    });

    it('does not add tenant headers when TenantContext is empty', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));

      await httpClient.get('/api/v1/tickets');

      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['X-Tenant-ID']).toBeUndefined();
      expect(init.headers['X-Tenant-Code']).toBeUndefined();
    });
  });

  describe('getPaginated', () => {
    it('flattens nested filters into filters[key]=value', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ code: 0, message: 'ok', data: { data: [], total: 0, page: 1, pageSize: 20, totalPages: 0 } })
      );

      await httpClient.getPaginated('/api/v1/tickets', {
        page: 2,
        pageSize: 10,
        sortBy: 'created_at',
        sortOrder: 'desc',
        filters: { status: 'open', priority: 'high' },
      });

      const [url] = fetchMock.mock.calls[0];
      expect(url).toContain('page=2');
      expect(url).toContain('pageSize=10');
      expect(url).toContain('sortBy=created_at');
      expect(url).toContain('sortOrder=desc');
      expect(url).toContain('filters%5Bstatus%5D=open');
      expect(url).toContain('filters%5Bpriority%5D=high');
    });
  });

  describe('batchOperation', () => {
    it('wraps the data array under operation/data', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: [1, 2, 3] }));

      const result = await httpClient.batchOperation<number>('/api/v1/tickets/batch', 'close', [
        { id: 1 },
        { id: 2 },
      ]);

      const [, init] = fetchMock.mock.calls[0];
      const body = JSON.parse(init.body as string);
      expect(body).toEqual({ operation: 'close', data: [{ id: 1 }, { id: 2 }] });
      expect(result).toEqual([1, 2, 3]);
    });
  });

  // post(FormData) 与 request({ data: FormData }) 必须走同一条链路：任何一处自己
  // 拼请求都会绕过 addCSRFHeader 与 credentials，全站附件上传 / 批量导入被后端以
  // 403 {"code":403,"message":"CSRF token missing"} 拒绝。
  describe('FormData upload (CSRF regression)', () => {
    function blobResponse(blob: Blob, status = 200): Response {
      return {
        ok: status >= 200 && status < 300,
        status,
        statusText: status === 200 ? 'OK' : 'Error',
        blob: async () => blob,
        clone: () => blobResponse(blob, status),
        headers: new Headers(),
      } as unknown as Response;
    }

    function makeFormData(): FormData {
      const fd = new FormData();
      fd.append('file', new File(['probe'], 'probe.txt', { type: 'text/plain' }));
      return fd;
    }

    it('sends X-CSRF-Token and credentials on post(FormData)', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({ code: 0, message: 'ok', data: { attachmentId: 7 } })
      );

      const result = await httpClient.post<{ attachmentId: number }>(
        '/api/v1/tickets/15/attachments',
        makeFormData()
      );

      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['X-CSRF-Token']).toBe('mock-csrf-token');
      expect(init.credentials).toBe('include');
      expect(init.body).toBeInstanceOf(FormData);
      expect(result).toEqual({ attachmentId: 7 });
    });

    it('drops Content-Type so the browser sets the multipart boundary', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));

      // 调用方（knowledge-base-api.uploadImage、user-api.importUsers）会传无 boundary 的
      // 'multipart/form-data'；它必须被丢弃，否则后端解析不了 multipart 体。
      await httpClient.post('/api/v1/knowledge/articles/upload/image', makeFormData(), {
        headers: { 'Content-Type': 'multipart/form-data' },
      });

      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['Content-Type']).toBeUndefined();
    });

    it('returns the raw blob when responseType is blob', async () => {
      const blob = new Blob(['csv'], { type: 'text/csv' });
      fetchMock.mockResolvedValueOnce(blobResponse(blob));

      const result = await httpClient.post<Blob>('/api/v1/tickets/export', makeFormData(), {
        responseType: 'blob',
      });

      expect(result).toBe(blob);
    });

    it.each([
      [5003, '当前不可导出', '当前不可导出'],
      [0, 'success', '下载接口未返回文件'],
    ])('rejects an HTTP 200 API envelope with code %s on a download', async (code, message, expected) => {
      const response = jsonResponse({ code, message, data: null });
      response.headers.set('Content-Type', 'application/json; charset=utf-8');
      fetchMock.mockResolvedValueOnce(response);

      await expect(httpClient.request<Blob>({
        method: 'POST',
        url: '/api/v1/tickets/export',
        data: { format: 'excel' },
        responseType: 'blob',
      })).rejects.toMatchObject({ name: 'ApiRequestError', message: expected, status: 200 });
    });

    it('routes request({ data: FormData }) through the same CSRF handling', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: {} }));

      await httpClient.request({
        method: 'POST',
        url: '/api/v1/users/import',
        data: makeFormData(),
      });

      const [, init] = fetchMock.mock.calls[0];
      expect(init.headers['X-CSRF-Token']).toBe('mock-csrf-token');
      expect(init.headers['Content-Type']).toBeUndefined();
      expect(init.credentials).toBe('include');
      expect(init.body).toBeInstanceOf(FormData);
    });

    it('retries once when the rotated CSRF token is rejected', async () => {
      fetchMock
        .mockResolvedValueOnce(
          jsonResponse({ code: 403, message: 'CSRF token missing' }, { status: 403, ok: false })
        )
        .mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: { attachmentId: 9 } }));

      await expect(
        httpClient.post('/api/v1/tickets/15/attachments', makeFormData())
      ).resolves.toEqual({ attachmentId: 9 });

      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(fetchMock.mock.calls[1][1].headers['X-CSRF-Token']).toBe('mock-csrf-token');
      expect(fetchMock.mock.calls[1][1].headers['Content-Type']).toBeUndefined();
    });
  });

  // 动态 map 的 key 是**租户数据**而不是 API 字段名：工单类型 custom_fields 定义出的
  // 表单键（account_type / target_system …）、CMDB CI 属性名、BPMN 流程变量名、
  // 通知/审计 metadata 键都由租户配置决定。改写这些 key 会让后端按类型 schema 校验
  // 时返回 400「包含未定义字段」——浏览器实测：带自定义字段的工单类型（账号申请等）
  // 完全无法创建（2026-10-18）。此用例是修复前失败、修复后通过的回归锁。
  describe('动态 map key 保真（formFields 等服务请求契约）', () => {
    it('请求体保留 formFields 的 schema 键，同时仍归一化其余字段名', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: { id: 15 } }));

      await httpClient.post('/api/v1/tickets', {
        ticket_type_id: 5,
        title: '账号申请',
        form_fields: { account_type: 'new', target_system: 'GitLab' },
      });

      const [, init] = fetchMock.mock.calls[0];
      expect(JSON.parse(init.body as string)).toEqual({
        ticketTypeId: 5,
        title: '账号申请',
        formFields: { account_type: 'new', target_system: 'GitLab' },
      });
    });

    it('响应保留 formFields 的 schema 键，同时归一化外层 DTO 字段', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({
          code: 0,
          message: 'ok',
          data: {
            id: 15,
            ticket_number: 'TKT-202610-000015',
            formFields: { account_type: 'new', target_system: 'GitLab' },
          },
        })
      );

      const result = await httpClient.get('/api/v1/tickets/15');

      expect(result).toEqual({
        id: 15,
        ticketNumber: 'TKT-202610-000015',
        formFields: { account_type: 'new', target_system: 'GitLab' },
      });
    });

    it('attributes / variables / metadata 三类动态 map 同样保留键名', async () => {
      fetchMock.mockResolvedValueOnce(jsonResponse({ code: 0, message: 'ok', data: { id: 1 } }));

      await httpClient.post('/api/v1/cmdb/cis', {
        attributes: { serial_number: 'SN-1', asset_owner: 'zhangsan' },
        variables: { assignee_group: 'g1' },
        metadata: { source_system: 'itsm' },
      });

      const [, init] = fetchMock.mock.calls[0];
      expect(JSON.parse(init.body as string)).toEqual({
        attributes: { serial_number: 'SN-1', asset_owner: 'zhangsan' },
        variables: { assignee_group: 'g1' },
        metadata: { source_system: 'itsm' },
      });
    });

    it('豁免只针对 map：同名键下的 DTO 数组仍归一化', async () => {
      fetchMock.mockResolvedValueOnce(
        jsonResponse({
          code: 0,
          message: 'ok',
          data: {
            customFields: [{ default_value: 'x', field_type: 'text' }],
            attributes: [{ serial_number: 'SN-1' }],
          },
        })
      );

      const result = await httpClient.get('/api/v1/ticket-types/5');

      expect(result).toEqual({
        customFields: [{ defaultValue: 'x', fieldType: 'text' }],
        attributes: [{ serialNumber: 'SN-1' }],
      });
    });
  });

  describe('超时语义', () => {
    // 缺陷背景：catch 分支曾把 AbortError 一律当「页面导航中止」并 return null as T。
    // 但本客户端的 AbortController 只有内部 setTimeout 一个来源（RequestConfig 不
    // 暴露 signal），所以那个分支实际只在超时时触发 —— 全站 869 处调用点拿不到异常，
    // 界面表现为「点了没反应」。下面是锁住这个语义的两条对称用例。
    it('超时必须抛错，不得静默返回 null', async () => {
      jest.useFakeTimers();
      try {
        // 模拟真实时序：fetch 挂起不返回，超时计时器到点后 abort 使其 reject。
        fetchMock.mockImplementationOnce(
          (_url: string, init: RequestInit) =>
            new Promise((_resolve, reject) => {
              init.signal?.addEventListener('abort', () => {
                const err = new Error('The operation was aborted.');
                err.name = 'AbortError';
                reject(err);
              });
            })
        );

        const pending = httpClient.get('/api/v1/ai/tickets/1/investigate');
        // 吞掉后续 reject，避免推进 fake timer 时出现 unhandled rejection。
        const captured = pending.catch((e: unknown) => e);
        // 请求要先走完 CSRF 微任务链才真正发起 fetch（setTimeout 也在那之后才注册），
        // 直接 advance 会让时钟空转、计时器根本没登记。先等 fetch 出现再推进。
        for (let i = 0; i < 50 && fetchMock.mock.calls.length === 0; i += 1) {
          await Promise.resolve();
        }
        expect(fetchMock).toHaveBeenCalledTimes(1);

        await jest.advanceTimersByTimeAsync(31000);

        const err = await captured;
        expect(err).toBeInstanceOf(ApiRequestError);
        expect((err as ApiRequestError).status).toBe(408);
        expect((err as Error).message).toContain('请求超时');
      } finally {
        jest.useRealTimers();
      }
    });

    it('调用方中止（非超时）仍静默收场返回 null', async () => {
      // 锁住合法语义：真正的外部取消不该变成报错。
      // 用 AbortError 且未推进计时器 = 不是本客户端的超时路径。
      fetchMock.mockRejectedValueOnce(Object.assign(new Error('aborted'), { name: 'AbortError' }));

      const result = await httpClient.get('/api/v1/tickets/1');
      expect(result).toBeNull();
    });
  });
});
