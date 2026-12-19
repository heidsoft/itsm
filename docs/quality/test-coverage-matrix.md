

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

## r130 执行记录（QA-0370 工单通知收件人跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r130-notif-tenant`，基线 `origin/main@1120e34f957c`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./internal/services -run '^TestListTicketNotifications_NoCrossTenantRecipientLeak$' -count=1 -v` | FAIL（精确红：`"&{ID:3 Username:LEAK-Stranger-B ... Email:stranger-b-r130@example.com ... TenantID:2}" should not contain "LEAK-Stranger-B"`） |
| 判别用例（修复后） | 同命令 | PASS（1/1，0.09s） |
| 反向注入 A（只摘 `WithUser` 租户谓词，`MATCH_COUNT=1`） | 同命令 | FAIL（同一负例精确红，兜底固定仍绿） |
| 反向注入 B（只把兜底退回裸 `User.Get`，`MATCH_COUNT=1`） | 同命令 | FAIL（同一负例精确红，eager 固定仍绿） |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL，SHA256 `cc106fa32dcd3c4b09ce3836794bafc1fb5cbffdc2d4457ae2b5fdc141eda83e`；裸 `User.Get(ctx, notification.UserID)` / 无谓词 `WithUser()` 哨兵 0 |
| 包级结果 | `go test ./internal/services -count=1` | 见 `output/v65-r130-commercial-quality-report.md` |
| 判据口径 | 真实 ent + SQLite 内存库（`cache=shared&_fk=1`），两租户 + 一工单 + 两条通知（脏引用/正控制）；admin 角色可见全量 | 未执行 Playwright / 真实 PG / 场景 A–G（无隔离栈授权） |

