package on_call

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestAcknowledgementJSONUsesFrontendContract 锁定 Acknowledgement 的 HTTP
// JSON 序列化形态必须与前端 OnCallAcknowledgement 类型（camelCase）一致。
//
// 回归背景（QA-0333 / QA-0305 场景 B）：结构体此前没有 json tag，Go 默认
// 输出 PascalCase（ID/TargetType/AssigneeID/...），而前端
// emailIntakeService.ts 的 OnCallAcknowledgement 全用 camelCase 读取，
// 导致值班回执列表在 UI 上：派单目标显示 "#"、值班人显示 "用户#undefined"、
// 状态显示 "—"、操作列无「确认受理」按钮——值班人无法从界面完成 QA-0303
// 回执。后端单元测试用结构体字段访问、前端单测用 camelCase mock，都不检查
// 真实 JSON 序列化形态，故该缺陷只能由 E2E 暴露。
//
// 本测试直接对领域对象做 json.Marshal，断言输出键为 camelCase 且不含
// PascalCase 键——这是「写已实现前必回代码核验」的可执行契约。
func TestAcknowledgementJSONUsesFrontendContract(t *testing.T) {
	decided := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	created := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	esc := 9
	ack := &Acknowledgement{
		ID:            11,
		TenantID:      1,
		TargetType:    AckTargetIncident,
		TargetID:      4,
		AssigneeID:    7,
		Status:        AckStatusPending,
		Version:       2,
		Reason:        "设备检修",
		DecidedAt:     &decided,
		PolicyVersion: "v1",
		TraceID:       "qa0305-b",
		EscalatedTo:   &esc,
		CreatedAt:     created,
		UpdatedAt:     created,
	}

	raw, err := json.Marshal(ack)
	if err != nil {
		t.Fatalf("marshal acknowledgement: %v", err)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("unmarshal acknowledgement envelope: %v", err)
	}

	// 前端 OnCallAcknowledgement 消费的全部 camelCase 键必须存在。
	wantKeys := []string{
		"id", "tenantId", "targetType", "targetId", "assigneeId",
		"status", "version", "reason", "decidedAt", "policyVersion",
		"traceId", "createdAt", "updatedAt",
	}
	for _, k := range wantKeys {
		if _, ok := obj[k]; !ok {
			t.Errorf("JSON missing camelCase key %q; serialized = %s", k, string(raw))
		}
	}

	// 严禁 PascalCase 键泄漏（Go 无 tag 时的默认行为）。
	pascal := []string{"ID", "TenantID", "TargetType", "TargetID", "AssigneeID", "Status", "Version", "DecidedAt", "PolicyVersion", "TraceID", "CreatedAt", "UpdatedAt"}
	for _, k := range pascal {
		if _, ok := obj[k]; ok {
			t.Errorf("JSON leaked PascalCase key %q (frontend would read undefined); serialized = %s", k, string(raw))
		}
	}

	// escalatedTo 为后端保留字段，若输出也必须是 camelCase。
	if _, ok := obj["EscalatedTo"]; ok {
		t.Errorf("JSON leaked PascalCase key %q; serialized = %s", "EscalatedTo", string(raw))
	}

	// 双保险：整串不含典型的 PascalCase 前缀键。
	for _, bad := range []string{`"ID":`, `"TargetType":`, `"AssigneeID":`, `"PolicyVersion":`} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("serialized JSON contains PascalCase key %s: %s", bad, string(raw))
		}
	}
}
