#!/usr/bin/env bash
# BL-01 验收脚本：外部异常事件 → 事件 + 跟进工单闭环。
#
# 前置条件（脚本不负责创建，避免伪造业务数据）：
#   1. ITSM 后端已部署包含本批改动的构建；
#   2. 配置 CLOUD_SIGNAL_AUTOMATION_REPORTER_ID，且该 reporter 在目标租户为活跃用户；
#   3. 告警源已在 ALERT_SOURCE_CONFIG 中注册（脚本默认 source=wms-webhook）；
#   4. 若告警源启用签名，设置 ALERT_SIGNATURE_SECRET；
#   5. ITSM_TOKEN 为具备 alert:write / ticket:read / incident:write 的 JWT，
#      且该用户是该事件的报告人/受理人或管理角色（行级守卫要求，可用自动化 reporter 账号）。
#
# 验收断言：
#   - 同一 external_alert_id 连续投递 3 次：首次生成 1 事件 + 1 工单，后两次 duplicate=true；
#   - 工单 formFields.incident_id 指向该事件；事件 metadata.ticketId 指向该工单；
#   - 全过程保存原始响应作为证据。
#
# 注意：本脚本需要真实运行中的后端与租户数据，不做 mock；未就绪时应直接失败，不以空结果冒充通过。

set -euo pipefail

BASE_URL="${ITSM_BASE_URL:-http://localhost:8090/api/v1}"
TOKEN="${ITSM_TOKEN:-}"
SOURCE="${ALERT_SOURCE:-wms-webhook}"
SECRET="${ALERT_SIGNATURE_SECRET:-}"
EVIDENCE_DIR="${EVIDENCE_DIR:-output/acceptance/alert-to-ticket-$(date -u +%Y%m%dT%H%M%SZ)}"
ALERT_ID="${ALERT_ID:-wms-outbound-$(date -u +%s)}"

if [[ -z "$TOKEN" ]]; then
  echo "FAIL: ITSM_TOKEN 未设置" >&2
  exit 2
fi
for tool in curl jq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: 缺少 $tool" >&2; exit 2; }
done
mkdir -p "$EVIDENCE_DIR"

health="$(curl -sS -m 5 "$BASE_URL/health")"
[[ "$(printf '%s' "$health" | jq -r '.status // empty')" == "ok" ]] || { echo "FAIL: 后端不健康: $health" >&2; exit 2; }

body="$(jq -nc --arg id "$ALERT_ID" '{
  alert_id: $id,
  severity: "P1",
  status: "firing",
  name: "WMS 出库接口异常",
  description: "出库任务创建失败，需人工介入",
  labels: {ci_number: "WMS-01", warehouse: "QINGPU-01"},
  service: "wms",
  fired_at: now | todate
}')"
printf '%s' "$body" > "$EVIDENCE_DIR/payload.json"

deliver() {
  local attempt="$1"
  local args=(-sS -m 20 -w '\n%{http_code}' -X POST "$BASE_URL/alerts/sources/$SOURCE/ingest"
    -H 'Content-Type: application/json' -H "Authorization: Bearer $TOKEN")
  if [[ -n "$SECRET" ]]; then
    local signature
    signature="$(printf '%s' "$body" | openssl dgst -sha256 -hmac "$SECRET" | awk '{print $2}')"
    args+=(-H "X-Signature: $signature")
  fi
  local raw
  raw="$(printf '%s' "$body" | curl "${args[@]}" --data-binary @-)"
  local status
  status="$(printf '%s' "$raw" | tail -n1)"
  printf '%s' "$raw" | sed '$d' > "$EVIDENCE_DIR/ingest-$attempt.json"
  printf '%s' "$status"
}

for attempt in 1 2 3; do
  status="$(deliver "$attempt")"
  [[ "$status" == "200" ]] || { echo "FAIL: 第 $attempt 次投递 HTTP $status" >&2; exit 1; }
done

