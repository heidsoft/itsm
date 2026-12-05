# 审批链写路径审批就绪守卫设计（V3.0）

- 基线：`origin/main@1c4c3b26f`
- 单一主题：审批链 Create / Update（含激活）写库前阻断空审批组引用，闭合第一优先级「审批绕过」缺口。
- 落点：Go 服务层 + handler 错误透传 + 回归测试。基于该基线不新增 schema、迁移、权限码、路由与种子数据。

## 1. 问题与根因

审批链是独立于 BPMN 流程定义的审批人来源：

- `ApprovalChain.chain` 以 JSON 存 `ApprovalChainStep[]`，`Role` 支持 `group:<name>` 形式；
- 运行时 `FindActiveChainByEntityType` 只按 `entity_type + status=active` 选链（`approval_chain_evaluation.go:262`）；
- `resolveChainApprovers` 把 `group:` 交给 `ExpandGroupsToUsers` 展开（`approval_chain_evaluation.go:321`）。

已有防护只覆盖三处：流程定义发布/激活的 `validatePublishApprovalReadiness`、组改名/删除的 `findGroupReferences`、存量只读诊断 `BuildApprovalReadiness`（未 push 的看板分支）。

缺口在写路径：`CreateApprovalChain`（status 默认 `active`）与 `UpdateApprovalChain`（可 `SetStatus` 激活）写库前没有任何就绪校验。于是一条引用空组的审批链可以直接落成 `active`，运行时解析出空审批人并落入 fallback（`approval_chain_evaluation.go:166-180`），形成「永远无人可批且无报错」的审批绕过。设计文档 `publish-approval-readiness-guard-design.md` 已把这一点登记为刻意遗留。

## 2. 判据：复用同一份解析语义，不另写口径

守卫复用同包 `approversForGroupName`（`bpmn_process_definition_service.go:603`），该函数已严格对齐运行时 `ExpandGroupsToUsers`：

- 组存在 → 只取 `Edges.Members`；成员为空也**不**回退同名角色（运行时 `found[name]=true` 直接跳过角色分支）；
- 组不存在 → 尝试同名 `role.code` 回退，只认 `Active=true` 用户；
- 严格限定 `tenantID`，避免他租户同名组/角色被误当作本租户合格审批人。

`group:` 后的值按 `splitApprovalCSVTokens` 切分（逗号 + 逐项 `TrimSpace` + 丢弃空项），与运行时 `GroupResolver.splitCSV` 同口径，因此 `group: a,b` 与 `group: name` 两种写法判定一致。

## 3. 规则

- 只在**目标状态**为 `active` 时校验；`inactive` 草稿允许先保存后补成员。这与流程定义「发布=激活」语义一致，运行时本来就只加载 active 链。
- Create：目标状态取 `req.Status`，空则默认 `active`。
- Update：目标 chain 取 `req.Chain`（非空时），否则取库中现有 chain；目标状态取 `req.Status`（非空时），否则取库中现有 status。
- 任一 `group:` 步骤解析不到审批人 → 返回 `common.NewAppError(ErrCodeConflict, 中文诊断, http.StatusConflict, nil)`，**零写入**。诊断含审批层级、组名与原因。
- 判据查询报错 → 失败关闭（拒绝写入），不因查询异常而放行。
- `client == nil || tenantID <= 0` 时不判定，与 `inspectPublishApprovalReadiness` 的同名边界口径一致。

## 4. 诊断可达性

`handlers/approval_chain/handler.go` 的 Create/Update 原用 `common.FailWithErr`，会把 AppError 的领域文案替换成「操作失败」。改为 `common.RespondError(c, err, ...)`（与 group handler 一致），使 409 与中文原因可直接透传到前端，管理员能据此定位到具体层级和组名。

## 5. 明确不做

- 不自动创建用户、不自动授予角色、不自动通过审批；空组必须由管理员显式补齐成员或改写为有效审批人。
- 不改动运行时 `ExpandGroupsToUsers` / `approversForGroupName` 的既有口径（含「组存在但成员全禁用仍解析出用户」这一既有行为）。
- 不主动扫描存量 active 链；存量侧的可观测性由只读诊断覆盖，属另一分支职责。
- 不改变审批链无独立发布入口这一现状；本轮把「激活」收敛为 `status=active` 的写路径校验。

## 6. 验收标准

1. Create 空组 + active → 409，库中零新增行，诊断含组名与原因。
2. Create 空组 + inactive → 成功（草稿可先建后补）。
3. Update 把 active 链的 chain 改为空组 → 409，库中 chain 不变。
4. Update 把 inactive 链激活且含空组 → 409。
5. 组有成员、或组不存在但同名角色有活跃用户 → 放行（对齐运行时回退）。
6. `group: a,b` 与 `group: name` 写法按 CSV token 判定，不因空格漏拦。
7. 跨租户：他租户同名组不算本租户审批人 → 409。
8. 反向验证：中和守卫后，阻断类用例必须变红。
