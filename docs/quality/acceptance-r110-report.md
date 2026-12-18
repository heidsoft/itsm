# V4.0 r110 — 真实环境稳定性与真实业务闭环验收报告（第四阶段）

- **基线**：`origin/main@8f6f90c11`（v1.6.79）
- **验收栈**：`.acceptance/`（compose override + 独立容器名/端口/数据卷/子网，四要素与生产栈隔离）
- **日期**：2026-12-18
- **测试状态口径**：PASS / FAIL / BLOCKED / NOT_RUN（严格四分，不混用）

---

## 1. 真实仓库状态

| 项 | 值 | 证据 |
|:---|:---|:---|
| origin/main | `8f6f90c11` fix(ai): 对齐知识搜索契约并按事件权限检索历史记录 | `git log origin/main` |
| 运行版本 | `v1.6.79-8f6f90c11`（build=release） | `GET /api/v1/version` |
| 开放 PR | 8 个（#320 #322 #324 #325 #326 #327 #328 #329），全部 `MERGEABLE` | `gh pr list` |
| main 基线检查 | `Lint` failure、`Swagger Docs Freshness` failure（**main 提交自身即红**） | `gh api commits/8f6f90c11/check-runs` |
| 本报告分支 | `accept/v4-r110-report`（基于 origin/main，零代码改动） | `git log -1` |

## 2. 真实环境部署记录（全新安装）

| 项 | 值 |
|:---|:---|
| 容器 | 7 常驻全 `healthy`（postgres/redis/backend/worker/frontend/nginx/ai-service）+ init 一次性 `ExitCode=0` |
| 镜像 | backend `acae5dfdac6a` / frontend `9492cb9acc26` / ai-service `436b37a7997d`，tag 均 `v1.6.79-8f6f90c11` |
| 迁移 | 102 条，最新 `add_missing_indexes_batch2` |
| 就绪 | `/api/v1/readyz` → `ready:true`，`schemaVersion = requiredSchemaVersion = 025_add_ai_feedback_suggestion_binding`，`baselineVersion = requiredBaselineVersion = 1.0.0` |
| 表数 | 186 |
| 种子 | admin（tenant 1, super_admin）；隔离端口 18080/18090/15433/16380，子网 172.30.0.0/16，卷 `accept_*` |
| 升级安装 | **NOT_RUN**（本轮只验全新安装；升级路径留待下一切片） |

## 3. 已验收场景（浏览器为主 + API 互证，零 Mock）

### PASS
- **六角色中的三个**：admin（登录/仪表盘/系统中心/用户管理/部门管理/租户管理）、employee1（建单）、servicedesk1（接单→解决→关闭）
- **工单全生命周期**：创建（AI 分类建议 置信度 82%、SLA-P2 自动绑定）→ 接单 → 解决 → 关闭（终态按钮全禁用）；API 全链 `accept→resolve→reopen→accept→resolve→close`
- **通知中心**：4 条真实通知渲染、标记已读（未读 4→3 即时生效）、tab/搜索/筛选/分页
- **审计日志**：312+ 条真实记录、登录成功/失败/改密/建单全部留痕、分页翻页生效
- **工单列表**：统计卡、高级搜索（关键字"打印机"→ 1 条精确命中）、重置、分页
- **知识库 / 问题 / 变更 / CMDB / 服务目录**：列表+统计+创建（PRB-20261218-0001、知识文章、`CI-202612-000002`、告警）全部 200 且页面渲染正确
- **多租户隔离（基础面）**：新建租户 `accept_t2` → t2 用户列表为空、直读 t1 工单 `4004`、t1 admin 直读 t2 工单 `4004`、t2 建单落 `tenantId=2` 且 t1 列表不可见、越权读用户/审计 `2003`
- **会话管理**：登出 → 访问 `/tickets` 重定向 `/login?redirect=%2Ftickets`（深链保留）；改密 `PUT /api/v1/account/change-password` 全链（旧密码失效、新密码可登、`tokensRevoked:true`）
- **密码找回降级**：SMTP 未配置 → `503 密码重置功能未启用`（fail-closed 正确）
- **导出**：`GET /tickets/export`、`/users/export` 返回真实 CSV

### FAIL（均已登记缺陷）
| 场景 | 缺陷 |
|:---|:---|
| 非默认端口部署的实时通知（WebSocket 恒 403） | QA-0358 (P1) |
| 创建后立即接单（工单死卡、resolve 恒 403） | QA-0359 (P1) |
| 工单「重新打开」UI 入口（API 通、按钮不存在） | QA-0360 (P2) |
| 新建用户密码长度提示（400 泛化文案） | QA-0361 (P2) |
| 服务目录提交申请（审批链无审批人 400） | QA-0362 (P2) |

