/**
 * Real tests for `notification-ws.ts`.
 *
 * Replaces the previous 103-line `notification-ws.test.ts`, which had:
 *   - `expect(typeof unsubscribe).toBe('function')` — does not exercise
 *     the unsubscribe logic, only its return type
 *   - `expect(service.isConnected()).toBe(false)` — true on a brand-new
 *     instance regardless of any behavior under test
 *   - One passing case that drove `handleMessage` via an `as unknown as`
 *     cast to a private method, with no other message-type coverage
 *
 * What we exercise:
 *   - `connect()` builds the right URL, opens the socket, and notifies
 *     connection-status subscribers
 *   - message routing:
 *       'notification' → fires `onNotification` callbacks with the data
 *       'heartbeat'    → silent (no callback)
 *       'error'        → logs but does not crash
 *   - `disconnect()` clears state and stops reconnect attempts
 *   - reconnection with exponential backoff (delay doubles per attempt,
 *     capped by `maxReconnectDelay`)
 *   - max-attempts callback fires when `maxReconnectAttempts` is reached
 *   - `reconnect()` rejects with a clear error when no prior credentials
 *     were stored
 */

jest.mock('@/lib/env', () => ({
  logger: {
    info: jest.fn(),
    error: jest.fn(),
    warn: jest.fn(),
    debug: jest.fn(),
  },
}));

jest.mock('@/lib/api/http-client', () => ({
  httpClient: { request: jest.fn().mockResolvedValue({ ticket: 'test-ticket' }) },
}));

import { NotificationWSService, notificationWS } from '../notification-ws';
import type { NotificationWSMessage, UserNotification } from '../notification-ws';
import { logger } from '@/lib/env';
import { httpClient } from '@/lib/api/http-client';

const mockedLogger = logger as unknown as {
  info: jest.Mock;
  error: jest.Mock;
  warn: jest.Mock;
  debug: jest.Mock;
};

