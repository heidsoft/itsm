# Kubernetes 部署清单（起步脚手架）

本目录提供 Docker Compose 之外的 Kubernetes 部署选项。清单为**起步脚手架**，生产落地前需按集群环境校验并调整：

- 镜像标签（如 `ghcr.io/heidsoft/itsm-backend:<version>` / `itsm-frontend:<version>`）—— 改为你的固定标签（不要用 `latest`）；清单中的版本仅为示例，本目录仍是起步脚手架，不是 HA 方案。
- `02-secrets.yaml` 为占位符，**部署前必须替换**（推荐 sealed-secrets / external-secrets / vault）。
- PVC 的 `storageClassName` 依赖集群默认；如需指定请显式设置。
- 若后端镜像依赖 `config.yaml`，请将 `itsm-backend/config.yaml.example` 挂载为 ConfigMap 并挂到容器 `/app/config`（或对应路径）。
- Ingress 示例用 `nginx` ingressClass，域名 `itsm.example.com` 改为真实域名，并自行配置 TLS（cert-manager 或手动 Secret）。
- `22-migrate-job.yaml` 必须与 Compose 的 `itsm-init` **同入口**：`command: ["./main"]` + `ITSM_BOOTSTRAP_ONLY=true` + `ITSM_AUTO_MIGRATE=true`。后端没有 `migrate` 子命令，`ITSM_PROCESS_MODE=migrate` 也不是合法取值；写过这两者之一时 Job 不会执行迁移。该入口同时完成 ent Schema.Create 与版本化迁移，跑完即退出。建议先用该 Job 完成迁移，再上线 backend/worker。

## 部署顺序

```bash
kubectl apply -f 00-namespace.yaml
kubectl apply -f 01-configmap.yaml
# 1) 先创建真实 secrets（见 02-secrets.yaml 头部命令），或 kubectl apply -f 02-secrets.yaml 后立刻改值
kubectl apply -f 02-secrets.yaml
kubectl apply -f 10-postgres.yaml 11-redis.yaml
# 2) 迁移数据库
kubectl apply -f 22-migrate-job.yaml
kubectl wait --for=condition=complete job/itsm-migrate -n itsm --timeout=300s
# 3) 应用层
kubectl apply -f 20-backend.yaml 21-worker.yaml 30-frontend.yaml 40-ingress.yaml
```

## 升级

1. 修改镜像标签（backend/frontend）为新版本。
2. 重新应用 `22-migrate-job.yaml`（或新建带版本后缀的 Job）完成迁移。
3. 滚动更新：`kubectl -n itsm rollout restart deployment/itsm-backend deployment/itsm-worker deployment/itsm-frontend`。
4. 破坏性变更与回滚见仓库根目录 [UPGRADE.md](../../UPGRADE.md)。

## Worker 健康检查

`ITSM_PROCESS_MODE=worker` 时不监听 Web API 端口（8090），健康面由进程内只读 HTTP 端口提供（默认 8091，可用 `ITSM_WORKER_HEALTH_PORT` 覆盖，监听地址为容器内全接口）：

| 端点 | 语义 | 说明 |
|:--|:--|:--|
| `/healthz` | liveness | 仅反映运行期是否启动、常驻任务 goroutine 是否存活；不访问 PostgreSQL/Redis，避免依赖抖动引发重启风暴 |
| `/readyz` | readiness | liveness + 消费循环心跳（默认 45s 内无进展即失败）+ 关键依赖探测（PostgreSQL、command bus 存储、Redis，默认 10s 探一次、45s 未刷新即视为过期） |
| `/healthz/dependencies` | 依赖健康 | 各依赖最近一次探测结果、时延与错误原因（供排障，不用于 K8s 探针） |

对应探针：`itsm-worker` Deployment 的 `livenessProbe` 打 `/healthz`、`readinessProbe` 打 `/readyz`，均已指向命名端口 `worker-health`（8091）；`docker-compose.prod.yml` 与 saas compose 的 `itsm-worker` 同样探测 `/readyz`，后端镜像的默认 `HEALTHCHECK` 按 `ITSM_PROCESS_MODE` 在 8091 `/readyz` 与 8090 `/api/v1/health` 之间分流。**不要**把 worker 探针改回 8090（该端口在 worker 模式下不存在），也不要用 `kill -0 1` 之类只证明 PID 存活的脚本冒充健康（依赖中断或消费循环卡死时会假绿）。

## 未覆盖（按需自补）

- **itsm-ai-service（受限分诊 sidecar）**：未部署时后端/worker 的 AI 分诊走降级路径。部署后确认 `01-configmap.yaml` 的 `GUIDANCE_URL` 指向真实 Service，并在 `02-secrets.yaml` 配置与 sidecar 同值的 `AI_SERVICE_TOKEN`（sidecar fail-closed，令牌不一致则分诊 401）。
- MinIO / 对象存储（默认部署不使用，对应 Compose `storage` profile）。
- Grafana / Prometheus monitoring 堆栈。
- HPA、PodDisruptionBudget、资源配额。
- 多副本 Postgres / Redis（生产建议托管或集群版）。