### BLOCKED / NOT_RUN
- **审批人 / 部门经理角色旅程**：NOT_RUN（fresh install 无 manager 用户，与 QA-0362 同源；配置审批人后复验）
- **BPMN 设计器发布、值班确认**：NOT_RUN（值班确认为历史已知 QA-0303 P0 能力缺口）
- **MSP 跨租委托、租户配额**：NOT_RUN（超出本轮基础隔离面）
- **升级安装**：NOT_RUN（见 §2）

## 4. 新缺陷（已登记 `docs/quality/defect-backlog.md`，编号避开在途分支 0348–0353，从 0358 起）

| ID | 级别 | 摘要 |
|:---|:---|:---|
| QA-0358 | P1 | 非默认端口部署通知 WebSocket 被 CheckOrigin 恒 403（nginx `$host` 丢端口 vs 比对带端口 Origin） |
| QA-0359 | P1 | 新建工单立即接单与流程实例异步启动竞态，工单永久卡死（`advanceTicketWorkflowSteer` 静默跳过违反原子性注释） |
| QA-0360 | P2 | 工单域「重新打开」无 UI 入口（`reopenTicket()` 全前端零调用，incident/problem 均有按钮） |
| QA-0361 | P2 | 新建用户密码 min=12 前端无提示，400 只回「请求参数错误」不指字段 |
| QA-0362 | P2 | 全新安装服务申请因审批链无审批人 400，安装引导缺失（文案自解释） |

### 观察项（不计缺陷，记录备查）
1. 工单 accept 路径从不写 `sla_states.first_response_at`（仅 service_request 路径写；工单首响 SLA 权威状态可能失真）
2. 审计日志把 WebSocket 升级请求记为「创建 ws」噪音较大；资源名列显示原始路径片段
3. 错误消息中英混杂（如「该任务已被他人认领」与英文 message 并存）
4. 已关闭工单仍可删除（终态可逆性与「closed 终态」语义待产品确认）
5. 服务台坐席菜单含「系统管理」入口（权限裁剪待验证）
6. 登出吊销 refresh + Cookie 会话，但 Bearer access token 在 900s TTL 内仍有效（常见设计，记录备查）

## 5. 代码与回归

- 本轮为验收轮：**零生产代码改动**，交付物 = 本报告 + 台账 5 条 + 验收栈配置（`.acceptance/`，含凭据的 `.env.accept` 不入库）
- 在途修复（前几轮产出，未合并）：PR #328（QA-0351 知识作者租户）、#329（QA-0352）、#327（QA-0350）等

## 6. CI 验收

- **基线归因（五问第④问）**：`gh api repos/.../commits/8f6f90c11/check-runs` 显示 main 自身 `Lint`+`Swagger Docs Freshness` 即 failure → 8 个在途 PR 上同名两红为**基线传导**，非各 PR 引入
- **PR #324**（同步 swagger 契约路径）：28 SUCCESS、0 fail，**全绿待审批**——正是修复 main 两红的收敛 PR
- 本地 go test：本轮无代码改动未跑（无回归对象）；验收结论全部来自真实栈端到端

## 7. 阻塞项

- 无硬阻塞。main 基线两红阻塞「全绿合并」心理线，但 #324 已修复待审批
- 值班确认（QA-0303 P0 能力缺口）为历史遗留，非本轮引入

## 8. 待人工审批（禁绕过分支保护）

- 优先：**#324**（修 main 两红，全绿）
- 其余：#320 #322 #325 #326 #327 #328 #329（均 MERGEABLE，两红为基线传导）

## 9. 风险与假设

1. 验收基于 `8f6f90c11` 构建的镜像；main 前进后需复验
2. 多租户仅验证基础隔离面，MSP/配额未覆盖
3. QA-0359 竞态窗口大小取决于流程实例启动耗时，正常操作也可能命中（实测立即操作必现）
4. 服务申请在配置三名审批人后的全链路仅由 `scenario10` 测试覆盖，真实 UI 未复验

## 10. 下一轮最值得解决的三个问题

1. **QA-0359（P1）**：接单竞态工单死卡——核心流程阻断，修 `advanceTicketWorkflowTx` 静默跳过语义（fail 或同步推进）
2. **QA-0358（P1）**：非端口部署通知全失效——nginx 一行 `$http_host` 即修，性价比最高
3. **QA-0362 + QA-0360/0356 打包（P2）**：「新用户装完即可用」缺口——安装引导审批人 + 重开按钮 + 密码提示，直接服务最终目标