first="$EVIDENCE_DIR/ingest-1.json"
incident_id="$(jq -r '.data.incident_id // 0' "$first")"
ticket_id="$(jq -r '.data.ticket_id // 0' "$first")"
applied="$(jq -r '.data.promotion.applied // false' "$first")"
[[ "$applied" == "true" && "$incident_id" -gt 0 && "$ticket_id" -gt 0 ]] || {
  echo "FAIL: 首次投递未生成事件/工单: $(cat "$first")" >&2; exit 1;
}

for attempt in 2 3; do
  duplicate="$(jq -r '.data.promotion.duplicate // false' "$EVIDENCE_DIR/ingest-$attempt.json")"
  [[ "$duplicate" == "true" ]] || { echo "FAIL: 第 $attempt 次重投未判为重复" >&2; exit 1; }
done

curl -sS -m 10 -H "Authorization: Bearer $TOKEN" "$BASE_URL/tickets/$ticket_id" > "$EVIDENCE_DIR/ticket.json"
curl -sS -m 10 -H "Authorization: Bearer $TOKEN" "$BASE_URL/incidents/$incident_id" > "$EVIDENCE_DIR/incident.json"

ticket_link="$(jq -r --argjson id "$incident_id" '.data.formFields.incident_id // .data.formFields.incidentId // 0' "$EVIDENCE_DIR/ticket.json")"
incident_link="$(jq -r --argjson id "$ticket_id" '.data.metadata.ticketId // 0' "$EVIDENCE_DIR/incident.json")"
[[ "$ticket_link" == "$incident_id" ]] || { echo "FAIL: 工单未回指事件 ($ticket_link != $incident_id)" >&2; exit 1; }
[[ "$incident_link" == "$ticket_id" ]] || { echo "FAIL: 事件未回指工单 ($incident_link != $ticket_id)" >&2; exit 1; }

# 业务恢复确认：记录确认人/时间/说明，并经权威生命周期解决+关闭事件。
confirm_status="$(curl -sS -m 10 -w '\n%{http_code}' -X POST \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  "$BASE_URL/incidents/$incident_id/confirm-recovery" \
  -d '{"note":"出库任务已恢复，业务确认关闭"}')"
printf '%s' "$confirm_status" | sed '$d' > "$EVIDENCE_DIR/confirm-recovery.json"
confirm_http="$(printf '%s' "$confirm_status" | tail -n1)"
[[ "$confirm_http" == "200" ]] || { echo "FAIL: 业务恢复确认 HTTP $confirm_http" >&2; exit 1; }
[[ "$(jq -r '.data.recovery_confirmed // false' "$EVIDENCE_DIR/confirm-recovery.json")" == "true" ]] || {
  echo "FAIL: 业务恢复确认未生效" >&2; exit 1;
}
[[ "$(jq -r '.data.status // empty' "$EVIDENCE_DIR/confirm-recovery.json")" == "closed" ]] || {
  echo "FAIL: 事件未在确认后关闭" >&2; exit 1;
}

curl -sS -m 10 -H "Authorization: Bearer $TOKEN" "$BASE_URL/incidents/$incident_id" > "$EVIDENCE_DIR/incident-final.json"
[[ "$(jq -r '.data.metadata.recoveryConfirmed // false' "$EVIDENCE_DIR/incident-final.json")" == "true" ]] || {
  echo "FAIL: 事件 metadata 未记录恢复确认" >&2; exit 1;
}

jq -n --arg alert_id "$ALERT_ID" --argjson incident_id "$incident_id" --argjson ticket_id "$ticket_id" \
  --arg evidence_dir "$EVIDENCE_DIR" \
  '{status:"PASS", alert_id:$alert_id, incident_id:$incident_id, ticket_id:$ticket_id, incident_status:"closed", recovery_confirmed:true, evidence_dir:$evidence_dir, redeliveries:2}' \
  > "$EVIDENCE_DIR/result.json"
cat "$EVIDENCE_DIR/result.json"
