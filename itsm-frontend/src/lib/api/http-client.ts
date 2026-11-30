import { API_BASE_URL } from '@/lib/api/api-config';
import { refreshSession, type RefreshOutcome } from '@/lib/api/session-api';
import { security } from '@/lib/security';
import { logger } from '@/lib/env';
import { getTenantId, getTenantCode, setTenantId as setContextTenantId, setTenantCode as setContextTenantCode, subscribe } from '@/lib/auth/tenant-context';

// 会话彻底过期后的登录页跳转只需发起一次；并行 401 不应重复导航。
let expiredSessionRedirectInFlight = false;

/**
 * 动态 map 的 key 是**租户数据**，不是 API 字段名，必须原样透传、不得参与
 * camelCase 归一化：
 *   - `formFields`：工单类型 `custom_fields` 定义出的表单键（`account_type`、
 *     `target_system` …），后端按类型 schema 的键做白名单校验；
 *   - `attributes`：CMDB CI 属性名（CI 类型 schema 定义）；
 *   - `variables`：BPMN 流程变量名（流程定义决定）；
 *   - `metadata`：通知/审计等扩展键。
 * 归一化这些 key 会让后端返回 `400 {"code":1001,"message":"包含未定义字段"}`，
 * 表现为「带自定义字段的工单类型在浏览器上无法创建」（2026-10-18 浏览器实测）。
 * 仅对「值为普通对象（map）」豁免递归；**数组照常归一化**，因为响应里的
 * `customFields` 是 `CustomFieldDefinition[]`（DTO 数组），其字段仍需转 camelCase。
 * 新增动态 map 容器时必须显式登记到这里，禁止用字段存在性做猜测。
 */
const DYNAMIC_MAP_KEYS: ReadonlySet<string> = new Set([
  'formFields',
  'attributes',
  'variables',
  'metadata',
]);

const isDynamicMap = (key: string, value: unknown): boolean =>
  DYNAMIC_MAP_KEYS.has(key) &&
  value !== null &&
  typeof value === 'object' &&
  !Array.isArray(value) &&
  (value as object).constructor === Object;

// 递归将对象的 key 从 snake_case 转换为 camelCase
const toCamelCase = (obj: unknown): unknown => {
  if (obj === null || obj === undefined) {
    return obj;
  }
  if (Array.isArray(obj)) {
    return obj.map(v => toCamelCase(v));
  } else if (obj && typeof obj === 'object' && obj.constructor === Object) {
    const typedObj = obj as Record<string, unknown>;
    return Object.keys(typedObj).reduce(
      (result, key) => {
        const camelKey = key.replace(/_([a-z])/g, g => g[1].toUpperCase());
        // 动态 map 的 value 整体保留：其 key 由租户配置决定，改写即破坏契约。
        // 判定用**归一化后**的键名（语义身份是 DTO 字段 formFields，而非调用方的写法）。
        result[camelKey] = isDynamicMap(camelKey, typedObj[key])
          ? typedObj[key]
          : toCamelCase(typedObj[key]);
        return result;
      },
      {} as Record<string, unknown>
    );
  }
  return obj;
};

// Request configuration interface
export interface RequestConfig {
  method?: 'GET' | 'POST' | 'PUT' | 'DELETE' | 'PATCH';
  headers?: Record<string, string>;
  body?: BodyInit | null;
  timeout?: number;
  responseType?: 'json' | 'blob';
}

// Axios-like request config used by some legacy API modules
export interface AxiosLikeRequestConfig {
  method?: 'GET' | 'POST' | 'PUT' | 'DELETE' | 'PATCH';
  url: string;
  params?: object;
  data?: unknown;
  headers?: Record<string, string>;
  responseType?: 'json' | 'blob';
}

// API response interface
interface ApiResponse<T> {
  code: number;
  message: string;
  data: T;
}

/**
 * 请求失败。status 是 HTTP 状态码，code 是后端业务码，两者让调用方能区分
 * 无权限、冲突和依赖不可用，而不是解析提示文案。
 */
