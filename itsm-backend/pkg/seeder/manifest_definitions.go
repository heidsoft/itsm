package seeder

// expectedCITypes and expectedStandardChanges are effective-manifest accessors:
// seed and verify must compare against the same list, otherwise an environment
// whose JSON section is empty installs built-in rows while verification
// expects none.
func (s *Seeder) expectedCITypes() []CITypeSeed {
	if len(s.config.CITypes) > 0 {
		return s.config.CITypes
	}
	return ciTypeDefinitions()
}

// expectedMarketplaceItems is the effective-manifest accessor for marketplace seeds.
// 与 CI 类型不同，市场商品表无 tenant_id，但同样存在“JSON 配置为空时回退到
// 内置默认”的契约：seed 与 verify 必须看到同一份列表，否则空 JSON 会
// 安装内置种子而校验器仍认为应为空。
func (s *Seeder) expectedMarketplaceItems() []MarketplaceItemSeed {
	if len(s.config.MarketplaceItems) > 0 {
		return s.config.MarketplaceItems
	}
	return marketplaceItemDefinitions()
}

func (s *Seeder) expectedStandardChanges() []StandardChangeSeed {
	if len(s.config.StandardChanges) > 0 {
		return s.config.StandardChanges
	}
	return standardChangeDefinitions()
}

// ticketTypeSeed and workflowTemplateSeed are the in-code product manifests
// that are not carried by the JSON seed config. They live here so the
// initialization checksum can cover them (see manifestDigestInputs).

type ticketTypeSeed struct {
	Code        string
	Name        string
	Description string
	Icon        string
	Color       string
}

func ticketTypeDefinitions() []ticketTypeSeed {
	return []ticketTypeSeed{
		{"k8s_scale", "K8S扩缩容", "Kubernetes容器集群扩容或缩容请求", "Container", "#1890ff"},
		{"ddl_execute", "DDL执行", "数据库表结构变更、索引创建等DDL操作", "Database", "#722ed1"},
		{"data_export", "数据导出", "从数据库或系统导出数据", "Download", "#13c2c2"},
		{"vm_apply", "虚拟机申请", "申请新的虚拟机资源", "Desktop", "#2f54eb"},
		{"account_apply", "账号申请", "申请系统账号、VPN账号、堡垒机账号等", "User", "#52c41a"},
		{"gitlab_repo_apply", "GitLab代码仓库申请", "申请创建新的GitLab代码仓库", "Code", "#fa541c"},
		{"domain_apply", "域名申请", "申请新的域名或域名解析变更", "Global", "#eb2f96"},
		{"firewall_apply", "防火墙规则申请", "申请开放或变更防火墙端口规则", "Safety", "#fa8c16"},
		{"app_apply", "应用申请", "申请在K8S集群中部署新应用服务", "Appstore", "#1890ff"},
		{"project_apply", "项目申请", "申请创建新项目或项目空间", "Project", "#722ed1"},
		{"db_account_apply", "数据库账号申请", "申请数据库读写账号、只读账号等", "Key", "#faad14"},
		{"general", "其他工单", "通用工单类型，用于不属于以上分类的请求", "FileText", "#8c8c8c"},
	}
}

type workflowTemplateSeed struct {
	key, name, desc, domain, bpmnFile string
}

func workflowTemplateDefinitions() []workflowTemplateSeed {
	return []workflowTemplateSeed{
		{key: "generic_request", name: "通用申请流程", desc: "适用于各类行政、IT、设施等通用申请场景", domain: "it", bpmnFile: "templates/generic_request.bpmn"},
		{key: "change_request", name: "变更申请流程", desc: "变更申请、影响分析、IT 负责人审批、实施和验证", domain: "change", bpmnFile: "templates/change_request.bpmn"},
		{key: "incident_response", name: "事件响应流程", desc: "ITIL 事件管理流程，包含分级、分派、解决与回顾", domain: "incident", bpmnFile: "templates/incident_response.bpmn"},
		{key: "service_request", name: "服务请求流程", desc: "服务请求审核、按需审批和履约办理", domain: "service_request", bpmnFile: "templates/service_request.bpmn"},
		{key: "leave_request", name: "请假审批流程", desc: "员工请假申请与部门经理审批", domain: "hr", bpmnFile: "templates/leave_request.bpmn"},
		{key: "expense_approval", name: "费用报销流程", desc: "员工费用报销申请与财务审批流程", domain: "expense", bpmnFile: "templates/expense_approval.bpmn"},
	}
}

