package sla

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"
	"itsm-backend/ent/sladefinition"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
)

// QA-0451：sla_definitions.priority 是 SLA 匹配引擎的键，不是展示字段。
// 匹配链（internal/services/ticket_sla_service.go getSLADefinition）先用
// Priority(priority) 精确匹配，未命中再回落 PriorityIsNil() 的通用定义，最后
// 才落到硬编码 60/480 分钟默认值。原写面从 DTO（无 binding 约束）经 handler、
// service 到 repository 全程透传，任何字符串都能以 200 存下，于是缺陷形态不是
// 报错而是静默错配：
//   - 拼错的档位（"critcial"）永不被匹配，该优先级的工单拿到别的时限；
//   - 空串本意是「不限优先级」的通用定义，却存成 ''（非 NULL），连兜底查询也
//     匹配不上，整条定义变成列表里看得见、引擎里用不上的死配置。
//
// 因此本文件锁定两件事：词表外取值 fail closed（400/4000 且零写入），
// 空值归一为 NULL（让兜底谓词真的能命中）。判据放在域 service，覆盖非 HTTP 入口。

// slaDefinitionPost 走真实 handler 路由，返回 HTTP status 与统一信封。
func slaDefinitionPost(t *testing.T, r http.Handler, method, path string, body interface{}) (int, *common.Response) {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	resp := &common.Response{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), resp), "status=%d body=%s", w.Code, w.Body.String())
	return w.Code, resp
}

// slaDefinitionPath 拼出真实路由上的定义详情路径（PUT /api/v1/sla/definitions/:id）。
func slaDefinitionPath(id int) string {
	return "/api/v1/sla/definitions/" + strconv.Itoa(id)
}

func TestSLAHandler_CreateDefinitionRejectsUnknownPriority(t *testing.T) {
	r, client, tenantID := setupSLAHandler(t)
	ctx := context.Background()

	// "critcial" 是漏写一个字母的真实拼写错误，前端下拉能挡住，
	// 但 API/导入/脚本调用挡不住——判据必须在服务端。
	body := slaTemplateCreateBody("事件 P1 词表回归")
	body.Priority = "critcial"

	status, resp := slaDefinitionPost(t, r, http.MethodPost, "/api/v1/sla/definitions", body)
	require.Equal(t, http.StatusBadRequest, status,
		"词表外优先级必须被拒绝（基线返回 200 并存成死配置），body=%s", slaStr(resp))
	require.Equal(t, common.BadRequestCode, resp.Code, "业务码必须是 4000，body=%s", slaStr(resp))
	assert.Contains(t, resp.Message, "low",
		"拒绝文案必须列出可用档位，否则操作员不知道该改成什么：body=%s", slaStr(resp))
	assert.Contains(t, resp.Message, "critical", "拒绝文案必须列出可用档位：body=%s", slaStr(resp))

	count, err := client.SLADefinition.Query().Where(sladefinition.TenantID(tenantID)).Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 0, count, "被拒绝的定义一行都不许落库")
}

func TestSLAHandler_CreateDefinitionNormalizesBlankPriority(t *testing.T) {
	r, client, tenantID := setupSLAHandler(t)
	ctx := context.Background()

	// 空串 = 不限优先级的通用定义，存储层必须是 NULL 才能被
	// PriorityIsNil() 兜底查询命中（'' IS NULL 为假）。
	body := slaTemplateCreateBody("通用兜底 SLA")
	body.Priority = ""

	status, resp := slaDefinitionPost(t, r, http.MethodPost, "/api/v1/sla/definitions", body)
	require.Equal(t, http.StatusOK, status, "空优先级应按「通用定义」接受，body=%s", slaStr(resp))

	data := resp.Data.(map[string]interface{})
	id := int(data["id"].(float64))
	isNil, err := client.SLADefinition.Query().
		Where(sladefinition.ID(id), sladefinition.TenantID(tenantID), sladefinition.PriorityIsNil()).
		Exist(ctx)
	require.NoError(t, err)
	require.True(t, isNil,
		"空优先级必须写 NULL，否则匹配引擎的通用兜底永远查不到这条定义")
}

