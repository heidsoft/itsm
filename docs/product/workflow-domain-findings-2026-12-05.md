# 工作流域十模块浏览器实测报告（2026-12-05）

> Status: **已修复并验证** · 实测对象：本地 prod v1.6.73（http://localhost）· 账号：qa-admin-a（租户管理员 role=admin）
> 方法：内置浏览器逐模块细粒度操作 + API 双通道取证；测试数据已清理（草稿按版本删除、测试实例已终止）
> 关联：[多租户实测与修复报告](./qa-multitenant-findings-2026-12-05.md) · 修复条目见 `CHANGELOG.md` [Unreleased] 2026-12-05「工作流域十模块实测整改」

## 0. 修复状态（2026-12-05 同批完成）

| 缺陷 | 状态 | 修复 | 回归锁 |
|------|------|------|--------|
| W1 审批链配置 403 | ✅ 已修 | `internal/authz/roles.go` synonymParity 补 `approval: read`（write⇒read） | `internal/authz/approval_read_parity_test.go` |
| W5 实例详情任务列表恒 0 | ✅ 已修 | 新增 `GET /bpmn/process-instances/:id/tasks`（bpmn:read、租户收口、全量含已完成/已取消）；前端 `getNodeInstances`/`listWorkflowTasks` 改调 | `handlers/bpmn/instance_tasks_and_start_owner_test.go`（全量 + 跨租户为空） |
| W4 删除留孤儿行 | ✅ 已修 | `deleteWorkflow(id, version)` 强制真实版本（缺参抛错）；`useDeleteWorkflowMutation` 同步 | 前端契约用例（真实版本 + 缺参拒绝） |
| W6 起流首个任务无受理人 | ✅ 已修 | handler 写 `triggered_by=发起人`（显式传入优先），经**精确反向验证**（禁用→红、恢复→绿） | `TestStartProcess_AssignsFirstTaskToStarter` / `..._KeepsExplicitTriggeredBy` |
| W2 版本号捏造 + 统计误导 | ✅ 已修 | 版本弹窗改「由系统自动分配」；版本页未选流程显示「—」 | 前端 tsc + jest |
| W8 瓶颈阈值未说明 | ✅ 已修 | 页面补阈值说明（处理 P95 > 30min / 等待 P95 > 15min / 排队 > 10） | — |
| W3 列表按版本逐行 / 按钮 aria-label | ⚠️ 部分误判 | 按钮**已有 aria-label**（此前 DOM 探针只读 textContent 误判）；按版本逐行在删除带真实版本后语义成立，保留观察 | — |
| W7 仪表盘指标口径 | 📋 待产品定义 | 「今日完成」（实例）与 SLA 合规率空态文案口径需产品确认后统一 | — |

---

## 1. 巡检结论一览

| 模块 | 路由 | 结论 |
|------|------|------|
| 工作流管理 | /admin/workflows | 列表可用；**AI 模板目录区块 403**（W1）；版本逐行重复（W3）；删除留孤儿行（W4）；版本号三套口径（W2） |
| 流程设计器 | /workflow/designer | ✅ 校验诚实（2 错误）、发布门禁拦截空流程、版本创建/切换可用；流程配置页（审批+SLA）正常 |
| 版本管理 | /workflow/versions | 需先选流程；**未选时「总版本数 0」误导**（W2）；流程下拉按 key 去重只 8 项（23 行定义） |
| 审批链配置 | /admin/approval-chains | ❌ **403 空白页**（W1） |
| 流程触发器 | /workflow/automation | ✅ 页面加载正常（新建规则/测试规则入口齐备），无 403 |
| 流程实例 | /workflow/instances | ✅ 列表/统计/详情/流程进度/执行历史/发起流程/暂停/终止均可用；**任务列表页签恒 0**（W5）；起流首个任务无受理人（W6） |
| 节点瓶颈分析 | /workflow/bottlenecks | ✅ 可运行；口径说明缺失（W8） |
| 流程 SLA 监控 | /workflow/sla | ✅ 指标区渲染正常（暂无违规=真实结论） |
| 操作日志 | /workflow/audit | ✅ BPMN 审计日志可查（历史记录含变量展开） |
| 监控仪表盘 | /workflow/dashboard | ✅ 真实数据（定义 23 / 运行 1 / 待处理 1）；指标口径混淆（W7） |

