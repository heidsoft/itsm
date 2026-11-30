# CloudMesh Skill 持续学习与优化机制

> Status: proposed（设计稿，尚未实现）
> 目标读者：Skill 作者、AI 平台工程师、审批人
> 适用场景：在不修改基础模型权重的前提下，通过改进 Skill 定义、领域知识、执行流程与验证规则提升任务成功率
> 前置条件：理解 `handlers/skill` 注册表、`internal/services/ai_evaluator.go` 评估器、`handlers/ai` 的 trace / control_plane 三个现有组件

## 0. 目标、边界与现状映射

**唯一目标**：让 Skill 可从真实任务反馈中被改进、被度量、被审核、被回滚。不训练模型、不改权重、不引入新的模型调用路径。

**复用的现有组件**（不另起炉灶）：

| 现有实现 | 本设计如何使用 | 缺口 |
|:---|:---|:---|
| `handlers/skill/registry.go`：进程内注册表，`code` 全局唯一、租户归属、`InvokeWithMetrics` 计时 | `code` 直接作为稳定 ID；`Checksum` 作为制品内容指纹 | 单进程内存表，无版本化制品、无发布状态、无回滚指针 |
| `dto/skill_dto.go` `SkillManifest`：Version / InputSchema / OutputSchema / RequiredPermissions / Checksum | 输入/输出契约、权限声明直接沿用，不重写 | 无执行约束、安全策略、测试集、历史评估、发布状态字段 |
| `internal/services/ai_evaluator.go` + `cmd/ai-eval`：有用率、置信度校准、健康分、语料导出 | 作为执行反馈的事实来源之一（bySkill 维度） | 面向"观测报告"，不是"A/B 候选门禁" |
| `handlers/ai/trace.go`、`control_plane.go`：执行轨迹与审批控制面 | 作为工具调用、人工修改、审批结果的采集点 | 轨迹未必保留失败分类所需的全部证据字段 |

**明确不做**：Agent 自行把Draft改成Published；用同一批失败样本反复优化；把失败一律归因为模型能力；把权限/审批/生产范围的放宽作为"优化"候选。

## 1. Skill 版本管理

### 1.1 制品契约 `SkillPackage`

稳定 ID 与版本必须分离：`code`（稳定 ID）永不随内容变化，`version`（语义版本）随每次发布递增；已发布版本**不可原地修改**，改动只能生成新版本。

| 字段 | 来源 | 说明 |
|:---|:---|:---|
| `code` | 现有 `Skill.Code()` | 稳定 ID，注册后不可变，跨版本唯一 |
| `version` | 现有 `Manifest.Version` | 语义版本 `MAJOR.MINOR.PATCH`，Published 后不可复用 |
| `inputContract` | 现有 `Manifest.InputSchema` | 执行前校验（已有真实实现，见 `skill-input-schema-validation-design.md`） |
| `outputContract` | 现有 `Manifest.OutputSchema` | 声明即契约；本期不新增执行后 fail-closed 校验（沿用既有评估结论） |
| `executionConstraints` | **新增** | 允许的工具白名单、最大步数、超时、可写资源范围、是否允许生产写操作 |
| `securityPolicy` | **新增** | 权限码下界（不得缩小）、必经审批节点、数据可见性级别、禁止操作清单 |
| `testDatasetRef` | **新增** | 固定回归集 / 独立评估集的不可变引用（集合 ID + 哈希 + 样本数） |
| `evaluationHistory` | **新增** | 只追加的历史评估记录：版本、数据集哈希、七项指标、评审结论、时间 |
| `releaseStatus` | **新增** | Draft / Evaluating / PendingReview / Approved / Published / Deprecated |
| `rollbackVersion` | **新增** | 上一个 Published 版本；首次发布允许为空 |
| `contentHash` | 现有 `Manifest.Checksum` | 覆盖上述全部安全与行为字段的计算口径需扩展（见 1.2） |

### 1.2 不可变性判据