export class ApiRequestError extends Error {
  readonly status?: number;
  readonly code?: number;

  constructor(message: string, status?: number, code?: number) {
    super(message);
    this.name = 'ApiRequestError';
    this.status = status;
    this.code = code;
  }
}

/** 无权限：后端可能返回 HTTP 403，也可能用业务码 2003 表达。 */
export function isPermissionDeniedError(error: unknown): boolean {
  return error instanceof ApiRequestError && (error.status === 403 || error.code === 2003);
}

/**
 * 服务端已给出可行动原因时优先透传，未知错误才回退到本地化文案。
 *
 * 业务拒绝（409/403/422/404）的 message 是后端写的可行动提示，例如
 * 「该变更未绑定运行中的审批流程实例…请配置审批流程模板」、「您不是该变更的待办
 * 审批人」。页面统一折叠成「操作失败」会让使用者无法判断该去改配置、换人还是重试，
 * 等于把后端已经做好的错误分级丢掉。网络错误没有 message（或只有技术文案），
 * 这时才用本地化兜底文案。
 */
export function serverErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiRequestError && error.message) {
    return error.message;
  }
  return fallback;
}

/** 非 2xx 响应体不是合法 JSON 时返回 null，由调用方回落到状态码文案。 */
async function readErrorEnvelope(
  response?: Response
): Promise<{ code?: number; message?: string } | null> {
  if (!response) return null;
  try {
    const payload = (await response.json()) as { code?: number; message?: string } | null;
    return payload && typeof payload === 'object' ? payload : null;
  } catch {
    return null;
  }
}

async function readDownload(response: Response): Promise<Blob> {
  const contentType = response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase();
  if (contentType === 'application/json' || contentType?.endsWith('+json')) {
    const envelope = await readErrorEnvelope(response.clone());
    if (typeof envelope?.code === 'number') {
      const message = envelope.code === 0 ? '下载接口未返回文件' : envelope.message || '下载失败';
      throw new ApiRequestError(message, response.status, envelope.code || undefined);
    }
  }
  return response.blob();
}

class HttpClient {
  private baseURL: string;
  private token: string | null = null;
  private readonly timeout: number;

  constructor(baseURL: string = API_BASE_URL) {
    this.baseURL =
      typeof window === 'undefined' ? process.env.ITSM_BACKEND_URL || baseURL : baseURL;
    this.timeout = parseInt(process.env.NEXT_PUBLIC_API_TIMEOUT || '30000');
	// Browser authentication uses HttpOnly cookies. JavaScript deliberately never
	// reads the token value; non-browser callers may still set this field.
  }

  setToken(token: string) {
    this.token = token;
    // Token is stored in httpOnly cookie by backend, no need to set here
    // This method kept for backward compatibility
  }

  clearToken() {
    this.token = null;
  }

  setTenantId(tenantId: number | null) {
    // Tenant state is now managed by TenantContext — kept for backward compat
    // New code should use tenant-context.ts directly
    setContextTenantId(tenantId);
  }

  setTenantCode(code: string | null) {
    setContextTenantCode(code);
  }

  // Get tenant code — now reads from TenantContext (single source of truth)
  getTenantCode(): string | null {
    return getTenantCode();
  }

  getTenantId(): number | null {
    return getTenantId();
  }

  getAuthToken(): string | null {
    return this.token;
  }

  // Backward-compat helpers (some legacy code expects these)
  getToken(): string | null {
    return this.getAuthToken();
  }

  getBaseURL(): string {
    return this.baseURL;
  }

