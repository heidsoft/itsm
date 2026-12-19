


## V5.2 r124 — 工单关单活动历史（QA-0366）

| 项 | 证据 |
|:---|:---|
| 隔离树 / 基线 | `fix/v5.2-r124-ticket-history-closed` / `origin/main@8f6f90c11`（未合并 / 未部署） |
| 新增用例 | 并入既有 `itsm-backend/internal/services/ticket_service_ext_test.go::TestTicketService_GetTicketActivity_ClosedEntry`（2 子例；真实 ent + SQLite 内存库 + 既有 ticketFixture；C.6.4 产物面 388=388） |
| 覆盖 | ① `resolved → closed` 后历史含 `closed` 活动、details「工单已关闭」、`createdAt` 与工单 `ClosedAt` 相等；② 未关闭工单无 `closed` 活动（防无条件伪造） |
| 修复前 | 正例精确红（`Should be true` / 关单后历史无 closed），负例 PASS；EXIT=1（0.170s） |
| 反向注入 | `if false && tkt.ClosedAt != nil`（`MATCH_COUNT=1`，可编译）→ 正例再精确红、负例仍绿，判别力独立；EXIT=1（0.268s） |
| 逐字恢复 | `cp` + `cmp` 逐字恢复 `BYTE_IDENTICAL`，SHA256 `9b5686c6efdea51d9658d136e3703e3d24b5e73a6cdd6da75b0e7a1dfe776589` |
| 包级结果 | `go test ./internal/services ./handlers/ticket -count=1`（结果见本轮质量报告） |
| 证据口径 | 服务层证据链；未执行 Playwright E2E / 真实 PG / 场景 A–G，不标记通过 |
