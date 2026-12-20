-- PostgreSQL. Run only as an authorized auditor with visibility across tenants.
-- RLS can hide a foreign user and classify that reference as missing.
-- Inspect counts first. Reconcile against the original audit trail per tenant.
-- Require separate approval and a backup before repairing any reference.
-- Never infer a replacement owner from email or name. Recheck after repair.
BEGIN READ ONLY;
SET LOCAL statement_timeout = '30s';
WITH refs AS (
    SELECT tenant_id, 'ticket.requester' AS field, requester_id AS user_id FROM tickets
    UNION ALL
    SELECT tenant_id, 'ticket.assignee', assignee_id FROM tickets WHERE assignee_id IS NOT NULL
    UNION ALL
    SELECT tenant_id, 'automation.creator', created_by FROM ticket_automation_rules
), findings AS (
    SELECT r.tenant_id, r.field,
           CASE WHEN r.tenant_id IS NULL OR r.tenant_id <= 0 THEN 'invalid_scope'
                WHEN u.id IS NULL THEN 'missing'
                WHEN u.tenant_id IS DISTINCT FROM r.tenant_id THEN 'foreign'
                WHEN u.deleted_at IS NOT NULL THEN 'deleted'
                WHEN u.active IS NOT TRUE THEN 'inactive'
           END AS reason
    FROM refs r LEFT JOIN users u ON u.id = r.user_id
)
SELECT tenant_id, field, reason, count(*) AS affected
FROM findings WHERE reason IS NOT NULL
GROUP BY tenant_id, field, reason ORDER BY tenant_id, field, reason;
ROLLBACK;