  private getHeaders(): Record<string, string> {
    // Set secure request headers
    const headers: Record<string, string> = {
      ...security.network.getSecureHeaders(),
    };

    // Browser requests authenticate with HttpOnly cookies. Only non-browser
    // callers that explicitly set a token use the Authorization header.
    const currentToken = typeof window === 'undefined' ? this.token : null;
    // Tenant state — read from TenantContext (single source of truth)
    const currentTenantId = getTenantId();
    const currentTenantCode = getTenantCode();

    if (currentToken) {
      headers['Authorization'] = `Bearer ${currentToken}`;
    }

    if (currentTenantId) {
      headers['X-Tenant-ID'] = currentTenantId.toString();
    }
    if (currentTenantCode) {
      headers['X-Tenant-Code'] = currentTenantCode;
    }

    return headers;
  }

  // 获取CSRF token（用于mutating请求）
  // 直接在 httpClient 中维护 token 缓存，避免跨模块实例化导致的状态不同步
  private csrfTokenCache: string | null = null;
  private csrfTokenPromise: Promise<string | null> | null = null;

  private async getCSRFToken(): Promise<string | null> {
    if (this.csrfTokenCache) {
      return this.csrfTokenCache;
    }
    if (this.csrfTokenPromise) {
      return this.csrfTokenPromise;
    }
    this.csrfTokenPromise = security.csrf.getToken().then(token => {
      this.csrfTokenCache = token;
      return token;
    }).catch(error => {
      console.warn('[HttpClient] getCSRFToken error:', error);
      return null;
    });
    this.csrfTokenPromise.finally(() => {
      this.csrfTokenPromise = null;
    });
    return this.csrfTokenPromise;
  }

  /** Public accessor for legacy API classes that use raw fetch */
  async getCSRFTokenForExternal(): Promise<string | null> {
    return this.getCSRFToken();
  }

  /**
   * External API classes that use raw fetch (instead of `requestInternal`) do not
   * trigger the post-mutation CSRF cache invalidation in `requestInternal`.
   * Backend rotates the CSRF cookie after every successful write; if the cache
   * keeps the old token, the next mutation races with the new cookie and returns
   * 403 "CSRF token mismatch". Call this after any external mutation succeeds.
   */
  invalidateCSRFToken(): void {
    this.csrfTokenCache = null;
    this.csrfTokenPromise = null;
    security.csrf.clearToken();
  }

  /** True when the method requires CSRF token in the request header. */
  isMutatingMethodPublic(method?: string): boolean {
    return this.isMutatingMethod(method);
  }

  // 为mutating请求添加CSRF header
  private async addCSRFHeader(
    headers: Record<string, string>,
    method: string
  ): Promise<Record<string, string>> {
    // 只对mutating请求添加CSRF token
    if (['POST', 'PUT', 'DELETE', 'PATCH'].includes(method)) {
      const csrfToken = await this.getCSRFToken();
      if (csrfToken) {
        return {
          ...headers,
          'X-CSRF-Token': csrfToken,
        };
      }
    }
    return headers;
  }

  private isMutatingMethod(method?: string): boolean {
    return ['POST', 'PUT', 'DELETE', 'PATCH'].includes(method || 'GET');
  }

  private async isCSRFRejection(response?: Response): Promise<boolean> {
    if (!response || response.status !== 403) return false;
    try {
      const payload = (await response.clone().json()) as { message?: string };
      return payload.message?.startsWith('CSRF token') === true;
    } catch {
      return false;
    }
  }

  // FormData 上传必须由浏览器生成带 boundary 的 multipart Content-Type，因此合并后
  // 要丢弃 Content-Type：既包括 getHeaders() 自带的 application/json，也包括调用方
  // 传入的无 boundary 的 'multipart/form-data'（后者会让后端无法解析 multipart 体）。
  private mergeRequestHeaders(
    base: Record<string, string>,
    extra?: Record<string, string>,
    isFormData = false
  ): Record<string, string> {
    const merged = { ...base, ...extra };
    if (isFormData) {
      delete merged['Content-Type'];
    }
    return merged;
  }

