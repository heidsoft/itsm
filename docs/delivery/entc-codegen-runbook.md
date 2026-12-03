# ent 代码生成操作手册

> Status: current

**实测数据（2026-08-30，macOS 16GB）**

| 项 | 数值 |
|---|---|
| schema 数量 | 132（2026-10-11 实测 133：`ls itsm-backend/ent/schema/*.go`）|
| 生成代码规模 | 71.7 万行 |
| **峰值内存** | **4.1 GB** |
| **耗时** | **4 分 40 秒** |
| 结果 | exit=0，schema 未改时 `ent/` 零 diff（生成是确定性的） |

当前（2026-11-19）：**137 个 schema / 284 个生成文件 / 74.7 万行**，其中
`ent/mutation.go` 单文件 **19.1 万行**。生成慢的根因是全图串行重写
（`entc/gen/graph.go:242` 逐个 node 跑模板），不是 ent 运行时本身；
`make entgen` 解决写入安全与重复编译，真正缩小单图规模需要按域拆 client。

---

## 一、标准命令

### 方式 0：`make entgen`（默认，推荐）

```bash
cd /Users/heidsoft/Downloads/research/itsm
make entgen          # 改过 ent/schema/** 之后运行
make entgen-check    # 只校验一致性，不写 ent/（CI 同款）
```

流程：按 `go.mod` 锁定 ent 版本 → 编译固定的生成入口 `cmd/entgen`（`entgen` build tag）
→ 生成到 gitignore 的 `itsm-backend/.cache/entgen/runs/stage-XXXXXX`（每次独立目录，
不做批量删除）→ 按 SHA-256 只把变化的文件同步进 `ent/`。生成失败或中途被杀时 `ent/` **一个字节都不会被写**，从根上消除
「生成中断留下数百个半成品、产出 854 文件不可审阅 diff」的事故。

**为什么不用 `ent generate --target` 做暂存**：ent CLI 会把 `--target` 的目录解析成
生成代码的 package path，暂存目录里的 import 会指向暂存包而不是 `itsm-backend/ent`。
`cmd/entgen` 直接固定 `gen.Config.Package = "itsm-backend/ent"`，只把 `Target` 指向暂存目录。

可用环境变量：`ENTGEN_MIN_FREE_MB`（默认 6000，低内存机器可下调）、
`ENTGEN_SKIP_MEM_CHECK=1`（跳过预检，风险自负）、`ENTGEN_MUTATION_BUDGET`（默认 250000 行）。

### 方式 A：预编译 entc 二进制（应急绕行）

```bash
cd /Users/heidsoft/Downloads/research/itsm/itsm-backend

# 1. 构建 entc（只需做一次，约 20 秒，产物 22MB）
go build -o /tmp/entc entgo.io/ent/cmd/ent

# 2. 生成代码（必须在 ent/ 目录下执行）
cd ent
/tmp/entc generate ./schema
```

只在 `make entgen` 本身不可用时用；它会**原地写入** `ent/`，中断后须
`git checkout -- itsm-backend/ent` 恢复。

> **⚠️ 方式 A / B / C 的产物与 `make entgen` 不是逐字节相同（2026-12-01 实测）**
>
> stock `entc` CLI 在模块内原地生成，会跑 goimports 并按 `.golangci.yml` 的
> `local-prefixes: itsm-backend` 重排 import 分组（`"time"` 归到 stdlib 组）；
> 而 `cmd/entgen` 写到模块外的暂存目录，goimports 无法解析模块路径，留下生成器裸输出
> （`"time"` 排在 local 组末尾）。
>
> 两者**只有 import 块不同、语义完全相同**，但字节不同 → `make entgen-check` 必红。
> 已提交的 `ent/` 基线是 `cmd/entgen` 的裸输出形态（853 个文件如此），所以：
>
> - 用方式 A/B/C 生成后，**必须再跑一次 `make entgen`** 把产物拉回规范形态；
> - 更稳妥的是根本不用方式 A/B/C——`make entgen` 已经解决写入安全，没有理由绕行。
>
> 2026-12-01 那次「6 个文件漂移」（`mutation.go` / `runtime.go` / `servicerequest*.go`）
> 就是这么来的：#158 用 stock 路径重生成后，`entgen-check` 从此恒红。

