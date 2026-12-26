# V13.0 P0-A 服务请求审批规则一致性 — 复现、修复与验证证据（QA-0446）

> Status: historical
> 只证明当次运行（2026-12-26）。缺陷簇：服务请求审批链规则一致性（超过三级截断 / 会签阈值钳制 / 解析失败回退默认链）。
> 基准 `origin/main@ee8ad9085`；复现栈 `itsm-v13-mainline`（镜像 `itsm-backend:main-qa0434-ee8ad908`，全新 PG17，HTTP `127.0.0.1:18093`，CSRF 双提交）。

## 一、缺陷与根因（修复前）

三个缺陷同簇，均在 `handlers/service_request/service.go` 的 Submit 链分支：

| # | 缺陷 | 修复前行为 | 根因位点 |
|---|------|-----------|---------|
| A | 超过三级审批静默截断 | 4 级必需链提交 HTTP 200，`totalLevels=3`，第 4 级必需审批被 `levels[:3]` 丢弃；`LOG_LEVEL=error` 下唯一线索（Warn）不可见 | 截断逻辑 + 激活守卫不设层级上限 |
| B | 会签阈值静默降低 | 配置 `parallel threshold=2`、可批 1 人（剔除发起人后）→ 落库 `quorum_threshold=1`，HTTP 200 | `normalizeApprovalPlan` 对链路径同样钳制 |
| C | 解析失败回退默认审批链 | `ResolveApprovalPlan` 把「无激活链」与「查询/求值异常」都折成 `perr!=nil`，异常时 Warn 后降级默认三级，绕过已配置审批链 | 分支无法区分两种错误；与 blocked 分支的失败关闭语义自相矛盾 |

## 二、复现证据（真实 PostgreSQL + HTTP，修复前）

前置：admin 会话 + CSRF；建 4 名审批人（user 4–7）；建激活链 `p0a-sr-4level`
（entityType=service_request，4 级全部 `isRequired=true`，显式 approverId 4/5/6/7）——**激活成功**（守卫不设层级上限）。

- **S1（缺陷 A）**：`POST /service-requests`（catalog 23，requiresApproval 默认 true）→ HTTP 200，
  SR id=1，`totalLevels=3`；DB `service_request_approvals` node 内容 `approver_ids=[4],[5],[6]`
  （证明是链的前三级截断而非默认链）；第 4 级（user 7）无任何审批行。
- **S2（缺陷 B）**：换链 `p0a-sr-quorum`（L1 parallel threshold=2 approverId=4；L2 approverId=5）→
  HTTP 200，SR id=2；DB L1 `quorum_threshold=1`（钳制），approvers=[4]。
- **S3（控制组）**：停用全部链 → HTTP 200，SR id=3 默认三级 manager/it/security（存量设计，修复后必须保持）。

## 三、修复设计（最小安全修复，全部失败关闭）

1. **contracts.go**：窄接口 `ApprovalChainResolver` 增加 `FindActiveChainByEntityType`
   （真实实现已有该方法），用于区分「无激活链」与「解析异常」。
2. **service.go**：
   - 新哨兵 `errApprovalChainUnavailable`；`resolveServiceRequestChain` 先查链：
     无链 → `(nil, nil)`（保留默认三级）；查询/求值异常 → 哨兵（拒绝提交）；
     阻塞 → 既有 `errApprovalChainBlocked`（不变）。
   - 链层级 `> srMaxApprovalChainLevels(=3)` → 409 拒绝提交（不再截断）。
   - 新增 `ensureChainQuorumFeasible`：仅对求值结果为 pending 的链路径层级校验
     会签阈值 ≤ 剔除发起人后的可批人数，超限 409（不再钳制）；satisfied 层
     （显式 auto_approve / 条件跳过）不校验，防误伤显式 fallback 语义。
   - 默认三级兜底路径与 `normalizeApprovalPlan` 保持原语义（仅无链时触达）。

## 四、红绿测试（真实 Router/Handler 入口 + sqlite enttest）

文件 `handlers/service_request/approval_chain_rule_consistency_test.go`（经 gin 路由打真实 HTTP handler）：

| 测试 | 修复前（RED 实跑） | 修复后（GREEN 实跑） |
|---|---|---|
| TestSubmit_RejectsApprovalChainBeyondThreeLevels_FailClosed | FAIL（200 + 落库） | PASS（409 + 零落库） |
| TestSubmit_RejectsQuorumThresholdExceedingEligibleApprovers_FailClosed | FAIL（200 + 阈值钳到 1） | PASS（409 + 零落库） |
| TestSubmit_ResolutionFailureRejectsInsteadOfDefaultChain_FailClosed | FAIL（200 + 默认三级） | PASS（409 + 零落库） |
| TestSubmit_DefaultThreeLevelsWhenNoActiveChain_Unchanged（控制） | PASS | PASS |
| TestSubmit_FeasibleQuorumThresholdPreserved（控制，阈值 2 配 2 人保留） | PASS | PASS |

回归：`go test ./handlers/service_request/` 全包 `ok 10.289s`（含既有 blocked 语义与
auto_approve 保护测试 `TestServiceRequest_Create_FallbackAutoApproveNotBlocked`）。

## 五、Production-like 验证（真实镜像）

- 镜像：修复分支构建（见 PR 描述的镜像 tag 与 SHA 标注）。
- 栈：`itsm-v13-mainline` 重建 backend 后复跑 S1'/S2'/S3'/C2'：
  S1'（4 级链）期望 409；S2'（阈值 2/可批 1）期望 409；S3'（无链）期望默认三级 200；
  C2'（阈值 2/可批 2）期望 200 且阈值保留 2。
- 结果：见 PR 描述「复验结果」小节（合并前必须全部符合预期，否则不得标记 CLOSE）。

## 六、NOT_RUN / BLOCKED / 遗留

- NOT_RUN：并发提交竞态下的双写一致性（同一幂等键）；change 域对同款规则的覆盖
  （change 域消费链经 BPMN，无三级限制，不属本簇）。
- NOT_RUN：按目录项维度绑定审批链（需 ServiceCatalog schema 变更，独立重构项）。
- 缺陷登记：QA-0446（编号依据：登记时刻已知最大号 QA-0445；defect-backlog 与
  test-coverage-matrix 由并行会话认领持有，台账条目随本 PR 说明入库，由台账持有方合并）。
- 反向验证：测试 C 的失败注入保持可编译（fake resolver 显式实现接口）。