func standardChangeDefinitions() []StandardChangeSeed {
	return []StandardChangeSeed{
		{
			Title:              "服务器重启",
			Description:        "标准服务器重启流程，用于常规维护",
			ImplementationPlan: "1. 通知相关用户\n2. 停止服务\n3. 重启服务器\n4. 验证服务恢复",
			RollbackPlan:       "如果重启失败，立即回滚到重启前状态",
			Justification:      "例行维护",
			Category:           "服务器",
			RiskLevel:          "low",
			ImpactScope:        "low",
			ExpectedDuration:   30,
			ApprovalRequired:   false,
			AffectedCIs:        []string{"服务器"},
			Prerequisites:      []string{"提前通知用户", "备份重要数据"},
			Remarks:            "仅适用于非关键业务服务器",
		},
		{
			Title:              "SSL证书更新",
			Description:        "更新即将过期的SSL证书",
			ImplementationPlan: "1. 申请新证书\n2. 在测试环境验证\n3. 生产环境部署\n4. 验证证书生效",
			RollbackPlan:       "保留旧证书，发现问题可立即回滚",
			Justification:      "证书即将过期，必须更新",
			Category:           "安全",
			RiskLevel:          "low",
			ImpactScope:        "low",
			ExpectedDuration:   60,
			ApprovalRequired:   false,
			AffectedCIs:        []string{"负载均衡器", "Web服务器"},
			Prerequisites:      []string{"新证书已申请", "获取证书文件"},
			Remarks:            "",
		},
		{
			Title:              "数据库备份",
			Description:        "执行数据库全量备份",
			ImplementationPlan: "1. 停止数据库写入\n2. 执行全量备份\n3. 验证备份完整性\n4. 恢复数据库服务",
			RollbackPlan:       "备份失败时取消备份操作",
			Justification:      "数据安全要求",
			Category:           "数据库",
			RiskLevel:          "low",
			ImpactScope:        "medium",
			ExpectedDuration:   120,
			ApprovalRequired:   false,
			AffectedCIs:        []string{"数据库服务器"},
			Prerequisites:      []string{"确认备份存储空间充足", "检查备份工具可用性"},
			Remarks:            "",
		},
		{
			Title:              "防火墙规则添加",
			Description:        "添加新的防火墙放行规则",
			ImplementationPlan: "1. 准备规则变更申请\n2. 在测试环境验证\n3. 生产环境应用新规则\n4. 监控网络流量",
			RollbackPlan:       "发现异常时立即删除新添加的规则",
			Justification:      "业务需要开放新端口",
			Category:           "网络安全",
			RiskLevel:          "medium",
			ImpactScope:        "medium",
			ExpectedDuration:   45,
			ApprovalRequired:   true,
			AffectedCIs:        []string{"防火墙", "网络交换机"},
			Prerequisites:      []string{"已完成安全评估", "相关业务部门确认"},
			Remarks:            "需安全部门审批",
		},
		{
			Title:              "应用配置更新",
			Description:        "更新应用程序配置文件中的参数",
			ImplementationPlan: "1. 备份当前配置\n2. 修改配置参数\n3. 重启应用服务\n4. 验证功能正常",
			RollbackPlan:       "回滚到备份的配置文件",
			Justification:      "优化系统性能",
			Category:           "应用",
			RiskLevel:          "low",
			ImpactScope:        "low",
			ExpectedDuration:   30,
			ApprovalRequired:   false,
			AffectedCIs:        []string{"应用服务器"},
			Prerequisites:      []string{"新配置已测试通过"},
			Remarks:            "",
		},
	}
}