### 方式 B：旧入口（已弃用，仅为兼容旧脚本）

```bash
cd /Users/heidsoft/Downloads/research/itsm/itsm-backend
go generate ./ent
```

等价于 `ent/generate.go` 里的 `go run -mod=mod entgo.io/ent/cmd/ent generate ./schema`。
每次重编译 entc、原地写入，且可能改动 go.mod/go.sum。**不要在新脚本或文档中使用**；
统一用仓库根目录的 `make entgen`（隔离暂存 + SHA-256 差分同步，失败不写 `ent/`）。
旧入口保留仅为兼容，未确认兼容性前不删除。

生成完成后建议跑 `make entgen-verify`（gofmt/build/test，不重复生成）。


### 方式 C：后台运行（强烈推荐，可规避超时）

```bash
cd /Users/heidsoft/Downloads/research/itsm/itsm-backend/ent
( /usr/bin/time -l /tmp/entc generate ./schema ) > /tmp/entc.log 2>&1
```

跑完看结果：

```bash
grep -E "maximum resident|peak memory" /tmp/entc.log
```

---

## 二、三条硬性前提（血泪教训）

### 1. 需要约 6GB 可用内存

实测峰值 4.1GB，留 2GB 余量。**可用内存不足是失败的唯一真实原因**。

跑之前先确认：

```bash
vm_stat | awk '/Pages free/{printf "free: %.0f MB\n",$3*4096/1048576} /Pages inactive/{printf "inactive: %.0f MB\n",$3*4096/1048576}'
```

`free + inactive` 应大于 6000 MB。不够就先关掉 Docker Desktop、IDE、浏览器等。

> Docker 容器路线不通：Docker 配额只有 5.8GB，扣掉自身开销后低于 entc 峰值需求。

### 2. 绝对不要用管道

```bash
# 错误！管道 + 超时会杀掉整个进程组，输出全空、报 137，极易误判为 OOM
/tmp/entc generate ./schema | tail -20
```

曾因此连续失败十几次，`/usr/bin/time` 的输出、stderr 全部丢失，看起来"毫无征兆地被杀"。
要捕获输出就重定向到**文件**，不要用管道。

### 3. 不要设大 GOMEMLIMIT

```bash
# 错误！GOMEMLIMIT=14GiB 会让 Go 以为内存充足而放任增长，反而更早被 kill
GOMEMLIMIT=14GiB /tmp/entc generate ./schema
```

**不设任何 GOGC/GOMEMLIMIT 反而成功了**。Go 1.19+ 默认的软性内存限制已经比较合理。
若一定要设，往小设（如 2GiB）用它换取更激进的 GC，不要往大设。

---

## 三、验证生成正确

```bash
cd /Users/heidsoft/Downloads/research/itsm

# 1. schema 未改动时，ent/ 应当零 diff（证明生成是确定性的、可复现的）
#    前提：这一步生成用的是 make entgen（cmd/entgen）。用方式 A/B/C 生成会因
#    goimports 分组差异出现 6 个「仅 import 不同」的文件，那是工具路径差异，不是漂移。
make entgen-check      # exit=0 才算一致；比 git status 更准（不写盘）

# 2. 编译
cd itsm-backend && go build ./...

# 3. 跑测试
go test ./service/... ./handlers/... -count=1
```

---

## 三·补、生成输入指纹（codegen-fingerprint.json）

`make entgen-check` 回答的是「ent/ 与当前输入一致吗」，但它不解释**为什么**漂移。工具链或 ent 版本一换，生成的 diff 就是几百个文件的格式重排，评审时无法区分「schema 改了」与「换了 Go 版本」。

`codegen-fingerprint.json`（提交在 `itsm-backend/` 根）记录的是生成**输入**，与生成物无关：

