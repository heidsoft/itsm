package cmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	domainrole "itsm-backend/domain/role"
	"itsm-backend/ent"
	"itsm-backend/ent/cicertificationtask"
	"itsm-backend/ent/citype"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/role"
	"itsm-backend/ent/tenant"
	"itsm-backend/ent/user"
	"itsm-backend/middleware"
)

const certificationBatchSize = 100

type certificationRule struct {
	TenantID     int    `json:"tenantId"`
	TypeID       int    `json:"ciTypeId"`
	Criticality  string `json:"criticality"`
	AssigneeID   int    `json:"assigneeId"`
	IntervalDays int    `json:"intervalDays"`
	DueDays      int    `json:"dueDays"`
}

// CertificationScheduler only scans explicitly configured tenant/type pairs.
type CertificationScheduler struct {
	svc   *CICertificationService
	rules []certificationRule
}

func (s *CICertificationService) Scheduler(raw string) (*CertificationScheduler, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var rules []certificationRule
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&rules) != nil || dec.Decode(new(any)) != io.EOF || len(rules) == 0 || len(rules) > 100 {
		return nil, errors.New("认证排期需要 1 到 100 条有效的 JSON 规则")
	}
	for i, r := range rules {
		if r.TenantID <= 0 || r.TypeID <= 0 || r.AssigneeID <= 0 || r.IntervalDays < 1 || r.IntervalDays > 3650 || r.DueDays < 1 || r.DueDays > 365 || strings.TrimSpace(r.Criticality) != r.Criticality {
			return nil, fmt.Errorf("认证排期第 %d 条规则无效", i+1)
		}
		for _, prev := range rules[:i] {
			if prev.TenantID == r.TenantID && prev.TypeID == r.TypeID && (prev.Criticality == "" || r.Criticality == "" || prev.Criticality == r.Criticality) {
				return nil, fmt.Errorf("认证排期第 %d 条规则范围重叠", i+1)
			}
		}
	}
	return &CertificationScheduler{svc: s, rules: rules}, nil
}

func (w *CertificationScheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		w.runOnce(ctx, time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *CertificationScheduler) runOnce(ctx context.Context, now time.Time) (created, failed int) {
	for i, r := range w.rules {
		if ctx.Err() != nil {
			break
		}
		scoped, cancel := context.WithTimeout(tenantctx.WithTenantID(ctx, r.TenantID), 30*time.Second)
		n, err := w.svc.scheduleBatch(scoped, r, now)
		cancel()
		log := w.svc.logger.With("tenant_id", r.TenantID, "ci_type_id", r.TypeID, "rule", i+1, "assignee_id", r.AssigneeID)
		if err != nil {
			failed++
			class := "storage"
			if errors.Is(err, errInactiveScope) {
				class = "scope_unavailable"
			} else if errors.Is(err, context.DeadlineExceeded) {
				class = "timeout"
			}
			log.Warnw("CMDB certification scheduling failed", "error_class", class)
			continue
		}
		created += n
		if n > 0 {
			log.Infow("CMDB certification tasks scheduled", "created", n)
		}
	}
	return
}

var errInactiveScope = errors.New("认证排期租户、类型或责任人不可用")

func (s *CICertificationService) scheduleBatch(ctx context.Context, r certificationRule, now time.Time) (int, error) {
	id, ok := tenantctx.TenantID(ctx)
	if !ok || id != r.TenantID || id <= 0 {
		return 0, errInactiveScope
	}
	active, err := s.client.Tenant.Query().Where(tenant.ID(id), tenant.StatusEQ("active")).Exist(ctx)
	if err != nil {
		return 0, err
	}
	if !active {
		return 0, errInactiveScope
	}
	enabled, err := s.client.CIType.Query().Where(citype.ID(r.TypeID), citype.TenantID(id), citype.IsActive(true)).Exist(ctx)
	if err != nil {
		return 0, err
	}
	if !enabled {
		return 0, errInactiveScope
	}
	actor, err := s.client.User.Query().Where(user.ID(r.AssigneeID), user.TenantID(id), user.Active(true), user.DeletedAtIsNil()).
		WithRoles(func(q *ent.RoleQuery) {
			q.Where(role.TenantID(id), role.IsActive(true), role.CodeNEQ(domainrole.SuperAdmin))
		}).Only(ctx)
	if ent.IsNotFound(err) {
		return 0, errInactiveScope
	}
	if err != nil {
		return 0, err
	}
	roles := []string{string(actor.Role)}
	for _, extra := range actor.Edges.Roles {
		roles = append(roles, extra.Code)
	}
	for _, action := range []string{"read", "write"} {
		if !middleware.AuthorizeResource(ctx, s.client, roles, "cmdb", action, id) {
			return 0, errInactiveScope
		}
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	// Only lock eligible CIs. A concurrent manual creation is also guarded by
	// ci_cert_pending_unique; a collision rolls back this batch and is retried next tick.
	q := tx.ConfigurationItem.Query().Where(configurationitem.TenantID(id), configurationitem.CiTypeID(r.TypeID),
		configurationitem.LifecycleStatusNEQ(common.CILifecycleStatusScrapped),
		configurationitem.Or(configurationitem.LastConfirmedAtIsNil(), configurationitem.LastConfirmedAtLTE(now.AddDate(0, 0, -r.IntervalDays))),
		func(sel *sql.Selector) {
			tasks := sql.Table(cicertificationtask.Table)
			pending := sql.Select(tasks.C(cicertificationtask.FieldCiID)).From(tasks).Where(sql.And(
				sql.EQ(tasks.C(cicertificationtask.FieldTenantID), id), sql.EQ(tasks.C(cicertificationtask.FieldStatus), "pending")))
			sel.Where(sql.NotIn(sel.C(configurationitem.FieldID), pending))
			if sel.Dialect() == dialect.Postgres {
				sel.ForUpdate(sql.WithLockAction(sql.SkipLocked))
			}
		})
	if r.Criticality != "" {
		q.Where(configurationitem.Criticality(r.Criticality))
	}
	ids, err := q.Unique(false).Order(ent.Asc(configurationitem.FieldID)).Limit(certificationBatchSize).IDs(ctx)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	tasks := make([]*ent.CICertificationTaskCreate, 0, len(ids))
	for _, ciID := range ids {
		tasks = append(tasks, tx.CICertificationTask.Create().SetTenantID(id).SetCiID(ciID).SetStatus("pending").
			SetSource("schedule").SetAssigneeID(actor.ID).SetDueAt(now.AddDate(0, 0, r.DueDays)))
	}
	if err := tx.CICertificationTask.CreateBulk(tasks...).Exec(ctx); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}
