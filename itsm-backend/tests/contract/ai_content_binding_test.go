package contract

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// V3.0 §10 内容绑定的 HTTP 契约测试。
//
// 本轮要锁的两件事：
//  1. **底账存的是建议本体**，不是元数据摘要——操作者审批的「就是这份内容」，
//     审计必须能回答「批的是哪一份」。
//  2. **内容变了必须重新决策**——决策入口回传指纹，服务端比对失配即 409，
//     这正是「如果审批后操作参数发生变化，必须重新评估并重新审批」。
//
// 反例（修复前的形态）：底账只存 {summaryChars: 123} / {category, priority} 这类
// 元数据，审计无从还原被审批的内容；也没有任何机制能发现「内容已变」。

// seedAuditRowWithSuggestion 落一条带建议本体与指纹的审计行。
//
// fingerprint 由调用方显式传入：一处用真实指纹（校验生产指纹算法），
// 另一处用故意失配的值（构造「内容已变」场景）。
func seedAuditRowWithSuggestion(t *testing.T, db *sql.DB, tenantID int, body, fingerprint string) int {
	t.Helper()
	res, err := db.Exec(`
		INSERT INTO ai_feedbacks (created_at, tenant_id, user_id, request_id, kind, query, item_type, useful, score, notes, suggestion_body, suggestion_fingerprint)
		VALUES (datetime('now'), ?, 1, 'req-content', 'triage', 'ticket:1', 'ai_audit', true, 80, '', ?, ?)`,
		tenantID, body, fingerprint)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return int(id)
}

// readSuggestionBinding 读回底账的建议本体与指纹。
func readSuggestionBinding(t *testing.T, db *sql.DB, id int) (body string, fingerprint string) {
	t.Helper()
	require.NoError(t, db.QueryRow(
		"SELECT COALESCE(suggestion_body, ''), COALESCE(suggestion_fingerprint, '') FROM ai_feedbacks WHERE id = ?", id,
	).Scan(&body, &fingerprint))
	return body, fingerprint
}

// TestAIContBinding_ReadFaceReturnsSuggestionBody 是本轮主断言：
// 读面必须回显**被审批的建议本体**。
//
// 修复前：Audit Console 展示的 suggestion 只有 {summaryChars: 123} 这类
// 元数据——操作者点「采纳」时看到的根本不是被审批的内容。
func TestAIContBinding_ReadFaceReturnsSuggestionBody(t *testing.T) {
	db := newAuditLogsTestDB(t)
	body := `{"category":"network","priority":"P1","reasoning":"疑似链路抖动"}`
	id := seedAuditRowWithSuggestion(t, db, 1, body, "fp-abc123")

	r := newDecisionBindingRouter(t, db, 1, 100)
	data := decodeAuditEnvelope(t, doAuditLogs(t, r, "pageSize=100"))
	items := data["items"].([]interface{})
	require.Len(t, items, 1)
	item := items[0].(map[string]interface{})

	assert.Equal(t, float64(id), item["id"])
	assert.Equal(t, body, item["suggestionBody"], "读面必须回显被审批的建议本体")
	assert.Equal(t, "fp-abc123", item["suggestionFingerprint"], "读面必须回显内容指纹供决策入口回传")

	// 关键反例断言：suggestion（面向读面的元数据摘要）与 suggestionBody
	// （被审批的本体）是两个不同语义，不能混为一谈。
	assert.Contains(t, item, "suggestion")

	// external fact：读面回显必须与底账落库值一致，不能只是 HTTP 层拼装。
	storedBody, storedFP := readSuggestionBinding(t, db, id)
	assert.Equal(t, body, storedBody, "建议本体必须真实落库")
	assert.Equal(t, "fp-abc123", storedFP, "内容指纹必须真实落库")
}