| 字段 | 含义 | 是否参与比对 |
|---|---|---|
| `goDirective` / `toolchainDirective` | `go.mod` 的语言/工具链指令（决定 `go/format` 行为） | 是 |
| `entVersion` | `go.mod` 里的 `entgo.io/ent` 版本 | 是 |
| `entModuleSum` / `entModuleGoModSum` | 该 ent 版本在 `go.sum` 的 `h1:` 校验和（证明模块字节没变） | 是 |
| `generatorSha256` | `cmd/entgen/**` 全量源码的 sha256 | 是 |
| `goRuntimeVersion` / `goRuntimeFull` | 本机 `go version` | 否（仅提示） |
| `schemaSha256` / `schemaFiles` | `ent/schema/**/*.go` 摘要 | 否（语义漂移由 entgen-check 负责） |

```bash
make entgen-fingerprint-check   # CI：输入漂移即 FAIL，不生成、不写盘（秒级）
make entgen-fingerprint         # 刷新基线（工具链/ent/生成器变更后，与生成物同一提交）
```

为什么 `entModuleSum` 取自 `go.sum` 而不是哈希整个 `go.sum`：无关依赖升级不应触发指纹漂移，而 ent 模块字节变了必须触发。

为什么 schema 不参与比对：schema 改动本来就要重新生成，`entgen-check` 已经强制这一点；把 schema 也塞进指纹只会让每个 schema PR 多一步无信息量的基线刷新。

**判定纪律**：指纹 FAIL 时不要直接 `make entgen-fingerprint` 洗掉。先看是哪个字段变了——
- `goDirective`/`entVersion`/`entModule*`：工具链/依赖变更，先 `make entgen` 生成并**逐文件确认差异只来自工具链**，再刷新指纹；
- `generatorSha256`：`cmd/entgen` 被改过，生成逻辑变了，必须重新生成并评审。

---

## 四、改过 schema 之后的完整流程

```bash
# 1. 改 schema（例如给 knowledgearticle 加字段）
vim itsm-backend/ent/schema/knowledgearticle.go

# 2. 生成（必须走 make entgen：只有它产出的字节形态与已提交基线一致）
make entgen

# 3. 确认编译
cd itsm-backend && go build ./...

# 4. 跑测试（重点看 service/ 与 handlers/）
go test ./service/... ./handlers/... -count=1

# 5. 检查 diff 范围是否合理（不应有大量无关文件变动）
cd .. && git status --porcelain -- itsm-backend/ent

# 6. schema 变化不需要刷新指纹（schema 是 informational）；
#    若同时动了 go.mod / cmd/entgen，则必须：
make entgen-fingerprint
```

**生产环境别忘了**：镜像上线前必须跑 `ent migrate`（见 AGENTS.md）。

---

## 五、故障排查

| 现象 | 原因 | 处理 |
|---|---|---|
| exit 137，无任何输出 | 可用内存不足，或用了管道 | 检查可用内存；改用重定向到文件 |
| exit 137，有部分输出 | 真 OOM | 关掉占内存的程序后重试；或换更大内存机器 |
| `ent/` 出现大量语法错误 | entc 被 kill 留下残片 | `git checkout -- itsm-backend/ent` 恢复后重跑 |
| 生成后编译报错 `undefined: xxx.FieldYyy` | schema 与生成代码不一致（生成中途被 kill） | 同上，恢复后重跑 |
| 卡住不动 | 正常，需要 4~5 分钟 | 耐心等；用后台方式跑 |

---

## 六、历史背景

此前长期认为「entc 在本机必然 OOM」，原因是：

1. 跑的时候可用内存只剩 590MB~1.2GB（Docker + 多个 worktree + IDE 占满）
2. 习惯性加管道（`| tail`），导致进程组被杀且输出丢失，无法定位原因
3. 错误地设置 `GOMEMLIMIT=14GiB`，适得其反

2026-08-30 后台运行（无管道、无 GOMEMLIMIT）实测成功，峰值 4.1GB / 4m40s，
且生成结果与 HEAD 逐字节一致。**该结论已修正。**

在此之前由于无法生成代码，项目采用了若干绕行方案（均无需改 schema），这些方案仍然有效：

- 工单 ↔ CI 绑定复用 schema 里已存在的 `edge.To("tickets")`
- 知识分类权限复用 `permission` 表的自由字符串 resource/action

后续若要加 L1 时效治理（`valid_until`）、L2 权威消歧（`authority_level`）等字段，
现在可以直接走正常的代码生成流程了。
