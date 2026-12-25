package servicerequest

import (
	"testing"

	"itsm-backend/common"
)

// TestServiceTaskTransitionsStayWithinVocabulary 锁定 BPMN 服务任务状态机与
// 数据库 CHECK 词表一致，并保证它不弱于运营状态机（运营迁移必须全部包含）。
func TestServiceTaskTransitionsStayWithinVocabulary(t *testing.T) {
	for from, targets := range serviceTaskTransitions {
		if !common.StatusValueAllowed("service_requests", "status", from) {
			t.Fatalf("服务任务状态机源状态 %q 不在词表内", from)
		}
		for to := range targets {
			if !common.StatusValueAllowed("service_requests", "status", to) {
				t.Fatalf("服务任务状态机允许迁移到 %q，但该值不在词表内", to)
			}
		}
	}
	for from, targets := range OperationalTransitions {
		for to := range targets {
			if !IsValidServiceTaskTransition(from, to) {
				t.Fatalf("运营迁移 %s -> %s 未被服务任务状态机包含", from, to)
			}
		}
	}
}

// TestTerminalStatusesHaveNoOutgoingEdges 终态（rejected/delivered/cancelled）出边必须为空，
// 且 IsTerminalStatus 与出边为空集合完全一致，防止新增终态时两处漂移。
func TestTerminalStatusesHaveNoOutgoingEdges(t *testing.T) {
	statuses := []string{
		StatusSubmitted, StatusManagerApproved, StatusITApproved, StatusSecurityApproved,
		StatusProvisioning, StatusFailed, StatusRejected, StatusDelivered, StatusCancelled,
	}
	for _, status := range statuses {
		outgoing := len(serviceTaskTransitions[status])
		if IsTerminalStatus(status) != (outgoing == 0) {
			t.Fatalf("状态 %s 终态判定与出边数量(%d)不一致", status, outgoing)
		}
	}
}

// TestApprovalEdgesFollowLevelMapping 审批迁移边必须覆盖 LevelApprovedStatus 的真实输出，
// 且不得允许跳过级别（如 submitted 直达 it_approved）。
func TestApprovalEdgesFollowLevelMapping(t *testing.T) {
	cases := []struct {
		current string
		level   int
		total   int
		want    bool
	}{
		{StatusSubmitted, 1, 1, true},
		{StatusSubmitted, 1, 3, true},
		{StatusManagerApproved, 2, 3, true},
		{StatusITApproved, 3, 3, true},
		{StatusSubmitted, 2, 3, false}, // submitted 不能直达 it_approved
		{StatusProvisioning, 1, 3, false},
		{StatusSecurityApproved, 1, 3, false},
	}
	for _, tc := range cases {
		target := LevelApprovedStatus(tc.level, tc.total)
		if got := IsValidServiceTaskTransition(tc.current, target); got != tc.want {
			t.Fatalf("IsValidServiceTaskTransition(%s, %s[level=%d/%d]) = %v, want %v",
				tc.current, target, tc.level, tc.total, got, tc.want)
		}
	}
}
