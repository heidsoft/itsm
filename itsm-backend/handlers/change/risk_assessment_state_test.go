package change

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"itsm-backend/ent"
	"itsm-backend/ent/user"
	"itsm-backend/middleware"
)

// 回归：GET /changes/:id/risk-assessment 在「尚未评估」时返回 data:null，
// CLI 只能报 ok:true 但拿不到任何内容 —— 调用方无法区分「未评估」「变更不存在」
// 「能力缺失」。现在恒返回对象并由 assessed 显式判别，变更不存在时明确 404。

func decodeRiskData(t *testing.T, w *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()
	var envelope struct {
		Code int                        `json:"code"`
		Data map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
	require.Zero(t, envelope.Code, w.Body.String())
	return envelope.Data
}

func TestGetRiskAssessment_UnassessedIsExplicit(t *testing.T) {
	r, _, repo := setupTestHandler(t)
	c := createTestChange(repo, 1, 1)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/changes/"+strconv.Itoa(c.ID)+"/risk-assessment", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), `"data":null`, "未评估不得返回 data:null")

	data := decodeRiskData(t, w)
	require.JSONEq(t, "false", string(data["assessed"]))
	require.Equal(t, strconv.Itoa(c.ID), string(data["changeId"]))
	require.NotContains(t, data, "id", "未评估不得下发 id:0 的假记录")
}

func TestGetRiskAssessment_UnknownChangeIs404(t *testing.T) {
	r, _, _ := setupTestHandler(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/changes/99999/risk-assessment", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	var envelope struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	require.Equal(t, 4004, envelope.Code)
}

func TestGetRiskAssessment_AssessedMarksTrue(t *testing.T) {
	r, _, repo := setupTestHandler(t)
	c := createTestChange(repo, 1, 1)
	repo.riskAssess[c.ID] = &RiskAssessment{
		ID:              7,
		ChangeID:        c.ID,
		TenantID:        1,
		RiskLevel:       "high",
		RiskDescription: "核心链路变更",
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/changes/"+strconv.Itoa(c.ID)+"/risk-assessment", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	data := decodeRiskData(t, w)
	require.JSONEq(t, "true", string(data["assessed"]))
	require.JSONEq(t, "7", string(data["id"]))
	require.JSONEq(t, `"high"`, string(data["riskLevel"]))
	require.JSONEq(t, `"核心链路变更"`, string(data["riskDescription"]))
}

// ---------------------------------------------------------------------------
// 职责分离（V15.1 已确认业务规则 3「变更风险评估必须由非申请人完成」）
//
// 修复前：PUT /changes/:id/risk 完全不校验操作人与变更申请人的关系，
// 申请人可以给自己的变更填一个「低风险」，让后续审批门禁失去意义。
// 全仓检索确认此前**没有任何**实现（无职责分离谓词、无 assessed_by 字段）。
//
// 修复后（两道闸）：
//  1. handler 层：操作人须具备 change:approve 权限（QA-0418 已确认口径：
//     评估人须为具备变更审批权限的用户），否则 403；
//  2. service 层：操作人不得是变更申请人（changes.created_by），否则 403。
// 拒绝路径不得落任何风险评估记录。
// ---------------------------------------------------------------------------

// riskScopeFixture 用真实 ent client 装配 change 域，使权限码判定走真实链路。
type riskScopeFixture struct {
	r          *gin.Engine
	client     *ent.Client
	repo       *EntRepository
	tenantID   int
	requester  int
	assessor   int
	noPermUser int
}

func newRiskScopeFixture(t *testing.T) *riskScopeFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	// change_risk_assessments 没有 Ent schema（走独立 raw SQL 仓储），
	// 因此必须像 rollback_step_repository_test.go 那样自己开 *sql.DB 并建表。
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-"))
	db, err := sql.Open("sqlite3", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := ent.NewClient(ent.Driver(entsql.OpenDB("sqlite3", db)))
	t.Cleanup(func() { _ = client.Close() })
	require.NoError(t, client.Schema.Create(context.Background()))
	_, err = db.ExecContext(context.Background(), `
		CREATE TABLE change_risk_assessments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			change_id INTEGER NOT NULL,
			tenant_id INTEGER NOT NULL,
			risk_level TEXT NOT NULL DEFAULT 'medium',
			risk_description TEXT,
			impact_analysis TEXT,
			mitigation_measures TEXT,
			contingency_plan TEXT,
			risk_owner TEXT,
			risk_review_date DATETIME,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`)
	require.NoError(t, err)

	ctx := context.Background()
	tenant := client.Tenant.Create().SetName("租户A").SetCode("risk-scope-a").
		SetDomain("risk-scope-a.example.com").SetStatus("active").SaveX(ctx)

	newUser := func(username string, role user.Role) int {
		return client.User.Create().SetUsername(username).SetEmail(username + "@example.com").
			SetName(username).SetPasswordHash("hash").SetRole(role).
			SetActive(true).SetTenantID(tenant.ID).SaveX(ctx).ID
	}
	// requester 用 admin 角色（内置角色显式持有 change:approve），确保被拒原因是
	// 「申请人自评」而不是「缺权限」——两道闸必须能分别被触发。
	requester := newUser("risk-requester", user.RoleAdmin)
	assessor := newUser("risk-assessor", user.RoleAdmin)
	// noPermUser 用 end_user 角色：没有 change:approve，用于验证权限闸。
	noPermUser := newUser("risk-noperm", user.RoleEndUser)

	logger := zaptest.NewLogger(t).Sugar()
	repo := NewEntRepository(client, db)
	svc := NewService(repo, client, logger, nil)
	handler := NewHandler(svc)

	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		// 每次请求按 query 里的 actor / role 切换身份（同一路由挂多身份）。
		actorID, _ := strconv.Atoi(c.Query("actor"))
		role := c.Query("role")
		if role == "" {
			role = "admin"
		}
		c.Set("user_id", actorID)
		c.Set("role", role)
		c.Set("roles", []string{role})
		c.Set("tenant_id", tenant.ID)
		c.Set("client", client)
		c.Set(middleware.TenantContextKey, &middleware.TenantContext{TenantID: tenant.ID})
		c.Next()
	})
	r.PUT("/api/v1/changes/:id/risk", handler.UpdateRisk)
	return &riskScopeFixture{
		r:          r,
		client:     client,
		repo:       repo,
		tenantID:   tenant.ID,
		requester:  requester,
		assessor:   assessor,
		noPermUser: noPermUser,
	}
}

func (f *riskScopeFixture) createChange(t *testing.T, createdBy int) *Change {
	t.Helper()
	ctx := context.Background()
	created, err := f.repo.Create(ctx, &Change{
		Title:         "风险评估职责分离用例",
		Description:   "描述",
		Justification: "理由",
		Type:          "normal",
		Status:        "draft",
		Priority:      "medium",
		ImpactScope:   "low",
		RiskLevel:     "low",
		CreatedBy:     createdBy,
		TenantID:      f.tenantID,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	})
	require.NoError(t, err)
	return created
}

func (f *riskScopeFixture) putRisk(t *testing.T, changeID, actorID int, level string) *httptest.ResponseRecorder {
	t.Helper()
	return f.putRiskAs(t, changeID, actorID, "admin", level)
}

func (f *riskScopeFixture) putRiskAs(t *testing.T, changeID, actorID int, role, level string) *httptest.ResponseRecorder {
	t.Helper()
	body := strings.NewReader(`{"riskLevel":"` + level + `","riskDescription":"风险说明"}`)
	req := httptest.NewRequest(http.MethodPut,
		"/api/v1/changes/"+strconv.Itoa(changeID)+"/risk?actor="+strconv.Itoa(actorID)+"&role="+role, body)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

func riskEnvelopeCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var envelope struct {
		Code int `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
	return envelope.Code
}

// 申请人自评 → 403，且不落任何风险评估记录。
func TestUpdateRisk_RequesterCannotAssessOwnChange(t *testing.T) {
	f := newRiskScopeFixture(t)
	c := f.createChange(t, f.requester)

	w := f.putRisk(t, c.ID, f.requester, "low")

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, 2003, riskEnvelopeCode(t, w), w.Body.String())
	// 拒绝路径必须无副作用：不得落任何风险评估记录。
	ra, err := f.repo.GetRiskAssessment(context.Background(), c.ID, f.tenantID)
	require.NoError(t, err)
	require.Nil(t, ra, "申请人自评不得落库")
}

// 非申请人（他人，具备 change:approve）评估 → 200 放行并落库。
func TestUpdateRisk_NonRequesterCanAssess(t *testing.T) {
	f := newRiskScopeFixture(t)
	c := f.createChange(t, f.requester)

	w := f.putRisk(t, c.ID, f.assessor, "high")

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ra, err := f.repo.GetRiskAssessment(context.Background(), c.ID, f.tenantID)
	require.NoError(t, err)
	require.NotNil(t, ra, "非申请人评估应当落库")
	require.Equal(t, "high", ra.RiskLevel)
}

// 缺变更审批权限 → 403（权限闸），不落库。
func TestUpdateRisk_MissingApprovePermissionIsRejected(t *testing.T) {
	f := newRiskScopeFixture(t)
	c := f.createChange(t, f.requester)

	// end_user 没有 change:approve：权限闸应先于职责分离闸拒绝。
	w := f.putRiskAs(t, c.ID, f.noPermUser, "end_user", "medium")

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	ra, err := f.repo.GetRiskAssessment(context.Background(), c.ID, f.tenantID)
	require.NoError(t, err)
	require.Nil(t, ra, "缺权限不得落库")
}
