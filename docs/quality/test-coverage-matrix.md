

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

## §r129 QA-0369 仪表盘团队负载跨租姓名富化回归

| 项 | 证据 |
|:---|:---|
| 用例文件 | `internal/services/dashboard_overview_failclosed_test.go` 1 例（并入既有文件，C.6.4 388 不增长） |
| 覆盖 | 他租受指人姓名/用户名不得出现在团队负载；本租受指人姓名必须正常展示（正控制） |
| 修复前 | 精确红：`"LEAK-Stranger-B" should not contain "LEAK-Stranger-B"`（API 200 假成功） |
| 反向注入 | 移除 `user.TenantID(tenantID)`（MATCH_COUNT=1，可编译）→ 同一负例再精确红 |
| 逐字恢复 | `cp` + `cmp` 逐字恢复 BYTE_IDENTICAL，SHA256 `0ead4502…`，生产代码哨兵零命中 |
| 证据口径 | SQLite 内存库 + 真实 ent；覆盖 `getTeamWorkload` 服务层，其 HTTP 入口 `GET /api/v1/dashboard/overview` 已核对路由注册；未执行 Playwright / 真实 PG / 场景 A–G |

