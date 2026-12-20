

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


## r140 执行记录（QA-0375 飞书出站被指派人跨租身份泄漏）

> 隔离树 `/private/tmp/itsm-r140-feishu-assignee-tenant`，基线 `origin/main@29eb9a34d`（未合并、未部署）。

| 判据 | 命令/口径 | 结果 |
|:---|:---|:---:|
| 判别用例（修复前） | `go test ./handlers/feishu -run 'TestTicketToFeishuTask_(CrossTenantAssigneeNotLeaked\|SameTenantAssigneeStillResolved)' -count=1 -v` | FAIL（精确红：`Should not be: "ou-STRANGER-B-QA0375"`；正控制 PASS） |
| 判别用例（修复后） | 同命令 | PASS（2/2，0.09s / 0.08s） |
| 反向注入（恢复裸 `User.Get(ctx, ticket.AssigneeID)`，`MATCH_COUNT=1`，可编译） | 同命令 | FAIL（同一负例精确红，正控制仍绿，判别力独立） |
| 逐字恢复 | `cp` + `cmp` vs FIXED 备份 | BYTE_IDENTICAL，SHA256 `7c41eba29856d9c54369d18109b7a19272da8dbe6d0fd19950e0eff682660449`；裸 `User.Get(ctx, ticket.AssigneeID)` 哨兵 0 |
| 包级结果 | `go test ./handlers/feishu -count=1` | PASS（2.379s，EXIT=0，存量全绿） |
| 判据口径 | 真实 ent + SQLite 内存库（`cache=shared&_fk=1`），两租户 + 他租/本租被指派人；测生产载荷构造器 `ticketToFeishuTask` | 未执行 Playwright / 真实 PG / 场景 A–G（无隔离栈授权） |
