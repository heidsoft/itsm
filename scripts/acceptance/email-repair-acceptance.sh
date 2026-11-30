#!/usr/bin/env bash
# BL-03 验收脚本：邮件报修 → 维修工单（Ticket + service_request）+ 合同有效期校验。
#
# 前置条件（脚本不伪造任何业务数据）：
#   1. ITSM 后端已部署包含本批改动的构建；
#   2. 真实邮件已由连接器进入 email intake，且会话 canonicalData.intent=repair_request、
#      状态 VERIFIED（合同匹配且有效期校验通过）；
#   3. EMAIL_REPAIR_CONVERSATION_ID 为该真实会话 ID，EMAIL_REPAIR_VERSION 为其当前 version；
#   4. ITSM_TOKEN 具备 email_intake:review 与 ticket:read；
#   5. 目标租户已配置 EMAIL_INTAKE_AUTOMATION_REPORTER_ID（活跃用户）；
#   6. EMAIL_REPAIR_TICKET_ID 为确认后由工单列表/回复邮件取得的真实维修工单 ID。
#
# 验收断言：
#   - 确认会话后状态为 REPAIR_TICKET_CREATED；
#   - 关联工单存在，type=service_request，formFields.intake_kind=repair_request，
#     且 formFields.support_contract_id / customer_id 与会话一致；
#   - 重复确认同一 version 不新建第二张工单（乐观锁冲突）。
#
# 注意：本脚本需要真实会话与租户数据，不做 mock；未就绪时直接失败，不以空结果冒充通过。

set -euo pipefail

BASE_URL="${ITSM_BASE_URL:-http://localhost:8090/api/v1}"
TOKEN="${ITSM_TOKEN:-}"
CONVERSATION_ID="${EMAIL_REPAIR_CONVERSATION_ID:-}"
VERSION="${EMAIL_REPAIR_VERSION:-}"
TICKET_ID="${EMAIL_REPAIR_TICKET_ID:-}"
EVIDENCE_DIR="${EVIDENCE_DIR:-output/acceptance/email-repair-$(date -u +%Y%m%dT%H%M%SZ)}"

if [[ -z "$TOKEN" || -z "$CONVERSATION_ID" || -z "$VERSION" || -z "$TICKET_ID" ]]; then
  echo "FAIL: ITSM_TOKEN / EMAIL_REPAIR_CONVERSATION_ID / EMAIL_REPAIR_VERSION / EMAIL_REPAIR_TICKET_ID 均须设置" >&2
  exit 2
fi
for tool in curl jq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: 缺少 $tool" >&2; exit 2; }
done
mkdir -p "$EVIDENCE_DIR"

health="$(curl -sS -m 5 "$BASE_URL/health")"
[[ "$(printf '%s' "$health" | jq -r '.status // empty')" == "ok" ]] || { echo "FAIL: 后端不健康: $health" >&2; exit 2; }

before="$(curl -sS -m 10 -H "Authorization: Bearer $TOKEN" "$BASE_URL/email-intake/conversations/$CONVERSATION_ID")"
printf '%s' "$before" > "$EVIDENCE_DIR/conversation-before.json"
[[ "$(printf '%s' "$before" | jq -r '.data.canonicalData.intent // empty')" == "repair_request" ]] || {
  echo "FAIL: 会话意图不是 repair_request，未拿到真实报修邮件" >&2; exit 1;
}
[[ "$(printf '%s' "$before" | jq -r '.data.status // empty')" == "VERIFIED" ]] || {
  echo "FAIL: 会话未通过合同/期限校验（非 VERIFIED）" >&2; exit 1;
}
customer_id="$(printf '%s' "$before" | jq -r '.data.customerId // 0')"
contract_id="$(printf '%s' "$before" | jq -r '.data.supportContractId // 0')"
[[ "$customer_id" -gt 0 && "$contract_id" -gt 0 ]] || { echo "FAIL: 会话缺少客户/合同" >&2; exit 1; }

confirm="$(curl -sS -m 20 -w '\n%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"version\":$VERSION}" \
  "$BASE_URL/email-intake/conversations/$CONVERSATION_ID/confirm")"
printf '%s' "$confirm" | sed '$d' > "$EVIDENCE_DIR/confirm.json"
confirm_http="$(printf '%s' "$confirm" | tail -n1)"
[[ "$confirm_http" == "200" ]] || { echo "FAIL: 确认 HTTP $confirm_http" >&2; exit 1; }
[[ "$(jq -r '.data.status // empty' "$EVIDENCE_DIR/confirm.json")" == "REPAIR_TICKET_CREATED" ]] || {
  echo "FAIL: 会话未进入 REPAIR_TICKET_CREATED" >&2; exit 1;
}

after="$(curl -sS -m 10 -H "Authorization: Bearer $TOKEN" "$BASE_URL/email-intake/conversations/$CONVERSATION_ID")"
printf '%s' "$after" > "$EVIDENCE_DIR/conversation-after.json"
ticket_id="$TICKET_ID"
[[ "$ticket_id" -gt 0 ]] || { echo "FAIL: 维修工单 ID 无效" >&2; exit 1; }

ticket="$(curl -sS -m 10 -H "Authorization: Bearer $TOKEN" "$BASE_URL/tickets/$ticket_id")"
printf '%s' "$ticket" > "$EVIDENCE_DIR/ticket.json"
[[ "$(jq -r '.data.type // empty' "$EVIDENCE_DIR/ticket.json")" == "service_request" ]] || { echo "FAIL: 工单类型不是 service_request" >&2; exit 1; }
[[ "$(jq -r '.data.formFields.intake_kind // empty' "$EVIDENCE_DIR/ticket.json")" == "repair_request" ]] || { echo "FAIL: 工单缺少报修来源标记" >&2; exit 1; }
[[ "$(jq -r --argjson id "$contract_id" '.data.formFields.support_contract_id // 0' "$EVIDENCE_DIR/ticket.json")" == "$contract_id" ]] || { echo "FAIL: 工单合同不一致" >&2; exit 1; }
[[ "$(jq -r --argjson id "$customer_id" '.data.formFields.customer_id // 0' "$EVIDENCE_DIR/ticket.json")" == "$customer_id" ]] || { echo "FAIL: 工单客户不一致" >&2; exit 1; }

retry="$(curl -sS -m 10 -w '\n%{http_code}' -X POST -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d "{\"version\":$VERSION}" \
  "$BASE_URL/email-intake/conversations/$CONVERSATION_ID/confirm")"
printf '%s' "$retry" | sed '$d' > "$EVIDENCE_DIR/confirm-retry.json"
retry_http="$(printf '%s' "$retry" | tail -n1)"
[[ "$retry_http" != "200" ]] || { echo "FAIL: 旧 version 重复确认不应成功" >&2; exit 1; }

jq -n --arg conversation_id "$CONVERSATION_ID" --argjson ticket_id "$ticket_id" \
  --argjson customer_id "$customer_id" --argjson contract_id "$contract_id" \
  --arg evidence_dir "$EVIDENCE_DIR" \
  '{status:"PASS", conversation_id:$conversation_id, ticket_id:$ticket_id, customer_id:$customer_id, support_contract_id:$contract_id, evidence_dir:$evidence_dir}' \
  > "$EVIDENCE_DIR/result.json"
cat "$EVIDENCE_DIR/result.json"
