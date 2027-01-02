package service

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect/sql"

	"itsm-backend/common"
	"itsm-backend/common/tenantctx"
	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/predicate"
	"itsm-backend/ent/processapprovaldecision"
	"itsm-backend/ent/processdefinition"
	"itsm-backend/ent/processinstance"
	"itsm-backend/ent/processtask"
	"itsm-backend/ent/servicerequest"
	"itsm-backend/ent/user"
	"itsm-backend/middleware"
	"itsm-backend/service/bpmn"

	"go.uber.org/zap"
)

// ---------------------------------------------------------------------------
// bpmn_task_service.go — BPMN 任务管理服务
//
// 职责：用户任务的 CRUD、认领/指派/委托/加签/升级/超时/重试、批量操作、
// 任务统计、会签子任务创建与投票、审批决策查询。
//
// 社区贡献者只需理解此文件即可掌握任务生命周期的全部操作。
// ---------------------------------------------------------------------------

// Request/Response structs

// ListUserTasksRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type ListUserTasksRequest = dto.ListUserTasksRequest

// TaskStatisticsRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type TaskStatisticsRequest = dto.TaskStatisticsRequest

// TaskStatistics 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type TaskStatistics = dto.TaskStatistics

// CounterSignStatus 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type CounterSignStatus = dto.CounterSignStatus

// CounterSignRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type CounterSignRequest = dto.CounterSignRequest

// VoteRequest 已下沉到 dto；此处保留别名，保证共享层方法签名与域内窄契约是同一类型身份。
type VoteRequest = dto.VoteRequest

type bpmnTaskService struct {
	client        *ent.Client
	logger        *zap.SugaredLogger
	groupResolver *bpmn.GroupResolver
	// engine 指向所属引擎：CompleteTask 经由它复用已注入的 timerStore 等运行时设施。
	// 直构实例（engine==nil）回退为新建裸引擎，行为同历史版本。
	engine *CustomProcessEngine
}

// completeTaskEngine 返回执行任务完成时应使用的引擎实例。
func (s *bpmnTaskService) completeTaskEngine() *CustomProcessEngine {
	if s.engine != nil {
		return s.engine
	}
	return NewCustomProcessEngine(s.client, s.logger).(*CustomProcessEngine)
}

// authorizeTaskAccess 收口任务对象级授权。
//
// 路由层的 task:read/task:update 只是资源级门槛；同一租户内还必须验证
// 当前操作人是任务的 assignee/candidate，或是显式的 task:admin。
// 后台任务必须携带 tenantctx 系统上下文，不能因为缺少 user_id 而静默放行。
func (s *bpmnTaskService) AuthorizeTaskAccess(ctx context.Context, task *ent.ProcessTask, requireActor bool) error {
	return s.authorizeTaskAccessWithClient(ctx, s.client, task, requireActor)
}

// authorizeTaskAccessWithClient 是对象级归属判定的显式 client 变体。
//
// 事务内调用方必须传 tx.Client()：本函数会查询权限表、操作人和候选人。若沿
// 用根 client，调用方在已持有事务连接的同时又去连接池取另一条连接——
// MaxOpenConns=1 时永久阻塞，池=N 并发时会耗死整个池，连无关请求一起挂住。
// 判定语义与公开入口完全一致，仅把数据来源交给调用方指定。
func (s *bpmnTaskService) authorizeTaskAccessWithClient(ctx context.Context, client *ent.Client, task *ent.ProcessTask, requireActor bool) error {
	if task == nil {
		return common.NewBusinessError(common.NotFoundCode, "任务不存在", "")
	}
	if tenantctx.IsSystemBypass(ctx) {
		return nil
	}
	// 授权判定必须落在请求租户内：下面 task:admin 短路按 task.TenantID 取角色定义，
	// 传入非本租户任务等于拿对方租户的角色配置给当前用户授权。跨租户按不存在处理，
	// 与 resolveCounterSignTask 的口径一致，不向调用方确认任务归属。
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}
	if task.TenantID != tenantID {
		return common.NewBusinessError(common.NotFoundCode, "任务不存在", "")
	}
	userID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if userID <= 0 {
		return common.NewBusinessError(common.UnauthorizedCode, "缺少执行人身份，无法校验任务归属", "")
	}
	if requireActor {
		if err := checkChangeTask(ctx, client, task, ""); err != nil {
			return err
		}
	}
	if role, ok := middleware.RBACRoleFromContext(ctx); ok &&
		middleware.AuthorizeResourceForRole(ctx, client, role, "task", "admin", task.TenantID) {
		return nil
	}
	actor, actorErr := client.User.Query().Where(user.ID(userID), user.TenantID(task.TenantID)).Only(ctx)
	if actorErr != nil {
		return common.NewBusinessError(common.ForbiddenCode, "当前用户不属于任务所在租户", "")
	}
	if identityMatchesTaskUser(task.TaskVariables["assigned_by"], actor) {
		return nil
	}
	if err := s.completeTaskEngine().authorizeTaskActorWithClient(ctx, client, task); err == nil {
		return nil
	}
	// 委托后原处理人仍应能读取自己处理过的任务；写操作仍只允许当前
	// assignee/candidate 或 task:admin，避免原处理人继续改写任务。
	if !requireActor {
		if identityMatchesTaskUser(task.TaskVariables["delegated_from"], actor) {
			return nil
		}
	}
	return common.NewBusinessError(common.ForbiddenCode, "当前用户不是该任务的处理人或候选人", "")
}

func identityMatchesTaskUser(value interface{}, actor *ent.User) bool {
	if actor == nil {
		return false
	}
	switch identity := value.(type) {
	case string:
		return identity == strconv.Itoa(actor.ID) || identity == actor.Username || identity == actor.Email
	case int:
		return identity == actor.ID
	case int64:
		return int(identity) == actor.ID
	case float64:
		return int(identity) == actor.ID
	default:
		return false
	}
}

// GetTask 根据任务ID (BPMN标准task_id字符串)获取任务
func (s *bpmnTaskService) GetTask(ctx context.Context, taskID string) (*ent.ProcessTask, error) {
	// 租户上下文必须显式有效（>0），fail-closed
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	task, err := s.client.ProcessTask.Query().
		Where(processtask.TaskID(taskID), processtask.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取任务失败: %w", err)
	}
	return task, nil
}

// GetTaskByID 根据数据库自增ID获取任务
func (s *bpmnTaskService) GetTaskByID(ctx context.Context, id int) (*ent.ProcessTask, error) {
	// 租户上下文必须显式有效（>0），fail-closed
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	task, err := s.client.ProcessTask.Query().
		Where(processtask.ID(id), processtask.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取任务失败: %w", err)
	}
	return task, nil
}

// CompleteTaskByID 根据数据库自增ID完成任务
func (s *bpmnTaskService) CompleteTaskByID(ctx context.Context, id int, variables map[string]interface{}) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}

	engine := s.completeTaskEngine()
	// 首次读取即按当前租户过滤，避免先全局读取再事后校验造成跨租户任务泄漏。
	task, err := s.client.ProcessTask.Query().
		Where(processtask.ID(id), processtask.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		return fmt.Errorf("获取任务失败: %w", err)
	}
	return engine.CompleteTask(ctx, task.TaskID, variables)
}

// csvTokenEQ 在 CSV 分隔的候选字段上做「整 token 相等」匹配，替代子串 Contains。
//
// candidate_users / candidate_groups 以逗号分隔存储多个值：写入侧 joinCSV 对每个值
// TrimSpace 后用 "," 拼接（无空格），执行侧 authorizeTaskActorWithClient 用
// strings.Split(csv, ",") + TrimSpace 逐 token 比较。查询侧若用 Contains 做子串匹配，
// 会产生子串误命中（候选 "12" 被用户 "2" 命中），且绕过执行侧的精确口径。
//
// 覆盖的分隔形态（与执行侧 split+trim 语义对齐）：
//   - 整串相等            "2"
//   - 首 token            "2,3" / "2, 3"      （前缀 "2," 同时覆盖 "2, "）
//   - 末 token            "1,2" / "1, 2"      （",2" 与 ", 2" 两种后缀）
//   - 中间 token          "1,2,3" / "1, 2,3"  （",2," 与 ", 2," 两种内段）
//
// 空 token 返回恒假谓词：空串经 Contains 会命中所有非空行，属越权放大而非筛选。
// LIKE 通配符（%、_）由 ent escapedLike 统一转义，token 含下划线不会误配。
func csvTokenEQ(column, token string) predicate.ProcessTask {
	token = strings.TrimSpace(token)
	if token == "" {
		return func(s *sql.Selector) { s.Where(sql.False()) }
	}
	return processtask.Or(
		sql.FieldEQ(column, token),
		sql.FieldHasPrefix(column, token+","),
		sql.FieldHasSuffix(column, ","+token),
		sql.FieldHasSuffix(column, ", "+token),
		sql.FieldContains(column, ","+token+","),
		sql.FieldContains(column, ", "+token+","),
	)
}

