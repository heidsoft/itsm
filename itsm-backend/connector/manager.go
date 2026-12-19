package connector

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
)

// Manager 负责"已注册连接器" + "已配置实例" 的生命周期管理
// 多个租户、每个租户可挂多个同名连接器实例（例如：飞书A区机器人 + 飞书B区机器人）
type Manager struct {
	registry *Registry
	logger   *zap.SugaredLogger

	mu              sync.RWMutex
	instances       map[string]*instance // key = tenantID + "/" + connectorName + "/" + instanceID
	inboundHandlers map[string]PollingInboundHandler
	ctx             context.Context
	cancel          context.CancelFunc
}

type instance struct {
	cfg           Config
	conn          Connector
	lastSuccessAt time.Time
	lastFailureAt time.Time
	lastError     string
}

// NewManager 创建管理器
func NewManager(registry *Registry, logger *zap.SugaredLogger) *Manager {
	if registry == nil {
		registry = Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		registry:        registry,
		logger:          logger,
		instances:       make(map[string]*instance),
		inboundHandlers: make(map[string]PollingInboundHandler),
		ctx:             ctx,
		cancel:          cancel,
	}
}

func (m *Manager) SetInboundHandler(connectorName string, handler PollingInboundHandler) {
	m.mu.Lock()
	m.inboundHandlers[connectorName] = handler
	instances := make([]*instance, 0)
	for _, inst := range m.instances {
		if inst.cfg.Name == connectorName {
			instances = append(instances, inst)
		}
	}
	m.mu.Unlock()
	for _, inst := range instances {
		if receiver, ok := inst.conn.(PollingReceiver); ok {
			receiver.SetInboundHandler(handler)
			_ = receiver.Start(m.ctx)
		}
	}
}

func instanceKey(c Config) string {
	return fmt.Sprintf("%d/%s/%s", c.TenantID, c.Name, c.Provider)
}

// Provision 根据配置创建/更新一个连接器实例
func (m *Manager) Provision(ctx context.Context, cfg Config) error {
	if !cfg.Enabled {
		m.Revoke(cfg)
		return nil
	}
	factory, ok := m.registry.Get(cfg.Name)
	if !ok {
		return fmt.Errorf("connector %q not registered", cfg.Name)
	}
	c := factory()
	if err := c.Init(ctx, cfg); err != nil {
		return fmt.Errorf("connector %q init failed: %w", cfg.Name, err)
	}
	m.mu.Lock()
	k := instanceKey(cfg)
	previous := m.instances[k]
	m.instances[k] = &instance{cfg: cfg, conn: c}
	handler := m.inboundHandlers[cfg.Name]
	m.mu.Unlock()
	if previous != nil {
		_ = previous.conn.Close()
	}
	if receiver, ok := c.(PollingReceiver); ok && handler != nil {
		receiver.SetInboundHandler(handler)
		if err := receiver.Start(m.ctx); err != nil {
			m.Revoke(cfg)
			return fmt.Errorf("connector %q polling start failed: %w", cfg.Name, err)
		}
	}
	if m.logger != nil {
		m.logger.Infow("connector provisioned",
			"tenant", cfg.TenantID, "name", cfg.Name, "provider", cfg.Provider)
	}
	return nil
}

// Revoke 关闭并移除一个实例
func (m *Manager) Revoke(cfg Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := instanceKey(cfg)
	inst, ok := m.instances[k]
	if !ok {
		return
	}
	_ = inst.conn.Close()
	delete(m.instances, k)
	if m.logger != nil {
		m.logger.Infow("connector revoked", "tenant", cfg.TenantID, "name", cfg.Name)
	}
}

// Get 根据租户+名称取出连接器
func (m *Manager) Get(tenantID int, name string) (Connector, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, inst := range m.instances {
		if inst.cfg.TenantID == tenantID && inst.cfg.Name == name && inst.cfg.Enabled {
			return inst.conn, true
		}
	}
	return nil, false
}

