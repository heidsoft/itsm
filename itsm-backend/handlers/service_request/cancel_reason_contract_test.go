package service_request

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"itsm-backend/common"
	"itsm-backend/dto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCancelServiceRequestPersistsReason 锁定「取消原因（选填）」端到端契约：
// 详情页取消弹窗收集的原因经 PUT /service-requests/{id}/status 的 comment 提交后，
// 必须持久化并在响应与再次 GET 的 formData.cancelReason 中读回，且不清空原表单字段；
// 超过 500 字必须在写入前拒绝（状态保持 submitted）。
func TestCancelServiceRequestPersistsReason(t *testing.T) {
	r, _, _, _, catID := srSetup(t)

	code, createResp := srDoHTTPReq(t, r, http.MethodPost, "/api/v1/service-requests",
		dto.CreateServiceRequestRequest{
			CatalogID: catID, Title: "CancelReason-" + srUID(), Reason: "initial",
			ComplianceAck: true, FormData: map[string]any{"businessTag": "keep-me"},
		})
	require.Equal(t, http.StatusOK, code, "body=%s", srStr(createResp))
	require.Equal(t, common.SuccessCode, createResp.Code, "body=%s", srStr(createResp))
	id := int(createResp.Data.(map[string]interface{})["id"].(float64))

	reason := "需求变更，暂时不需要了"
	code, cancelResp := srDoHTTPReq(t, r, http.MethodPut, "/api/v1/service-requests/"+strconv.Itoa(id)+"/status",
		map[string]any{"status": "cancelled", "comment": reason})
	require.Equal(t, http.StatusOK, code, "body=%s", srStr(cancelResp))
	require.Equal(t, common.SuccessCode, cancelResp.Code, "body=%s", srStr(cancelResp))

	formData, ok := cancelResp.Data.(map[string]interface{})["formData"].(map[string]interface{})
	require.True(t, ok, "响应必须携带 formData，body=%s", srStr(cancelResp))
	assert.Equal(t, reason, formData["cancelReason"], "取消响应应立即回传 cancelReason")
	assert.Equal(t, "keep-me", formData["businessTag"], "写入取消原因不得覆盖原表单字段")

	_, getResp := srDoHTTPReq(t, r, http.MethodGet, "/api/v1/service-requests/"+strconv.Itoa(id), nil)
	require.Equal(t, common.SuccessCode, getResp.Code, "body=%s", srStr(getResp))
	got := getResp.Data.(map[string]interface{})
	assert.Equal(t, "cancelled", got["status"])
	gotForm, ok := got["formData"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, reason, gotForm["cancelReason"], "数据库读回必须保留取消原因")
	assert.Equal(t, "keep-me", gotForm["businessTag"])

	code, create2 := srDoHTTPReq(t, r, http.MethodPost, "/api/v1/service-requests",
		dto.CreateServiceRequestRequest{
			CatalogID: catID, Title: "TooLongCancel-" + srUID(), Reason: "initial", ComplianceAck: true,
		})
	require.Equal(t, common.SuccessCode, create2.Code)
	id2 := int(create2.Data.(map[string]interface{})["id"].(float64))

	code, over := srDoHTTPReq(t, r, http.MethodPut, "/api/v1/service-requests/"+strconv.Itoa(id2)+"/status",
		map[string]any{"status": "cancelled", "comment": strings.Repeat("因", 501)})
	assert.Equal(t, http.StatusBadRequest, code, "501 字取消原因必须在写库前拒绝，body=%s", srStr(over))
	assert.Equal(t, common.ParamErrorCode, over.Code, "body=%s", srStr(over))

	_, get2 := srDoHTTPReq(t, r, http.MethodGet, "/api/v1/service-requests/"+strconv.Itoa(id2), nil)
	require.Equal(t, common.SuccessCode, get2.Code)
	assert.Equal(t, "submitted", get2.Data.(map[string]interface{})["status"], "超长原因被拒后不得部分取消")
}