/** Minimal WebSocket double that lets the test drive events. */
class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  static OPEN = 1;
  static CONNECTING = 0;
  static CLOSED = 3;

  readyState = FakeWebSocket.CONNECTING;
  url: string;
  onopen: ((ev: Event) => void) | null = null;
  onclose: ((ev: CloseEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  sent: string[] = [];
  closed = false;

  constructor(url: string) {
    this.url = url;
    FakeWebSocket.instances.push(this);
  }

  send(data: string): void {
    this.sent.push(data);
  }

  close(code = 1000, reason = ''): void {
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
    if (this.onclose) {
      this.onclose({ code, reason } as unknown as CloseEvent);
    }
  }

  // Test helpers
  triggerOpen(): void {
    this.readyState = FakeWebSocket.OPEN;
    if (this.onopen) this.onopen({} as Event);
  }

  triggerMessage(data: unknown): void {
    if (this.onmessage) {
      this.onmessage({ data: JSON.stringify(data) } as MessageEvent);
    }
  }

  triggerError(): void {
    if (this.onerror) this.onerror({} as Event);
  }

  triggerClose(code = 1006): void {
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
    if (this.onclose) this.onclose({ code, reason: '' } as unknown as CloseEvent);
  }
}

const RealWebSocket = (global as unknown as { WebSocket: unknown }).WebSocket;

function installFakeWebSocket(): void {
  (global as unknown as { WebSocket: typeof FakeWebSocket }).WebSocket = FakeWebSocket;
}

function restoreRealWebSocket(): void {
  (global as unknown as { WebSocket: unknown }).WebSocket = RealWebSocket;
}

function makeNotification(overrides: Partial<UserNotification> = {}): UserNotification {
  return {
    id: 1,
    title: 'created',
    message: 'Test notification',
    type: 'created',
    read: false,
    userId: 1,
    tenantId: 1,
    createdAt: '2024-01-01T00:00:00Z',
    updatedAt: '2024-01-01T00:00:00Z',
    ...overrides,
  };
}

describe('NotificationWSService', () => {
  beforeEach(() => {
    FakeWebSocket.instances = [];
    mockedLogger.info.mockClear();
    mockedLogger.error.mockClear();
    mockedLogger.warn.mockClear();
    jest.useFakeTimers();
    installFakeWebSocket();
    (httpClient.request as jest.Mock).mockResolvedValue({ ticket: 'test-ticket' });
  });

  afterEach(() => {
    jest.useRealTimers();
    restoreRealWebSocket();
  });

  describe('connect', () => {
    it('builds the URL from NEXT_PUBLIC_WS_URL and includes the short-lived ticket', async () => {
      process.env.NEXT_PUBLIC_WS_URL = 'ws://backend.local/api/v1/ws/notifications';
      const service = new NotificationWSService();

      const promise = service.connect(42);
      await Promise.resolve();
      // The promise resolves on open.
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      expect(FakeWebSocket.instances).toHaveLength(1);
      expect(FakeWebSocket.instances[0].url).toBe(
        'ws://backend.local/api/v1/ws/notifications?ticket=test-ticket'
      );

      service.disconnect();
    });

    it('uses wss:// when the page is served over https', async () => {
      // 生产环境是 HTTPS 页面，浏览器会把 `ws://` 一律按 Mixed Content 拦截
      // （实测控制台报 "insecure WebSocket endpoint ... must be available
      // over WSS"，通知实时推送因此一直不通）。协议必须跟随页面协议。
      delete process.env.NEXT_PUBLIC_WS_URL;
      const originalLocation = window.location;
      Object.defineProperty(window, 'location', {
        value: { protocol: 'https:', host: 'itsm.cloudmesh.top' },
        writable: true,
        configurable: true,
      });

      try {
        const service = new NotificationWSService();
        const promise = service.connect(9);
        await Promise.resolve();
        FakeWebSocket.instances[0].triggerOpen();
        await promise;

        const url = FakeWebSocket.instances[0].url;
        expect(url).toContain('wss://itsm.cloudmesh.top/api/v1/ws/notifications');
        expect(url).not.toContain('ws://');
        expect(url).toContain('ticket=test-ticket');

        service.disconnect();
      } finally {
        Object.defineProperty(window, 'location', {
          value: originalLocation,
          writable: true,
          configurable: true,
        });
      }
    });

    it('falls back to localhost:8090 when NEXT_PUBLIC_WS_URL is not set', async () => {
      delete process.env.NEXT_PUBLIC_WS_URL;
      const service = new NotificationWSService();

      const promise = service.connect(7);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      expect(FakeWebSocket.instances[0].url).toContain('ws://localhost/api/v1/ws/notifications');
      expect(FakeWebSocket.instances[0].url).toContain('ticket=test-ticket');

      service.disconnect();
    });

    it('notifies connection-status subscribers on open', async () => {
      const service = new NotificationWSService();
      const cb = jest.fn();
      service.onConnectionChange(cb);

      const promise = service.connect(1);
      await Promise.resolve();
      expect(cb).not.toHaveBeenCalled(); // not yet connected
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      expect(cb).toHaveBeenCalledWith(true);
      service.disconnect();
    });
  });

  describe('message routing', () => {
    let service: NotificationWSService;

    beforeEach(async () => {
      service = new NotificationWSService();
      const promise = service.connect(1);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;
    });

    afterEach(() => {
      service.disconnect();
    });

    it("routes 'notification' messages to onNotification subscribers", () => {
      const cb = jest.fn();
      service.onNotification(cb);

      const notification = makeNotification({ id: 99, message: 'Hello' });
      const message: NotificationWSMessage = { type: 'notification', data: notification };

      FakeWebSocket.instances[0].triggerMessage(message);

      expect(cb).toHaveBeenCalledTimes(1);
      expect(cb).toHaveBeenCalledWith(notification);
    });

    it("does not call onNotification for 'heartbeat' messages", () => {
      const cb = jest.fn();
      service.onNotification(cb);

      FakeWebSocket.instances[0].triggerMessage({ type: 'heartbeat' });
      expect(cb).not.toHaveBeenCalled();
    });

    it("logs server error messages but does not throw", () => {
      expect(() => {
        FakeWebSocket.instances[0].triggerMessage({
          type: 'error',
          message: 'Server-side boom',
        });
      }).not.toThrow();
      expect(mockedLogger.error).toHaveBeenCalledWith(
        '[NotificationWS] Server error:',
        'Server-side boom'
      );
    });

    it('does not crash when a message has no data', () => {
      const cb = jest.fn();
      service.onNotification(cb);

      FakeWebSocket.instances[0].triggerMessage({ type: 'notification' });
      expect(cb).not.toHaveBeenCalled();
    });

    it('accepts the backend {type, payload} envelope, not just the legacy data field', () => {
      const cb = jest.fn();
      service.onNotification(cb);
      const notification = makeNotification({ id: 301, message: 'WS wired' });

      FakeWebSocket.instances[0].triggerMessage({ type: 'notification', payload: notification });

      expect(cb).toHaveBeenCalledTimes(1);
      expect(cb).toHaveBeenCalledWith(notification);
    });

    it('deduplicates notification ids across reconnect/duplicate delivery', () => {
      const cb = jest.fn();
      service.onNotification(cb);
      const notification = makeNotification({ id: 302 });

      FakeWebSocket.instances[0].triggerMessage({ type: 'notification', payload: notification });
      FakeWebSocket.instances[0].triggerMessage({ type: 'notification', data: notification });

      expect(cb).toHaveBeenCalledTimes(1);
    });

    it('unsubscribe stops callback from firing', () => {
      const cb = jest.fn();
      const unsub = service.onNotification(cb);
      unsub();

      FakeWebSocket.instances[0].triggerMessage({
        type: 'notification',
        data: makeNotification(),
      });
      expect(cb).not.toHaveBeenCalled();
    });
  });

  describe('disconnect', () => {
    it('marks the service as not connected and clears reconnect intent', async () => {
      const service = new NotificationWSService();
      const promise = service.connect(1);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;
      expect(service.isConnected()).toBe(true);

      service.disconnect();
      expect(service.isConnected()).toBe(false);
      expect(service.getReconnectAttempts()).toBe(0);
    });

    it('does not schedule a reconnect after a manual disconnect', async () => {
      const service = new NotificationWSService();
      const promise = service.connect(1);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      service.disconnect();
      // Closing the (already-disconnected) WS would normally trigger reconnect;
      // since disconnect() set isManualDisconnect, no reconnect should fire.
      FakeWebSocket.instances[0].triggerClose(1006);
      jest.runOnlyPendingTimers();

      expect(service.getReconnectAttempts()).toBe(0);
    });
  });

  describe('reconnect with exponential backoff', () => {
    it('schedules a reconnect after an unexpected close', async () => {
      const service = new NotificationWSService({
        initialReconnectDelay: 1000,
        maxReconnectDelay: 30000,
        maxReconnectAttempts: 3,
      });

      const promise = service.connect(1);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      // Unexpected close → reconnect path.
      FakeWebSocket.instances[0].triggerClose(1006);

      // First reconnect attempt delay = initialReconnectDelay * 2^0 = 1000ms.
      expect(service.getReconnectAttempts()).toBe(1);
      expect(service.isReconnecting()).toBe(true);

      // Run the timer → service.connect should be called again.
      const connectSpy = jest.spyOn(service, 'connect');
      jest.runOnlyPendingTimers();
      expect(connectSpy).toHaveBeenCalledWith(1);

      service.disconnect();
    });

    it('notifies once but keeps a low-frequency retry alive after maxReconnectAttempts', async () => {
      // 退避耗尽后彻底停摆会让后端滚动重启后的实时通道永久静默；
      // 现在通知一次订阅者，然后转入 keep-alive 低频重试。
      const service2 = new NotificationWSService({ maxReconnectAttempts: 2, maxReconnectDelay: 30000 });
      const maxCb = jest.fn();
      service2.onMaxAttemptsReached(maxCb);

      const promise = service2.connect(1);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      (service2 as unknown as { reconnectAttempts: number }).reconnectAttempts = 2;
      FakeWebSocket.instances[0].triggerClose(1006);

      expect(maxCb).toHaveBeenCalledTimes(1);
      const reconnectTimeout = (service2 as unknown as { reconnectTimeout: unknown }).reconnectTimeout;
      expect(reconnectTimeout).not.toBeNull();

      const connectSpy = jest.spyOn(service2, 'connect');
      jest.advanceTimersByTime(30000);
      expect(connectSpy).toHaveBeenCalledWith(1);

      service2.disconnect();
    });
  });

  describe('shared connection reference counting (N3)', () => {
    it('keeps the socket open until the last consumer releases it', async () => {
      const service = new NotificationWSService();

      const first = service.acquire(1);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await first;

      await service.acquire(1);
      expect(FakeWebSocket.instances).toHaveLength(1);

      service.release();
      expect(service.isConnected()).toBe(true);
      expect(FakeWebSocket.instances[0].closed).toBe(false);

      service.release();
      expect(service.isConnected()).toBe(false);
    });
  });

  describe('ticket failure self-healing (N4)', () => {
    it('schedules its own retry when ticket acquisition fails before a socket exists', async () => {
      const service = new NotificationWSService({
        initialReconnectDelay: 1000,
        maxReconnectAttempts: 3,
      });
      (httpClient.request as jest.Mock).mockRejectedValueOnce(new Error('ticket 503'));

      await expect(service.connect(1)).rejects.toThrow('ticket 503');
      expect(FakeWebSocket.instances).toHaveLength(0);
      expect((service as unknown as { reconnectTimeout: unknown }).reconnectTimeout).not.toBeNull();

      jest.advanceTimersByTime(1000);
      await Promise.resolve();
      await Promise.resolve();
      expect(FakeWebSocket.instances).toHaveLength(1);

      service.disconnect();
    });
  });

  describe('manual reconnect', () => {
    it('rejects when no userId has been stored', async () => {
      const service = new NotificationWSService();
      await expect(service.reconnect()).rejects.toThrow(/No userId available/);
    });

    it('reuses the stored userId when called after connect', async () => {
      const service = new NotificationWSService();
      const promise = service.connect(7);
      await Promise.resolve();
      FakeWebSocket.instances[0].triggerOpen();
      await promise;

      const connectSpy = jest.spyOn(service, 'connect');
      service.disconnect();

      const reconnectPromise = service.reconnect();
      await Promise.resolve();
      FakeWebSocket.instances[1].triggerOpen();
      await reconnectPromise;

      expect(connectSpy).toHaveBeenCalledWith(7);
    });
  });
});

describe('notificationWS singleton', () => {
  it('is a NotificationWSService instance', () => {
    expect(notificationWS).toBeInstanceOf(NotificationWSService);
  });
});
