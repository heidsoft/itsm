

## r126 执行记录（PIR 审查人 QA-0367）

> 隔离树 `fix/v5.3-r126-pir-reviewer`，基线 `origin/main@8f6f90c11`（未合并、未部署）。

| 命令 / 注入 | 环境 | 结果 | 备注 |
|:---|:---|:---|:---|
| `go test ./handlers/change -run 'TestCreatePIR_(PersistsReviewerIdentity\|OptionalFieldsSurviveFailedSecondWrite)' -count=1 -v` | 修复前 | **FAIL / EXIT=1** | `reviewerId` 响应与库内均为 0；第二例 nil-pointer panic（`pir_service.go:128`） |
| 反向注入 1：删除 `SetReviewerID(reviewerID).`（`MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 审查人断言精确红（expected 9 / actual 0） |
| 反向注入 2：恢复二次 UPDATE 且失败时置 `pir=nil`（`MATCH_COUNT=1`，可编译） | 修复后 | **FAIL / EXIT=1** | 仅第二例红，复现 panic 路径 |
| `cp` + `cmp` 逐字恢复 `pir_service.go` | 修复后 | **BYTE_IDENTICAL** | 两路注入后均还原 |
| `go test ./handlers/change -run 'TestCreatePIR_' -count=1 -v` | 修复后 | **PASS / EXIT=0** | 4/4，0.436s |
| `go test ./handlers/change -count=1` | 修复后 | **PASS / EXIT=0** | 整包 5.728s |

**新增用例**（`handlers/change/pir_service_test.go`，并入既有文件）：`TestCreatePIR_PersistsReviewerIdentity`（响应 + 数据库双断言）与 `TestCreatePIR_OptionalFieldsSurviveFailedSecondWrite`（ent hook 注入二次写入失败，断言无 panic、全部可选字段落库）。

## r131 执行记录（QA-0371 单工单评分详情读面跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r131-rating-tenant`，基线 `origin/main@fcfad8a1d`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/ticket_rating -run 'TestGetRatingNoCrossTenantRaterNameLeak' -count=1 -v` | FAIL（精确红：`Should be empty, but was LEAK-Rater-Stranger-B`，HTTP 200） |
| 判别用例（修复后） | 同命令 | PASS（1/1，0.06s；同租正控制 `Local-Rater-A` 正常解析） |
| 反向注入（恢复裸 `User.Get(ctx, ticketEntity.RatedBy)`，MATCH_COUNT=1，可编译） | 同命令 | FAIL（同一负例精确红，判别力独立） |
| 逐字恢复 | `cp` + `cmp` service.go vs FIXED 备份 | BYTE_IDENTICAL；SHA256 `ef3f85d6...`；裸 `User.Get(ctx, ticketEntity.RatedBy)` 哨兵 0 |
| 整包测试 | `go test ./handlers/ticket_rating -count=1` | PASS（0.679s，EXIT=0，存量全绿） |
| E2E / 真实 PG / 场景 A–G | 未执行 | NOT_RUN（本轮纯 Go 后端读面修复，未部署、无浏览器/PG 授权） |

