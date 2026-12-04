# 菜单权限运行期一致性：工单类型入口对齐（V6.0 r4）

## 背景与边界

菜单是**导航展示**，接口鉴权由路由中间件独立完成。本轮只修正「菜单可见性与接口读权限口径不同」这一类断链，**不**把菜单隐藏当作接口禁止，也**不**为迁就菜单而放宽写操作权限。

## 确认的证据（AUDIT-010，2026-11-21 审计已登记，至今未修）

- 菜单基线 `pkg/menubaseline/baseline.go`: `/tickets/types` 的 `PermissionCode=ticket_type:read`。
- 路由 `router/ticket_type_routes.go`: `GET /ticket-types` 与 `GET /ticket-types/:id` 要求 `ticket:read`。
- 角色 `internal/authz/roles.go`: `service_catalog_admin` 持有 `ticket_type:read/manage/install_preset/archive`，**不**持有 `ticket:read`。
- 复现：以服务目录管理员登录，侧栏出现「工单类型」，点进去列表接口返回 `code 2003`（权限不足），页面是空壳。

同时存在反向风险：多个持有 `ticket:read` 的角色（变更经理、问题经理、知识管理员、最终用户、技术员）并不持有 `ticket_type:read`。若只把接口改成 `ticket_type:read` 而不补角色，建单页类型下拉会变空、保存时类型恒未选。

## 修复方案（三处同步）

1. **接口读口径**：`GET /ticket-types` 与 `/ticket-types/:id` 改为 `RequirePermission("ticket_type", "read")`。配置页与建单页共用同一份类型元数据，读码取 `ticket_type:read` 与目录定义「查看工单类型和预设」一致；写操作仍分别由 `ticket_type:manage` / `archive` 把关。
2. **菜单闸口径**：`/tickets/types` 是**配置页**（新建/启停/归档），改为 `ticket_type:manage`。只读角色不再看到一个写操作全 403 的空壳页。
3. **角色补齐**：给持 `ticket:read` 但缺 `ticket_type:read` 的五个内置角色补只读码 `ticket_type:read`，保证建单页下拉与工单详情类型展示不回归。该码是只读元数据（含产品内置预设），不授予任何写能力；配置页因菜单码为 `manage` 仍不出现。

生成物由 `go run ./cmd/authz-gen` 重新生成：`middleware/rbac_precheck_gen.go` 两条读路径改为 `ticket_type:read`；前端权限码目录无新增码，逐字未变。

## 回归守卫

- `middleware/ticket_type_preset_permission_test.go`：把两条读路径加入 `want`，声明漂移即 FAIL。反向注入恢复 `ticket:read` → 用例精确红在「权限口径漂移」。
- `pkg/menubaseline/baseline_guard_test.go`：新用例锁定菜单码为 `ticket_type:manage`、持 manage 的角色必须持 read、持 `ticket:read` 的角色必须持 `ticket_type:read`、最终用户不得持 manage。反向注入把菜单码改回 read → 用例精确红。
- 既有 `router/ticket_type_precheck_route_test.go` 夹具同步为路由声明的真实持有者（`ticket_type:read`），保留「零权限角色仍 403」的 fail-closed 断言。

## 验收标准

- 服务目录管理员（有 manage 无 `ticket:read`）：菜单可见，类型列表/详情 200；写操作按 `manage`/`archive` 判定。
- 最终用户 / 技术员（有 `ticket:read` 无 manage）：看不到配置页菜单，建单页类型下拉可读。
- 无权限角色：接口仍 403（fail-closed 不变）。
- Ent schema / 迁移 / 数据表：**零改动**；新增角色授权由既有 seeder 协调逻辑在初始化/升级时补齐，无需数据迁移。

## 回滚

revert 本提交即可（含重新生成的预检映射）；已授予的内置角色只读码如需撤销，由 seeder 协调逻辑在下一次初始化按回滚后的角色定义处理。不涉及用户数据与生产数据。