func (s *bpmnTaskService) ListUserTasks(ctx context.Context, req *ListUserTasksRequest) ([]*ent.ProcessTask, int, error) {
	if req == nil {
		return nil, 0, fmt.Errorf("任务列表请求不能为空")
	}
	if req.TenantID <= 0 {
		return nil, 0, fmt.Errorf("缺少有效租户上下文")
	}
	if !req.AllTasks && req.UserID <= 0 {
		return nil, 0, fmt.Errorf("我的任务查询缺少有效用户上下文")
	}
	s.logger.Debugw("ListUserTasks called", "assignee", req.Assignee, "userID", req.UserID, "tenantID", req.TenantID)
	query := s.client.ProcessTask.Query().Where(processtask.TenantID(req.TenantID))

	// 「我的待办」语义：UserID 透传时，查出"分配给我 OR 我是候选人 OR 我所在组是候选组"的任务。
	// 这样能同时覆盖 assignee / candidate_users / candidate_groups 三种途径。
	if !req.AllTasks {
		tenantID := req.TenantID
		userIDStr := strconv.Itoa(req.UserID)

		// 1. 取得该用户所在的组名（逗号分隔）
		userGroupsCSV := ""
		if s.groupResolver != nil {
			groups, gErr := s.groupResolver.GetUserGroupNames(ctx, tenantID, req.UserID)
			if gErr != nil {
				s.logger.Warnw("查询用户所属组失败", "error", gErr, "userID", req.UserID)
			} else {
				userGroupsCSV = groups
			}
		}

		// 2. OR 复合查询：assignee == me OR candidate_users 精确包含我 OR candidate_groups 精确包含我所在组
		orPreds := []predicate.ProcessTask{
			processtask.Assignee(userIDStr),
			csvTokenEQ(processtask.FieldCandidateUsers, userIDStr),
		}
		// 同时以 username 形式匹配（process_task.candidate_users 中保存的是 username/email/ID 混合）
		if u, err := s.client.User.Get(ctx, req.UserID); err == nil && u != nil {
			username := strings.TrimSpace(u.Username)
			if username != "" && username != userIDStr {
				orPreds = append(orPreds, csvTokenEQ(processtask.FieldCandidateUsers, username))
				// assignee 同样可能存 username：BPMN 静态 assignee 在设计器里写
				// 用户名（r150 场景A 实测 assignee="r150_approver"），执行层
				// authorizeTaskActorWithClient 的 matches() 放行 username，列表却
				// 只按数字 ID 匹配 → 审批人执行得了却永远看不到自己的待办。
				//
				// 跨租户口径与执行层 usernameUsable 对齐：任务租户内存在同名用户
				// 时按歧义跳过，防止 MSP 委托操作人列到别人的任务。
				if u.TenantID == tenantID {
					orPreds = append(orPreds, processtask.Assignee(username))
				} else {
					collision, cErr := s.client.User.Query().
						Where(user.TenantIDEQ(tenantID), user.UsernameEQ(username)).
						Exist(ctx)
					if cErr == nil && !collision {
						orPreds = append(orPreds, processtask.Assignee(username))
					} else if cErr != nil {
						s.logger.Warnw("校验 assignee 用户名歧义失败，跳过用户名匹配", "error", cErr, "userID", req.UserID)
					}
				}
			}
			email := strings.TrimSpace(u.Email)
			if email != "" && email != userIDStr && email != username {
				orPreds = append(orPreds, csvTokenEQ(processtask.FieldCandidateUsers, email))
			}
		}
		for _, group := range strings.Split(userGroupsCSV, ",") {
			if group = strings.TrimSpace(group); group != "" {
				orPreds = append(orPreds, csvTokenEQ(processtask.FieldCandidateGroups, group))
			}
		}
		query = query.Where(processtask.Or(orPreds...))
	} else {
		if req.Assignee != "" {
			query = query.Where(processtask.Assignee(req.Assignee))
		}
		if v := strings.TrimSpace(req.CandidateUsers); v != "" {
			query = query.Where(csvTokenEQ(processtask.FieldCandidateUsers, v))
		}
		if v := strings.TrimSpace(req.CandidateGroups); v != "" {
			query = query.Where(csvTokenEQ(processtask.FieldCandidateGroups, v))
		}
	}
	if req.Status != "" {
		query = query.Where(processtask.Status(req.Status))
	}
	if req.ProcessDefinitionKey != "" {
		query = query.Where(processtask.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	if req.ProcessInstanceID > 0 {
		query = query.Where(processtask.ProcessInstanceID(req.ProcessInstanceID))
	}
	if req.ProcessInstanceKey != "" {
		// 业务键→数值外键的解析必须带租户谓词：用别人的实例键探测时本租户查不到，
		// 返回空列表而不是越权命中，也不是把整个租户的待办当成该实例的节点。
		instance, ierr := s.client.ProcessInstance.Query().
			Where(processinstance.ProcessInstanceID(req.ProcessInstanceKey), processinstance.TenantID(req.TenantID)).
			Only(ctx)
		if ent.IsNotFound(ierr) {
			return []*ent.ProcessTask{}, 0, nil
		}
		if ierr != nil {
			return nil, 0, fmt.Errorf("按实例键解析任务失败: %w", ierr)
		}
		query = query.Where(processtask.ProcessInstanceID(instance.ID))
	}
	total, err := query.Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("获取任务总数失败: %w", err)
	}

	// 分页归一化是 SQL 上界的唯一入口：service 直调方可能不设分页（0 会
	// 跳过整个 LIMIT 分支=全量拉取）或传超大页长。缺省 1/20，超上限夹紧。
	req.Page, req.PageSize = common.ValidatePagination(req.Page, req.PageSize)
	offset := (req.Page - 1) * req.PageSize
	query = query.Offset(offset).Limit(req.PageSize)

	tasks, err := query.Order(ent.Desc(processtask.FieldCreatedTime)).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("获取任务列表失败: %w", err)
	}

	return tasks, total, nil
}

// ListUserTaskViews 「我的待办」视图：任务列表附带所属实例的 businessKey 等业务上下文，
// 供审批中心跳转业务单据使用。返回 DTO 而非 Ent 模型。
func (s *bpmnTaskService) ListUserTaskViews(ctx context.Context, req *ListUserTasksRequest) ([]*dto.BPMNTaskResponse, int, error) {
	tasks, total, err := s.ListUserTasks(ctx, req)
	if err != nil {
		return nil, 0, err
	}

	// 批量加载任务所属流程实例，避免 N+1 查询
	instanceIDs := make([]int, 0, len(tasks))
	seen := make(map[int]bool, len(tasks))
	for _, task := range tasks {
		if !seen[task.ProcessInstanceID] {
			seen[task.ProcessInstanceID] = true
			instanceIDs = append(instanceIDs, task.ProcessInstanceID)
		}
	}
	instanceMap := make(map[int]*ent.ProcessInstance, len(instanceIDs))
	if len(instanceIDs) > 0 {
		instances, err := s.client.ProcessInstance.Query().
			Where(processinstance.IDIn(instanceIDs...)).
			All(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("加载任务所属流程实例失败: %w", err)
		}
		for _, instance := range instances {
			instanceMap[instance.ID] = instance
		}
	}

	responses := dto.ToBPMNTaskResponseList(tasks, instanceMap)

	// 批量解析负责人显示名：assignee 存的是数字用户 ID，直接渲染会让审批中心
	// 显示「1」这类裸 ID。这里一次性按去重后的 ID 查用户，避免 N+1。
	assigneeIDs := make([]int, 0, len(responses))
	seenAssignee := make(map[int]bool, len(responses))
	// 非数字 assignee 是 BPMN 静态 username 写法（assignee="zhangsan"），同样
	// 要解析显示名，否则审批中心「负责人」列空白（与列表匹配修复同源）。
	assigneeNames := make([]string, 0, len(responses))
	seenAssigneeName := make(map[string]bool, len(responses))
	for _, resp := range responses {
		raw := strings.TrimSpace(resp.Assignee)
		if id, err := strconv.Atoi(raw); err == nil && id > 0 && !seenAssignee[id] {
			seenAssignee[id] = true
			assigneeIDs = append(assigneeIDs, id)
			continue
		}
		if raw != "" && raw != "0" && !seenAssigneeName[raw] {
			seenAssigneeName[raw] = true
			assigneeNames = append(assigneeNames, raw)
		}
	}
	if len(assigneeIDs) > 0 {
		// assignee 存的是无租户约束的字符串用户 ID，历史跨租脏引用/主键复用会让
		// 本租任务的 assignee 指向他租用户。身份富化必须在请求租户内解析：查不到
		// 就留空（fail-closed），绝不回退到裸主键查询，避免以 API 200 回显他租
		// 用户的姓名/用户名（QA-0379，读面富化跨租泄漏家族）。
		users, err := s.client.User.Query().
			Where(user.IDIn(assigneeIDs...), user.TenantID(req.TenantID)).
			Select(user.FieldID, user.FieldName, user.FieldUsername).
			All(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("加载任务负责人失败: %w", err)
		}
		nameByID := make(map[int]string, len(users))
		for _, u := range users {
			if u.Name != "" {
				nameByID[u.ID] = u.Name
			} else {
				nameByID[u.ID] = u.Username
			}
		}
		for _, resp := range responses {
			if id, err := strconv.Atoi(strings.TrimSpace(resp.Assignee)); err == nil {
				resp.AssigneeName = nameByID[id]
			}
		}
	}
	if len(assigneeNames) > 0 {
		// username 形式按当前租户解析：username 只在租户内唯一，跨租户同名
		// 不能顶替显示（与执行层 usernameUsable 的歧义口径一致）。
		users, err := s.client.User.Query().
			Where(user.TenantIDEQ(req.TenantID), user.UsernameIn(assigneeNames...)).
			Select(user.FieldID, user.FieldName, user.FieldUsername).
			All(ctx)
		if err != nil {
			return nil, 0, fmt.Errorf("加载任务负责人失败: %w", err)
		}
		nameByUsername := make(map[string]string, len(users))
		for _, u := range users {
			if u.Name != "" {
				nameByUsername[u.Username] = u.Name
			} else {
				nameByUsername[u.Username] = u.Username
			}
		}
		for _, resp := range responses {
			raw := strings.TrimSpace(resp.Assignee)
			if _, err := strconv.Atoi(raw); err != nil && resp.AssigneeName == "" {
				resp.AssigneeName = nameByUsername[raw]
			}
		}
	}

	// 批量回填流程定义显示名：审批中心「流程」列不能直接暴露 processDefinitionKey
	// （ticket_general_flow 这类工程标识）。同一 key 可能有多个版本，优先取 is_latest。
	if req.TenantID > 0 {
		defKeys := make([]string, 0, len(responses))
		seenKey := make(map[string]bool, len(responses))
		for _, resp := range responses {
			if key := strings.TrimSpace(resp.ProcessDefinitionKey); key != "" && !seenKey[key] {
				seenKey[key] = true
				defKeys = append(defKeys, key)
			}
		}
		if len(defKeys) > 0 {
			defs, err := s.client.ProcessDefinition.Query().
				Where(
					processdefinition.KeyIn(defKeys...),
					processdefinition.TenantID(req.TenantID),
				).
				Select(processdefinition.FieldID, processdefinition.FieldKey, processdefinition.FieldName, processdefinition.FieldIsLatest).
				All(ctx)
			if err != nil {
				return nil, 0, fmt.Errorf("加载流程定义名称失败: %w", err)
			}
			nameByKey := make(map[string]string, len(defs))
			latestSeen := make(map[string]bool, len(defs))
			for _, def := range defs {
				// 已记录 is_latest 版本的名称后不再被旧版本覆盖
				if latestSeen[def.Key] {
					continue
				}
				nameByKey[def.Key] = def.Name
				if def.IsLatest {
					latestSeen[def.Key] = true
				}
			}
			for _, resp := range responses {
				resp.ProcessDefinitionName = nameByKey[resp.ProcessDefinitionKey]
			}
		}
	}

	return responses, total, nil
}