  /**
   * 续签统一走 session-api：后端 refresh 凭证是单次使用的，续签必须全局单飞，
   * 否则并行 401 会各自重放同一枚已消费的凭证，把有效会话踢出。
   * 返回 false 只表示「本次没能续签」，是否掉线由三态调用方判断（见 redirect到登录的逻辑）。
   */
  private async refreshTokenInternal(): Promise<RefreshOutcome> {
    try {
      return await refreshSession();
    } catch (error) {
      logger.error('Token refresh failed:', error);
      return {
        state: 'unavailable',
        reason: error instanceof Error ? error.message : 'refresh error',
      };
    }
  }

  /**
   * 会话到期（refresh 凭证也失效）才跳登录；瞬时故障保留当前会话并让调用方看到错误，
   * 避免一次后端抖动把已登录用户登出。导航去重：并行 401 只发起一次跳转。
   */
  private redirectToLoginOnExpiredSession(): void {
    if (typeof window === 'undefined') return;
    if (expiredSessionRedirectInFlight) return;
    if (window.location.pathname.startsWith('/login')) return;
    expiredSessionRedirectInFlight = true;
    const redirect = encodeURIComponent(`${window.location.pathname}${window.location.search}`);
    window.location.href = `/login?redirect=${redirect}&expired=true`;
  }

  /**
   * 主动刷新会话（access token 有效期由后端给出）。
   * 由布局层按后端剩余时间定时调用，避免 token 过期后才被动触发刷新。
   * 刷新失败不抛错：下一次请求的 401 处理流程会兜底。
   */
  async refreshToken(): Promise<boolean> {
    const outcome = await this.refreshTokenInternal();
    if (outcome.state === 'expired') {
      this.clearToken();
      this.redirectToLoginOnExpiredSession();
      return false;
    }
    return outcome.state === 'refreshed';
  }

