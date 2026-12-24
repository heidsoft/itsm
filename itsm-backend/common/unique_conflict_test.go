package common

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// QA-0358：唯一约束冲突是客户端可修复的资源冲突，必须返回 409/4090 与
// 可操作文案，而不是 500/5001「服务器内部错误」。
//
// 本文件用真实 ent + 内存 SQLite 唯一约束抛出 *ent.ConstraintError（不是手写
// 错误字符串），确保测的是「驱动层唯一冲突 → 错误分类」这条真实链路。
// 反向验证要点：
//   - 去掉 classifyError 的唯一冲突分支 → 两个正向用例在 HTTP 状态码断言上红；
//   - 把分支放宽成「所有 ent 约束错误 → 409」→ 外键违规负例在 500 断言上红
//     （把服务端缺陷伪装成客户端冲突）；
//   - 仅按字符串匹配而不要求 ent.IsConstraintError → 既有
//     TestFailWithErr_DoesNotLeakRawError（裸 errors.New + duplicate key 文案）
//     在 500 断言上红（驱动层裸错误必须继续按内部错误处理）。

func openUniqueConstraintDB(t *testing.T) *ent.Client {
	t.Helper()
	dsn := fmt.Sprintf("file:unique_conflict_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// uniqueViolationErr 制造一个真实的 ent 唯一约束冲突并返回与生产同形的包装错误
// （ConfigurationItemService.CreateCI 用 fmt.Errorf("...: %w", err) 包装后交给
// handler 的 RespondError）。
func uniqueViolationErr(t *testing.T) error {
	t.Helper()
	client := openUniqueConstraintDB(t)
	ctx := context.Background()
	_, err := client.Tenant.Create().SetName("租户甲").SetCode("qa0358-dup").Save(ctx)
	require.NoError(t, err)
	_, err = client.Tenant.Create().SetName("租户乙").SetCode("qa0358-dup").Save(ctx)
	require.Error(t, err)
	require.True(t, ent.IsConstraintError(err), "fixture 必须是 ent 约束错误，实际: %v", err)
	return fmt.Errorf("failed to create configuration item: %w", err)
}

func TestRespondError_UniqueConstraintConflictIs409(t *testing.T) {
	err := uniqueViolationErr(t)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/cmdb/cis", nil)

	RespondError(c, err, "创建配置项失败")

	assert.Equal(t, http.StatusConflict, w.Code, "唯一约束冲突必须是 409，不能是 500 毛刺")
	var resp Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, ConflictCode, resp.Code)
	assert.NotEmpty(t, resp.Message)
	assert.NotEqual(t, "创建配置项失败", resp.Message, "唯一冲突必须给出可操作文案，而不是落回 handler 兜底")
	// 驱动层细节（表名/索引名/SQL 关键字）不得透出。
	assert.NotContains(t, w.Body.String(), "UNIQUE")
	assert.NotContains(t, w.Body.String(), "unique")
	assert.NotContains(t, w.Body.String(), "tenants")
	assert.NotContains(t, w.Body.String(), "constraint")
}

func TestFailWithErr_UniqueConstraintConflictIs409(t *testing.T) {
	err := uniqueViolationErr(t)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/tenants", nil)

	FailWithErr(c, err, "创建失败")

	assert.Equal(t, http.StatusConflict, w.Code)
	var resp Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, ConflictCode, resp.Code)
	assert.Equal(t, "创建失败", resp.Message, "FailWithErr 保持 handler 文案权威")
	assert.NotContains(t, w.Body.String(), "UNIQUE")
	assert.NotContains(t, w.Body.String(), "tenants")
}

// 负例：外键违规同样是 *ent.ConstraintError，但不是客户端可修复的唯一冲突，
// 必须继续按内部错误（500/5001）暴露，不能被「一律 409」掩盖成用户错误。
func TestRespondError_ForeignKeyViolationStays500(t *testing.T) {
	client := openUniqueConstraintDB(t)
	ctx := context.Background()
	_, err := client.User.Create().
		SetUsername("qa0358-orphan").
		SetEmail("qa0358-orphan@example.invalid").
		SetName("孤儿用户").
		SetPasswordHash("x").
		SetTenantID(999999).
		Save(ctx)
	require.Error(t, err)
	require.True(t, ent.IsConstraintError(err), "fixture 必须是 ent 约束错误，实际: %v", err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/users", nil)

	RespondError(c, err, "创建用户失败")

	assert.Equal(t, http.StatusInternalServerError, w.Code, "外键违规不得伪装成 409 资源冲突")
	var resp Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, InternalErrorCode, resp.Code)
	assert.Equal(t, "创建用户失败", resp.Message)
}

// 负例：领域错误（BusinessError）永远优先于驱动层分类，自带文案不得被
// 唯一冲突通用文案覆盖——即使 Detail 里带驱动层关键词。
func TestRespondError_BusinessErrorPrecedesUniqueConflict(t *testing.T) {
	err := NewBusinessError(ConflictCode, "该序列号已被其他配置项占用", "UNIQUE constraint failed: configuration_items.serial_number")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/cmdb/cis", nil)

	RespondError(c, err, "创建配置项失败")

	assert.Equal(t, http.StatusConflict, w.Code)
	var resp Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, ConflictCode, resp.Code)
	assert.Equal(t, "该序列号已被其他配置项占用", resp.Message)
	assert.NotContains(t, w.Body.String(), "UNIQUE")
}