## 2. 缺陷清单（含根因位置）

### W1（P1）审批链配置页对租户管理员 403
- 现象：菜单「审批链配置」可见 → 进入页面 `/approval-chains` 列表与 stats 均 403，页面只显示「审批链统计 + 暂无数据」与「权限不足」，无任何修复指引。
- 根因：菜单基线闸 `approval:write`（[baseline.go:226](file:///Users/heidsoft/Downloads/research/itsm/itsm-backend/pkg/menubaseline/baseline.go)），而路由闸 `approval:read`（[approval_chain_routes.go:15](file:///Users/heidsoft/Downloads/research/itsm/itsm-backend/router/approval_chain_routes.go)）；admin 角色只授 `approval:write`（[roles.go:285](file:///Users/heidsoft/Downloads/research/itsm/itsm-backend/internal/authz/roles.go)），且同义补齐表 `synonymParity`（roles.go:428）没有 `approval: write⇒read`。
- 修法：补 `approval: read` 到 synonymParity（或给 admin 显式加 `approval:read`）；同时把菜单闸与接口闸对齐，避免再出现「菜单可见、页内区块 403」。

### W2（P2）版本号三套口径 + 全局指标按选中流程计算
- 列表显示 `v1`/`v2`（整数序号），创建新版本弹窗显示 `1.0.0 → 1.1`，后端存 semver（`1.0.0`）；版本管理页未选流程时「总版本数/激活版本/未激活」全为 0，语义像「没有版本」。
- 修法：统一版本展示口径（semver），未选流程时指标显式标注「请选择流程」而非 0。

### W3（P2）工作流列表按版本逐行 + 草稿行按钮为裸图标
- 同一 key 的 v1/v2 各占一行，造成重复条目；草稿行的「设计流程/启用/更多操作」是无文字图标按钮（无 aria-label/title），读屏与自动化均不可识别。
- 修法：列表按 key 聚合、版本列展示完整 semver；图标按钮补 aria-label。

### W4（P2）删除工作流后留下不可见的孤儿行
- 删除走软删（`is_latest=false, is_active=false`），但 `ListProcessDefinitions`（[bpmn_process_definition_service.go:403](file:///Users/heidsoft/Downloads/research/itsm/itsm-backend/internal/services/bpmn_process_definition_service.go)）不按这两个字段过滤 → 列表仍显示该工作流，而按 key 取详情返回 4004（因为详情取 is_latest 行）；UI 无清除路径，只能再发 `DELETE ?version=`。
- 修法：列表默认过滤 `is_latest=true`（或把删除语义改为硬删），删除后若仍有版本则提升最新版本为 latest。

### W5（P2）实例详情「任务列表」与「执行历史」自相矛盾（确定性复现）
- 新建实例后：执行历史 1 条、任务列表 0 条，文案称「该流程实例还没有产生任何任务」。
- 根因：前端调用 `/api/v1/bpmn/tasks?processInstanceKey=`（**“我的任务”语义**，按当前用户过滤），而后端 `AllTasks` 刻意 `form:"-"` 禁止 HTTP 传入（[bpmn_engine_dto.go:140](file:///Users/heidsoft/Downloads/research/itsm/itsm-backend/dto/bpmn_engine_dto.go)）→ 管理员/旁观者恒见 0 条；真实任务在 `/api/v1/workflow/tasks/all`（task:admin 闸，实测 17 条）。
- 修法：实例详情改用 admin 语义端点，或后端为实例详情提供专用查询。

### W6（P2）手动发起的实例首个任务无受理人
- 「发起流程」创建的实例，首个「任务分配」任务 `assignee` 为空 → 无人的待指派任务，任何角色都看不到（与“坐席无待分配队列”同源）。
- 修法：与待分配队列一并解决（datascope 增 `OwnedOrAssignedOrUnclaimed`）。

### W7（P3）监控仪表盘指标口径混淆
- 「今日完成 1」（完成任务数）与「热门流程 已完成 0」「SLA 合规率：所选时间范围内暂无已完成的流程实例」并存。
- 修法：指标标题明确口径（任务/实例/定义分列）。

### W8（P3）瓶颈分析阈值语义未说明
- 有已完成任务的流程，瓶颈分析返回「总等待时间 - / 总处理时间 -」，页面未说明触发阈值。

## 3. 实测正常项（可作为回归基线）
- 设计器：校验对仅含开始→结束的草稿如实报 2 个错误；「保存并部署」被门禁拦截（「流程存在错误，请修复后再部署」）；版本创建与版本历史可用。
- 流程实例：发起流程、暂停、终止、详情（基本信息/流程进度/任务列表/执行历史）、统计卡、实例筛选均可用。
- 仪表盘：真实数据回显（流程定义 23 / 运行中 1 / 待处理任务 1 / 任务分布占比）。
- 流程触发器、节点瓶颈分析、SLA 监控、操作日志页面加载与权限均正常。

## 4. 本批开发经验（工作流域）

1. **契约测试可能先于实现**：W5 的 `getNodeInstances` 契约用例早已断言 `/bpmn/process-instances/:id/tasks`，实现却调旧端点——测试红着进了主干。**红灯契约测试必须当场追平或回滚**，否则它会掩盖真实缺口（本例正是靠实测才发现测试一直是红的）。
2. **反向验证要打在正确的行上**：W6 首次反向验证替换到了同文件另一处 `ctx.GetInt("user_id")`，测试仍绿，误以为修复冗余；按函数上下文精确定位后才得到「禁用→红」。**反向验证必须确认变红，否则等于没验证**。
3. **不要重复引擎已有机制**：W6 初版在 handler 注入 `triggered_by`，反向验证暴露引擎路径另有来源；必须先定位既有实现再决定改哪一层，避免双实现。
4. **删除类接口必须携带服务端定位所需的全部维度**：W4 的根因是前端硬编码 `version=1.0.0`，而后端按 `(key, version)` 精确定位。**凡服务端按复合键定位的写操作，客户端必须回传列表行的真实键值，缺参应在客户端直接失败**。
5. **权限码的“写⇒读”要在派生层统一**：W1 的根因是角色只授 write、页面读接口要 read。逐角色补码会漂移，同义补齐表才是单一真源；新增受管资源时应同步检查「写权限是否派生读」。
6. **前端不得捏造服务端分配的值**：W2 的版本号推算（`parseFloat+0.1`）与后端落库不一致，UI 承诺了系统不保证的东西。**服务端分配的值一律显示为「由系统分配」**。
7. **统计卡片的 0 与「—」语义不同**：未选流程时的 0 会被读成“没有数据”，应显示占位符表达“尚未选择”。

## 5. 后续批次建议（未修项）
1. **W1**（权限码对齐）：`synonymParity` 增 `approval: read`，菜单闸与接口闸对齐 + 菜单基线守卫用例。
2. **W5**（契约错配）：实例详情任务页签改调 admin 端点，前端契约测试锁定；后端补「按实例查全部任务」的显式端点。
3. **W4**（删除残留）：列表过滤 is_latest；删除后提升剩余版本。
4. **W2/W3/W7/W8**（口径与可访问性）：版本展示统一 semver、列表按 key 聚合、图标按钮补 aria-label、指标标题标注口径、瓶颈阈值说明。

> 关联产品缺陷见多租户报告 §4；本轮未修改代码，修复需走同一批次（CHANGELOG + 回归用例 + 反向验证）。