  // Core request method using fetch API (internal)
  private async requestInternal<T>(endpoint: string, config: RequestConfig): Promise<T> {
    const url = `${this.baseURL}${endpoint}`;
    const responseType = config.responseType || 'json';
    const isFormData = typeof FormData !== 'undefined' && config.body instanceof FormData;
    let headers = this.getHeaders();
    // 为mutating请求添加CSRF token
    headers = await this.addCSRFHeader(headers, config.method || 'GET');
    const sanitizedHeaders = { ...headers };
    if (sanitizedHeaders.Authorization) {
      sanitizedHeaders.Authorization = '[REDACTED]';
    }
    const requestConfig: RequestInit = {
      method: config.method,
      headers: this.mergeRequestHeaders(headers, config.headers, isFormData),
      // Normalize request body keys to camelCase to keep the HTTP contract consistent.
      body:
        config.body && typeof config.body === 'string' && config.body.startsWith('{')
          ? JSON.stringify(toCamelCase(JSON.parse(config.body as string)))
          : config.body,
    };

    logger.debug('HTTP Client Request:', {
      url,
      method: config.method,
      headers: sanitizedHeaders,
      body: config.body,
    });

    // 在开发模式下，如果后端服务不可用，使用模拟数据
    if (process.env.NODE_ENV === 'development' && this.baseURL.includes('localhost')) {
      logger.warn('开发模式：正在连接到后端服务，如果后端服务未运行，将显示错误');
    }

    // timedOut 记录「本次中止是超时造成的」。
    // AbortError 在本客户端只有一个来源：下面这个 setTimeout 主动 abort
    // （RequestConfig 不暴露 signal，调用方无法传入自己的控制器）。
    // 之所以要单独标记，是因为 catch 分支必须把「超时」和「调用方真取消」分开：
    // 前者是失败，必须让调用方看到；后者才是可以静默收场的正常中止。
    let timedOut = false;
    // 提到 try 外，让 catch 也能清理：fetch 抛网络错误时若不 clearTimeout，
    // 计时器会活到超时点并在已结束的请求上再 abort 一次（jest 里表现为悬挂计时器）。
    let timeoutId: ReturnType<typeof setTimeout> | undefined;
    try {
      const controller = new AbortController();
      const timeoutMs = config.timeout ?? this.timeout;
      timeoutId = setTimeout(() => {
        timedOut = true;
        controller.abort();
      }, timeoutMs);

      let response = await fetch(url, {
        ...requestConfig,
        credentials: 'include', // Include httpOnly cookies for authenticated requests
        signal: controller.signal,
      });

      clearTimeout(timeoutId);

      // The backend rotates the token after every successful mutation. A cached token
      // can therefore race with the CSRF cookie; refresh it once and retry the request.
      if (
        this.isMutatingMethod(config.method) &&
        (await this.isCSRFRejection(response))
      ) {
        this.csrfTokenCache = null;
        security.csrf.clearToken();
        const retryHeaders = await this.addCSRFHeader(this.getHeaders(), config.method || 'GET');
        response = await fetch(url, {
          ...requestConfig,
          credentials: 'include',
          headers: this.mergeRequestHeaders(retryHeaders, config.headers, isFormData),
        });
      }

      if (response?.ok && this.isMutatingMethod(config.method)) {
        this.csrfTokenCache = null;
        security.csrf.clearToken();
      }

      logger.debug('HTTP Client Response:', {
        status: response?.status,
        statusText: response?.statusText,
        headers: response?.headers ? Object.fromEntries(response.headers.entries()) : {},
      });

      // If 401 error, try to refresh token
      if (response?.status === 401) {
        const outcome = await this.refreshTokenInternal();
        if (outcome.state === 'refreshed') {
          // Retry original request with credentials: 'include' to send cookies
          const retryHeaders = await this.addCSRFHeader(this.getHeaders(), config.method || 'GET');
          const retryConfig: RequestInit = {
            ...requestConfig,
            credentials: 'include',
            headers: this.mergeRequestHeaders(retryHeaders, config.headers, isFormData),
          };
          const retryResponse = await fetch(url, retryConfig);
          if (!retryResponse.ok) {
            const rid = retryResponse.headers.get('X-Request-Id') || '';
            const suffix = rid ? ` [RID: ${rid}]` : '';
            const failure = await readErrorEnvelope(retryResponse);
            throw new ApiRequestError(
              (failure?.message || `HTTP error! status: ${retryResponse?.status}`) + suffix,
              retryResponse.status,
              failure?.code
            );
          }

          if (responseType === 'blob') {
            return (await readDownload(retryResponse)) as unknown as T;
          }

          const retryData = (await retryResponse.json()) as ApiResponse<T>;
          logger.debug('HTTP Client Retry Response Data:', retryData);

          // Check response code - 容忍后端没有返回 code 字段的情况
          if (retryData.code !== undefined && retryData.code !== null && retryData.code !== 0) {
            const rid = retryResponse.headers.get('X-Request-Id') || '';
            const suffix = rid ? ` [RID: ${rid}]` : '';
            throw new ApiRequestError(
              (retryData.message || 'Request failed') + suffix,
              retryResponse.status,
              retryData.code
            );
          }

          return toCamelCase(retryData.data) as T;
        }

        this.clearToken();
        if (outcome.state === 'expired') {
          this.redirectToLoginOnExpiredSession();
          throw new Error('会话已过期，请重新登录');
        }
        // unavailable：不能断定会话失效，交给调用方展示错误并重试。
        throw new Error(`无法确认会话状态：${outcome.reason}`);
      }

      if (!response?.ok) {
        const rid = response?.headers?.get('X-Request-Id') || '';
        const suffix = rid ? ` [RID: ${rid}]` : '';
        // 服务端 message 必须透传：旧写法在 try 内 throw，被紧跟的 catch 吞掉，
        // 「权限不足」到不了调用方，页面只能把 403 渲染成空数据。
        const failure = await readErrorEnvelope(response);
        throw new ApiRequestError(
          (failure?.message || `HTTP error! status: ${response?.status}`) + suffix,
          response?.status,
          failure?.code
        );
      }

      // 下载路径校验错误信封后交付文件。
      if (responseType === 'blob') {
        logger.debug('HTTP Client Blob Response:', { status: response?.status });
        return (await readDownload(response)) as unknown as T;
      }

      const responseData = (await response.json()) as ApiResponse<T>;
      logger.debug('HTTP Client Raw Response Data:', responseData);

      // Check response code - defense-in-depth，容忍历史未使用 common.Success 的 controller。
      // 允许 code 为 0、undefined、null 或不存在
      if (
        responseData.code !== undefined &&
        responseData.code !== null &&
        responseData.code !== 0
      ) {
        const rid = (response.headers && response.headers.get('X-Request-Id')) || '';
        const suffix = rid ? ` [RID: ${rid}]` : '';
        throw new ApiRequestError(
          (responseData.message || 'Request failed') + suffix,
          response.status,
          responseData.code
        );
      }

      // 自动转换响应数据 key 为 camelCase
      return toCamelCase(responseData.data) as T;
    } catch (error: unknown) {
      if (timeoutId !== undefined) {
        clearTimeout(timeoutId);
      }
      // 超时不是「正常中止」，必须抛出去。
      // 此前这里把 AbortError 一律当作「页面导航中止」并 `return null as T`，
      // 但本客户端的 AbortController 只由内部超时触发（调用方无法传入 signal），
      // 于是全站（869 处 httpClient 调用）在超过 30s 时拿到的都是 null 而不是异常。
      // 后果是界面「点了没反应」：调用方没有 catch 可走，null 又被渲染成未开始态。
      // AI 调查编排（ticket 详情页 · ai:read）正是典型受害者——后端已正确降级返回
      // 200，前端却在 30s 处放弃并把结果丢掉。
      if (timedOut) {
        const timeoutMs = config.timeout ?? this.timeout;
        // status=408 让调用方按「请求超时」分流（error-message-handler 与 notify
        // 都已把 408 归入超时并给了重试文案）；不传业务码，因为超时是客户端
        // 行为、后端没参与，凭空编一个 code 会让调用方误判成服务端返回。
        throw new ApiRequestError(
          `请求超时（${Math.round(timeoutMs / 1000)}s）：服务端处理时间超过客户端等待上限`,
          408
        );
      }
      // 真正的调用方中止（例如组件卸载、页面切换）才静默收场。
      if (error instanceof Error && error.name === 'AbortError') {
        logger.debug('Request aborted by caller');
        return null as T;
      }
      logger.error('Request failed:', error);
      if (error instanceof Error) {
        // ApiRequestError 来自真实响应，服务端已可达，不能被网络文案替换掉状态码。
        if (error instanceof ApiRequestError) throw error;
        if (error.message.includes('fetch')) {
          throw new Error('无法连接到服务器，请检查网络连接和后端服务是否运行');
        }
        throw error;
      }
      throw new Error('未知错误发生');
    }
  }

