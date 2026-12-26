# QA-0431 · P0 发布终结与流程一致性

状态 OPEN。此页是发布域缺陷台账和验收矩阵，合并与产品验收分别记录。无 schema 变更，不批量重写历史发布。

## 修复前证据

生产镜像 6d03bcb14，独立 PostgreSQL，POST /api/v1/releases 后先确认 running 和 Activity_TechReview。技术评审和审批由另一账号接收指派。以下请求均返回 HTTP 200 和业务码 0，但提交后另一个数据库连接仍能读到活动任务。

| 操作 | 发布 | 业务 | 实例 | 活动任务 | 决定 |
|---|---|---|---|---|---|
| PUT /releases/12/status 两次 cancelled | 12 | cancelled | running | Activity_TechReview | 无 |
| POST /releases/13/reject | 13 | cancelled | running | Activity_Schedule | rejected |
| POST /releases/14/rollback | 14 | rolled_back | running | Activity_Schedule | approved |

在 cd07a3faa 上用同一 PostgreSQL 回归复验。ReleaseService.UpdateReleaseStatus 和 RollbackRelease 原先仅更新发布，ApplyReleaseApproval 提交决定后仍可能留下排期任务。起流时的终态重验无法回收已经提交的流程。发布没有整数版本，使用租户、主键、原状态和 updated_at 匹配原快照。并发丢失快照返回 409。

```sql
SELECT r.id,r.status,p.id,p.status,t.id,t.status,t.task_definition_key
FROM releases r LEFT JOIN process_instances p
  ON p.tenant_id=r.tenant_id AND p.business_key='release:'||r.id
LEFT JOIN process_tasks t ON t.tenant_id=p.tenant_id AND t.process_instance_id=p.id
WHERE r.tenant_id=1 AND r.id IN (12,13,14) ORDER BY r.id,p.id,t.id;
```

## PostgreSQL 锁依赖矩阵

| 事务 | 先锁 | 后续依赖 |
|---|---|---|
| workflow.start | 发布行，重验终态 | 创建实例及任务，提交后 Worker 单独确认命令 |
| 取消或专用回滚 | 发布行，状态 CAS | 同租户 release:id 全部实例按 ID 升序锁定，再逐实例处理任务、实例命令、定时器和审计，最后撤销起流命令 |
| 审批 | 发布行，再锁上述实例 | 桥接完成审批任务、写决定，拒绝时同事务收回剩余工作；无独立待审批行 |
| 完成任务或人工终止 | 实例 | 任务、后续命令；人工终止保持原提交边界 |
| Service Task 回写和错误清理 | 实例 | 命令的 processing、所有者、期限和 fencing token，实例版本 CAS；不持命令行反向等待实例 |

取消先提交，迟到起流必须重读终态。起流先持锁，取消等其提交后再查实例。仅 running / suspended 改为 terminated。保留 completed、历史决定和已终止结果。挂起本身不触发发布取消。定时器的持久化取消随事务生效，调度器以数据库状态认领。外部已发出的通知或回调无法随事务撤回，仍需接收方幂等。此修复不扩展其他业务域的终态集合。

## 测试契约

在 itsm-backend 下使用专用空库 itsm_v106_pg，设置 ITSM_RELEASE_LIFECYCLE_DSN 后执行 bash ../scripts/ci/release-lifecycle.sh。必需 Test 作业先运行 --self-test。缺 DSN、初始化错误、SKIP、缺子项或父套件未通过都必须失败。普通单测允许未设置 DSN。

| 场景 | 断言 |
|---|---|
| A / B / G / H | 已起流取消、先取消、重放、重复取消不遗留活动工作或重复终止 |
| C / D / E | 起流、任务完成、人工终止先写未提交，取消等待；正常完成保留 completed |
| F | Worker 已认领，取消持实例锁，Worker 回写等待，随后失租，重放不再次执行 |
| I / J / K | 审计失败整体回滚、租户隔离、多实例和并行任务及定时器 |
| L_reject / L_rollback / L_complete | 拒绝、专用回滚、正常完成，保留原决定 |
| CAS | 同状态编辑后旧快照冲突 |

C/D/E/F/CAS 用独立连接的 application_name 和 pg_blocking_pids 验证等待边。锁等待必须在屏障解除后正常结束，40P01 或超时均为失败。产品验收另查真实 HTTP、SQL 和浏览器结果。