func (s *bpmnTaskService) ListApprovalDecisions(ctx context.Context, processInstanceKey string) ([]*ent.ProcessApprovalDecision, error) {
	tenantID, _ := ctx.Value(bpmn.BPMNTenantIDContextKey).(int)
	if tenantID <= 0 {
		return nil, fmt.Errorf("缺少租户上下文")
	}
	return s.client.ProcessApprovalDecision.Query().
		Where(
			processapprovaldecision.ProcessInstanceKey(processInstanceKey),
			processapprovaldecision.TenantID(tenantID),
		).
		Order(ent.Asc(processapprovaldecision.FieldCreatedAt)).
		All(ctx)
}

func (s *bpmnTaskService) AssignTask(ctx context.Context, taskID string, assignee string) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if actorID <= 0 {
		return fmt.Errorf("缺少有效的操作人上下文")
	}

	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if err := checkChangeTask(ctx, s.client, task, assignee); err != nil {
		return err
	}
	if strings.TrimSpace(task.Assignee) != "" && task.Assignee != "0" {
		if err := s.AuthorizeTaskAccess(ctx, task, true); err != nil {
			return err
		}
	}

	// 租户隔离：任务必须属于当前租户
	if task.TenantID != tenantID {
		return fmt.Errorf("任务不属于当前租户")
	}

	// 操作人校验：操作人必须存在于当前租户
	if _, err := s.client.User.Query().Where(user.IDEQ(actorID), user.TenantIDEQ(tenantID)).Only(ctx); err != nil {
		return fmt.Errorf("操作人不存在或不属于当前租户")
	}

	// 目标用户校验：被分配人必须存在于同一租户且活跃
	if err := s.validateTargetUser(ctx, tenantID, assignee); err != nil {
		return fmt.Errorf("分配目标用户校验失败: %w", err)
	}

	taskVars := make(map[string]interface{}, len(task.TaskVariables)+1)
	for key, value := range task.TaskVariables {
		taskVars[key] = value
	}
	taskVars["assigned_by"] = strconv.Itoa(actorID)
	update := s.client.ProcessTask.UpdateOne(task)
	if independentTask(task) {
		update.Where(processtask.TenantID(tenantID), processtask.StatusIn(bpmnTaskOpenStatuses...))
	}
	_, err = update.SetAssignee(assignee).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetAssignedTime(time.Now()).
		SetTaskVariables(taskVars).
		Save(ctx)

	return err
}

// ReassignTask atomically validates the tenant-scoped target, reassigns an
// active BPMN task, and records the operator decision in the BPMN audit log.
func (s *bpmnTaskService) ReassignTask(ctx context.Context, taskID string, newAssigneeID int, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("重新分配原因不能为空")
	}
	tenantID, _ := ctx.Value(bpmn.BPMNTenantIDContextKey).(int)
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if tenantID <= 0 || actorID <= 0 {
		return fmt.Errorf("缺少有效的租户或操作人上下文")
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启重新分配事务失败: %w", err)
	}
	defer tx.Rollback()

	task, err := tx.ProcessTask.Query().Where(
		processtask.TaskID(taskID),
		processtask.TenantID(tenantID),
	).Only(ctx)
	if err != nil {
		return fmt.Errorf("任务不存在或不属于当前租户: %w", err)
	}
	if err := checkChangeTask(ctx, tx.Client(), task, strconv.Itoa(newAssigneeID)); err != nil {
		return err
	}
	if strings.TrimSpace(task.Assignee) != "" && task.Assignee != "0" {
		// 已在事务内：归属判定必须复用 tx.Client()，否则会去根池再取一条连接。
		if err := s.authorizeTaskAccessWithClient(ctx, tx.Client(), task, true); err != nil {
			return err
		}
	}
	if task.Status != common.ProcessTaskStatusCreated && task.Status != common.ProcessTaskStatusAssigned && task.Status != common.ProcessTaskStatusStarted && task.Status != "running" {
		return fmt.Errorf("任务状态 %s 不允许重新分配", task.Status)
	}
	assignee, err := tx.User.Query().Where(
		user.IDEQ(newAssigneeID),
		user.TenantIDEQ(tenantID),
		user.ActiveEQ(true),
	).Only(ctx)
	if err != nil {
		return fmt.Errorf("目标处理人不存在、已停用或不属于当前租户")
	}
	actor, err := tx.User.Query().Where(user.IDEQ(actorID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).Only(ctx)
	if err != nil {
		return fmt.Errorf("操作人不存在、已停用或不属于当前租户")
	}
	instance, err := tx.ProcessInstance.Get(ctx, task.ProcessInstanceID)
	if err != nil || instance.TenantID != tenantID {
		return fmt.Errorf("任务所属流程实例不存在或租户不一致")
	}
	previousAssignee := task.Assignee
	taskVars := make(map[string]interface{}, len(task.TaskVariables)+1)
	for key, value := range task.TaskVariables {
		taskVars[key] = value
	}
	taskVars["assigned_by"] = strconv.Itoa(actorID)
	update := tx.ProcessTask.UpdateOne(task)
	if independentTask(task) {
		update.Where(processtask.TenantID(tenantID), processtask.StatusIn(bpmnTaskOpenStatuses...))
	}
	if _, err = update.SetAssignee(strconv.Itoa(assignee.ID)).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetAssignedTime(time.Now()).
		SetTaskVariables(taskVars).
		Save(ctx); err != nil {
		return fmt.Errorf("重新分配任务失败: %w", err)
	}
	if _, err = tx.ProcessAuditLog.Create().
		SetProcessInstanceID(instance.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).
		SetProcessDefinitionID(instance.ProcessDefinitionID).
		SetActivityID(task.TaskDefinitionKey).
		SetActivityName(task.TaskName).
		SetActivityType(task.TaskType).
		SetAction(AuditActionTaskReassigned).
		SetUserID(actor.ID).
		SetUserName(actor.Name).
		SetAssigneeID(assignee.ID).
		SetAssigneeName(assignee.Name).
		SetComment(reason).
		SetVariablesBefore(map[string]interface{}{"assignee": previousAssignee}).
		SetVariablesAfter(map[string]interface{}{"assignee": strconv.Itoa(assignee.ID)}).
		SetTenantID(tenantID).
		SetTimestamp(time.Now()).
		SetMetadata(map[string]interface{}{"recoveryAction": "reassign", "taskId": task.TaskID}).
		Save(ctx); err != nil {
		return fmt.Errorf("记录重新分配审计失败: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("提交重新分配事务失败: %w", err)
	}
	return nil
}

// TerminateTask terminates the owning process rather than cancelling a single
// task and leaving an unrecoverable running instance behind.
func (s *bpmnTaskService) TerminateTask(ctx context.Context, taskID string, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("终止原因不能为空")
	}
	tenantID, _ := ctx.Value(bpmn.BPMNTenantIDContextKey).(int)
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if tenantID <= 0 || actorID <= 0 {
		return fmt.Errorf("缺少有效的租户或操作人上下文")
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开启终止事务失败: %w", err)
	}
	defer tx.Rollback()
	task, err := tx.ProcessTask.Query().Where(processtask.TaskID(taskID), processtask.TenantID(tenantID)).Only(ctx)
	if err != nil {
		return fmt.Errorf("任务不存在或不属于当前租户: %w", err)
	}
	if independentTask(task) {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持此操作", "")
	}
	instance, err := tx.ProcessInstance.Get(ctx, task.ProcessInstanceID)
	if err != nil || instance.TenantID != tenantID {
		return fmt.Errorf("任务所属流程实例不存在或租户不一致")
	}
	if instance.Status == "completed" || instance.Status == "terminated" {
		return fmt.Errorf("流程实例已处于终态 %s", instance.Status)
	}
	actor, err := tx.User.Query().Where(user.IDEQ(actorID), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).Only(ctx)
	if err != nil {
		return fmt.Errorf("操作人不存在、已停用或不属于当前租户")
	}
	now := time.Now()
	if _, err = tx.ProcessInstance.UpdateOne(instance).SetStatus("terminated").SetEndTime(now).Save(ctx); err != nil {
		return fmt.Errorf("终止流程实例失败: %w", err)
	}
	if _, err = tx.ProcessTask.Update().Where(
		processtask.ProcessInstanceID(instance.ID),
		processtask.StatusNotIn(common.ProcessTaskStatusCompleted, common.ProcessTaskStatusCancelled),
	).SetStatus(common.ProcessTaskStatusCancelled).SetCompletedTime(now).Save(ctx); err != nil {
		return fmt.Errorf("取消流程未完成任务失败: %w", err)
	}
	if _, err = tx.ProcessAuditLog.Create().
		SetProcessInstanceID(instance.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).
		SetProcessDefinitionID(instance.ProcessDefinitionID).
		SetActivityID(task.TaskDefinitionKey).
		SetActivityName(task.TaskName).
		SetActivityType(task.TaskType).
		SetAction(AuditActionProcessTerminated).
		SetUserID(actor.ID).
		SetUserName(actor.Name).
		SetComment(reason).
		SetTenantID(tenantID).
		SetTimestamp(now).
		SetMetadata(map[string]interface{}{"recoveryAction": "terminate", "sourceTaskId": task.TaskID}).
		Save(ctx); err != nil {
		return fmt.Errorf("记录终止审计失败: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("提交终止事务失败: %w", err)
	}
	return nil
}

// ClaimTask 认领任务 (根据task_id字符串)
func (s *bpmnTaskService) ClaimTask(ctx context.Context, taskID string, userID string) error {
	currentUserID, err := strconv.Atoi(userID)
	if err != nil {
		return fmt.Errorf("invalid user ID: %w", err)
	}
	return s.claimTask(ctx, currentUserID, func(client *ent.Client, tenantID int) (*ent.ProcessTask, error) {
		return client.ProcessTask.Query().
			Where(processtask.TaskID(taskID), processtask.TenantID(tenantID)).
			First(ctx)
	})
}

// ClaimTaskByID 认领任务 (根据数据库自增ID)
func (s *bpmnTaskService) ClaimTaskByID(ctx context.Context, id int, userID int) error {
	return s.claimTask(ctx, userID, func(client *ent.Client, tenantID int) (*ent.ProcessTask, error) {
		return client.ProcessTask.Query().
			Where(processtask.ID(id), processtask.TenantID(tenantID)).
			First(ctx)
	})
}

func (s *bpmnTaskService) claimTask(
	ctx context.Context,
	currentUserID int,
	findTask func(*ent.Client, int) (*ent.ProcessTask, error),
) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}

	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("start claim task transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := findTask(tx.Client(), tenantID)
	if err != nil {
		return fmt.Errorf("get task: %w", err)
	}
	if err := checkChangeTask(ctx, tx.Client(), task, strconv.Itoa(currentUserID)); err != nil {
		return err
	}
	if actor, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int); independentTask(task) && actor != currentUserID {
		return common.NewBusinessError(common.ForbiddenCode, "只能本人认领评估", "")
	}
	// V19 P0-B：服务请求「执行服务」任务不得绕过业务履约责任人（processor_id）
	// 被直接认领——否则流程待办归属与业务归属分叉，且会绕过受理的队列授权。
	if err := guardServiceRequestFulfillmentClaim(ctx, tx.Client(), task, currentUserID); err != nil {
		return err
	}
	currentUser := strconv.Itoa(currentUserID)
	if task.Assignee != "" && task.Assignee != "0" && task.Assignee != currentUser {
		return common.NewStateConflictError("任务已被他人认领",
			fmt.Sprintf("assignee=%s", task.Assignee))
	}
	if task.Assignee == currentUser {
		return tx.Commit()
	}

	if err = validateTaskCandidate(ctx, tx.Client(), task, tenantID, currentUserID); err != nil {
		return err
	}

	// 条件更新防并发认领竞态：读到的 assignee 已被并发改写时命中 0 行，
	// 不得覆盖他人的认领结果（last-writer-wins）。
	claimWhere := []predicate.ProcessTask{
		processtask.ID(task.ID),
		processtask.TenantID(tenantID),
		processtask.StatusNotIn("completed", "cancelled"),
	}
	// 未分配任务的 assignee 在库中是 NULL 而非空串，空值必须用 IsNil 谓词，
	// 否则合法首认领命中 0 行被误判成并发冲突。
	if task.Assignee == "" {
		claimWhere = append(claimWhere, processtask.AssigneeIsNil())
	} else {
		claimWhere = append(claimWhere, processtask.AssigneeEQ(task.Assignee))
	}
	updated, err := tx.ProcessTask.Update().
		Where(claimWhere...).
		SetAssignee(currentUser).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetAssignedTime(time.Now()).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("claim task: %w", err)
	}
	if updated != 1 {
		return common.NewStateConflictError("任务已被他人认领，请刷新后重试",
			fmt.Sprintf("task_id=%s", task.TaskID))
	}
	// 归属变更必须留下审计事实，且与领取同事务：此前认领只写 process_tasks，
	// 实例「执行历史」（数据源 process_audit_logs）里既看不到「谁在何时领取」，
	// 也让 claim 成为唯一无审计的归属变更路径（reassign 有、delegate 有决策行、
	// complete 有）。审计失败即回滚，不得出现「已领取但无事实」。
	actorName := ""
	if actor, aerr := tx.User.Query().
		Where(user.ID(currentUserID), user.TenantID(tenantID)).
		Only(ctx); aerr == nil {
		actorName = actor.Name
	} else if !ent.IsNotFound(aerr) {
		return fmt.Errorf("查询领取人失败: %w", aerr)
	}
	if err = NewBPMNAuditService(s.client, s.logger).RecordTaskClaimedWithClient(
		ctx, tx.Client(), task, currentUserID, actorName, strings.TrimSpace(task.Assignee),
	); err != nil {
		return fmt.Errorf("记录任务领取审计失败: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit claim task transaction: %w", err)
	}
	return nil
}