// TestSLAHandler_CreateDefinitionAcceptsFullTicketVocabulary 是判别用例两侧的
// 控制项（基线同样通过）：证明拒绝来自词表而非误伤，五档工单优先级全部可用。
func TestSLAHandler_CreateDefinitionAcceptsFullTicketVocabulary(t *testing.T) {
	r, client, _ := setupSLAHandler(t)
	ctx := context.Background()

	for _, priority := range []string{"low", "medium", "high", "urgent", "critical"} {
		body := slaTemplateCreateBody("档位 " + priority)
		body.Priority = priority

		status, resp := slaDefinitionPost(t, r, http.MethodPost, "/api/v1/sla/definitions", body)
		require.Equal(t, http.StatusOK, status, "priority=%s 必须可用，body=%s", priority, slaStr(resp))

		data := resp.Data.(map[string]interface{})
		fresh, err := client.SLADefinition.Get(ctx, int(data["id"].(float64)))
		require.NoError(t, err)
		assert.Equal(t, priority, fresh.Priority, "回读必须等于写入档位")
	}
}

func TestSLAHandler_UpdateDefinitionPriorityVocabulary(t *testing.T) {
	r, client, tenantID := setupSLAHandler(t)
	ctx := context.Background()

	create := slaTemplateCreateBody("升级路径词表回归")
	create.Priority = "medium"
	status, resp := slaDefinitionPost(t, r, http.MethodPost, "/api/v1/sla/definitions", create)
	require.Equal(t, http.StatusOK, status, "前置数据构造失败，body=%s", slaStr(resp))
	id := int(resp.Data.(map[string]interface{})["id"].(float64))

	t.Run("非法档位被拒且存量值不变", func(t *testing.T) {
		for _, bad := range []string{"URGENT", "p0", "critcial"} {
			status, resp := slaDefinitionPost(t, r, http.MethodPut, slaDefinitionPath(id),
				dto.UpdateSLADefinitionRequest{Priority: ptrSLAString(bad)})
			require.Equal(t, http.StatusBadRequest, status,
				"priority=%q 必须拒绝（大小写敏感，引擎按精确匹配），body=%s", bad, slaStr(resp))

			fresh, err := client.SLADefinition.Get(ctx, id)
			require.NoError(t, err)
			assert.Equal(t, "medium", fresh.Priority, "非法更新不得改动已有时限档位")
		}
	})

	t.Run("空串更新归一为 NULL", func(t *testing.T) {
		status, resp := slaDefinitionPost(t, r, http.MethodPut, slaDefinitionPath(id),
			dto.UpdateSLADefinitionRequest{Priority: ptrSLAString("")})
		require.Equal(t, http.StatusOK, status, "改为通用定义应被接受，body=%s", slaStr(resp))

		isNil, err := client.SLADefinition.Query().
			Where(sladefinition.ID(id), sladefinition.TenantID(tenantID), sladefinition.PriorityIsNil()).
			Exist(ctx)
		require.NoError(t, err)
		require.True(t, isNil, "更新为空必须落 NULL，否则该定义从精确匹配与兜底两侧同时消失")
	})

	// 同一写面的第二条链路：编辑时不提交 priority，原实现仍会无条件
	// SetPriority(existing.Priority)，把存量 NULL（通用定义）覆写成 ''。
	// '' 既不等于任何档位、也不满足兜底的 IS NULL，等于「改个名字就把 SLA 改死」。
	t.Run("仅改名的编辑不得把 NULL 降级成空串", func(t *testing.T) {
		generic, err := client.SLADefinition.Create().
			SetName("存量通用 SLA-" + slaUniqueID()).
			SetServiceType("incident").
			SetResponseTime(30).
			SetResolutionTime(240).
			SetIsActive(true).
			SetTenantID(tenantID).
			Save(ctx)
		require.NoError(t, err)

		wasNil, err := client.SLADefinition.Query().
			Where(sladefinition.ID(generic.ID), sladefinition.PriorityIsNil()).Exist(ctx)
		require.NoError(t, err)
		require.True(t, wasNil, "夹具必须是 NULL 优先级的通用定义，否则本用例不成立")

		status, resp := slaDefinitionPost(t, r, http.MethodPut, slaDefinitionPath(generic.ID),
			dto.UpdateSLADefinitionRequest{Name: ptrSLAString("只改名字")})
		require.Equal(t, http.StatusOK, status, "body=%s", slaStr(resp))

		stillNil, err := client.SLADefinition.Query().
			Where(sladefinition.ID(generic.ID), sladefinition.PriorityIsNil()).Exist(ctx)
		require.NoError(t, err)
		require.True(t, stillNil, "未提交 priority 时不得覆写该列，否则通用定义失去兜底匹配")
	})

	t.Run("合法档位可继续修改", func(t *testing.T) {
		status, resp := slaDefinitionPost(t, r, http.MethodPut, slaDefinitionPath(id),
			dto.UpdateSLADefinitionRequest{Priority: ptrSLAString("urgent")})
		require.Equal(t, http.StatusOK, status, "body=%s", slaStr(resp))

		fresh, err := client.SLADefinition.Get(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, "urgent", fresh.Priority)
	})
}