  /**
   * Unified request method.
   * Supports:
   * - request('/path', { method, headers, body })
   * - request({ method, url, data, headers, responseType })
   */
  async request<T>(endpoint: string, config?: Partial<RequestConfig>): Promise<T>;
  async request<T>(config: AxiosLikeRequestConfig): Promise<T>;
  async request<T>(
    arg1: string | AxiosLikeRequestConfig,
    arg2?: Partial<RequestConfig>
  ): Promise<T> {
    // Axios-like style: request({ url, method, data, headers, responseType })
    if (typeof arg1 === 'object' && arg1 && 'url' in arg1) {
      const cfg = arg1 as AxiosLikeRequestConfig;
      const method = cfg.method || 'GET';
      let endpoint = cfg.url;
      if (cfg.params) {
        const qs = new URLSearchParams();
        Object.entries(cfg.params as Record<string, unknown>).forEach(([k, v]) => {
          if (v !== undefined && v !== null) qs.append(k, String(v));
        });
        const q = qs.toString();
        if (q) endpoint += (endpoint.includes('?') ? '&' : '?') + q;
      }

      let body: BodyInit | null | undefined = undefined;
      if (cfg.data !== undefined) {
        if (cfg.data instanceof FormData) body = cfg.data;
        else body = JSON.stringify(cfg.data);
      }

      // blob 路径走 requestInternal 统一处理 CSRF / credentials / tenant header / retry
      const data = await this.requestInternal<T>(endpoint, {
        method,
        headers: cfg.headers,
        body,
        responseType: cfg.responseType || 'json',
      });

      return data as T;
    }

    // Fetch-like style: request('/path', { ... })
    const endpoint = arg1 as string;
    const cfg = arg2 || {};
    return this.requestInternal<T>(endpoint, {
      method: cfg.method || 'GET',
      headers: cfg.headers,
      body: cfg.body,
      timeout: cfg.timeout,
      responseType: cfg.responseType || 'json',
    });
  }

