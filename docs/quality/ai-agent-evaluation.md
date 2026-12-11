# AI / Agent 商业能力验证基线

> 证据截止：2026-12-09。规则：**已实现才验证，未实现进 Backlog，不伪造通过**。

## 1. 能力清单（只登记有代码路径者）

| 场景 | 代码证据 | 验证状态 | 缺口 |
|:---|:---|:---:|:---|
| 1 工单分类与优先级建议 | `handlers/ai/handler.go`、`builtin_skills.go` | 预览 | 无准确率评测集 |
| 2 知识库检索与引用 | `handlers/ai/rag_contract.go`、`handlers/vector_store` | 预览 | 引用真实性/来源归属未量化 |
| 3 工单摘要 | `handlers/ai/handler.go` | 预览 | 输出 Schema 与人工确认口径未量化 |
| 4 故障原因分析 | `handlers/ai/investigation.go` | 预览 | 无对照评测 |
| 5 AI 辅助生成工作流 | `handlers/bpmn` + AI 生成入口 | 预览 | 「应用到画布」已真正落地（r 文档），无质量评测 |
| 6 AI 关联 CMDB | `handlers/ai`（CMDB 工具） | 未核实 | 无端到端证据 |
| 7 运维操作建议 | `handlers/ai`、`handlers/mcp` | 预览 | 建议≠执行，需明确边界 |
| 8 Agent 只读工具调用 | `handlers/ai/control_plane.go`、`tool_invocation.go` | 已验证部分 | 越权读面已按 `ai:approve`/`ai:write` 收口（r18/r27） |
| 9 Human-in-the-Loop 审批 | `handlers/ai/control_plane.go`、`process_approval_decision.go`、`handlers/learning/service.go` | 已验证部分 | 审批 CAS 基线快照（PR #228 OPEN）；r46 补技能发布 `status=accepted` CAS，并发拒绝不再被覆盖 |

| 9 Human-in-the-Loop 审批 | `handlers/ai/control_plane.go`、`handlers/learning/service.go` | 已验证部分（r47 增量） | 技能审批的拒绝路径补并发 CAS（QA-0313）；通用审批 CAS 仍见 PR #228 |
| 10 执行审计与效果评价 | `handlers/ai/audit_*`、AI 审计读面 | 已验证部分 | 读面收口 r27；效果评价无指标 |

## 2. 高风险操作硬契约

```
Plan → Policy Check → Human Approval → Execute → Verify → Audit
```

- 生产数据库变更：高风险 SQL 必须人工审批；执行凭据不得进入前端或模型上下文。
- OT/生产控制：必须人工审批，Agent 不得自动执行危险操作。
- 越权调用：读面与动作面分别鉴权——r27 证明「动作被拒绝」不等于「数据没被看到」。
- 审批状态：CAS 基线必须贯穿审批快照，避免乐观锁失效后执行与审批不一致（#228）。r47 在技能候选拒绝路径验证：并发发布后拒绝操作不再把已发布状态覆盖为 rejected。

## 3. 质量指标状态（全部未测，禁止填假值）

| 指标 | 定义 | 本轮值 |
|:---|:---|:---:|
| 分类准确率 | 正确分类数 / 评测集总数 | 未测 |
| 检索命中率 | 命中目标文档的查询数 / 总查询数 | 未测 |
| 引用真实性 | 可回溯到原文版本的引用数 / 总引用数 | 未测 |
| 工具调用成功率 | 成功调用数 / 发起数 | 未测 |
| 高风险操作审批覆盖率 | 经人工审批的高风险执行数 / 高风险执行总数 | 未测 |
| 越权调用阻断率 | 被阻断的越权尝试数 / 越权尝试总数 | 未测 |
| Token 成本 | 每完成任务的平均 token | 未测 |
| 任务完成率 | 达标完成任务数 / 发起数 | 未测 |
| 人工接管率 | 人工接管数 / 任务数 | 未测 |

## 4. 下一轮前置条件

1. 固定评测集（标注样本 + 金标答案），否则所有准确率指标不可复现。
2. 为「Plan/Policy/Approval/Execute/Verify/Audit」每步留结构化事件，才能算审批覆盖率与越权阻断率。
3. 对 `handlers/ai` 现有守卫做一次全量回归，避免读面收口被回退。
