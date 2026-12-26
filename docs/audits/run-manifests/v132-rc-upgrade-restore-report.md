# V13.2 RC 升级与备份恢复报告 (Phase 4)

> 升级链: **v1.6.74(最新官方 release, GitHub Latest, 2026-12-17)→ RC 基线 `039b1d1e1`**
> v1.6.74..RC = 280 commits; `itsm-backend/migrations` 与 `ent/schema` 零 diff(升级负载=纯应用逻辑, 迁移验证退化为幂等重跑验证)
> 升级源镜像从干净 worktree(/private/tmp/itsm-v16-upgsrc @ v1.6.74)构建: `itsm-backend:v16upg-v1.6.74` = `7f791c465b11`
> 栈: itsm-v132-upg (独立卷 pg_v132upg, API :18084)

## U1 全新安装 + 代表性数据 — PASS

- v1.6.74 空卷安装: init exit 0, backend health 200, readyIn=122s
- 代表性数据(纯 API): 租户 B(id=2) + agent 用户 + 工单×2(1 张 resolve→sla_states=met) + CI 类型 + CI
- 升级前快照: tickets=2 users=2 tenants=2 sla_states=2 audit_logs=8 schema_migrations=102 cis=1

## U2 备份 (RPO 锚点) — PASS

- `pg_dump -Fc`: **duration=1s, size=900,500B, sha256=57b1ce57…**
- ⚠️ 本次备份与在飞 `tenant.bootstrap.install`(租户基线安装命令)发生竞态, 见 U6 发现

## U3 升级 — PASS

- 换镜像 rc-v132-039b1d1e1 → init(既有库迁移+bootstrap) exit 0 → backend health 200
- **停机时长 = 19s**(stop backend → 迁移 → backend healthy)
- 数据保全: 除 users 2→3(v1.6.74 种子自带 `system-baseline-2`, 非 RC 引入)外全表计数一致
- 抽查: 工单标题原样; **sla_states 2 行保持(1 met + 1 active), deadline 未漂移(SLA backfill 检查 PASS)**; audit_logs 8→8(完整性 PASS); permissions 租户目录 174×2 完整

## U4 升级后 init 幂等 — PASS

- init 重跑 exit 0, 业务计数不翻倍

## U5 备份恢复演练 (干净恢复环境) — PASS

- 恢复环境: 全新 pg 容器 + 空 itsm_rst 库; 预建角色 itsm_app/itsm_admin 后 `pg_restore` **exit 0 零错误**
- 恢复保真: 186 表 / tickets=2 / tenants=2 / sla=2 / audit=8 — 与备份源逐项一致
- **RTO ≈ 51s**(pg_restore 1s + init bootstrap + backend boot, 含容器拉起)
- 恢复库 RC 后端: strict 启动 → authz 门禁拒启(见 U6) → report 模式首启自愈 → **strict 重启 health=200, 登录 200, 业务工单可见=2**

## U6 DR 发现 (登记为运维要点, 非代码缺陷)

- **现象**: 备份与在飞 `tenant.bootstrap.install` 命令竞态 — dump 捕获 `operational_commands status=processing`, 租户基线权限目录行未提交 → 恢复库缺 174 权限码
- **影响链**: 恢复库 strict 启动被 authz 门禁拒(fail-closed, 按设计工作); 命令队列在 backend 启动后才排水 → 门禁拒启=队列无法排水(死锁)
- **实证恢复 runbook**: `ITSM_AUTHZ_BOOTSTRAP_VALIDATION=report` 首启(门禁降级为诊断) → 命令队列重放 `tenant.bootstrap.install` → 目录补全(command→succeeded, tenant2 perms 0→174) → strict 重启成功
- **运维要点**: **备份前必须确认 `operational_commands` 无 `processing` 在飞行, 否则 RPO 锚点不成立**(本例即捕获到 processing)

## 佐证文件

- phase4 判定流(含中间 FAIL 与终局判定): `v132-rc-phase4-verdicts.txt`
- 幂等不变量: `v132-rc-init-idempotency-invariants.txt`