// ciTypeDefinitions 是 CMDB 统一 CI 抽象的产品基线。
//
// 词表覆盖两条主线：
//   - 应用拓扑：business_service → application → application_environment →
//     deployment → runtime_instance。一套应用可以有多套独立生产环境，
//     同一应用不必覆盖全部平台。
//   - 资源与设备：server(主机) / cloud_vm(虚拟机) / container /
//     kubernetes(K8s 集群) / database / network(网络设备) / storage /
//     industrial_equipment(工业设备) / middleware。
//
// 🔴 只增不改：既有 code（server/cloud_vm/kubernetes/network）被多处硬编码依赖
// ——configurationitem.go 的 ci_type 字段默认值 "server"、云发现投影
// discovery_ci_projection.go 的 ecs|cvm|ec2→cloud_vm 与 pod→kubernetes 映射、
// 规范类型排序白名单 canonicalCITypeCodes。重命名会让存量 CI 指向已不存在的
// 类型、并打断发现链路，因此本基线只做新增，历史 code 保持稳定。
//
// 该清单是 in-code 事实源，且已计入 cmdb-core 组件摘要（见 manifest_digest.go），
// 因此新增类型会让已初始化部署重放 cmdb-core 组件并补齐存量租户，无需额外迁移。
// 内置属性模板只覆盖商业场景 B/C 与应用拓扑链直接依赖的 5 类，避免把未经验证的
// 字段塞进通用 CI 核心模型。模板 JSON 契约与前端 attributeSchemaUtils 一致：
// {fields:[{key,label,type,options?,required?,placeholder?}]}，type 取值
// string/number/boolean/date/select。select 必须带非空 options。
const (
	businessServiceAttributeSchema        = `{"fields":[{"key":"service_owner","label":"服务负责人","type":"string","required":true},{"key":"service_tier","label":"服务等级","type":"select","options":["L1","L2","L3","L4"],"required":true}]}`
	applicationEnvironmentAttributeSchema = `{"fields":[{"key":"environment_type","label":"环境类型","type":"select","options":["生产","预发","测试","开发"],"required":true},{"key":"region","label":"区域","type":"string"},{"key":"cluster","label":"集群","type":"string"}]}`
	deploymentAttributeSchema             = `{"fields":[{"key":"deploy_platform","label":"部署平台","type":"select","options":["kubernetes","虚拟机","裸金属"],"required":true},{"key":"version","label":"部署版本","type":"string"},{"key":"deployed_at","label":"部署时间","type":"date"}]}`
	runtimeInstanceAttributeSchema        = `{"fields":[{"key":"replica_count","label":"副本数","type":"number"},{"key":"image","label":"容器镜像","type":"string"},{"key":"port","label":"服务端口","type":"number"},{"key":"health_status","label":"健康状态","type":"select","options":["健康","降级","异常"]}]}`
	industrialEquipmentAttributeSchema    = `{"fields":[{"key":"asset_code","label":"设备编号","type":"string","required":true},{"key":"manufacturer","label":"厂商","type":"string"},{"key":"location","label":"安装位置","type":"string"},{"key":"operating_status","label":"运行状态","type":"select","options":["运行","停机","检修","报废"],"required":true},{"key":"maintenance_plan","label":"维保计划","type":"date"}]}`
)