// guardServiceRequestFulfillmentClaim 保证流程任务认领与业务履约责任人
// （service_requests.processor_id）不分叉：
//   - 未受理的请求（processor_id 为空）：拒绝直接认领，必须先经受队列授权的受理；
//   - 已归属他人的请求：拒绝抢单，变更须走服务请求分派/转派；
//   - 已终结的请求：拒绝认领；
//   - 仅当前履约责任人本人认领放行（幂等）。
//
// 非服务请求流程（如 release_approval_flow 的同名节点）不受影响。
func guardServiceRequestFulfillmentClaim(ctx context.Context, client *ent.Client, task *ent.ProcessTask, currentUserID int) error {
	if task == nil || task.TaskDefinitionKey != serviceRequestFulfillmentNodeKey {
		return nil
	}
	instance, err := client.ProcessInstance.Query().
		Where(
			processinstance.ID(task.ProcessInstanceID),
			processinstance.TenantIDEQ(task.TenantID),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("查询任务所属流程实例失败: %w", err)
	}
	if !strings.HasPrefix(instance.BusinessKey, serviceRequestBusinessKeyPrefix) {
		return nil
	}
	requestID, err := strconv.Atoi(strings.TrimPrefix(instance.BusinessKey, serviceRequestBusinessKeyPrefix))
	if err != nil || requestID <= 0 {
		return nil
	}
	req, err := client.ServiceRequest.Query().
		Where(
			servicerequest.IDEQ(requestID),
			servicerequest.TenantIDEQ(task.TenantID),
			servicerequest.DeletedAtIsNil(),
		).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return common.NewNotFoundError("Service Request")
		}
		return fmt.Errorf("查询服务请求履约责任人失败: %w", err)
	}
	// 与 service_request 域状态词表一致：这些状态表示请求已终结，不再产生履约待办。
	switch req.Status {
	case "delivered", "rejected", "cancelled", "failed":
		return common.NewStateConflictError("服务请求已结束，不能认领履约任务", req.Status)
	}
	if req.ProcessorID <= 0 {
		return common.NewStateConflictError("服务请求尚未受理，请先受理后再认领履约任务", "processor_unassigned")
	}
	if req.ProcessorID != currentUserID {
		return common.NewStateConflictError("履约任务归属当前履约责任人，请通过服务请求转派变更",
			fmt.Sprintf("processor_id=%d", req.ProcessorID))
	}
	return nil
}

func validateTaskCandidate(ctx context.Context, client *ent.Client, task *ent.ProcessTask, tenantID, currentUserID int) error {
	candidateUsers := splitNonEmptyCSV(task.CandidateUsers)
	candidateGroups := splitNonEmptyCSV(task.CandidateGroups)
	if len(candidateUsers) == 0 && len(candidateGroups) == 0 {
		return nil
	}

	identities := map[string]struct{}{strconv.Itoa(currentUserID): {}}
	actor, err := client.User.Query().
		Where(user.ID(currentUserID), user.TenantID(tenantID)).
		Only(ctx)
	if err == nil {
		identities[strings.TrimSpace(actor.Username)] = struct{}{}
		identities[strings.TrimSpace(actor.Email)] = struct{}{}
	} else if !ent.IsNotFound(err) {
		return fmt.Errorf("get claiming user: %w", err)
	}
	for _, candidate := range candidateUsers {
		if _, ok := identities[candidate]; ok {
			return nil
		}
	}

	if len(candidateGroups) > 0 {
		groupsCSV, groupErr := bpmn.NewGroupResolver(client).GetUserGroupNames(ctx, tenantID, currentUserID)
		if groupErr != nil {
			return fmt.Errorf("get user groups: %w", groupErr)
		}
		groups := make(map[string]struct{})
		for _, groupName := range splitNonEmptyCSV(groupsCSV) {
			groups[groupName] = struct{}{}
		}
		for _, candidateGroup := range candidateGroups {
			if _, ok := groups[candidateGroup]; ok {
				return nil
			}
		}
	}

	return common.NewForbiddenError("您不是该任务的候选人，无法认领")
}

func (s *bpmnTaskService) CompleteTask(ctx context.Context, taskID string, variables map[string]interface{}) error {
	return s.completeTaskEngine().CompleteTask(ctx, taskID, variables)
}

func (s *bpmnTaskService) CancelTask(ctx context.Context, taskID string, reason string) error {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if independentTask(task) {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持此操作", "")
	}
	if err := s.AuthorizeTaskAccess(ctx, task, true); err != nil {
		return err
	}

	// 已完成/已取消的任务不允许翻转成 cancelled，避免审计口径被覆盖。
	updated, err := s.client.ProcessTask.Update().
		Where(
			processtask.ID(task.ID),
			processtask.TenantID(task.TenantID),
			processtask.StatusNotIn("completed", "cancelled"),
		).
		SetStatus("cancelled").
		Save(ctx)
	if err != nil {
		return err
	}
	if updated != 1 {
		return common.NewStateConflictError("任务已结束，不能取消",
			fmt.Sprintf("task_id=%s status=%s", task.TaskID, task.Status))
	}
	return nil
}