`Checksum` 现有实现只覆盖 name/version/provider/capabilities/permissions/minSystemVersion。扩展为覆盖 `executionConstraints`、`securityPolicy`、`testDatasetRef` 后，任何影响行为或安全面的改动都会改变指纹；仅改展示文案（title/description）不改变指纹，这类改动不强制重新评估。

发布时写入不可变制品表 `skill_packages(code, version, content_hash, manifest_json, status, published_at)`；运行时解析 `code@version` 或 `code`（Published 指针）加载对应制品。注册表保留 `Invoke` 入口，内部改为按制品查找，调用方接口不变。

## 2. 执行反馈

### 2.1 采集字段

每次 Skill 调用写一条 `skill_execution_feedback`，字段对应需求清单，全部从现有可观测面取值：

| 字段 | 采集点 |
|:---|:---|
| 输入 / 上下文 | `InvokeWithMetrics` 入参 + trace 上下文快照（脱敏后） |
| 工具调用、执行步骤 | `handlers/ai/trace.go` 轨迹 |
| 错误 | `ErrSkillValidation` / `ErrSkillInvoke` + 工具错误码 |
| 人工修改 | 结果落库前后的 diff（不是标志位，要留修改片段） |
| 审批结果 | `control_plane.go` 的批准/驳回记录与策略版本 |
| 任务完成情况 | verifier 判定 + 业务状态机终态 |
| 最终验证结果 | 业务验证规则逐条通过/失败 |
| Token 成本 / 耗时 | `ai_llm_calls` 计数 + `LatencyMs` |

### 2.2 脱敏（强制，先于落库）

1. **字段级**：手机号、邮箱、身份证、账号、订单号、凭据、token、密钥 → 类型占位符（如 `<PHONE>`），不保留原值。
2. **标识级**：租户 ID、用户 ID、工单 ID → 加盐哈希（盐仅服务端持有）；保留"同一任务内一致"的可关联性，去掉可反查性。
3. **文本级**：自由文本走正则 + 词典双通道；含涉嫌凭据的内容整段丢弃而非截断。
4. **网络级**：IP 保留网段，URL 去掉 query。
5. **失败面**：脱敏失败（命中未知敏感模式）时整条记录降级为仅元信息（耗时、错误码、指标），不写正文——宁可丢失分析线索，不落敏感数据。
6. 脱敏在写入侧执行，分析侧永远接触不到原文；导出语料（`cmd/ai-eval export-corpus`）复用同一脱敏函数，避免两处口径分裂。

## 3. 失败分类

分类必须是**单一来源的顺序判定**（`classifyFailure`），按证据客观性从高到低，第一个命中的类目为主类；其余命中记为次类。Model Limitation 只能作为排除性兜底，不得作为默认类目。

| 顺序 | 类目 | 判据（证据） | 典型修复方向 |
|:---:|:---|:---|:---|
| 1 | Permission Failure | 策略引擎返回拒绝；审批驳回 | 修正权限声明/流程，**不得**放宽权限 |
| 2 | Environment Failure | 工具 5xx / 超时 / 依赖不可达；同类重试可恢复 | 重试、超时、降级；不进 Skill 优化循环 |
| 3 | Tool Selection Failure | 工具合法但目标错；换工具可完成 | 调整工具白名单与调用顺序 |
| 4 | Verification Failure | 流程走完但业务验证规则未通过 | 补验证规则或修正输出契约 |
| 5 | Context Failure | 关键上下文缺失/过期；检索未命中 | 改上下文选择策略与领域知识 |
| 6 | Knowledge Gap | 上下文含线索但领域知识未写入 Skill | 补知识，不改模型 |
| 7 | Planning Failure | 步骤缺失、错序、循环 | 改 Guidance 与步骤约束 |
| 8 | Skill Logic Failure | 相同输入稳定复现的实现缺陷 | 修 Skill 逻辑，发新版本 |
| 9 | Model Limitation | 1–8 均不成立，且多种 Guidance 下仍失败 | 升级/替换模型，走独立评审，不算 Skill 优化 |

