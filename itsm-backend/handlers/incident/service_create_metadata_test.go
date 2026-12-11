package incident

import (
	"context"
	"fmt"
	"testing"
	"time"

	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestCreateIncidentPersistsRequestMetadata 锁住 POST /incidents 手动创建路径上
// 请求体携带的业务元数据必须真正落库并回显。
//
// 2026-12-11 prod 实测发现的静默缺陷：CreateIncidentRequest.Metadata 有字段、
// handler.Create 也透传了 Metadata: req.Metadata，但 handlers/incident/service.go
// 的 Create 为在同事务写 command outbox 而复刻了一份 tx.Incident.Create() 建库语句，
// 那份语句漏了 SetMetadata——于是接口 200、库里 metadata 列却是 NULL，PUT 更新
// 路径（走 repository_impl.go:Create，有 SetMetadata）却能落库，行为不一致。
//
// 元数据是告警来源、CI 关联、跟进工单等执行证据的载体（r48 恢复确认就依赖
// metadata 里的 ticketId/alertId），创建时丢失等于证据链从源头断裂。
// 同族被复刻语句漏掉的还有 source/subcategory/impact_analysis/is_automated，
// 一并纳入断言，防止「只修一个字段、其余继续静默丢失」。
func TestCreateIncidentPersistsRequestMetadata(t *testing.T) {
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:inc_meta_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	t.Cleanup(func() { _ = client.Close() })

	tenant, err := client.Tenant.Create().
		SetName("元数据测试租户").SetCode("incmeta").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	reporter, err := client.User.Create().
		SetUsername("incmeta-reporter").SetEmail("incmeta@example.com").
		SetName("Reporter").SetPasswordHash("hash").SetRole("end_user").
		SetActive(true).SetTenantID(tenant.ID).Save(ctx)
	require.NoError(t, err)

	svc := NewService(newMockRepository(), client, nil, nil, nil, nil, nil, zap.NewNop().Sugar())

	meta := map[string]interface{}{
		"alertId":       "wms-err-meta-1",
		"ticketId":      77,
		"cloudProvider": "aliyun",
	}
	impactAnalysis := map[string]interface{}{"affectedUsers": 12, "technicalImpact": "分拣线中断"}

	created, err := svc.Create(ctx, tenant.ID, &Incident{
		Title:          "元数据落库验证",
		Description:    "d",
		Priority:       "high",
		Severity:       "high",
		Impact:         "high",
		Urgency:        "high",
		Category:       "application",
		Subcategory:    "wms",
		ImpactAnalysis: impactAnalysis,
		Source:         "monitoring",
		Metadata:       meta,
		IsAutomated:    true,
		ReporterID:     reporter.ID,
	})
	require.NoError(t, err)

	// 1) 落库必须是调用方给的值（此前为 NULL / schema 默认，且无报错）
	row, err := client.Incident.Get(ctx, created.ID)
	require.NoError(t, err)
	require.NotNil(t, row.Metadata, "创建时 metadata 必须落库，不能是 NULL")
	assert.Equal(t, "wms-err-meta-1", row.Metadata["alertId"])
	assert.Equal(t, float64(77), row.Metadata["ticketId"], "JSON 列数字读出为 float64")
	assert.Equal(t, "aliyun", row.Metadata["cloudProvider"])
	assert.Equal(t, "wms", row.Subcategory, "subcategory 不得被复刻建库语句漏掉")
	assert.Equal(t, "monitoring", row.Source, "source 不得被 schema 默认 manual 覆盖")
	assert.Equal(t, true, row.IsAutomated, "is_automated 不得被复刻建库语句漏掉")
	require.NotNil(t, row.ImpactAnalysis)
	assert.Equal(t, float64(12), row.ImpactAnalysis["affectedUsers"], "JSON 列数字读出为 float64")

	// 2) 创建响应必须与库一致（此前回显不含这些字段）
	require.NotNil(t, created.Metadata)
	assert.Equal(t, "wms-err-meta-1", created.Metadata["alertId"])
	assert.Equal(t, "wms", created.Subcategory)
	assert.Equal(t, "monitoring", created.Source)
	assert.Equal(t, true, created.IsAutomated)

	// 3) 反保护：未传 metadata 时保持 Optional 语义（不臆造）、source 沿用 manual 默认
	fallbackTenant, err := client.Tenant.Create().
		SetName("元数据测试租户2").SetCode("incmeta2").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	fallbackReporter, err := client.User.Create().
		SetUsername("incmeta-reporter-2").SetEmail("incmeta2@example.com").
		SetName("Reporter").SetPasswordHash("hash").SetRole("end_user").
		SetActive(true).SetTenantID(fallbackTenant.ID).Save(ctx)
	require.NoError(t, err)

	fallback, err := svc.Create(ctx, fallbackTenant.ID, &Incident{
		Title: "无元数据", Description: "d", Priority: "low", ReporterID: fallbackReporter.ID,
	})
	require.NoError(t, err)
	fallbackRow, err := client.Incident.Get(ctx, fallback.ID)
	require.NoError(t, err)
	assert.Nil(t, fallbackRow.Metadata, "未传 metadata 时不得臆造")
	assert.Equal(t, "manual", fallbackRow.Source, "未传 source 时沿用 schema 默认 manual")
}