func (s *bpmnTaskService) GetTaskVariables(ctx context.Context, taskID string) (map[string]interface{}, error) {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}

	return task.TaskVariables, nil
}

func (s *bpmnTaskService) SetTaskVariables(ctx context.Context, taskID string, variables map[string]interface{}) error {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if err := s.AuthorizeTaskAccess(ctx, task, true); err != nil {
		return err
	}

	if err := rejectStarterVariableChanges(variables); err != nil {
		return err
	}
	merged := make(map[string]interface{}, len(task.TaskVariables)+len(variables))
	for key, value := range task.TaskVariables {
		merged[key] = value
	}
	for key, value := range variables {
		if managedTaskVariable(key) {
			return fmt.Errorf("流程内部任务变量 %s 不允许通过 API 覆盖", key)
		}
		merged[key] = value
	}
	_, err = s.client.ProcessTask.UpdateOne(task).
		SetTaskVariables(merged).
		Save(ctx)

	return err
}

func managedTaskVariable(key string) bool {
	switch key {
	case "taskPurpose", "approvalMode", "approvalThreshold", "timeoutAction",
		"allowDelegate", "allowAddApprover", "commentRequiredOnReject",
		"assignmentState", "assignmentSource", "assignmentReason", "candidateExpansionError",
		"assigned_by", "delegated_from":
		return true
	default:
		return false
	}
}

func (s *bpmnTaskService) HandleTaskTimeout(ctx context.Context, taskID string) error {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}

	if !task.DueDate.IsZero() && time.Now().After(task.DueDate) {
		_, err = s.client.ProcessTask.UpdateOne(task).
			SetStatus("timeout").
			Save(ctx)
		return err
	}

	return fmt.Errorf("任务未超时")
}

func (s *bpmnTaskService) RetryTask(ctx context.Context, taskID string, maxRetries int) error {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}

	if independentTask(task) {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持此操作", "")
	}
	retryCount := 0
	if task.TaskVariables != nil {
		if count, exists := task.TaskVariables["retry_count"]; exists {
			if countInt, ok := count.(float64); ok {
				retryCount = int(countInt)
			}
		}
	}

	if retryCount >= maxRetries {
		return fmt.Errorf("任务重试次数已达上限: %d", maxRetries)
	}

	if task.TaskVariables == nil {
		task.TaskVariables = make(map[string]interface{})
	}
	task.TaskVariables["retry_count"] = retryCount + 1
	task.TaskVariables["last_retry_time"] = time.Now().Format(time.RFC3339)

	_, err = s.client.ProcessTask.UpdateOne(task).
		SetStatus("pending").
		SetTaskVariables(task.TaskVariables).
		Save(ctx)

	return err
}

// bpmnTaskOpenStatuses 是委托/加签允许介入的「待办」状态集合：
// 引擎创建 userTask 落 created，显式指派/认领后落 assigned。
var bpmnTaskOpenStatuses = []string{
	common.ProcessTaskStatusCreated,
	common.ProcessTaskStatusAssigned,
}

func isBpmnTaskOpen(status string) bool {
	return slices.Contains(bpmnTaskOpenStatuses, status)
}

func (s *bpmnTaskService) DelegateTask(ctx context.Context, taskID string, newAssignee string) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if actorID <= 0 {
		return fmt.Errorf("缺少有效的操作人上下文")
	}

	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}

	if err := checkChangeTask(ctx, s.client, task, newAssignee); err != nil {
		return err
	}
	// 租户隔离：任务必须属于当前租户
	if task.TenantID != tenantID {
		return fmt.Errorf("任务不属于当前租户")
	}

	// 终态守卫：completed/cancelled/timeout 等已结束任务不得委托，
	// 否则引擎已关闭的节点会被复活成新待办。
	if !isBpmnTaskOpen(task.Status) {
		return common.NewStateConflictError("任务已结束，不能委托",
			fmt.Sprintf("task_id=%s status=%s", task.TaskID, task.Status))
	}

	// 操作人校验：只有当前 assignee 才能委托
	actor, err := s.client.User.Query().Where(user.IDEQ(actorID), user.TenantIDEQ(tenantID)).Only(ctx)
	if err != nil {
		return fmt.Errorf("操作人不存在或不属于当前租户")
	}
	if !matchesAssignee(task.Assignee, actorID, actor.Username) {
		return fmt.Errorf("只有当前处理人才能委托此任务")
	}

	if task.TaskVariables == nil {
		task.TaskVariables = make(map[string]interface{})
	}
	allowDelegate, _ := task.TaskVariables["allowDelegate"].(bool)
	if !allowDelegate {
		return fmt.Errorf("该审批节点不允许委托")
	}
	if strings.TrimSpace(newAssignee) == "" {
		return fmt.Errorf("委托目标不能为空")
	}

	// 目标用户校验：必须存在于同一租户
	if err := s.validateTargetUser(ctx, tenantID, newAssignee); err != nil {
		return fmt.Errorf("委托目标用户校验失败: %w", err)
	}

	// 记录委托来源和时间（覆盖已有值，支持多次委托链）
	task.TaskVariables["delegated_from"] = task.Assignee
	task.TaskVariables["delegated_time"] = time.Now().Format(time.RFC3339)

	originalAssignee := task.Assignee

	// 保持任务活跃状态（"assigned"），仅更换负责人；设为 "delegated" 会导致被委托人看不到该任务。
	// 条件更新防并发复活：终态守卫只挡顺序错误，读后并发完成的任务在此处
	// 因 StatusIn 不命中而 affected==0，按冲突拒绝，不得把终态覆盖回 assigned。
	updated, err := s.client.ProcessTask.Update().
		Where(
			processtask.ID(task.ID),
			processtask.TenantID(tenantID),
			processtask.StatusIn(bpmnTaskOpenStatuses...),
		).
		SetAssignee(newAssignee).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetTaskVariables(task.TaskVariables).
		Save(ctx)
	if err != nil {
		return err
	}
	if updated != 1 {
		return common.NewStateConflictError("任务已结束，不能委托",
			fmt.Sprintf("task_id=%s", task.TaskID))
	}

	instance, ierr := s.client.ProcessInstance.Get(ctx, task.ProcessInstanceID)
	if ierr != nil {
		return nil
	}
	delegatedFrom, _ := strconv.Atoi(originalAssignee)
	if _, err := s.client.ProcessApprovalDecision.Create().
		SetProcessInstanceID(instance.ID).SetProcessTaskID(task.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).SetTaskID(task.TaskID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).SetNodeKey(task.TaskDefinitionKey).
		SetActorID(actorID).SetAction("delegate").SetDecision("delegated").
		SetNillableDelegatedFrom(&delegatedFrom).
		SetTenantID(instance.TenantID).Save(ctx); err != nil {
		// 审计事实失败不得静默：委派本身已生效，仅记录日志供巡检补偿
		s.logger.Errorw("记录委派审计决策失败",
			"task_id", task.TaskID, "process_instance_id", instance.ID, "error", err)
	}
	return nil
}

// DelegateTaskByID 按数据库主键委托任务（与 CompleteTaskByID 对称）。
func (s *bpmnTaskService) DelegateTaskByID(ctx context.Context, id int, newAssignee string) error {
	task, err := s.client.ProcessTask.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("任务不存在: %w", err)
	}
	return s.DelegateTask(ctx, task.TaskID, newAssignee)
}

func (s *bpmnTaskService) AddApproverTask(ctx context.Context, taskID string, newApprover string) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if actorID <= 0 {
		return fmt.Errorf("缺少有效的操作人上下文")
	}

	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}

	if independentTask(task) {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持此操作", "")
	}
	// 租户隔离：任务必须属于当前租户
	if task.TenantID != tenantID {
		return fmt.Errorf("任务不属于当前租户")
	}

	// 终态守卫：已结束的审批节点不得加签，否则会为已完成审批复活出新待办子任务。
	if !isBpmnTaskOpen(task.Status) {
		return common.NewStateConflictError("任务已结束，不能加签",
			fmt.Sprintf("task_id=%s status=%s", task.TaskID, task.Status))
	}

	// 操作人校验：只有当前 assignee 才能加签
	actor, err := s.client.User.Query().Where(user.IDEQ(actorID), user.TenantIDEQ(tenantID)).Only(ctx)
	if err != nil {
		return fmt.Errorf("操作人不存在或不属于当前租户")
	}
	if !matchesAssignee(task.Assignee, actorID, actor.Username) {
		return fmt.Errorf("只有当前处理人才能加签此任务")
	}

	if task.TaskVariables == nil {
		task.TaskVariables = make(map[string]interface{})
	}
	allowAdd, _ := task.TaskVariables["allowAddApprover"].(bool)
	if !allowAdd {
		return fmt.Errorf("该审批节点不允许加签")
	}
	if strings.TrimSpace(newApprover) == "" {
		return fmt.Errorf("加签目标不能为空")
	}

	// 目标用户校验：必须存在于同一租户
	if err := s.validateTargetUser(ctx, tenantID, newApprover); err != nil {
		return fmt.Errorf("加签目标用户校验失败: %w", err)
	}

	rootTaskID := task.TaskID
	if task.RootTaskID != "" {
		rootTaskID = task.RootTaskID
	}
	parentTaskID := task.TaskID
	if task.ParentTaskID != "" {
		parentTaskID = task.ParentTaskID
	}

	addedTaskID := fmt.Sprintf("%s_addapprover_%d", task.TaskID, time.Now().UnixNano())

	// 落库前复查父任务仍为待办：终态守卫读到的是入口快照，
	// 读后父任务被完成的，加签子任务不得落库。
	parentOpen, perr := s.client.ProcessTask.Query().
		Where(
			processtask.ID(task.ID),
			processtask.TenantID(tenantID),
			processtask.StatusIn(bpmnTaskOpenStatuses...),
		).
		Exist(ctx)
	if perr != nil {
		return fmt.Errorf("复查加签父任务状态失败: %w", perr)
	}
	if !parentOpen {
		return common.NewStateConflictError("任务已结束，不能加签",
			fmt.Sprintf("task_id=%s", task.TaskID))
	}

	newTask, err := s.client.ProcessTask.Create().
		SetTaskID(addedTaskID).
		SetProcessInstanceID(task.ProcessInstanceID).
		SetProcessDefinitionKey(task.ProcessDefinitionKey).
		SetTaskDefinitionKey(task.TaskDefinitionKey).
		SetTaskName(task.TaskName).
		SetTaskType("user_task").
		SetAssignee(newApprover).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetPriority(task.Priority).
		SetParentTaskID(parentTaskID).
		SetRootTaskID(rootTaskID).
		SetTaskVariables(map[string]interface{}{
			"taskPurpose":    "approval",
			"added_by":       task.Assignee,
			"added_time":     time.Now().Format(time.RFC3339),
			"source_task_id": task.TaskID,
		}).
		SetTenantID(tenantID).
		SetCreatedTime(time.Now()).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("创建加签任务失败: %w", err)
	}

	instance, ierr := s.client.ProcessInstance.Get(ctx, task.ProcessInstanceID)
	if ierr != nil {
		return nil
	}
	if _, err := s.client.ProcessApprovalDecision.Create().
		SetProcessInstanceID(instance.ID).SetProcessTaskID(newTask.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).SetTaskID(addedTaskID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).SetNodeKey(task.TaskDefinitionKey).
		SetActorID(actorID).SetAction("add_approver").SetDecision("added").
		SetTenantID(instance.TenantID).Save(ctx); err != nil {
		// 审计事实失败不得静默：加签本身已生效，仅记录日志供巡检补偿
		s.logger.Errorw("记录加签审计决策失败",
			"task_id", addedTaskID, "process_instance_id", instance.ID, "error", err)
	}
	return nil
}

