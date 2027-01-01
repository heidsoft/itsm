# V25 · QA-0499 工单自动分派规则数字型条件等值判断失效（2027-01-01）

- **基准**：`origin/main@8a9eeb7d7489efe27a6538069a26979b7bf266f9`（复现与修复起点）；合并前已重基线到 `origin/main@22a4172f5`（PR #527 合入后）。
- **级别**：P1（产品配置「保存成功但不生效」/ 工单自动分派业务闭环）
- **涉及文件**：
  - `itsm-backend/internal/services/ticket_assignment_rule_service.go`
  - `itsm-backend/handlers/assignment_smart/rule_lifecycle_http_test.go`
  - `.changes/unreleased/cl-20270101-fae8efaf.yaml`
- **零变更面**：schema / 迁移 / 路由 / 权限码 / DTO / API 契约 / 前端。

## 1. 缺陷现象

管理端「工单分配规则」里，按**分类**或**部门**配置等值条件后：

1. 规则可以正常保存（HTTP 200），列表回显条件 JSON 正确；
2. 「测试」弹窗对**分类完全一致**的工单返回「未匹配。条件不匹配: category_id equals 9」；
3. 工单类型勾选「自动分派」并绑定该规则后，新工单不再自动分配处理人（`assignee_id` 为空），
   工单停在未分配状态；
4. 反方向的 `not_equals` 条件对**分类相同**的工单却返回「匹配成功」——会把工单派给本不应承接该分类的处理人。

数值型字段用 `greater_than` / `less_than` 时行为正常，`priority` / `status` 字符串等值也正常——只有
数字型字段（`category_id` / `department_id`）的 `equals` / `not_equals` 失效，因此问题在配置页面上
不易被察觉。

## 2. 复现证据（真实主干镜像 + 隔离 PG17 / Redis7）

环境：`itsm-backend:v17-r5-8a9eeb7d7`（`org.opencontainers.image.revision=8a9eeb7d7489efe27a6538069a26979b7bf266f9`），
新卷 `pgvector/pgvector:pg17`，`ITSM_BOOTSTRAP_ONLY=true` 初始化后启动 API；数据经真实 HTTP API 写入。

| 操作 | 修复前（主干镜像） | 修复后（`itsm-backend:v25-qa0495-wip`） |
|:---|:---|:---|
| `POST /tickets/assignment-rules`：`category_id equals 9` | 200，规则落库（`conditions=[{"field":"category_id","value":9,"operator":"equals"}]`） | 同左 |
| `POST /tickets/assignment-rules/test`（工单 `category_id=9`） | `matched=false`，`reason=条件不匹配: category_id equals 9` | `matched=true`，`assignedTo=1` |
| `category_id not_equals 9`（同一工单） | `matched=true`（**反向误判**） | `matched=false` |
| `category_id greater_than 8`（同一工单，对照） | `matched=true` | 保持 `matched=true` |
| `priority equals "high"`（同一工单，对照） | `matched=true` | 保持 `matched=true` |
| 工单类型绑定 `category_id equals 9` 规则并开启自动分派，创建分类 9 的工单 | 工单落库 `category_id=9`、`assignee_id=NULL`（未分配） | 工单落库 `category_id=9`、`assignee_id=1` |
| 工单类型绑定 `category_id greater_than 8` 规则（对照） | `assignee_id=1` | `assignee_id=1` |

真实浏览器（Playwright Chromium headless，前端镜像 `itsm-frontend:v17-r5-8a9eeb7d7`，
管理员登录 → `/admin/tickets/assignment-rules` → 目标规则行「测试」→ 工单 ID 1 →「执行测试」）：

- 修复前弹窗：`未匹配。条件不匹配: category_id equals 9`
- 修复后弹窗：`匹配成功，会分配给用户 ID 1。规则匹配成功，将分配给用户ID: 1（这里只做预演，不会真的改工单的处理人）`

截图：`output/v25-qa0495-rule-conditions/evidence/browser-before.png`、`browser-after.png`；
逐条响应 JSON 见同目录 `repro/`、`fixed_*.json`、`db-*.txt`。

## 3. 根因