func ciTypeDefinitions() []CITypeSeed {
	return []CITypeSeed{
		{Name: "business_service", Description: "业务服务", Icon: "business-service", Color: "#0d6efd", AttributeSchema: businessServiceAttributeSchema},
		{Name: "application", Description: "应用服务", Icon: "app", Color: "#6610f2"},
		{Name: "application_environment", Description: "应用环境", Icon: "environment", Color: "#6f42c1", AttributeSchema: applicationEnvironmentAttributeSchema},
		{Name: "deployment", Description: "部署单元", Icon: "deployment", Color: "#5a23c4", AttributeSchema: deploymentAttributeSchema},
		{Name: "runtime_instance", Description: "运行实例", Icon: "runtime", Color: "#3b0f91", AttributeSchema: runtimeInstanceAttributeSchema},
		{Name: "server", Description: "服务器", Icon: "server", Color: "#28a745"},
		{Name: "cloud_vm", Description: "云虚拟机", Icon: "cloud", Color: "#6f42c1"},
		{Name: "container", Description: "容器", Icon: "container", Color: "#20c997"},
		{Name: "kubernetes", Description: "Kubernetes资源", Icon: "kubernetes", Color: "#20c997"},
		{Name: "database", Description: "数据库", Icon: "database", Color: "#fd7e14"},
		{Name: "network", Description: "网络设备", Icon: "network", Color: "#17a2b8"},
		{Name: "storage", Description: "存储设备", Icon: "storage", Color: "#e83e8c"},
		{Name: "industrial_equipment", Description: "工业设备", Icon: "industrial", Color: "#dc3545", AttributeSchema: industrialEquipmentAttributeSchema},
		{Name: "middleware", Description: "中间件", Icon: "middleware", Color: "#e74c3c"},
	}
}

func (s *Seeder) expectedTicketTags() []TicketTagSeed {
	if len(s.config.TicketTags) > 0 {
		return s.config.TicketTags
	}
	return ticketTagDefinitions()
}

func (s *Seeder) expectedIncidentCategories() []TicketCategorySeed {
	if len(s.config.IncidentCategories) > 0 {
		return s.config.IncidentCategories
	}
	return incidentCategoryDefinitions()
}

func ticketTagDefinitions() []TicketTagSeed {
	return []TicketTagSeed{
		{Name: "紧急", Code: "urgent", Description: "紧急处理的问题", Color: "#ff4d4f"},
		{Name: "重要", Code: "important", Description: "重要但不紧急", Color: "#fa8c16"},
		{Name: "bug", Code: "bug", Description: "程序缺陷", Color: "#f5222d"},
		{Name: "功能需求", Code: "feature", Description: "新功能请求", Color: "#1890ff"},
		{Name: "性能问题", Code: "performance", Description: "系统性能相关", Color: "#722ed1"},
		{Name: "安全", Code: "security", Description: "安全问题", Color: "#eb2f96"},
		{Name: "网络", Code: "network", Description: "网络相关问题", Color: "#13c2c2"},
		{Name: "数据库", Code: "database", Description: "数据库相关问题", Color: "#52c41a"},
		{Name: "待反馈", Code: "pending-feedback", Description: "等待用户反馈", Color: "#faad14"},
		{Name: "重复", Code: "duplicate", Description: "重复问题", Color: "#8c8c8c"},
		{Name: "无法复现", Code: "cannot-reproduce", Description: "无法复现的问题", Color: "#d9d9d9"},
		{Name: "已解决", Code: "resolved", Description: "已解决的问题", Color: "#52c41a"},
		{Name: "需要审核", Code: "needs-review", Description: "需要上级审核", Color: "#1677ff"},
		{Name: "高可用", Code: "high-availability", Description: "高可用相关", Color: "#fa541c"},
		{Name: "监控告警", Code: "monitoring", Description: "监控和告警相关", Color: "#fa8c16"},
	}
}

func incidentCategoryDefinitions() []TicketCategorySeed {
	return []TicketCategorySeed{
		{Name: "硬件故障", Code: "hardware", Description: "服务器、存储、网络设备等硬件故障"},
		{Name: "软件故障", Code: "software", Description: "操作系统、应用软件故障"},
		{Name: "网络故障", Code: "network", Description: "网络连接、网络设备问题"},
		{Name: "数据库问题", Code: "database", Description: "数据库性能、连接问题"},
		{Name: "安全问题", Code: "security", Description: "安全事件、漏洞"},
		{Name: "性能问题", Code: "performance", Description: "系统响应慢、卡顿"},
		{Name: "配置问题", Code: "config", Description: "系统配置错误"},
		{Name: "其他", Code: "other", Description: "其他类型事件"},
	}
}

