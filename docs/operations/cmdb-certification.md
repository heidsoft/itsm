# CMDB 周期数据认证

周期排期只生成待确认任务。核实资产、填写依据和签名仍由有权限的人完成。启用前请在隔离租户完成下述验证。

## 上线准备

1. 核对生产迁移 `20261126_certification_pending_unique.sql` 已执行。索引 `ci_cert_pending_unique` 必须对同租户、同配置项的 pending 任务唯一。如果迁移因重复记录停止，请先人工核对，保留真实的待办和确认历史。
2. 选择一个启用的租户及其启用的配置项类型。指定同租户在职账号，核实同时具有 `cmdb:read` 和 `cmdb:write`。责任人负责跟进，有写权限的其他操作员也可确认，系统记录实际确认人。
3. 在部署环境文件中设置以下变量。示例 ID 只用于说明，须替换为本环境实际 ID。空值关闭排期。

```dotenv
ITSM_CMDB_CERTIFICATION_RULES='[{"tenantId":8,"ciTypeId":23,"criticality":"high","assigneeId":105,"intervalDays":90,"dueDays":7}]'
```

每条规则仅作用于指定租户和类型。省略 `criticality` 表示该类型全部重要性，否则按存储值精确匹配。间隔范围为 1 至 3650 天，截止期限为 1 至 365 天。最多 100 条规则。相同租户和类型的规则不能重叠。格式或范围无效时整组关闭，日志包含 `invalid_rules`，不输出配置正文。

## 启动与观察

下列命令适用于已完成初始化的生产 Compose 部署。在项目根目录执行，先检查环境文件，再仅重建 Worker。

```bash
docker compose --env-file .env.prod -f docker-compose.prod.yml config --quiet
docker compose --env-file .env.prod -f docker-compose.prod.yml up -d --no-deps --force-recreate itsm-worker
docker compose --env-file .env.prod -f docker-compose.prod.yml logs --since 20m itsm-worker
```

Worker 或单进程 all 模式启动时运行一次，之后每 15 分钟扫描。每轮每条规则最多创建 100 条，按配置项 ID 升序，积压任务将在后续轮次继续生成。每条规则有 30 秒超时。每次重启也会扫描，首次上线要预估从未确认的资产总量。多个副本可分摊队列，限额按副本计算。

从未确认或距最近一次确认已满规定天数的配置项进入队列。已退役、已有待办或已逾期未确认的配置项不重复派单。截止时间按 UTC 建单时间加 `dueDays` 计算。治理看板的 90 天新鲜度是独立指标。排期不会自动发送外部通知。

成功日志包含 `CMDB certification tasks scheduled`、租户、类型、责任人和创建数。出现 `scope_unavailable` 时检查租户、类型、账号状态和权限。出现 `storage` 或 `timeout` 时核对数据库可用性和索引。该规则的批次回滚，下次扫描重试，其他规则继续执行。

## 租户验收与回退

- 在数据认证页确认任务来源、责任人和截止时间。核对第二轮不会重复创建，其他租户、退役资产和未到期资产没有新增任务。
- 打开逾期筛选并翻页，确认总数与同一范围的逾期统计一致。完成一条认证后，核对实际确认人、时间、依据和治理看板。下一个周期以这次确认为起点。
- 保存部署版本、租户、规则编号、脱敏的任务编号、两轮扫描时间、异常处理记录与验收人签字。正式验收前保持预览状态。
- 回退时清空变量并重建 Worker。已生成的任务与确认历史保留，人工跟进未决任务。
