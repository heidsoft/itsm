# V13 SLA 语义决策文档 — QA-0441 / QA-0442

> 状态：**已决策，待验证**（2026-12-27）。第 1 至 4 节保留决策前的证据与备选方案，实施以第 5 节为准。
> 来源：V13.0 G2 专项一验收（`docs/audits/2026-12-26-v13-g2-ticket-lifecycle-acceptance.md`）
> 约束：章程红线 5 —— 升级 SLA 语义先确认产品规则再修改；QA-0431~0433 禁重复修复
> 日期：2026-12-26

---

## 1. 背景

G2 双账号全生命周期验收确认：SLA 权威计时器（`sla_states` 表）在 **创建绑定、受理 first_response、解决 met、pause/resume 精确顺延** 上全部正确（97s 暂停实测 deadlines 顺延 97s）。两个语义缺口需要产品定规则后才能修：

| 缺陷 | 现象 | 阻塞点 |
|------|------|--------|
| QA-0441（P2） | escalate 提升 priority（high→urgent）后，SLA 定义与截止时间不重算，仍按原 `SLA-P1-高` 计时 | 「升级」的 SLA 语义无产品定义 |
| QA-0442（P2） | status→pending 后解决时钟继续跑（`sla_states.status=active`），仅手动 `PUT /:id/sla/pause` 能暂停 | pending 是否联动暂停需产品确认 |

---

## 2. QA-0441 — 升级后的 SLA 语义

### 2.1 现状（代码事实）

- `TicketService.EscalateTicket`（`internal/services/ticket_service.go:1856`）执行：状态机校验 → `getEscalatedPriority` 提升优先级 → 换升级受理人 → 状态强制 `in_progress` → 落 workflow_records（QA-0439 已补）→ 通知。
- **全程无 SLA 调用**。`CalculateSLADeadlineForTicket` 仅在工单创建路径执行一次（`ticket_service.go:490` 附近），绑定 (type, priority) → SLA 定义 → deadlines，此后 priority 变更不触碰 SLA。
- 实测证据：ticket 2 high→urgent 后 `slaDefinitionId=2 (SLA-P1-高)` 不变、deadlines 不变；urgent 本应命中 P0（15/120min）。

### 2.2 选项

| 方案 | 语义 | 优点 | 代价/风险 |
|------|------|------|-----------|
| **A. 升级重算** | 升级即按新 priority 匹配新 SLA 定义，deadlines 从升级时刻重置 | urgent 工单获得 P0 响应保障；升级是人工+有审计+换受理人的罕见动作，滥用重置时钟的风险低 | 「对原始承诺的履约度量」被重置，历史 SLA 报表需注明重算事件 |
| **B. 换定义、按已耗比例映射** | 新定义生效但 deadlines 按原定义已耗比例折算 | 兼顾公平与保障 | 实现复杂：需记录原定义已耗时、跨定义时间基准换算；收益有限 |
| **C. 保持现状** | SLA 只在创建绑定，升级不影响计时 | 简单、可预测；SLA 度量的是「原始承诺」 | urgent 工单按原 P1/P2 时钟运行，高级别保障缺失 |

### 2.3 建议

**方案 A**。理由：系统里「升级」是强语义动作（强制换受理人 + 状态拉回 in_progress + 审计记录 + 通知），运营上代表「原处理路径失效、提级介入」；此时按新优先级重新承诺 SLA 符合直觉。若产品把 SLA 定位为「对用户原始承诺的度量指标」则选 C，QA-0441 降级为文档登记（known limitation）。

**无论选哪案**：escalate 落 workflow_records 的审计已就绪（QA-0439），方案 A 的重算事件可直接复用该记录追溯。

---

## 3. QA-0442 — pending 与 SLA 暂停联动

### 3.1 现状（代码事实）

- pending 是普通状态转换（`UpdateTicket` 状态机路径），**不触碰 SLA**；`sla_states.status` 保持 `active`，解决倒计时继续。
- 独立端点 `PUT /api/v1/tickets/:id/sla/pause`（`handlers/ticket/handler.go:1621` → `Service.PauseSLA` → `SLAMonitorService.PauseSLA`，`internal/services/sla_monitor_service.go:1118）工作正常：paused_at/reason 落库；resume 按暂停时长精确顺延 deadlines（实测 97s）。
- ITIL 惯例：pending（等待用户/第三方补充信息）期间解决时钟应暂停。

### 3.2 选项

| 方案 | 语义 | 优点 | 代价/风险 |
|------|------|------|-----------|
| **A. 完整联动** | status→pending 自动 PauseSLA（reason=`auto:pending`）；pending 退出（→in_progress 等）自动 ResumeSLA | 符合 ITIL 惯例；SLA 数据不再因漏点暂停而失真 | 需处理幂等（pending 期间再手动 pause、重复 resume）与叠加状态机；「等内部第三方」类 pending 场景时钟被暂停是否符合预期需确认 |
| **B. 保持手动** | 现状：服务台自行判断何时 pause/resume | 控制权完全在服务台；实现零改动 | 依赖人工记得操作；漏点则 SLA 判定偏严（本应 met 判成 breach） |
| **C. 半联动** | 进入 pending 自动 pause；退出不自动 resume，需人工恢复 | 进入侧零依赖人工 | 漏恢复导致 SLA 永久暂停，比 B 更危险 |

### 3.3 建议

**方案 A**，并附带两个保护：
1. **幂等**：已 paused 时再次 pause 是 no-op；已 active 时 resume 是 no-op（`sla_states` 状态机天然可表达）。
2. **类型级开关**（可选二期）：工单类型配置 `slaPauseOnPending bool`，默认开；对「等内部第三方」语义的 pending（不应停时钟）的类型可关。首版可不实现开关，全类型联动。

**前置澄清**（请产品确认）：系统中的 pending 是否只表达「等待请求方补充信息」？若同时也表达「等待内部排期/第三方」，方案 A 需要类型级开关先行。

---

## 4. 关联项说明（无需产品决策）

- **QA-0443（P3）**：`GET /:id/sla` 响应对 paused 无感知（`fillSLAComputedFields` 固定 deadline-vs-now 计算，`handlers/ticket/service.go:998-1072`）。权威计时正确，纯显示层缺陷，修复不需要语义决策——将在独立缺陷轮处理。
- **QA-0434 已闭环**：重开 resolved 工单复活 SLA（met→active、resolved_at 清空）主干复验 PASS，不受本文档影响。

---

## 5. 产品决策（2026-12-27）

- QA-0441 采用 D1-A。升级时从原始起算时间按新优先级重算 SLA，保留已暂停时长，不从升级时刻重新开始计时。已完成的首次响应记录保留。验收时核对策略、起算点、暂停时长和截止时间。
- QA-0442 采用 D2-A。所有进入 pending 的工单自动暂停 SLA，不以等待原因为条件，无需类型开关。退出 pending 时恢复自动暂停的计时，避免重复顺延、提前解除人工暂停或复活终态计时。
- 组合用例采用连续计时策略。09:00 起算，09:30 至 10:00 暂停，10:15 升级到解决时限 2 小时的策略，预期截止时间为 11:30。重复读取或重试不得再次累加 30 分钟。

规则确认与验收分开记录。关闭缺陷前需保留修复前失败、修复后通过的测试结果和生产镜像复验记录。
