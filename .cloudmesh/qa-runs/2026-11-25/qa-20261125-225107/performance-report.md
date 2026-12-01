# 性能与资源基线报告 — QA Run qa-20261125-225107

- 环境: macOS Intel i9 / 16 vCPU / 宿主 16GiB / Docker VM 6.2GiB / Docker 29.6.1
- 版本: v1.6.72 (HEAD 7ac678529)
- 说明: 无历史基线，本次为首次建立基线，不虚构改善比例。

## 空闲状态容器资源（docker stats --no-stream）

| 容器 | CPU | 内存 | 限额 | 占比 |
|:--|:--|:--|:--|:--|
| itsm-qa-nginx | 0.00% | 21.23 MiB | 128 MiB | 16.58% |
| itsm-qa-frontend | 0.00% | 152.3 MiB | 512 MiB | 29.75% |
| itsm-qa-backend | 0.00% | 44.23 MiB | 1 GiB | 4.32% |
| itsm-qa-worker | 0.20% | 40.89 MiB | 512 MiB | 7.99% |
| itsm-qa-postgres | 0.12% | 114.6 MiB | 1 GiB | 11.19% |
| itsm-qa-redis | 0.68% | 19.68 MiB | 640 MiB | 3.08% |
| itsm-qa-ai-service | 0.20% | 70.51 MiB | 768 MiB | 9.18% |

结论: 空闲 CPU 全部 <1%，内存无压力，无容器重启（除受控重启测试）。

## API 响应时间

| 场景 | 样本 | P50 | P95 | P99 | Avg | Max |
|:--|:--|:--|:--|:--|:--|:--|
| `/api/v1/version` 未认证 | 10 | — | — | — | 5.1ms | 7.0ms |
| `/api/v1/tickets?page=1&pageSize=20` 认证态 | 30 | 11.7ms | 13.6ms | 14.0ms | 12.0ms | 14.0ms |

延迟稳定，无长尾抖动。数据目录 `logs/perf-latency-30.txt`。

## 构建资源观察（异常，如实记录）

- 三镜像并行 `--no-cache` 构建时，宿主 swap 达 7106MB/8192MB、Swapins 6.19 亿次，出现严重内存抖动。
- 后端 Dockerfile.prod 容器内 `go build` 在 ent 包编译阶段停滞 47 分钟无产出（GOMEMLIMIT=2GiB/GOGC=50 + 6GiB VM），按项目 runbook 转宿主机交叉编译（GOMEMLIMIT=8GiB/GOGC=100）11 分钟完成。
- 前端 Next.js 全新构建 57 分钟（首次，含 npm ci 804s + next build 6min + 148 页预渲染），修复 QA-001 后增量重建 431s。
- 构建期资源压力属本机 6GiB VM 环境约束，非运行时性能问题；运行时性能优异（见上表）。

## 未覆盖 / 后续建议
- 受控并发下的 N+1 / 慢查询 / 数据库连接池饱和未做压测（无历史基线，建议后续用 k6 + pg_stat_statements 建立）。
- 前端内存变化、重复渲染、WebSocket 长连接内存泄漏未做长时间观测（建议 1h soak test）。