func (s *bpmnTaskService) AddApproverTaskByID(ctx context.Context, id int, newApprover string) error {
	task, err := s.client.ProcessTask.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("任务不存在: %w", err)
	}

	return s.AddApproverTask(ctx, task.TaskID, newApprover)
}

// matchesAssignee 检查 assignee 字段是否匹配给定的用户 ID 或用户名。
// assignee 字段可能是用户 ID（数字字符串）或用户名。
func matchesAssignee(assignee string, userID int, username string) bool {
	assignee = strings.TrimSpace(assignee)
	if assignee == "" {
		return false
	}
	if assignee == strconv.Itoa(userID) || assignee == username {
		return true
	}
	return false
}

// validateTargetUser 校验目标用户是否存在于同一租户且处于活跃状态。
// target 可能是用户 ID（数字字符串）或用户名。
func (s *bpmnTaskService) validateTargetUser(ctx context.Context, tenantID int, target string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return fmt.Errorf("目标用户不能为空")
	}

	// 尝试按 ID 查找
	if id, err := strconv.Atoi(target); err == nil && id > 0 {
		exists, err := s.client.User.Query().
			Where(user.IDEQ(id), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("查询目标用户失败: %w", err)
		}
		if exists {
			return nil
		}
	}

	// 尝试按用户名查找
	exists, err := s.client.User.Query().
		Where(user.UsernameEQ(target), user.TenantIDEQ(tenantID), user.ActiveEQ(true)).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("查询目标用户失败: %w", err)
	}
	if !exists {
		return fmt.Errorf("目标用户不存在、已停用或不属于当前租户")
	}
	return nil
}

func (s *bpmnTaskService) EscalateTask(ctx context.Context, taskID string, reason string) error {
	task, err := s.GetTask(ctx, taskID)
	if err != nil {
		return err
	}

	if independentTask(task) {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持此操作", "")
	}
	if task.TaskVariables == nil {
		task.TaskVariables = make(map[string]interface{})
	}
	task.TaskVariables["escalation_reason"] = reason
	task.TaskVariables["escalated_time"] = time.Now().Format(time.RFC3339)

	_, err = s.client.ProcessTask.UpdateOne(task).
		SetStatus("escalated").
		SetTaskVariables(task.TaskVariables).
		Save(ctx)

	return err
}

func (s *bpmnTaskService) BatchAssignTasks(ctx context.Context, taskIDs []string, assignee string, tenantID int) error {
	if len(taskIDs) == 0 {
		return fmt.Errorf("任务ID列表为空")
	}

	protected, err := s.client.ProcessTask.Query().Where(processtask.TenantID(tenantID), processtask.TaskIDIn(taskIDs...), processtask.ProcessDefinitionKey(normalChangeFlow), processtask.TaskDefinitionKeyIn(assessmentNode, cabNode)).Exist(ctx)
	if err != nil {
		return err
	}
	if protected {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持批量指派", "")
	}
	// 租户过滤，防止跨租户批量指派
	_, err = s.client.ProcessTask.Update().
		Where(
			processtask.TaskIDIn(taskIDs...),
			processtask.TenantID(tenantID),
		).
		SetAssignee(assignee).
		SetStatus(common.ProcessTaskStatusAssigned).
		SetAssignedTime(time.Now()).
		Save(ctx)

	return err
}

func (s *bpmnTaskService) GetTaskStatistics(ctx context.Context, req *TaskStatisticsRequest) (*TaskStatistics, error) {
	query := s.client.ProcessTask.Query()

	if req.ProcessDefinitionKey != "" {
		query = query.Where(processtask.ProcessDefinitionKey(req.ProcessDefinitionKey))
	}
	if req.Assignee != "" {
		query = query.Where(processtask.Assignee(req.Assignee))
	}
	if req.Status != "" {
		query = query.Where(processtask.Status(req.Status))
	}
	if req.TenantID > 0 {
		query = query.Where(processtask.TenantID(req.TenantID))
	}
	if req.StartDate != nil {
		query = query.Where(processtask.CreatedTimeGTE(*req.StartDate))
	}
	if req.EndDate != nil {
		query = query.Where(processtask.CreatedTimeLTE(*req.EndDate))
	}

	tasks, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取任务统计信息失败: %w", err)
	}

	stats := &TaskStatistics{
		TotalTasks:        len(tasks),
		StatusBreakdown:   make(map[string]int),
		AssigneeBreakdown: make(map[string]int),
		TimeDistribution:  make(map[string]interface{}),
	}

	var totalCompletionTime time.Duration
	completedCount := 0

	for _, task := range tasks {
		stats.StatusBreakdown[task.Status]++

		if task.Assignee != "" {
			stats.AssigneeBreakdown[task.Assignee]++
		}

		if task.Status == "completed" && !task.CompletedTime.IsZero() && !task.AssignedTime.IsZero() {
			completionTime := task.CompletedTime.Sub(task.AssignedTime)
			totalCompletionTime += completionTime
			completedCount++
		}

		if !task.DueDate.IsZero() && time.Now().After(task.DueDate) && task.Status != "completed" {
			stats.OverdueTasks++
		}
	}

	if completedCount > 0 {
		stats.AverageCompletion = float64(totalCompletionTime.Milliseconds()) / float64(completedCount)
	}

	stats.CompletedTasks = stats.StatusBreakdown["completed"]
	stats.PendingTasks = stats.StatusBreakdown["pending"] + stats.StatusBreakdown["assigned"]

	return stats, nil
}

// resolveCounterSignTask 按数字主键或业务键解析任务，限定本租户。
// 解析不到（含跨租户键）返回带标识的 not-found，由 handler 映射成 404/4004。
func resolveCounterSignTask(ctx context.Context, client *ent.Client, taskIDOrKey string, tenantID int) (*ent.ProcessTask, error) {
	query := client.ProcessTask.Query().Where(processtask.TenantID(tenantID))
	if numericID, err := strconv.Atoi(taskIDOrKey); err == nil {
		query = query.Where(processtask.ID(numericID))
	} else {
		query = query.Where(processtask.TaskID(taskIDOrKey))
	}
	task, err := query.First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError(taskIDOrKey)
		}
		return nil, fmt.Errorf("获取任务失败: %w", err)
	}
	return task, nil
}

