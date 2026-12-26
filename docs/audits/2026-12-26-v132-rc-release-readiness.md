# V13.2 RC 候选版本收敛与生产交付验收 — 发布就绪报告

> Status: current
> 轮次: V13.2(章程 `docs/quality/v13-program-charter.md` 续接, RC 收敛专项)
> 执行会话: claude-v132-rc-20261226(隔离工作树 /private/tmp/itsm-v130-ratelimit, 分支 rc/v13.2-baseline)
> RC 基线: **origin/main `039b1d1e1`**(PR #433/#435/#436/#437/#439 合并后; 轮内 main 仅前移纯文档 #441→`ea2f94607`、#438→`55ba2bf78`, 均不影响镜像)
> 镜像: `itsm-backend:rc-v132-039b1d1e1` = `sha256:8b85fd07f047`(从 039b1d1e1 干净构建); `itsm-frontend:rc-v132-039b1d1e1` = `sha256:5bd213d43538`(前端源码 56f56baa9..039b1d1e1 零 diff, 与 qa0437/qa0447 标签同内容, 全缓存复用合规)
> 日期: 2026-12-26 ~ 2026-12-27

## 0. 最终判定

# **CONDITIONAL_READY**

- **P0 清零**: QA-0437(P0 前端死锁)/QA-0446(P0 审批 fail-closed)/QA-0447(P0-B1 租户生命周期)全部 CLOSED_VERIFIED
- **7/9 Release Gate 达成**: CI 绿 ✓ 黄金路径 ✓ 租户/权限门禁 ✓ 全新安装 ✓ 升级 ✓ 备份恢复 ✓ 稳定性 ✓ 证据同 SHA+镜像 ✓
- **阻断项=1 条 Gate**: 「无阻断 P1」未达成 — P1×3 开放(其中 2 项修复在飞), 详见 §3
- 正式发布及线上部署必须获得人工授权(章程红线)。

## 1. 七阶段验收汇总

| Phase | 内容 | 判定 | 证据 |
|---|---|---|---|
| 0 | 前置核查: #433/#435/#436/#437/#439 合并态, QA-0439 归属他窗, 复用 QA-0434/0435/0447 证据 | 完成 | 本报告 §3 编号不重复 |
| 1 | RC 统一基线: 定 SHA、前后端镜像、独立栈(itsm-v132-rc, 全新卷, 端口 18083/13083/55523/56523)、空卷 init、health、登录冒烟、**init×2 幂等** | PASS | `v132-rc-rc-release-manifest.json`, `v132-rc-init-idempotency-invariants.txt`(186 表/1 租户/102 迁移不翻倍) |
| 2 | 核心业务: 工单全生命周期+SLA 复活(QA-0434 回归)、越权零副作用、跨租户隔离、租户 suspend fail-closed(#437 实证)、CMDB 闭环、AI fail-closed; QA-0439/0440 在 RC SHA 如实复现 | PASS(34 判定) | `v132-rc-phase2-verdicts.txt`, `v132-rc-tenant-security-matrix.md` |
| 3 | 稳定性: 默认限流契约(11×401+3×429+4290+Retry-After)、RATE_LIMIT=30 覆盖阳性对照(30×200+3×429)、会话跨重启、Redis 宕机并发 5×429=回退 fail-closed 实证、容器重启恢复 | PASS | `v132-rc-phase3-verdicts.txt`, `v132-rc-resource-peak-report.md`; QA-0435 归档证据沿用 |
| 4 | v1.6.74→RC 升级(停机 19s, 数据零丢失, SLA/审计完整)+init 幂等+备份恢复(RTO≈51s)+DR 竞态发现与 runbook 实证 | PASS | `v132-rc-upgrade-restore-report.md`, `v132-rc-phase4-verdicts.txt` |
| 5 | 真实浏览器 4 角色黄金路径(员工提单/服务台受理+解决/经理审批中心/租户管理员隔离), 会话隔离, 截图 6 张 | PASS | `v132-rc-business-golden-path-matrix.md`, `docs/audits/v132-rc-evidence/phase5/` |
| 6 | 缺陷收敛: 开放 P0=0; 本轮未新增 P0/P1; P1×3 开放(2 在飞) | N/A(开放 P0 计数=0, 无可收敛项) | §3 |
| 7 | 证据归档: 本文件 + run-manifests 9 件 + 截图 6 张, 全部脱敏(无密码/Token/Cookie/客户数据) | 完成 | `docs/audits/run-manifests/v132-rc-*` |

## 2. 本轮新增事实

1. **升级负载事实**: v1.6.74..RC=280 commits 但 migrations+ent/schema 零 diff — 升级验证退化为幂等重跑+数据保真验证(已 PASS)。
2. **DR 运维要点(新)**: 备份若与在飞 `tenant.bootstrap.install` 命令竞态, 恢复库 strict 启动会被 authz 门禁拒(fail-closed 正确), 需 report 模式首启让队列重放自愈(已实证)。**备份前确认 operational_commands 无 processing**。
3. **Redis 宕机行为实证**: 回退内存限流 fail-closed 生效(并发 5×429), 代价 ~40s/请求超时延迟(O-9)。
4. **呈现层不一致(新观察 O-11)**: 同一工单员工/服务台双视角流程绑定口径不同(简化审批模式 vs BPMN 进行中)。
5. QA-0435 审计文档证据引用修正(#441)、G2 验收报告入库(#438)。

## 3. 剩余阻断项与缺陷台账

| 编号 | 级别 | 内容 | 状态 |
|---|---|---|---|
| QA-0438 | P1 | 类型 workflow_definition_key 死字段, 配置面与运行时脱节(UI 显示绑定流程、运行时仍走 ticket_general_flow) | **开放, 无在飞修复 — 本轮最大交付影响缺陷** |
| QA-0439 | P1 | 历史操作者失真(userName 空/动作缺失/排序乱) | 修复 PR #440 在飞(CI 中), 在 RC SHA 复现已确认 |
| QA-0440 | P1 | 批量删除部分执行报整体 409 无逐项结果 | 他窗修复在飞, RC SHA 复现已确认 |
| QA-0441/0442 | P2 | escalate 不重算 SLA / pending 不联动暂停 | 需产品确认语义后修 |
| QA-0443~0445 | P3 | /sla paused 无感知 / executionCount 恒 0 / WS 通知 403(降级非中断) | 台账在册 |

编号纪律: 本轮零新编号; QA-0437~0447 已由 #438(G2 报告入库)承载, canonical 台账并入仍待认领窗口(主 checkout 的 defect-backlog.md 落后, 未擅动)。

## 4. 下一步优先级 (≤3)

1. **P1 三连清零**: 合并 #440(QA-0439)、QA-0440 在飞修复, 新开 QA-0438 修复(process_resolver 读类型绑定或移除误导配置入口, 单一事实源); 三项落地后空卷复验 → READY。
2. **DR runbook 固化**: 将「备份前确认 operational_commands 无 processing」+「恢复后 report 首启→strict」写入部署文档(本轮已实证)。
3. **呈现层收敛批**: O-11 双视角流程口径 + O-12 版本常量 + 在册文案退化族, 一个小专项统一收口。

## 5. 证据与脱敏声明

- 清单: `docs/audits/run-manifests/v132-rc-rc-release-manifest.json`; 总判定: `v132-rc-acceptance-verdict.json`
- 阶段判定/矩阵/报告: run-manifests 下 12 件 v132-rc-* 文件; 截图 6 张为**本地留存产物**(docs/audits/v132-rc-evidence/phase5/, 遵循仓库 `*.png` 忽略惯例, 与 G2 g2-evidence 同口径; 清单与判定文字已入 `v132-rc-business-golden-path-matrix.md`)
- 全部证据基于 RC SHA `039b1d1e1` 镜像(backend 8b85fd07f047 / frontend 5bd213d43538)
- 脱敏: 测试账号口令仅存本地隔离 .env(chmod 600, 不入库); 无密码/Token/Cookie/客户数据入库; 临时栈凭据文件留存 /private/tmp(轮末保留供复验, 不提交)
