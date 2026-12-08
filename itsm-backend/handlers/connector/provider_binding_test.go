package connector

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"itsm-backend/connector"
	"itsm-backend/connector/marketplace"
	"itsm-backend/ent/enttest"
)

// providerBindingStub 的 manifest.Provider 是权威值 "canonical"。
// 请求体可伪造任意 provider，服务端必须以 manifest 为准绑定实例键。
type providerBindingStub struct{}

func (s *providerBindingStub) Manifest() connector.Manifest {
	return connector.Manifest{
		Name:                "binding-stub",
		Version:             "1.0.0",
		Title:               "绑定桩",
		Provider:            "canonical",
		Type:                connector.TypeCustom,
		Capabilities:        []connector.Capability{connector.CapHealthCheck},
		RequiredPermissions: []string{"connector.write"},
	}
}
func (s *providerBindingStub) Init(_ context.Context, _ connector.Config) error { return nil }
func (s *providerBindingStub) Send(_ context.Context, _ *connector.Message) error {
	return nil
}

func (s *providerBindingStub) HealthCheck(_ context.Context) connector.HealthStatus {
	return connector.HealthStatus{OK: true}
}
func (s *providerBindingStub) Close() error { return nil }

type bindingFixture struct {
	handler *Handler
	manager *connector.Manager
	store   *connector.PersistentConfigStore
}

func newBindingFixture(t *testing.T) *bindingFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:provider-binding?mode=memory&cache=shared&_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	store, err := connector.NewPersistentConfigStore(client, "test-connector-encryption-key")
	require.NoError(t, err)
	reg := connector.NewRegistry()
	reg.Register(func() connector.Connector { return &providerBindingStub{} })
	mgr := connector.NewManager(reg, zap.NewNop().Sugar())
	h := NewHandler(mgr, reg, marketplace.New(), zap.NewNop().Sugar(), nil)
	h.SetPersistentStore(store)
	return &bindingFixture{handler: h, manager: mgr, store: store}
}

func provisionBinding(t *testing.T, h *Handler, body string) int {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/connectors/configs", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("tenant_id", 1)
	h.Provision(c)
	return w.Code
}

// 核心Bug：请求体把 provider 伪造成 "forged"，服务端必须以 manifest.Provider
// ("canonical") 为准建实例键并落库，否则同一 name 会衍生多个实例键，
// manager.Get/Send 只按 name 取第一个（map 随机）→ 消息随机命中、Revoke 键不匹配残留。
func TestProvision_BindsProviderToManifestAuthoritative(t *testing.T) {
	f := newBindingFixture(t)

	code := provisionBinding(t, f.handler,
		`{"name":"binding-stub","provider":"forged","enabled":true,"credentials":{},"settings":{}}`)
	require.Equal(t, 200, code, "请求体伪造 provider 不应导致失败，服务端应静默以 manifest 为准")

	// 内存实例键必须用 manifest.Provider，而非请求体的 forged。
	cfgs := f.manager.ListByTenant(1)
	require.Len(t, cfgs, 1, "只能有一个实例键")
	assert.Equal(t, "canonical", cfgs[0].Provider,
		"实例 provider 必须绑定 manifest.Provider（权威值），不得采用请求体伪造值")

	// 落库同样以 manifest.Provider 为准——重启 rehydrate 后实例键保持一致。
	stored, err := f.store.LoadAll(context.Background())
	require.NoError(t, err)
	require.Len(t, stored, 1)
	assert.Equal(t, "canonical", stored[0].Provider, "落库 provider 必须是 manifest 权威值")

	// 只按 name 即可取到实例（Send/Get 的调用口径），且就是那个权威实例。
	_, ok := f.manager.Get(1, "binding-stub")
	assert.True(t, ok, "Get 按 name 必须能命中唯一实例")
}

// 反向保护：请求体 provider 与 manifest 一致时行为不变，不能因修复破坏合法配置。
func TestProvision_MatchingProviderStillWorks(t *testing.T) {
	f := newBindingFixture(t)
	code := provisionBinding(t, f.handler,
		`{"name":"binding-stub","provider":"canonical","enabled":true,"credentials":{},"settings":{}}`)
	require.Equal(t, 200, code)
	cfgs := f.manager.ListByTenant(1)
	require.Len(t, cfgs, 1)
	assert.Equal(t, "canonical", cfgs[0].Provider)
}

// 反向保护：provider 留空（前端可能不传）时也能以 manifest 权威值建键，不产生空 provider 实例。
func TestProvision_EmptyProviderFallsBackToManifest(t *testing.T) {
	f := newBindingFixture(t)
	code := provisionBinding(t, f.handler,
		`{"name":"binding-stub","enabled":true,"credentials":{},"settings":{}}`)
	require.Equal(t, 200, code)
	cfgs := f.manager.ListByTenant(1)
	require.Len(t, cfgs, 1)
	assert.Equal(t, "canonical", cfgs[0].Provider, "空 provider 必须回落到 manifest 权威值")
}

// 并发/重复配置：同名反复配置（即便每次 provider 不同）始终只有一个实例键，
// 且 provider 恒为 manifest 权威值——证明同名多实例随机命中被根除。
func TestProvision_RepeatedCallsKeepSingleAuthoritativeKey(t *testing.T) {
	f := newBindingFixture(t)
	for _, p := range []string{"forged-a", "canonical", "forged-b"} {
		body := `{"name":"binding-stub","provider":"` + p + `","enabled":true,"credentials":{},"settings":{}}`
		require.Equal(t, 200, provisionBinding(t, f.handler, body))
	}
	cfgs := f.manager.ListByTenant(1)
	require.Len(t, cfgs, 1, "反复配置同名连接器只能有一个实例键")
	assert.Equal(t, "canonical", cfgs[0].Provider)
	assert.Equal(t, 0, strings.Count(strings.ToLower(cfgs[0].Provider), "forged"))
}
