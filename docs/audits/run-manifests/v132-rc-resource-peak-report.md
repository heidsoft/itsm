# V13.2 RC 资源与稳定性峰值报告 (Phase 3)

> 栈: itsm-v132-rc (backend/frontend/pg/redis), 16GB 宿主机共享环境
> 方法: 压力段(限流突发/跨窗口) + 稳态采样; 完整判定流见 `v132-rc-phase3-verdicts.txt`

## 稳态采样 (docker stats --no-stream, 点值)

| 容器 | CPU | 内存 | 网络 | 块 IO |
|---|---|---|---|---|
| backend | 71.52%(采样瞬值) | 30.5 MiB | 1.83MB/830kB | 2.21MB |
| frontend | 0.00% | 148.8 MiB | 9.75kB/258kB | 414kB |
| pg | 208.7%(采样瞬值, 恰逢后台维护) | 64.2 MiB | 20.4MB/26.5MB | 5.22MB/141MB |
| redis | 4.23% | 4.5 MiB | 88.9kB/48kB | 561kB |

内存水位全部 < 150MiB/容器; 宿主磁盘使用率 79.8%(admin 面板采样, 共享环境)。

## 压力段行为

| 场景 | 负载 | 结果 |
|---|---|---|
| 登录限流默认 | 14 连发 POST /auth/login | 11×401 + 3×429 (budget=10+1), 单响应毫秒级 |
| 全局限流覆盖 | RATE_LIMIT=30, 干净窗口 33 连发 | 30×200 + 3×429, 无内存/崩溃 |
| Redis 宕机 | 并发 15×GET /health | 9×200(39-46s 延迟) + 5×429(回退内存限流), 服务不崩溃; 每请求 ~40s 为 Redis 客户端超时(观察项 O-9) |
| 容器重启恢复 | backend restart(RATE_LIMIT 覆盖态/默认态各一次) | 2s 内 health 200; 会话 cookie 有效(200→200); 数据完好(tickets 计数不变) |
| Redis 恢复 | start redis | PONG, backend health 200, 限流回 Redis 窗口(分布式窗口跨重启保持) |

## 峰值判读

- 限流路径在突发下毫秒级响应, 429 语义稳定(4290 + Retry-After)
- 内存无泄漏迹象(整个 Phase 2-5 约 2000+ 请求后 backend 仍 30MiB 量级)
- **观察项 O-9**: Redis 宕机时限流决策延迟 ~40s(客户端超时), 可用性窗口内体验降级 — 建议后续调低 redis 超时或加快速健康探测
- **观察项 O-10**: 宕机期回退 Warn 日志未在容器日志 grep 'fallback' 命中(429 行为证明回退已生效) — 可观测性小缺口待核