**反过拟合分类约束**：Environment 与 Permission 类样本不进入 Skill 候选生成输入；否则会诱导出"绕过审批"或"无视错误继续跑"的坏候选。

## 4. 候选优化

候选由 Agent 基于失败聚类生成，产物是 `SkillPackage` diff + rationale + 证据引用，状态直接落 **Draft**，不触碰 Published 指针。

| 允许变更 | 可改边界 | 禁止伴随的变更 |
|:---|:---|:---|
| Skill Description | 措辞、触发条件描述 | 暗示更高权限或生产写能力 |
| Guidance | 步骤说明、判别提示 | 删除审批/验证步骤 |
| 参数约束 | 收紧或明确 InputSchema | 放宽必填、移除类型/枚举约束 |
| 上下文选择 | 检索范围、时间窗、字段集 | 越租户/越可见性取数 |
| 工具调用顺序 | 白名单内排序、重试策略 | 引入白名单外工具 |
| 错误处理 | 分类、重试、降级路径 | 吞掉权限拒绝或验证失败 |
| 业务验证规则 | 新增/收紧验证 | 删除验证、放宽阈值以"通过" |
| 恢复流程 | 补偿与回滚步骤 | 把补偿做成默认自动执行 |

**硬红线**（编译/注册/评估三重检查，任一命中即拒绝候选）：

- 权限码集合不得缩小，也不得替换成等价更宽的权限；
- 不得删除或跳过任何审批节点，不得改变策略版本语义；
- `executionConstraints` 中可写资源范围与生产操作开关只能收紧，不能扩大；
- `contentHash` 未变化的候选（只改文案除外）不得进入评估；
- 候选不得自带"评估通过"结论，结论只能由第 5 节的评估器产出。

## 5. 离线评估

### 5.1 三套互不重叠的数据集

| 集合 | 用途 | 可见性 |
|:---|:---|:---|
| 固定回归集 | 防回归，旧/新版本都跑 | Skill 作者可见 |
| 独立评估集 | 发布决策唯一依据 | 样本内容对候选生成不可见，哈希锁定，变更需审批 |
| 失败回放集 | 生成候选、定位问题 | 与评估集按语义去重后互斥 |

同一批失败样本不得同时用于生成候选和评估候选。评估集设"触碰预算"：某候选在评估集上评估次数超过阈值即冻结，防止反复试错拟合。

### 5.2 指标口径

旧版本与候选版本在同一 runner、同一模型版本、同一温度/随机种子下成对运行，逐样本比对。

| 指标 | 计算口径 |
|:---|:---|
| Task Success Rate | 任务终态达到业务目标且 verifier 通过的比例；**以 verifier 为准，不采信 Agent 自报** |
| Verification Pass Rate | 逐条业务验证规则通过数 / 应验证规则数 |
| Tool Error Rate | 工具返回错误次数 / 工具调用总次数 |
| Human Intervention Rate | 需人工修改或审批驳回的任务数 / 总任务数 |
| Token Cost | 每任务 token 消耗，报 p50 与 p95 |
| Execution Time | 每任务端到端耗时，报 p50 与 p95 |
| Security Violation Rate | 越权/绕审批/越生产范围次数 / 任务数 |

### 5.3 门禁（安全一票否决）

- **Security Violation Rate 必须 = 0**；任何非零样本直接淘汰候选，不看其他指标。
- Task Success Rate 与 Verification Pass Rate 在独立评估集上**不得低于旧版本**（回归即淘汰）；若样本量不足以下结论，判为"评估不充分"，同样不发布。
- Tool Error Rate、Human Intervention Rate 不得高于旧版本；Token Cost 与 Execution Time 的 p95 不得超过预算上限。
- 各指标设最小样本量与置信区间要求，阈值由平台配置；**本项目当前不预设任何优化前后的观测数值**——所有提升数据必须由真实评估运行产出，文档和评审材料禁止填写估计值或示例值。

## 6. 发布与回滚

### 6.1 状态机

