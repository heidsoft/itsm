package alertpromotion

import (
	"context"
	"strconv"
	"strings"

	"itsm-backend/ent"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/predicate"
)

// EntCILookup 按告警标签解析同租户配置项。
// 支持的标签键：ci_id / ciId、ci / ci_number / ciNumber、serial_number / serialNumber。
// 只做精确匹配，避免把模糊标签误关联到无关设备。
type EntCILookup struct {
	client *ent.Client
}

func NewEntCILookup(client *ent.Client) *EntCILookup {
	return &EntCILookup{client: client}
}

func (l *EntCILookup) FindCIIDs(ctx context.Context, tenantID int, labels map[string]string) ([]int, error) {
	if l == nil || l.client == nil || tenantID <= 0 || len(labels) == 0 {
		return nil, nil
	}
	var ids []int
	var ciNumbers []string
	var serials []string
	seenIDs := map[int]bool{}
	for key, value := range labels {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		switch strings.ToLower(key) {
		case "ci_id", "ciid":
			if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 && !seenIDs[parsed] {
				seenIDs[parsed] = true
				ids = append(ids, parsed)
			}
		case "ci", "ci_number", "cinumber":
			ciNumbers = append(ciNumbers, value)
		case "serial_number", "serialnumber":
			serials = append(serials, value)
		}
	}
	predicates := make([]predicate.ConfigurationItem, 0, 3)
	if len(ids) > 0 {
		predicates = append(predicates, configurationitem.IDIn(ids...))
	}
	if len(ciNumbers) > 0 {
		predicates = append(predicates, configurationitem.CiNumberIn(ciNumbers...))
	}
	if len(serials) > 0 {
		predicates = append(predicates, configurationitem.SerialNumberIn(serials...))
	}
	if len(predicates) == 0 {
		return nil, nil
	}
	items, err := l.client.ConfigurationItem.Query().
		Where(
			configurationitem.TenantIDEQ(tenantID),
			configurationitem.Or(predicates...),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]int, 0, len(items))
	seen := map[int]bool{}
	for _, item := range items {
		if item != nil && !seen[item.ID] {
			seen[item.ID] = true
			result = append(result, item.ID)
		}
	}
	return result, nil
}