// CreateCounterSignTasks 创建会签子任务，返回 camelCase DTO（不暴露 Ent 模型）。
//
// 通用会签入口的收口顺序（codex 审计 P1-03）：
//  1. 请求形状校验（审批人非空、无重复）——语义错误先于寻址与授权，
//     保证 400 不被 404/403 掩盖；
//  2. 父任务解析（数字主键/业务键，限定本租户）；
//  3. 对象级授权 AuthorizeTaskAccess：路由的 task:update 只是资源级门槛，
//     同租户内还须是该任务的处理人/候选人或 task:admin，杜绝任意登录用户
//     对任意任务发起会签；
//  4. 终态守卫：父任务已结束、流程实例非 running 时不得复活出子任务；
//  5. 审批人逐一校验（同租户且活跃），拒绝跨租户/已停用/不存在的账号；
//  6. 子任务 + 父任务会签配置 + 审计写入包进同一事务，任一步失败零残留。
//
// 与 AddApproverTask 不同，本入口不检查 allowAddApprover：加签是在既有审批
// 结构上追加一人，而会签是按请求显式声明整套审批结构（模式/阈值/全员），
// 操作语义不同。这里的等价门禁是对象级授权（只有任务处理人/候选人/task:admin
// 能发起）加全量审计留痕（action=create_countersign）。
func (s *bpmnTaskService) CreateCounterSignTasks(ctx context.Context, parentTaskID string, req *CounterSignRequest) ([]*dto.BPMNTaskResponse, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}

	// 1) 请求形状：先于寻址/授权，语义错误必须是 400。
	if req == nil || len(req.Approvers) == 0 {
		return nil, common.NewBadRequestError("会签审批人不能为空", nil)
	}
	seenApprovers := make(map[string]bool, len(req.Approvers))
	for _, approver := range req.Approvers {
		key := strings.TrimSpace(approver)
		if key == "" {
			return nil, common.NewBadRequestError("会签审批人不能为空", nil)
		}
		if seenApprovers[key] {
			return nil, common.NewBadRequestError(fmt.Sprintf("会签审批人重复: %s", key), nil)
		}
		seenApprovers[key] = true
	}

	// 2) 父任务解析（数字主键/业务键，跨租户一律 not-found）。
	parentTask, err := resolveCounterSignTask(ctx, s.client, parentTaskID, tenantID)
	if err != nil {
		return nil, err
	}

	// 3) 对象级授权：只有该任务的处理人/候选人或 task:admin 能发起会签。
	if independentTask(parentTask) {
		return nil, common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持会签", "")
	}
	if err := s.AuthorizeTaskAccess(ctx, parentTask, true); err != nil {
		return nil, err
	}

	// 4) 终态守卫（入口快照；helper 在事务内落库前还会复查一次）。
	if !isBpmnTaskOpen(parentTask.Status) {
		return nil, common.NewBadRequestError("任务已结束，不能创建会签", nil)
	}
	instance, err := s.client.ProcessInstance.Query().
		Where(processinstance.ID(parentTask.ProcessInstanceID), processinstance.TenantID(tenantID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, common.NewNotFoundError(parentTaskID)
		}
		return nil, fmt.Errorf("加载流程实例失败: %w", err)
	}
	if instance.Status != "running" {
		return nil, common.NewBadRequestError("流程实例已结束，不能创建会签", nil)
	}

	// 5) 审批人逐一校验：同租户且活跃。
	for _, approver := range req.Approvers {
		if verr := s.validateTargetUser(ctx, tenantID, strings.TrimSpace(approver)); verr != nil {
			return nil, common.NewBadRequestError(
				fmt.Sprintf("会签审批人校验失败: %s (%v)", approver, verr), nil)
		}
	}

	// 6) 整套写入（子任务 + 父任务配置 + 审计）包进一个事务。
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return nil, fmt.Errorf("开启会签事务失败: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	tasks, err := createCounterSignTasksWithClient(ctx, tx.Client(), parentTaskID, tenantID, req)
	if err != nil {
		return nil, err
	}
	// 审计与创建同事务落库；写入失败不回滚业务（与 AddApproverTask 同一立场），
	// 仅记录日志供巡检补偿。
	actorID, _ := ctx.Value(bpmn.BPMNUserIDContextKey).(int)
	if _, aerr := tx.ProcessApprovalDecision.Create().
		SetProcessInstanceID(instance.ID).
		SetProcessTaskID(parentTask.ID).
		SetProcessInstanceKey(instance.ProcessInstanceID).
		SetTaskID(parentTask.TaskID).
		SetProcessDefinitionKey(instance.ProcessDefinitionKey).
		SetNodeKey(parentTask.TaskDefinitionKey).
		SetActorID(actorID).
		SetAction("create_countersign").
		SetDecision("created").
		SetComment(fmt.Sprintf("approvalType=%s approvers=%d", req.ApprovalType, len(req.Approvers))).
		SetTenantID(instance.TenantID).
		Save(ctx); aerr != nil {
		s.logger.Errorw("记录会签创建审计决策失败",
			"task_id", parentTask.TaskID, "process_instance_id", instance.ID, "error", aerr)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交会签事务失败: %w", err)
	}
	committed = true

	instanceIDs := make([]int, 0, len(tasks))
	seen := make(map[int]bool, len(tasks))
	for _, task := range tasks {
		if !seen[task.ProcessInstanceID] {
			seen[task.ProcessInstanceID] = true
			instanceIDs = append(instanceIDs, task.ProcessInstanceID)
		}
	}
	instanceMap := make(map[int]*ent.ProcessInstance, len(instanceIDs))
	if len(instanceIDs) > 0 {
		instances, ierr := s.client.ProcessInstance.Query().
			Where(processinstance.IDIn(instanceIDs...), processinstance.TenantID(tenantID)).
			All(ctx)
		if ierr != nil {
			return nil, fmt.Errorf("加载任务所属流程实例失败: %w", ierr)
		}
		for _, instance := range instances {
			instanceMap[instance.ID] = instance
		}
	}

	return dto.ToBPMNTaskResponseList(tasks, instanceMap), nil
}

func createCounterSignTasksWithClient(ctx context.Context, client *ent.Client, parentTaskID string, tenantID int, req *CounterSignRequest) ([]*ent.ProcessTask, error) {
	if req == nil || len(req.Approvers) == 0 {
		return nil, common.NewBadRequestError("会签审批人不能为空", nil)
	}
	// 父任务支持数字主键与业务键两种寻址；解析后一律以父任务的业务键命名子任务，
	// 保证「按主键创建」与「按业务键创建」产出同一套子任务标识与父子关系。
	parentTask, err := resolveCounterSignTask(ctx, client, parentTaskID, tenantID)
	if err != nil {
		return nil, err
	}
	// 终态守卫的事务内复查：入口快照到落库之间父任务可能已被完成/取消，
	// 读到终态就整笔回滚，不再复活子任务。
	if !isBpmnTaskOpen(parentTask.Status) {
		return nil, common.NewBadRequestError("任务已结束，不能创建会签", nil)
	}
	// 会签模式只允许 serial/parallel（空串沿用历史默认 parallel）；
	// 自由字符串写进父任务配置后会由投票/状态读出歧义行为，这里直接拒绝。
	approvalType, err := normalizeCounterSignApprovalType(req.ApprovalType)
	if err != nil {
		return nil, err
	}
	canonicalParentID := parentTask.TaskID

	// 生成根任务ID（如果是第一个会签任务）
	rootTaskID := canonicalParentID
	if parentTask.RootTaskID != "" {
		rootTaskID = parentTask.RootTaskID
	}

	threshold := req.Threshold
	if threshold == 0 {
		threshold = len(req.Approvers)
	}
	if threshold < 1 || threshold > len(req.Approvers) {
		return nil, common.NewBadRequestError(
			fmt.Sprintf("会签通过阈值 %d 不在 1..%d 范围内", threshold, len(req.Approvers)), nil)
	}

	var tasks []*ent.ProcessTask
	for i, approver := range req.Approvers {
		taskID := fmt.Sprintf("%s_countersign_%d", canonicalParentID, i)
		status := common.ProcessTaskStatusAssigned
		if approvalType == "serial" && i > 0 {
			status = "created"
		}
		task, err := client.ProcessTask.Create().
			SetTaskID(taskID).
			SetProcessInstanceID(parentTask.ProcessInstanceID).
			SetProcessDefinitionKey(parentTask.ProcessDefinitionKey).
			SetTaskDefinitionKey(parentTask.TaskDefinitionKey + "_counter").
			SetTaskName(parentTask.TaskName + "_会签").
			SetTaskType("user_task").
			SetAssignee(approver).
			SetStatus(status).
			SetPriority(parentTask.Priority).
			SetParentTaskID(canonicalParentID).
			SetRootTaskID(rootTaskID).
			SetTenantID(parentTask.TenantID).
			SetCreatedTime(time.Now()).
			Save(ctx)
		if err != nil {
			return nil, fmt.Errorf("创建会签任务失败: %w", err)
		}
		tasks = append(tasks, task)
	}

	// 更新父任务状态为会签中。父任务 TaskVariables 必须合并而非整体覆盖：
	// 引擎创建的父任务可能携带 rejectStrategy/timeoutAction/allowDelegate/
	// allowAddApprover 等节点配置，整体覆盖会把它们静默销毁。
	parentVars := make(map[string]interface{}, len(parentTask.TaskVariables)+6)
	for key, value := range parentTask.TaskVariables {
		parentVars[key] = value
	}
	parentVars["approval_type"] = approvalType
	parentVars["threshold"] = threshold
	parentVars["total"] = len(req.Approvers)
	parentVars["completed"] = 0
	parentVars["approved"] = 0
	parentVars["rejected"] = 0
	_, err = client.ProcessTask.UpdateOneID(parentTask.ID).
		SetTaskVariables(parentVars).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("更新父任务会签配置失败: %w", err)
	}

	return tasks, nil
}

// normalizeCounterSignApprovalType 归一化并校验收口会签模式。
// 空串沿用历史默认 parallel；其余非 {serial, parallel} 一律拒绝。
func normalizeCounterSignApprovalType(value string) (string, error) {
	switch strings.TrimSpace(value) {
	case "":
		return "parallel", nil
	case "serial", "parallel":
		return strings.TrimSpace(value), nil
	default:
		return "", common.NewBadRequestError(fmt.Sprintf("不支持的会签模式: %s", value), nil)
	}
}

// GetCounterSignStatus 获取会签状态。
// 先确认父任务存在（数字主键或业务键均可），不存在/跨租户一律 not-found，
// 绝不返回一份 total=0 的统计冒充成功；parentTaskId 一律回父任务的业务键。
func (s *bpmnTaskService) GetCounterSignStatus(ctx context.Context, parentTaskID string) (*CounterSignStatus, error) {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return nil, err
	}
	parent, err := resolveCounterSignTask(ctx, s.client, parentTaskID, tenantID)
	if err != nil {
		return nil, err
	}
	canonicalParentID := parent.TaskID

	// 获取所有会签子任务
	subTasks, err := s.client.ProcessTask.Query().
		Where(processtask.ParentTaskID(canonicalParentID), processtask.TenantID(tenantID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取会签子任务失败: %w", err)
	}

	status := &CounterSignStatus{
		ParentTaskID: canonicalParentID,
		Total:        len(subTasks),
		Completed:    0,
		Approved:     0,
		Rejected:     0,
		Pending:      len(subTasks),
		Status:       "pending",
	}

	for _, task := range subTasks {
		switch task.Status {
		case "completed":
			status.Completed++
			status.Pending--
			// 检查审批结果
			if vars := task.TaskVariables; vars != nil {
				if approved, ok := vars["approved"].(bool); ok && approved {
					status.Approved++
				} else {
					status.Rejected++
				}
			}
		case "assigned", "created":
			// still pending
		}
	}

	threshold := status.Total
	if value, ok := numericInt(parent.TaskVariables["threshold"]); ok && value > 0 {
		threshold = value
	}
	// 没有子任务时是「尚未发起会签」，不是「0 票即通过」：避免 0>=0 的假批准。
	if status.Total == 0 {
		status.Status = "pending"
	} else if status.Approved >= threshold {
		status.Status = "approved"
	} else if status.Approved+status.Pending < threshold {
		status.Status = "rejected"
	} else {
		status.Status = "pending"
	}

	return status, nil
}

