package provisioning

// CatalogDelivery 返回规范目录类型对应的自动交付资源。只有已知类型且资源为空时才允许无任务人工履约。
func CatalogDelivery(serviceType string) (resource ResourceType, known bool) {
	switch serviceType {
	case "vm":
		return ResourceECS, true
	case "rds", "oss", "network", "storage", "security", "custom":
		return "", true
	default:
		return "", false
	}
}
