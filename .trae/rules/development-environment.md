---
alwaysApply: false
description: ITSM 开发环境适配提示（规范正文见 AGENTS.md）
---

# 开发环境（Trae 适配层）

**规范正文：[AGENTS.md](../../AGENTS.md) §3（环境预检）与 §5（Worktree 生命周期）。**
本文件只列入口与命令。

## 预检

```bash
git --version && gh auth status && go version && node -v && docker info >/dev/null && df -h /
```

## 取最新状态（不得沿用旧报告）

```bash
git fetch origin --prune
git rev-parse origin/main
gh pr list --state open
git worktree list
git status --porcelain --untracked-files=all
```

## 常用命令

```bash
cd itsm-backend && GOFLAGS=-p=1 GOMAXPROCS=2 go build ./...
cd itsm-backend && go test ./handlers/<domain>/ ./internal/layering/
cd itsm-frontend && npm run type-check && npm run lint:antd
cd itsm-frontend && npm test
bash scripts/static-gates/run-all.sh
bash scripts/docs-gate/run-all.sh
```

## 注意

- Go 版本唯一真相源是 `itsm-backend/go.mod` 的 `go` 指令。
- 本机 `go build ./...` 需 `GOFLAGS=-p=1 GOMAXPROCS=2`，否则可能 exit 137。
- macOS 无 `timeout` 命令。
- `gh`/`git` 外网优先直连：去掉 `HTTPS_PROXY` 等代理环境变量。
