---
alwaysApply: false
description: ITSM 生产部署适配提示（规范正文见 AGENTS.md §11）
---

# 生产部署（Trae 适配层）

**规范正文：[AGENTS.md](../../AGENTS.md) §11（发布与人工审批边界）。**
本文件只列入口与命令。

## 硬边界

- **禁止**创建正式生产 Tag、发布生产镜像、部署未经审批的后端变更。
- 发布走 `changelog-release.yml`（`workflow_dispatch` + `release` environment 审批）；
  仓库必须存在名为 `release` 的 environment，否则审批形同虚设。
- Agent 不得自行宣布验收通过、不得自行 approve、不得强推、不得删远端分支。

## 启动

```bash
# 生产：必须显式传入 env-file
docker compose -f docker-compose.prod.yml --env-file .env.prod up -d

# 开发
docker compose -f docker-compose.dev.yml up -d
```

## 排查

```bash
docker ps --format "table {{.Names}}\t{{.Status}}\t{{.Ports}}"
docker logs <container> --tail 30
docker inspect <container> --format '{{json .NetworkSettings.Networks}}' | jq -r 'keys[]'
docker exec <container> wget -qO- http://localhost:8090/api/v1/health
```

生产与开发容器可能处于不同网络（`itsm_itsm-network` / `itsm_itsm-prod-network`），
DNS 解析失败时先查容器所在网络。
