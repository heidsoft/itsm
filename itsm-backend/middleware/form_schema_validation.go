package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"

	"github.com/gin-gonic/gin"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/servicecatalog"
	"itsm-backend/handlers/service_catalog"
)

// ValidateCatalogFormSchema 在真实服务请求创建入口按目录 formSchema 校验 formData。
//
// 设计边界：
//   - 读取后逐字节还原 c.Request.Body，保持 handler 的 ShouldBindJSON 语义不变；
//   - 目录按租户谓词在 SQL 层收窄，不信任请求体中的租户字段；
//   - 旧目录 formSchema 为空时直接放行，完整保留通用合规字段与历史申请兼容；
//   - schema 已配置但格式损坏、或提交字段不满足约束时显式 400 拒绝，绝不静默绕过。
func ValidateCatalogFormSchema(client *ent.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != "POST" || client == nil {
			c.Next()
			return
		}
		var body struct {
			CatalogID int                    `json:"catalogId"`
			FormData  map[string]interface{} `json:"formData"`
		}
		// 解析失败或缺少 catalogId 时交给 handler 输出它自己的参数错误，避免双重口径。
		rawBody, err := io.ReadAll(c.Request.Body)
		c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
		if err != nil || json.Unmarshal(rawBody, &body) != nil || body.CatalogID <= 0 {
			c.Next()
			return
		}
		tenantID := c.GetInt("tenant_id")
		if tenantID <= 0 {
			common.Fail(c, common.AuthFailedCode, "租户信息缺失")
			return
		}
		catalog, err := client.ServiceCatalog.Query().
			Where(
				servicecatalog.ID(body.CatalogID),
				servicecatalog.TenantID(tenantID),
			).
			Only(c.Request.Context())
		if err != nil {
			// 目录不存在/跨租户交 handler 统一 404；真实 DB 故障 fail-closed。
			if ent.IsNotFound(err) {
				c.Next()
				return
			}
			common.RespondError(c, err, "表单配置校验失败")
			return
		}
		schema, err := service_catalog.ParseFormSchema(catalog.FormSchema)
		if err != nil {
			common.Fail(c, common.ParamErrorCode, "目录表单配置无效："+err.Error())
			return
		}
		if errs := service_catalog.ValidateFormSubmission(schema, body.FormData); len(errs) > 0 {
			common.Fail(c, common.ParamErrorCode, strings.Join(errs, "；"))
			return
		}
		c.Next()
	}
}