// marketplaceItemDefinitions 是内置商品目录；缺这一项市场页就是空的。
//
// 设计原则：
//   - 全部 status=published（ListItems 唯一可见的状态）。
//   - 全部 is_official=true（首批预置必须由平台背书，避免来源不明）。
//   - 全部 is_free=true（私有部署场景禁止“未配置收费”造成隐性账单）。
//   - name 唯一；global catalog，无 tenant_id；不会与租户安装记录冲突。
//   - 涵盖连接器/技能/插件三类，与 Schema.Type enum 对齐。
//
// 当 JSON 配置中显式提供 marketplace_items 时，回退不生效（见 expectedMarketplaceItems）。
func marketplaceItemDefinitions() []MarketplaceItemSeed {
	return []MarketplaceItemSeed{
		{
			Name:             "feishu-connector",
			Type:             "connector",
			Title:            "飞书审批增强连接器",
			Provider:         "ITSM Foundation",
			Description:      "将 ITSM 工单与飞书审批原生打通，支持审批实例双向同步、消息卡片回调",
			LongDescription:  "飞书审批增强连接器提供与飞书开放平台的原生集成：审批实例创建、状态回调、消息卡片推送、用户身份映射。可用于变更请求、服务请求等场景的飞书端审批入口。",
			IconURL:          "https://trae-api-cn.mchost.guru/api/ide/v1/text_to_image?prompt=Feishu%20logo%20badge%20blue%20square&image_size=square",
			Tags:             []string{"飞书", "审批", "IM", "OA"},
			Category:         "im",
			Capabilities:     []string{"approval.sync", "im.notify", "user.map"},
			RequiredPerms:    []string{"feishu.app.read", "feishu.approval.write"},
			LatestVersion:    "1.2.0",
			MinSystemVersion: "v1.6.0",
			IsOfficial:       true,
			IsFree:           true,
			Price:            0,
			License:          "Apache-2.0",
			Homepage:         "https://open.feishu.cn",
			Repository:       "https://github.com/itsm-marketplace/feishu-connector",
		},
		{
			Name:             "dingtalk-ai-assistant",
			Type:             "skill",
			Title:            "钉钉 AI 工单助手",
			Provider:         "ITSM Foundation",
			Description:      "钉钉群聊内的 AI 工单助理，支持自然语言创建工单、查询状态、催办",
			LongDescription:  "钉钉 AI 工单助手是面向运维/客服群聊的 Skill：识别用户文本中的工单意图，调用 ITSM API 创建/查询/催办；支持「帮我开个 P2 工单」「这个工单处理到哪一步了」「催一下张三」等表达工单操作。",
			IconURL:          "https://trae-api-cn.mchost.guru/api/ide/v1/text_to_image?prompt=DingTalk%20logo%20blue%20square&image_size=square",
			Tags:             []string{"钉钉", "AI", "skill", "工单"},
			Category:         "ai-skill",
			Capabilities:     []string{"ticket.create", "ticket.query", "ticket.escalate"},
			RequiredPerms:    []string{"dingtalk.robot.send", "ticket.write"},
			LatestVersion:    "0.9.1",
			MinSystemVersion: "v1.6.0",
			IsOfficial:       true,
			IsFree:           true,
			Price:            0,
			License:          "Apache-2.0",
			Homepage:         "https://open.dingtalk.com",
			Repository:       "https://github.com/itsm-marketplace/dingtalk-ai-assistant",
			// 交付物定位符必须命中本进程已装配的技能码：这个条目的能力
			// （自然语言创建工单/催办）由内置 ai.create_ticket 提供。
			ManifestPath: "skill://ai.create_ticket",
		},
		{
			Name:             "wecom-connector",
			Type:             "connector",
			Title:            "企业微信连接器",
			Provider:         "ITSM Foundation",
			Description:      "与企微通讯录、审批、应用消息集成，承接内网审批与告警推送",
			LongDescription:  "企业微信连接器提供通讯录同步、自建应用消息推送、审批回调等能力，适合与企微深度绑定的客户在 IT 服务台场景中复用现有账号体系与审批流。",
			IconURL:          "https://trae-api-cn.mchost.guru/api/ide/v1/text_to_image?prompt=WeCom%20logo%20green%20square&image_size=square",
			Tags:             []string{"企业微信", "通讯录", "审批"},
			Category:         "im",
			Capabilities:     []string{"contact.sync", "approval.sync", "im.notify"},
			RequiredPerms:    []string{"wecom.contact.read", "wecom.message.send"},
			LatestVersion:    "1.0.3",
			MinSystemVersion: "v1.6.0",
			IsOfficial:       true,
			IsFree:           true,
			Price:            0,
			License:          "Apache-2.0",
			Homepage:         "https://developer.work.weixin.qq.com",
			Repository:       "https://github.com/itsm-marketplace/wecom-connector",
		},
		{
			Name:             "ai-ticket-classify",
			Type:             "skill",
			Title:            "AI 工单分类与优先级建议",
			Provider:         "ITSM Foundation",
			Description:      "基于 LLM 的工单自动分类、优先级推荐、标签补全 Skill",
			LongDescription:  "AI 工单分类 Skill 在工单创建后异步运行，结合知识库与历史工单给出分类、优先级、标签建议，置信度高于阈值时直接接受，否则回到人工确认流程。",
			IconURL:          "https://trae-api-cn.mchost.guru/api/ide/v1/text_to_image?prompt=AI%20brain%20neural%20network%20square&image_size=square",
			Tags:             []string{"AI", "skill", "分类", "triage"},
			Category:         "ai-skill",
			Capabilities:     []string{"ticket.classify", "ticket.priority", "ticket.suggest.tags"},
			RequiredPerms:    []string{"llm.invoke", "knowledge.read"},
			LatestVersion:    "1.4.0",
			MinSystemVersion: "v1.6.0",
			IsOfficial:       true,
			IsFree:           true,
			Price:            0,
			License:          "Apache-2.0",
			Homepage:         "https://github.com/itsm-marketplace",
			Repository:       "https://github.com/itsm-marketplace/ai-ticket-classify",
			// 分类/优先级建议由内置 ai.triage 交付；定位符写运行时技能码，
			// 不是文件路径——平台不托管第三方技能代码。
			ManifestPath: "skill://ai.triage",
		},
		{
			Name:             "jira-sync-plugin",
			Type:             "plugin",
			Title:            "Jira 双向同步插件",
			Provider:         "Community",
			Description:      "Jira Issue 与 ITSM 工单双向同步，状态/评论/附件双向同步",
			LongDescription:  "Jira 同步插件把 Jira Project/Issue 作为外部系统接入：可配置字段映射、定时同步或事件触发同步，处理 Issue 与 ITSM 工单之间的状态/评论/附件双向同步。",
			IconURL:          "https://trae-api-cn.mchost.guru/api/ide/v1/text_to_image?prompt=Jira%20logo%20blue%20square&image_size=square",
			Tags:             []string{"Jira", "plugin", "sync"},
			Category:         "integration",
			Capabilities:     []string{"issue.sync", "comment.sync", "attachment.sync"},
			RequiredPerms:    []string{"jira.api.read", "jira.api.write"},
			LatestVersion:    "0.8.0",
			MinSystemVersion: "v1.6.0",
			IsOfficial:       false,
			IsFree:           true,
			Price:            0,
			License:          "MIT",
			Homepage:         "https://www.atlassian.com/software/jira",
			Repository:       "https://github.com/itsm-marketplace/jira-sync",
			// 插件类商品没有宿主运行时可扩展，平台无法交付：这里停用而不是删除，
			// 因为已安装租户的记录与历史审计仍指向这条目录项。
			// 目录写入面（CreateCatalogItem/PublishCatalogItem）也已拒绝 plugin 类型。
			Status: "deprecated",
		},
	}
}