`conditions` 是 Ent JSON 字段（`[]map[string]interface{}`），经 HTTP 写入与从库读出时**数字一律解码为
`float64`**；而被比较的工单字段 `ticket.CategoryID` / `ticket.DepartmentID` 是 Go `int`。

`TicketAssignmentRuleService.compareValue` 原先用 `interface{}` 直接比较：

```go
case "equals":     return actual == expected
case "not_equals": return actual != expected
```

Go 的接口相等要求动态类型一致，`interface{}(int(9)) == interface{}(float64(9))` 恒为 `false`：

- `equals` → 永不命中；
- `not_equals` → 对相等值恒为 `true`（反向误判）；
- `priority` / `status` 两侧都是 `string`，所以工作正常；
- `greater_than` / `less_than` 走 `compareNumbers`（内部 `toFloat64` 归一），所以也正常。

这与自动化规则引擎 `TicketAutomationRuleService.compareValues`（按 `%v` 文本比较）的等值语义不一致，
属于同一类「JSON 数字类型 vs Go 强类型字段」比较缺陷。

## 4. 修复

`compareValue` 的等值/不等值收敛到单一判据 `ruleConditionValuesEqual`：

- 两侧都能归一到数值（复用既有 `toFloat64`）→ 按数值相等比较；
- 其余 → 按 `fmt.Sprintf("%v")` 文本相等比较（与自动化规则引擎口径一致，字符串字段语义不变）；
- `contains` / `greater_than` / `less_than` 保持原实现（`contains` 本已字符串化，数值比较本已归一）。

## 5. 回归测试（真实 Router/Handler 入口）

新增 `TestAssignmentRuleNumericConditionMatchHttp`（并入既有 `rule_lifecycle_http_test.go`，不新增测试文件）：

1. 分类 ID 等值条件（规则经真实 `POST /tickets/assignment-rules` 写入，`value` 为 JSON 数字）→ 试运行应命中；
2. 部门 ID 等值条件 → 应命中；
3. 分类 ID 不等值条件 → 不应命中；
4. 优先级字符串等值条件（正控制）→ 应命中；
5. `AutoAssignWithRule` 绑定规则自动分派 → 响应 `assignedTo=userA.ID` 且库内 `assignee_id` 真写入。

修复前运行（`origin/main` 原始 `compareValue`）：

```
--- FAIL: TestAssignmentRuleNumericConditionMatchHttp
    --- FAIL: .../分类ID等值条件应命中        (条件不匹配: category_id equals 1)
    --- FAIL: .../部门ID等值条件应命中        (条件不匹配: department_id equals 1)
    --- FAIL: .../分类ID不等值条件不应命中    (规则匹配成功，将分配给用户ID: 1)
    --- PASS: .../优先级等值条件正控制
    --- FAIL: .../绑定规则自动分派真实落库    (bound assignment rule does not match ticket)
FAIL	itsm-backend/handlers/assignment_smart	0.196s
```

修复后：

```
--- PASS: TestAssignmentRuleNumericConditionMatchHttp (0.08s)
    --- PASS: .../分类ID等值条件应命中
    --- PASS: .../部门ID等值条件应命中
    --- PASS: .../分类ID不等值条件不应命中
    --- PASS: .../优先级等值条件正控制
    --- PASS: .../绑定规则自动分派真实落库
ok  	itsm-backend/handlers/assignment_smart	0.198s
```

整包与相关回归：

- `go test ./handlers/assignment_smart/ -count=1` → ok 0.361s
- `go test ./internal/services/ -run 'TestAssignmentRule|TestTicketAssignment|TestCreateAssignmentRule' -count=1` → ok 0.777s

## 6. 未完成 / 边界

- 本轮为纯比较逻辑修复，不涉及事务/并发写面；未额外做真实 PG 并发压测（既有 17 万级回归由 CI 覆盖）。
- 前端未改动（缺陷在后端比较逻辑，浏览器验证使用既有主干前端镜像）。
- `docs/quality/defect-backlog.md` 当时被并行会话 `2027-01-01-kernel-approval-levels` 认领，未写入；
  本文档作为 QA-0499 的台账替代记录，待该路径释放后并入。
- 生产未部署。
