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

// TestServiceRequestReasonLengthMatchesFrontend2000 锁定申请理由 2000 字符契约：
// 前端 TextArea maxLength=2000，后端 Create/Update 也必须接受 ≤2000 并拒绝 2001，
// 不允许用户在页面填 501~2000 字后提交才收到笼统的「请求参数错误」。
func TestServiceRequestReasonLengthMatchesFrontend2000(t *testing.T) {
	r, _, _, _, catID := srSetup(t)

	reason600 := strings.Repeat("申", 600)
	create := dto.CreateServiceRequestRequest{
		CatalogID: catID, Title: "Reason600-" + srUID(), Reason: reason600, ComplianceAck: true,
	}
	code, resp := srDoHTTPReq(t, r, http.MethodPost, "/api/v1/service-requests", create)
	require.Equal(t, http.StatusOK, code, "body=%s", srStr(resp))
	require.Equal(t, common.SuccessCode, resp.Code, "body=%s", srStr(resp))
	id := int(resp.Data.(map[string]interface{})["id"].(float64))

	_, getResp := srDoHTTPReq(t, r, http.MethodGet, "/api/v1/service-requests/"+strconv.Itoa(id), nil)
	require.Equal(t, common.SuccessCode, getResp.Code, "body=%s", srStr(getResp))
	assert.Equal(t, reason600, getResp.Data.(map[string]interface{})["reason"], "600 字理由必须完整落库读回")

	reason2000 := strings.Repeat("理", 2000)
	code, updResp := srDoHTTPReq(t, r, http.MethodPut, "/api/v1/service-requests/"+strconv.Itoa(id),
		dto.UpdateServiceRequestRequest{Reason: reason2000})
	require.Equal(t, http.StatusOK, code, "body=%s", srStr(updResp))
	require.Equal(t, common.SuccessCode, updResp.Code, "body=%s", srStr(updResp))

	_, getResp = srDoHTTPReq(t, r, http.MethodGet, "/api/v1/service-requests/"+strconv.Itoa(id), nil)
	require.Equal(t, common.SuccessCode, getResp.Code)
	assert.Equal(t, reason2000, getResp.Data.(map[string]interface{})["reason"], "2000 字边界理由必须完整落库读回")

	tooLong := strings.Repeat("超", 2001)
	code, overCreate := srDoHTTPReq(t, r, http.MethodPost, "/api/v1/service-requests",
		dto.CreateServiceRequestRequest{CatalogID: catID, Title: "TooLong", Reason: tooLong, ComplianceAck: true})
	assert.Equal(t, http.StatusBadRequest, code, "body=%s", srStr(overCreate))
	assert.Equal(t, common.ParamErrorCode, overCreate.Code, "body=%s", srStr(overCreate))

	code, overUpdate := srDoHTTPReq(t, r, http.MethodPut, "/api/v1/service-requests/"+strconv.Itoa(id),
		dto.UpdateServiceRequestRequest{Reason: tooLong})
	assert.Equal(t, http.StatusBadRequest, code, "body=%s", srStr(overUpdate))
	assert.Equal(t, common.ParamErrorCode, overUpdate.Code, "body=%s", srStr(overUpdate))

	_, getResp = srDoHTTPReq(t, r, http.MethodGet, "/api/v1/service-requests/"+strconv.Itoa(id), nil)
	require.Equal(t, common.SuccessCode, getResp.Code)
	assert.Equal(t, reason2000, getResp.Data.(map[string]interface{})["reason"], "2001 字被拒后不得改写原值")
}