// GetByCallbackInstanceID resolves a public webhook without exposing an enumerable tenant ID.
func (m *Manager) GetByCallbackInstanceID(name, callbackInstanceID string) (Connector, int, bool) {
	if callbackInstanceID == "" {
		return nil, 0, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var matched *instance
	for _, inst := range m.instances {
		id, _ := SettingString(inst.cfg.Settings, "callbackInstanceId")
		if inst.cfg.Name == name && inst.cfg.Enabled && id == callbackInstanceID {
			// A public callback identifier must resolve to exactly one tenant.
			// Fail closed on legacy/corrupt duplicate configuration instead of
			// selecting a tenant according to randomized map iteration order.
			if matched != nil {
				return nil, 0, false
			}
			matched = inst
		}
	}
	if matched == nil || matched.cfg.TenantID <= 0 {
		return nil, 0, false
	}
	return matched.conn, matched.cfg.TenantID, true
}

// ListByTenant 列出某租户所有运行中的连接器
func (m *Manager) ListByTenant(tenantID int) []Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Config, 0)
	for _, inst := range m.instances {
		if inst.cfg.TenantID == tenantID {
			out = append(out, inst.cfg)
		}
	}
	return out
}

// Send 通过指定连接器发送消息，同时记录 last_success_at / last_failure_at，
// 供运维 dashboard 与 health 端点展示最近一次成败。
func (m *Manager) Send(ctx context.Context, tenantID int, name string, msg *Message) error {
	c, ok := m.Get(tenantID, name)
	if !ok {
		return fmt.Errorf("connector %q not provisioned for tenant %d", name, tenantID)
	}
	err := c.Send(ctx, msg)
	m.recordSendOutcome(tenantID, name, err)
	return err
}

func (m *Manager) recordSendOutcome(tenantID int, name string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, inst := range m.instances {
		if inst.cfg.TenantID == tenantID && inst.cfg.Name == name {
			now := time.Now()
			if err != nil {
				inst.lastFailureAt = now
				inst.lastError = "发送失败"
			} else {
				inst.lastSuccessAt = now
			}
			return
		}
	}
}

// HealthCheckAll 对所有运行中的连接器做健康检查；返回结果包含上次 Send 成功 / 失败时间。
func (m *Manager) HealthCheckAll(ctx context.Context) map[string]HealthStatus {
	m.mu.RLock()
	insts := make([]*instance, 0, len(m.instances))
	for _, v := range m.instances {
		insts = append(insts, v)
	}
	m.mu.RUnlock()
	return m.healthCheckInstances(ctx, insts)
}

// HealthCheckTenant 只检查指定租户的连接器。
//
// 与 HealthCheckAll 的区别是安全边界：健康检查会真实拨号到第三方（SMTP / 飞书 / 钉钉），
// 租户级只读接口不能借这个调用去探测别家租户的端点，否则等于给出跨租户的连通性探针。
func (m *Manager) HealthCheckTenant(ctx context.Context, tenantID int) map[string]HealthStatus {
	m.mu.RLock()
	insts := make([]*instance, 0, len(m.instances))
	for _, v := range m.instances {
		if v.cfg.TenantID == tenantID {
			insts = append(insts, v)
		}
	}
	m.mu.RUnlock()
	return m.healthCheckInstances(ctx, insts)
}

func (m *Manager) healthCheckInstances(ctx context.Context, insts []*instance) map[string]HealthStatus {
	out := make(map[string]HealthStatus, len(insts))
	for _, ins := range insts {
		key := fmt.Sprintf("%d/%s/%s", ins.cfg.TenantID, ins.cfg.Name, ins.cfg.Provider)
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		status := ins.conn.HealthCheck(cctx)
		cancel()
		if status.CheckedAt.IsZero() {
			// 探针实现可以不起草时间戳，但"刚刚检查过"这一事实由 Manager 掌握。
			// 由这里统一落戳，避免 API 把 0001-01-01 当成最后检查时间返回。
			status.CheckedAt = time.Now()
		}
		if !status.OK {
			status.Message = "连接器健康检查失败"
		}
		// 不能修改连接器复用的结果，也不能在拨号期间持有 Manager 锁。
		extra := make(map[string]interface{}, len(status.Extra)+3)
		for k, v := range status.Extra {
			extra[k] = v
		}
		status.Extra = extra
		m.mu.RLock()
		if !ins.lastSuccessAt.IsZero() {
			status.Extra["lastSendSuccessAt"] = ins.lastSuccessAt
		}
		if !ins.lastFailureAt.IsZero() {
			status.Extra["lastSendFailureAt"] = ins.lastFailureAt
			if ins.lastError != "" {
				status.Extra["lastSendError"] = ins.lastError
			}
		}
		m.mu.RUnlock()
		out[key] = status
	}
	return out
}

// CloseAll 关闭所有连接器（用于优雅停机）
func (m *Manager) CloseAll() {
	m.cancel()
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, inst := range m.instances {
		_ = inst.conn.Close()
		delete(m.instances, k)
	}
}