// TestAIContBinding_DecisionWithMatchingFingerprintSucceeds 校验：
// 指纹一致时决策正常通过（内容比对不能把正常流程挡死）。
func TestAIContBinding_DecisionWithMatchingFingerprintSucceeds(t *testing.T) {
	db := newAuditLogsTestDB(t)
	id := seedAuditRowWithSuggestion(t, db, 1, `{"category":"network"}`, "fp-match")

	r := newDecisionBindingRouter(t, db, 1, 200)
	w := patchAuditDecision(t, r, id, `{"accepted":true,"suggestionFingerprint":"fp-match"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	accepted, decidedBy, _ := readDecisionBinding(t, db, id)
	assert.True(t, accepted.Valid)
	assert.True(t, accepted.Bool)
	assert.True(t, decidedBy.Valid, "决策者身份必须落库")
	assert.Equal(t, int64(200), decidedBy.Int64)
}

// TestAIContBinding_DecisionWithStaleFingerprintIsRejected 是本轮最关键的断言：
// **内容已变时必须拒绝决策**（V3.0 §10「审批后操作参数发生变化，必须重新评估
// 并重新审批」）。
//
// 修复前：PATCH 只按 id 更新 accepted，操作者拿着旧内容的判断去批一份
// 已被改写的内容，系统照单全收——这正是「形式化按钮」。
func TestAIContBinding_DecisionWithStaleFingerprintIsRejected(t *testing.T) {
	db := newAuditLogsTestDB(t)
	// 库内当前内容是 X（指纹 fp-current）
	id := seedAuditRowWithSuggestion(t, db, 1, `{"category":"software"}`, "fp-current")

	r := newDecisionBindingRouter(t, db, 1, 300)
	// 决策方读到的是旧内容 Y（指纹 fp-stale）
	w := patchAuditDecision(t, r, id, `{"accepted":true,"suggestionFingerprint":"fp-stale"}`)

	require.Equal(t, http.StatusConflict, w.Code, "内容已变时必须 409 拒绝决策：%s", w.Body.String())
	var envelope map[string]interface{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
	assert.Equal(t, float64(4090), envelope["code"], "必须是冲突码而非参数错误")

	// 零写入：拒绝后 accepted 不得被翻转。
	accepted, decidedBy, decidedAt := readDecisionBinding(t, db, id)
	assert.False(t, accepted.Valid, "被拒绝的决策不得写入 accepted")
	assert.False(t, decidedBy.Valid, "被拒绝的决策不得写入决策者")
	assert.False(t, decidedAt.Valid, "被拒绝的决策不得写入决策时间")
}

// TestAIContBinding_DecisionWithoutFingerprintStillWorks 锁住兼容路径：
// 未携带指纹时不做内容比对，决策照常通过。
//
// 这是刻意设计：旧客户端不携带指纹，若因此全部不可用就是把「补一个能力」
// 变成「打断既有功能」。但这条路径**不提供**内容保护——它只是兼容，
// 不是「内容一定没变」的证明。
func TestAIContBinding_DecisionWithoutFingerprintStillWorks(t *testing.T) {
	db := newAuditLogsTestDB(t)
	id := seedAuditRowWithSuggestion(t, db, 1, `{"category":"network"}`, "fp-current")

	r := newDecisionBindingRouter(t, db, 1, 400)
	w := patchAuditDecision(t, r, id, `{"accepted":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	accepted, _, _ := readDecisionBinding(t, db, id)
	assert.True(t, accepted.Valid)
	assert.True(t, accepted.Bool)
}

// TestAIContBinding_DecisionAgainstNonAuditRowIsRejected 校验：
// 指纹比对不得越过 item_type='ai_audit' 边界——普通反馈行不可被决策。
func TestAIContBinding_DecisionAgainstNonAuditRowIsRejected(t *testing.T) {
	db := newAuditLogsTestDB(t)
	res, err := db.Exec(`
		INSERT INTO ai_feedbacks (created_at, tenant_id, user_id, request_id, kind, query, item_type, useful, score, notes, suggestion_body, suggestion_fingerprint)
		VALUES (datetime('now'), 1, 1, 'req-plain', 'triage', 'q', 'ai_feedback', true, 80, '', '{"a":1}', 'fp-plain')`)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)

	r := newDecisionBindingRouter(t, db, 1, 500)
	w := patchAuditDecision(t, r, int(id), `{"accepted":true,"suggestionFingerprint":"fp-plain"}`)
	require.Equal(t, http.StatusNotFound, w.Code, "非 ai_audit 行不可决策：%s", w.Body.String())
}

// TestAIContBinding_CrossTenantContentStillRejected 校验：
// 内容绑定不得削弱租户隔离——跨租户决策仍 404 且零写入。
func TestAIContBinding_CrossTenantContentStillRejected(t *testing.T) {
	db := newAuditLogsTestDB(t)
	id := seedAuditRowWithSuggestion(t, db, 2, `{"category":"network"}`, "fp-other")

	r := newDecisionBindingRouter(t, db, 1, 600)
	w := patchAuditDecision(t, r, id, `{"accepted":true,"suggestionFingerprint":"fp-other"}`)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	accepted, decidedBy, _ := readDecisionBinding(t, db, id)
	assert.False(t, accepted.Valid, "跨租户决策必须零写入")
	assert.False(t, decidedBy.Valid)
}

// TestAIContBinding_ContentFingerprintIsStableAcrossReads 校验：
// 同一行多次读面返回的指纹恒等——决策方据此回传才有效。
//
// 指纹若在两次读之间漂移，决策方回传的值就会与库内不符，每次决策都被
// 误判为「内容已变」，审批流直接瘫痪。
func TestAIContBinding_ContentFingerprintIsStableAcrossReads(t *testing.T) {
	db := newAuditLogsTestDB(t)
	id := seedAuditRowWithSuggestion(t, db, 1, `{"category":"network","priority":"P1"}`, "fp-stable")

	r := newDecisionBindingRouter(t, db, 1, 700)
	for i := 0; i < 5; i++ {
		data := decodeAuditEnvelope(t, doAuditLogs(t, r, "pageSize=100"))
		items := data["items"].([]interface{})
		require.Len(t, items, 1)
		item := items[0].(map[string]interface{})
		require.Equal(t, float64(id), item["id"])
		assert.Equal(t, "fp-stable", item["suggestionFingerprint"], "第 %d 次读指纹漂移了", i)
	}
}

// TestAIContBinding_MissingFingerprintColumnIsNotFatal 校验：
// 存量行没有绑定值时读面不得报错——迁移前的老数据要能正常显示。
func TestAIContBinding_MissingFingerprintColumnIsNotFatal(t *testing.T) {
	db := newAuditLogsTestDB(t)
	// 只写老字段，suggestion_body / suggestion_fingerprint 留 NULL。
	seedAuditFeedbacks(t, db, 1, "legacy", 1)

	r := newDecisionBindingRouter(t, db, 1, 800)
	data := decodeAuditEnvelope(t, doAuditLogs(t, r, "pageSize=100"))
	items := data["items"].([]interface{})
	require.Len(t, items, 1)
	item := items[0].(map[string]interface{})

	// 存量行不得凭空出现绑定值（那会假装有内容被绑定了）。
	assert.NotContains(t, item, "suggestionBody", "存量行不得凭空出现建议本体")
	assert.NotContains(t, item, "suggestionFingerprint", "存量行不得凭空出现内容指纹")

	// 且存量行仍可正常决策（兼容路径）。
	w := patchAuditDecision(t, r, 1, `{"accepted":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