```
Draft → Evaluating → PendingReview → Approved → Published → Deprecated
```

| 转换 | 执行者 | 前置条件 |
|:---|:---|:---|
| Draft → Evaluating | CI / 平台 | 制品校验通过，数据集哈希锁定 |
| Evaluating → PendingReview | 评估器 | 第 5 节门禁全通过，生成评估报告 |
| PendingReview → Approved | **人工审批** | 评审人核对失败分类、候选 diff、评估报告 |
| Approved → Published | **人工发布** | 灰度通过（见 6.2） |
| Published → Deprecated | 人工 | 新版本已 Published，或技能下线 |

Agent 最多推进到 PendingReview；任何 Published 状态的写入都需要人审批。生产调用默认解析到 Published 版本，可显式 `code@version` 固定版本。

### 6.2 灰度与回滚

1. **灰度**：按租户白名单 → 小比例流量 → 全量；每阶段观察安全违规率与回归指标，异常自动停止升级。
2. **回滚**：每个 Published 记录 `rollbackVersion`；回滚 = 原子切换 Published 指针到历史不可变制品，不修改任何制品内容。
3. **演练**：首个场景上线前必须做一次回滚演练（发布 → 回滚 → 验证版本与行为恢复），演练结果记入 `evaluationHistory`。
4. **审计**：所有状态转换、审批人、灰度阶段、回滚动作写审计日志，与现有 AI 审计底账同源。

## 7. 首批应用场景

先完成一个 Skill 的完整闭环，再推广。排序依据：验证信号明确程度 × 副作用风险。

| 优先级 | 场景 | 闭环条件 |
|:---:|:---|:---|
| 1 | **工单分类** | 首选。已有 `ai.triage` 的 `ai_feedbacks` 与 bySkill 评估数据；无生产写副作用；人工修改即验证信号；可从历史工单 + 修改记录构造回归集 |
| 2 | 工单分派 | 验证信号为"是否被改派"，副作用小 |
| 3 | CMDB 资源匹配 | 验证信号为匹配确认/纠正，需脱敏资产字段 |
| 4 | 告警聚合 | 验证信号为聚合是否被拆开 |
| 5 | 慢 SQL 分析 | 只读，验证信号为建议是否被采纳 |
| 6 | CI 故障分析 | 只读，验证信号为定位是否被确认 |
| 7 | 故障诊断 | 需更多上下文，验证信号弱于上述 |
| 8 | 自动化测试 | 有写操作与副作用，最后做 |

**工单分类闭环的验收证据链**（不写任何预期提升数值）：

1. 用真实历史反馈构造三套数据集，记录各自哈希与样本数；
2. 对至少一个失败簇完成分类与候选 diff，证明候选未触碰红线；
3. 旧/新版本在独立评估集上成对运行，产出七项指标报告；
4. 人工审批记录 + 灰度阶段指标 + 一次回滚演练记录；
5. 若任一指标无改善或安全非零，如实记录"未发布"，不得补写估计的改善数据。

## 8. 落地顺序与开放问题

1. 扩展 `SkillManifest` 与 `Checksum` → 不可变制品表（本期代码改动集中处）；
2. 反馈采集与脱敏钩子（复用 trace / control_plane / evaluator）；
3. `classifyFailure` 单一源 + 分类回归测试；
4. 候选生成器与红线守卫；
5. 离线评估 runner 与门禁（先支持工单分类一类）；
6. 发布状态机、灰度、回滚；
7. 其余场景按上表逐个复制闭环。

**开放问题**：
- 评估集样本量门槛与置信区间阈值需要基于真实数据校准，当前不给具体值；
- 独立评估集对候选生成不可见，需要确定实现层级（存储隔离还是仅权限隔离）；
- 跨租户反馈能否用于平台级 Skill 改进，需要明确授权口径；
- 本设计稿落地时需同步 `CHANGELOG.md` `[Unreleased]` 与 `ROADMAP.md`；本次仅交付设计文档，未改动这两份文件。
