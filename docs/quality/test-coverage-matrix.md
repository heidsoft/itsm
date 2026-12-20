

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


## r139 执行记录（QA-0374 读面富化裸主键反查静态棘轮守卫）

**更新（da23fc4a6）** 运行 `go test internal/layering/read_face_enrichment_scope_guard_test.go -count=1 -v` 通过。9 类关联，34 处历史例外。隔离叠加 #357、#361、#362 后旧清单失败，移除 9 处并核对两处行号后 25 处通过。

### 初版历史记录（已被上述实现取代）


> 隔离树 `/private/tmp/itsm-r139-enrichment-guard`，基线 `origin/main@29eb9a34d`（rebase 后；未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 守卫三例（修复后） | `go test ./internal/layering -run 'TestReadFaceEnrichment' -count=1 -v` | PASS（3/3，0.491s；全仓扫描 494 文件 / 14 命中文件 / 23 命中，基线 23） |
| 反向注入 A | 中和 `User.Get` 正则为 `User\.Get\(NEVER`（可编译，`MATCH_COUNT=1`） | FAIL（`bare-call hits = 2, want 3`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 反向注入 B | 中和 `WithUser|WithUploader` 正则（可编译，`MATCH_COUNT=1`） | FAIL（`bare-call hits = 1, want 3`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 反向注入 C | 向 `internal/services/ticket_workflow_service.go` 追加一条真裸 `c.User.Get(ctx, id)` 调用 | FAIL（`unscoped read-face user enrichment grew to 24 (baseline 23)`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 反向注入 D | 跳过 `stripGoComments`（注释串重新计入，可编译，`MATCH_COUNT=1`） | FAIL（`scoped-call fixture hits = 2, want 0`），`cp`+`cmp` 逐字恢复 BYTE_IDENTICAL |
| 恢复后复验 | 同守卫三例命令 | PASS（3/3，EXIT=0） |
| 包级回归 | `go test ./internal/layering -count=1` | 见本轮质量报告 |
| 判据口径 | 纯静态扫描 + 临时夹具自证，不依赖 PG / 浏览器；扫描数下限 400 文件 + 命中文件下限 10 防假绿 | 未执行 Playwright / 真实 PG / 场景 A–G（无隔离栈授权） |