func numericInt(value interface{}) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

// Vote 投票（完成会签任务）
func (s *bpmnTaskService) Vote(ctx context.Context, taskID string, req *VoteRequest) error {
	tenantID, err := requireBPMNTenantContext(ctx)
	if err != nil {
		return err
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return fmt.Errorf("开始会签投票事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 事务内的只读判定必须复用 tx.Client()：任务解析与归属授权都要读库，
	// 用根 client 会在事务已持有一条连接时再向池里要第二条——池=1 时永久
	// 阻塞，池=N 并发时把整池占死，连无关请求一起挂住（V3.0 r27）。
	task, err := resolveCounterSignTask(ctx, tx.Client(), taskID, tenantID)
	if err != nil {
		return err
	}
	if independentTask(task) {
		return common.NewBusinessError(common.ForbiddenCode, "独立评估和评审任务不支持此操作", "")
	}
	if err := s.completeTaskEngine().authorizeTaskActorWithClient(ctx, tx.Client(), task); err != nil {
		return err
	}
	if task.Status == "completed" || task.Status == "cancelled" {
		return fmt.Errorf("会签任务已结束")
	}
	if task.ParentTaskID != "" && task.Status != common.ProcessTaskStatusAssigned {
		return fmt.Errorf("会签任务尚未轮到当前审批人")
	}

	// 更新任务状态为完成
	updated, err := backfillStartedTime(tx.ProcessTask.Update().Where(
		processtask.ID(task.ID), processtask.TenantID(tenantID), processtask.StatusEQ(common.ProcessTaskStatusAssigned),
	).
		SetStatus("completed").
		SetCompletedTime(time.Now()), task).
		SetTaskVariables(map[string]interface{}{
			"approved": req.Approved,
			"comment":  req.Comment,
		}).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("完成任务失败: %w", err)
	}
	if updated != 1 {
		return fmt.Errorf("会签任务已被处理，请刷新后重试")
	}
	instance, err := tx.ProcessInstance.Query().Where(processinstance.ID(task.ProcessInstanceID), processinstance.TenantID(tenantID)).Only(ctx)
	if err == nil {
		action, decision := "reject", "rejected"
		if req.Approved {
			action, decision = "approve", "approved"
		}
		engine := NewCustomProcessEngine(s.client, s.logger).(*CustomProcessEngine)
		if err := engine.recordApprovalDecision(ctx, tx.Client(), instance, task, map[string]interface{}{"approvalAction": action, "approvalResult": decision, "approvalComment": req.Comment}); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交会签投票失败: %w", err)
	}

	// 获取会签状态
	parentTaskID := task.ParentTaskID
	if parentTaskID == "" {
		return nil // 没有父任务，不需要检查会签状态
	}

	status, err := s.GetCounterSignStatus(ctx, parentTaskID)
	if err != nil {
		return fmt.Errorf("获取会签状态失败: %w", err)
	}

	// 根据会签类型和阈值判断是否需要终止其他任务
	parentTask, err := s.client.ProcessTask.Query().
		Where(processtask.TaskID(parentTaskID), processtask.TenantID(tenantID)).
		First(ctx)
	if err != nil {
		return nil
	}

	vars := parentTask.TaskVariables
	if vars == nil {
		vars = make(map[string]interface{})
	}
	threshold := 1
	if t, ok := numericInt(vars["threshold"]); ok {
		threshold = t
	}
	approvalType := "parallel"
	if at, ok := vars["approval_type"].(string); ok {
		approvalType = at
	}

	// 串行模式：只要结论仍为 pending 就激活下一位，与当前票是同意还是反对无关。
	// 旧实现只在 req.Approved 时激活：三人阈值二，第一人反对后结论仍 pending
	// （0 赞成 + 2 待投 >= 2），后两位永远停在 created 无法投票，会签静默卡死
	// （codex 审计 P2-01）。结论已定时不走这里，由下方抢占 finalizing 收口。
	if approvalType == "serial" && status.Status == "pending" {
		next, err := s.client.ProcessTask.Query().Where(
			processtask.ParentTaskID(parentTaskID),
			processtask.TenantID(tenantID),
			processtask.Status("created"),
		).Order(ent.Asc(processtask.FieldID)).First(ctx)
		if err == nil {
			_, _ = s.client.ProcessTask.Update().Where(
				processtask.ID(next.ID),
				processtask.TenantID(tenantID),
				processtask.Status("created"),
			).SetStatus(common.ProcessTaskStatusAssigned).Save(ctx)
		} else {
			// pending 却没有可激活的下一位＝异常窗口，必须可见而不是静默。
			s.logger.Warnw("串行会签结论仍 pending 但没有可激活的下一位审批人",
				"parent_task_id", parentTaskID, "tenant_id", tenantID,
				"total", status.Total, "completed", status.Completed,
				"approved", status.Approved, "pending", status.Pending,
				"query_error", err)
		}
	}

	// 检查是否达到阈值
	if status.Status == "approved" || status.Status == "rejected" {
		finalVariables := map[string]interface{}{
			"approval_type": approvalType,
			"threshold":     threshold,
			"total":         status.Total,
			"completed":     status.Completed,
			"approved":      status.Approved,
			"rejected":      status.Rejected,
			"final_status":  status.Status,
		}
		// Only one concurrent voter may claim and advance the parent task. Other
		// voters observe the finalizing/completed state and return successfully.
		claimed, claimErr := s.client.ProcessTask.Update().Where(
			processtask.ID(parentTask.ID),
			processtask.TenantID(tenantID),
			processtask.StatusNEQ("completed"),
			processtask.StatusNEQ("cancelled"),
			processtask.StatusNEQ("finalizing"),
		).SetStatus("finalizing").SetTaskVariables(finalVariables).Save(ctx)
		if claimErr != nil {
			return fmt.Errorf("抢占会签父任务失败: %w", claimErr)
		}
		if claimed == 0 {
			return nil
		}
		_, _ = s.client.ProcessTask.Update().
			Where(
				processtask.ParentTaskID(parentTaskID),
				processtask.TenantID(tenantID),
				processtask.StatusNEQ("completed"),
				processtask.StatusNEQ("cancelled"),
			).
			SetStatus("cancelled").SetCompletedTime(time.Now()).Save(ctx)
		engine := NewCustomProcessEngine(s.client, s.logger)
		// 会签末票结束后推进父任务没有单一执行人身份：父任务的 assignee 是会签整体，
		// 沿用任一投票人身份会被判为「非认领人」。这里显式清除投票人身份并声明系统上下文，
		// 使其与超时扫描等后台任务走同一条可审计的特权路径；沿用 ctx 以保留取消与超时。
		systemCtx := context.WithValue(ctx, bpmn.BPMNTenantIDContextKey, tenantID)
		systemCtx = context.WithValue(systemCtx, bpmn.BPMNUserIDContextKey, nil)
		systemCtx = tenantctx.SystemContext(
			systemCtx,
			"bpmn:countersign-parent-advance",
			"会签全部投票完成后由系统推进父任务，无单一执行人身份",
		)
		if err := engine.CompleteTask(systemCtx, parentTask.TaskID, map[string]interface{}{"approvalResult": status.Status, "approved": status.Status == "approved"}); err != nil {
			return fmt.Errorf("推进会签父任务失败: %w", err)
		}
	}

	return nil
}

// backfillStartedTime 为任务完成时回填 process_tasks.started_time。
//
// 背景（真实库实测得出，非推测）：`process_tasks.started_time` 在生产写路径上
// **从未被写过**——ent 生成代码之外零 `SetStartedTime` 调用点。任务完成时只写
// `completed_time`，于是该列在真实库里全为 NULL。
//
// 后果：任何依赖「开始处理时点」的统计口径都取不到样本。节点瓶颈分析的处理
// 时长样本恒为空 → completedCount 恒为 0 → 整个节点组被跳过 → 瓶颈分析对
// 任何真实流程恒空，用户看到「暂无瓶颈任务」却并非「没有瓶颈」。真实库实测：
// tenant 1 的 ticket_general_flow 有 17 条任务、3 个节点、6 条 completed，
// 接口仍返回空 bottleneckAnalysis。
//
// 回填口径：started_time 为空时用 assigned_time（任务被分配给处理人的时刻）
// 回填，再无 assigned_time 则用 created_time（任务创建时刻）。这是**近似**——
// assigned_time 到 completed_time 混入了「领取后未立即开始」的等待，但好过完全
// 没有该列。精确口径需要任务开始时单独打点，属后续演进项。
//
// 幂等：started_time 已有值时不覆盖（保留真实打点）。
func backfillStartedTime(update *ent.ProcessTaskUpdate, task *ent.ProcessTask) *ent.ProcessTaskUpdate {
	if task == nil || !task.StartedTime.IsZero() {
		return update
	}
	if !task.AssignedTime.IsZero() {
		return update.SetStartedTime(task.AssignedTime)
	}
	if !task.CreatedTime.IsZero() {
		return update.SetStartedTime(task.CreatedTime)
	}
	return update
}