  async get<T>(endpoint: string, params?: object): Promise<T> {
    let url = endpoint;
    if (params) {
      const searchParams = new URLSearchParams();
      Object.entries(params as Record<string, unknown>).forEach(([key, value]) => {
        if (value === undefined || value === null) return;
        // 数组按重复键展开：Gin 的 []string 绑定只认 status=a&status=b，
        // 拼成 status=a,b 会被当成单个非法枚举值。
        if (Array.isArray(value)) {
          value.forEach(item => {
            if (item !== undefined && item !== null) searchParams.append(key, String(item));
          });
          return;
        }
        searchParams.append(key, String(value));
      });
      url += `?${searchParams.toString()}`;
    }

    return this.requestInternal<T>(url, {
      method: 'GET',
    });
  }

  private isCSRFRejectionText(responseText: string): boolean {
    try {
      const payload = JSON.parse(responseText) as { message?: string };
      return payload.message?.startsWith('CSRF token') === true;
    } catch {
      return false;
    }
  }

  // 带上传进度的 FormData 上传只能走 XHR，无法复用 requestInternal，因此这里显式对齐
  // 同一套语义：X-CSRF-Token、withCredentials（httpOnly cookie）、tenant header、
  // CSRF 轮换后重试一次、code 校验与 camelCase 转换。
  private postFormDataWithProgress<T>(
    url: string,
    data: FormData,
    onProgress: (progress: number) => void
  ): Promise<T> {
    const send = (attempt: number): Promise<T> =>
      this.addCSRFHeader(this.getHeaders(), 'POST').then((headers) => {
        const requestHeaders = this.mergeRequestHeaders(headers, undefined, true);

        return new Promise<T>((resolve, reject) => {
          const xhr = new XMLHttpRequest();
          // 浏览器端认证由 httpOnly cookie 承载，XHR 必须显式开启凭证
          xhr.withCredentials = true;

          xhr.upload.addEventListener('progress', event => {
            if (event.lengthComputable) {
              onProgress(Math.round((event.loaded * 100) / event.total));
            }
          });

          xhr.addEventListener('load', () => {
            // 后端每次成功变更后轮换 token，缓存值可能与 cookie 失配；清缓存后重试一次
            if (xhr.status === 403 && attempt === 0 && this.isCSRFRejectionText(xhr.responseText)) {
              this.csrfTokenCache = null;
              security.csrf.clearToken();
              send(attempt + 1).then(resolve, reject);
              return;
            }

            if (xhr.status < 200 || xhr.status >= 300) {
              reject(new ApiRequestError(`HTTP error! status: ${xhr.status}`, xhr.status));
              return;
            }

            let response: ApiResponse<T>;
            try {
              response = JSON.parse(xhr.responseText) as ApiResponse<T>;
            } catch {
              reject(new Error('Failed to parse response'));
              return;
            }

            // 容忍后端没有返回 code 字段的情况
            if (response.code !== undefined && response.code !== null && response.code !== 0) {
              reject(new Error(response.message || 'Request failed'));
              return;
            }

            this.csrfTokenCache = null;
            security.csrf.clearToken();
            resolve(toCamelCase(response.data) as T);
          });

          xhr.addEventListener('error', () => reject(new Error('Network error')));

          xhr.open('POST', url);
          Object.entries(requestHeaders).forEach(([key, value]) => {
            xhr.setRequestHeader(key, value);
          });
          xhr.send(data);
        });
      });

    return send(0);
  }