// TestService_CreateDefinitionRejectsUnknownPriority 把判据钉在域 service 上：
// 若只给 DTO 加 binding tag，非 HTTP 调用方（seed、模板安装、未来的内部编排）
// 仍可写入死配置。
func TestService_CreateDefinitionRejectsUnknownPriority(t *testing.T) {
	_, client, tenantID := setupSLAHandler(t)
	ctx := context.Background()
	svc := NewService(NewEntRepository(client), zaptest.NewLogger(t).Sugar())

	before, err := client.SLADefinition.Query().Where(sladefinition.TenantID(tenantID)).Count(ctx)
	require.NoError(t, err)

	created, err := svc.CreateDefinition(ctx, &SLADefinition{
		Name:           "内部调用非法档位",
		ServiceType:    "incident",
		Priority:       "asap",
		ResponseTime:   30,
		ResolutionTime: 240,
		IsActive:       true,
		TenantID:       tenantID,
	})
	require.Error(t, err, "非 HTTP 入口同样必须 fail closed")
	require.Nil(t, created, "拒绝时不得返回半成品定义")

	var appErr *common.AppError
	require.True(t, errors.As(err, &appErr), "必须返回可映射 HTTP 语义的 AppError，实际 %T", err)
	assert.Equal(t, http.StatusBadRequest, appErr.HTTPStatus, "参数性拒绝不得映射成 500")

	after, err := client.SLADefinition.Query().Where(sladefinition.TenantID(tenantID)).Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, before, after, "service 层拒绝后不得留下写入")

	// 更新面同一判据：先造合法定义，再尝试写入词表外档位。
	valid, err := svc.CreateDefinition(ctx, &SLADefinition{
		Name:           "内部调用合法档位",
		ServiceType:    "incident",
		Priority:       "high",
		ResponseTime:   30,
		ResolutionTime: 240,
		IsActive:       true,
		TenantID:       tenantID,
	})
	require.NoError(t, err)

	_, err = svc.UpdateDefinition(ctx, valid)
	require.NoError(t, err, "合法档位更新不得被新判据误伤")

	valid.Priority = "Critical "
	_, err = svc.UpdateDefinition(ctx, valid)
	require.Error(t, err, "更新面同样必须拒绝（大小写错误与尾随空格都不在词表内）")

	var updateErr *common.AppError
	require.True(t, errors.As(err, &updateErr))
	assert.Equal(t, http.StatusBadRequest, updateErr.HTTPStatus)

	fresh, err := client.SLADefinition.Get(ctx, valid.ID)
	require.NoError(t, err)
	assert.Equal(t, "high", fresh.Priority, "被拒的更新不得改动存量行")
}