  async post<T>(
    endpoint: string,
    data?: unknown,
    config?: {
      onUploadProgress?: (progress: number) => void;
      headers?: Record<string, string>;
      responseType?: 'json' | 'blob';
    }
  ): Promise<T> {
    // FormData 上传：无进度需求时统一交给 requestInternal，复用 CSRF / credentials /
    // tenant header / 401 刷新 / CSRF 轮换重试 / camelCase 转换。
    if (data instanceof FormData) {
      if (config?.onUploadProgress) {
        return this.postFormDataWithProgress<T>(
          `${this.baseURL}${endpoint}`,
          data,
          config.onUploadProgress
        );
      }

      return this.requestInternal<T>(endpoint, {
        method: 'POST',
        body: data,
        headers: config?.headers,
        responseType: config?.responseType || 'json',
      });
    }

    return this.requestInternal<T>(endpoint, {
      method: 'POST',
      body: data ? JSON.stringify(data) : undefined,
      headers: config?.headers,
    });
  }

  async put<T>(endpoint: string, data?: unknown): Promise<T> {
    return this.requestInternal<T>(endpoint, {
      method: 'PUT',
      body: data ? JSON.stringify(data) : undefined,
    });
  }

  async patch<T>(endpoint: string, data?: unknown): Promise<T> {
    return this.requestInternal<T>(endpoint, {
      method: 'PATCH',
      body: data ? JSON.stringify(data) : undefined,
    });
  }

  async delete<T>(endpoint: string, data?: unknown): Promise<T> {
    return this.requestInternal<T>(endpoint, {
      method: 'DELETE',
      body: data ? JSON.stringify(data) : undefined,
    });
  }

  // 分页查询方法
  async getPaginated<T>(
    endpoint: string,
    params?: {
      page?: number;
      pageSize?: number;
      sortBy?: string;
      sortOrder?: 'asc' | 'desc';
      filters?: Record<string, unknown>;
    }
  ): Promise<{
    data: T[];
    total: number;
    page: number;
    pageSize: number;
    totalPages: number;
  }> {
    const queryParams = new URLSearchParams();
    if (params) {
      Object.entries(params).forEach(([key, value]) => {
        if (value !== undefined && value !== null) {
          if (key === 'filters' && typeof value === 'object') {
            Object.entries(value).forEach(([filterKey, filterValue]) => {
              if (filterValue !== undefined && filterValue !== null) {
                queryParams.append(`filters[${filterKey}]`, String(filterValue));
              }
            });
          } else {
            queryParams.append(key, String(value));
          }
        }
      });
    }

    const url = queryParams.toString() ? `${endpoint}?${queryParams.toString()}` : endpoint;

    return this.get(url);
  }

  // 批量操作方法
  async batchOperation<T>(endpoint: string, operation: string, data: unknown[]): Promise<T[]> {
    return this.post<T[]>(endpoint, {
      operation,
      data,
    });
  }

  // 文件上传方法
  async uploadFile(
    endpoint: string,
    file: File,
    onProgress?: (progress: number) => void
  ): Promise<{
    url: string;
    filename: string;
    size: number;
  }> {
    const formData = new FormData();
    formData.append('file', file);

    const uploadUrl = endpoint.startsWith('http') ? endpoint : `${this.baseURL}${endpoint}`;
    return this.postFormDataWithProgress(uploadUrl, formData, onProgress ?? (() => {}));
  }
}

export const httpClient = new HttpClient();
export default HttpClient;
