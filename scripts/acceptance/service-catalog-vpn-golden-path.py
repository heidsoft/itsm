#!/usr/bin/env python3
"""服务目录与服务请求黄金路径验收脚本（--scenario vpn / vm）。

仅使用 Python 标准库，按真实产品 API 契约逐步执行并产出 PASS/FAIL/BLOCKED/NOT_RUN 报告：
  S00 管理员登录、角色表、创建员工/审批人/服务台/执行人四类账号
  S01 管理员创建禁用草稿服务目录（按场景）
  S02 管理员配置并回读 formSchema
  S03 管理员配置 1 级 service_request 审批链（显式审批人）
  S04 管理员发布服务目录
  S05 普通员工检索并查看服务
  S06 普通员工提交申请（含负向、幂等、伪造身份、BPMN 实例/任务、审批人待办富化）
  S07 审批人审批（含越权、空意见拒绝负向、BPMN 推进）
  S08 服务台从待受理队列发现并受理（scope=queue）
  S09 分派执行人员（越权校验 + 服务请求级分派 + 执行人可见性）
  S10 执行人提交交付证据完成服务请求（含越权反向、BPMN 完成）
  S11 员工查看结果与历史（含目录/申请人富化与 SLA）
  S12 跨租户与身份欺骗反向断言（可选 --with-cross-tenant，需 super_admin）
  S13 PostgreSQL 最终一致性核对（可选 --dsn / ITSM_ACCEPTANCE_DSN + psql）
  S14 可选清理自建审批链与目录（--cleanup）

真实 PostgreSQL 与浏览器验收需要统一验收环境；本脚本未启用 --dsn 时 DB 部分记 NOT_RUN，
前端展示为「预期」条目，不替代真实浏览器验收。

示例：
  python3 scripts/acceptance/service-catalog-vpn-golden-path.py \\
      --base http://127.0.0.1 --env-file .env.prod \\
      --json output/service-catalog-vpn-golden-path.json \\
      --md output/service-catalog-vpn-golden-path.md
"""

import argparse
import http.cookiejar
import json
import os
import shutil
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from datetime import datetime, timedelta, timezone
from pathlib import Path

REPO_DIR = Path(__file__).resolve().parents[2]
API = "/api/v1"
WRITE_METHODS = {"POST", "PUT", "PATCH", "DELETE"}
OPEN_TASK_STATUSES = {"created", "assigned", "started", "delegated"}
PAGE_KEYS = ["items", "total", "page", "pageSize", "totalPages"]
SENSITIVE_KEYS = {
    "password", "token", "accesstoken", "refreshtoken", "csrftoken", "secret",
    "authorization", "cookie", "dsn", "database_dsn",
}

SCENARIOS = {
    "vpn": {
        "label": "VPN 权限申请",
        "search_keyword": "VPN",
        "catalog_name": "VPN 权限申请验收",
        "catalog_category": "网络与访问",
        "catalog_description": "远程办公 VPN 权限申请与开通（黄金路径验收）",
        "form_schema": {
            "version": 1,
            "fields": [
                {"key": "vpnAccount", "label": "VPN 账号", "type": "text", "required": True, "placeholder": "例如 zhangsan"},
                {"key": "accessScope", "label": "访问网段", "type": "select", "required": True,
                 "options": ["研发网", "测试网", "生产只读"]},
                {"key": "durationDays", "label": "申请时长（天）", "type": "number", "required": True, "min": 1, "max": 90},
                {"key": "reasonDetail", "label": "访问用途说明", "type": "textarea", "required": True, "maxLength": 500},
            ],
        },
        "form_data": {
            "vpnAccount": "vpn_{run_id}",
            "accessScope": "研发网",
            "durationDays": 30,
            "reasonDetail": "远程研发访问内网代码仓库",
        },
        "negative_form_data": {"vpnAccount": "emp_neg", "accessScope": "研发网", "durationDays": 30, "reasonDetail": "负向"},
        "title": "VPN 权限申请 - 研发网访问-{run_id}",
        "negative_title": "VPN 权限申请缺少合规确认-{run_id}",
        "delivery_comment": "VPN 权限已开通并交付（执行人提交交付证据）",
    },
    "vm": {
        "label": "虚拟机申请",
        "search_keyword": "虚拟机",
        "catalog_name": "虚拟机申请验收",
        "catalog_category": "计算资源",
        "catalog_description": "研发测试虚拟机申请与交付（黄金路径验收）",
        "form_schema": {
            "version": 1,
            "fields": [
                {"key": "vmName", "label": "虚拟机名称", "type": "text", "required": True, "placeholder": "例如 dev-vm-01"},
                {"key": "cpuCores", "label": "CPU 核数", "type": "number", "required": True, "min": 1, "max": 64},
                {"key": "osImage", "label": "操作系统镜像", "type": "select", "required": True,
                 "options": ["Ubuntu 22.04", "Rocky Linux 9", "Debian 12"]},
                {"key": "envType", "label": "部署环境", "type": "select", "required": True,
                 "options": ["开发", "测试", "预发"]},
                {"key": "remark", "label": "用途备注", "type": "textarea", "required": True, "maxLength": 500},
            ],
        },
        "form_data": {
            "vmName": "vm_{run_id}",
            "cpuCores": 4,
            "osImage": "Ubuntu 22.04",
            "envType": "测试",
            "remark": "集成测试环境部署",
        },
        "negative_form_data": {"vmName": "vm_neg", "cpuCores": 4, "osImage": "Ubuntu 22.04", "envType": "测试", "remark": "负向"},
        "title": "虚拟机申请 - 测试环境-{run_id}",
        "negative_title": "虚拟机申请缺少合规确认-{run_id}",
        "delivery_comment": "测试虚拟机已创建并交付（执行人提交交付证据）",
    },
}

CURRENT_STEP = None
BASE_URL = "http://127.0.0.1"
NETWORK_TIMEOUT = 30.0


def set_current(step):
    global CURRENT_STEP
    CURRENT_STEP = step


def now_iso():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _short(value, limit=600):
    if value is None:
        return "-"
    if isinstance(value, bool):
        text = "true" if value else "false"
    elif isinstance(value, (int, float, str)):
        text = str(value)
    else:
        try:
            text = json.dumps(value, ensure_ascii=False, default=str)
        except Exception:
            text = str(value)
    if len(text) > limit:
        return text[:limit] + "...<truncated %d chars>" % len(text)
    return text


def redact(value):
    if isinstance(value, dict):
        out = {}
        for key, val in value.items():
            if str(key).lower() in SENSITIVE_KEYS:
                out[key] = "[REDACTED]"
            else:
                out[key] = redact(val)
        return out
    if isinstance(value, list):
        return [redact(item) for item in value]
    return value


def safe_request_headers(headers):
    out = {}
    for key, val in (headers or {}).items():
        if str(key).lower() in ("x-csrf-token", "authorization", "cookie"):
            out[key] = "[REDACTED]"
        else:
            out[key] = val
    return out


def append_call_record(method, path, headers, body, status, payload, elapsed_seconds, note=""):
    step = CURRENT_STEP
    if step is None:
        return
    step.calls.append({
        "note": note,
        "request": {
            "method": method,
            "url": BASE_URL.rstrip("/") + path,
            "headers": safe_request_headers(headers),
            "body": redact(body),
        },
        "http": status,
        "response": redact(payload),
        "elapsedMs": int(round(elapsed_seconds * 1000)),
    })


def success_code(payload):
    return isinstance(payload, dict) and payload.get("code") == 0


def data_of(payload):
    return payload.get("data") if isinstance(payload, dict) else None


def page_data(payload):
    data = data_of(payload)
    return data if isinstance(data, dict) else {}


def list_items(payload):
    data = data_of(payload)
    if isinstance(data, dict) and isinstance(data.get("items"), list):
        return data["items"]
    if isinstance(data, list):
        return data
    return []


def find_by_id(items, target_id):
    try:
        target = int(target_id)
    except (TypeError, ValueError):
        return None
    for item in items or []:
        if isinstance(item, dict):
            try:
                if int(item.get("id") or 0) == target:
                    return item
            except (TypeError, ValueError):
                continue
    return None


def retry_seconds(payload, headers):
    value = None
    data = data_of(payload)
    if isinstance(data, dict):
        value = data.get("retryAfterSeconds")
    if value is None:
        for key, val in (headers or {}).items():
            if key.lower() == "retry-after":
                value = val
                break
    try:
        seconds = float(value)
    except (TypeError, ValueError):
        return 2.0
    return max(1.0, min(seconds, 20.0))


def sql_literal(value):
    return "'" + str(value).replace("'", "''") + "'"


def poll_until(fetch, done, timeout_seconds, interval_seconds):
    attempts = 0
    deadline = time.monotonic() + max(1.0, float(timeout_seconds))
    result = None
    while True:
        attempts += 1
        result = fetch()
        if done(result):
            return result, attempts
        if time.monotonic() >= deadline:
            return result, attempts
        time.sleep(max(0.1, float(interval_seconds)))


class Step:
    def __init__(self, step_id, title, account=""):
        self.id = step_id
        self.title = title
        self.account = account
        self.tenant_id = 0
        self.tenant_code = ""
        self.calls = []
        self.primary = {}
        self.db = {"available": False, "before": None, "after": None, "note": "未启用数据库探针"}
        self.business_before = "未记录"
        self.business_after = "未记录"
        self.workflow_before = "未记录"
        self.workflow_after = "未记录"
        self.assertions = []
        self.frontend_expectation = "未设置"
        self.notes = []
        self.product_gaps = []
        self.blocked = False
        self.blocked_reason = ""
        self.not_run_reason = ""

    def set_business(self, before, after):
        self.business_before = before
        self.business_after = after

    def set_workflow(self, before, after):
        self.workflow_before = before
        self.workflow_after = after

    def add_note(self, text):
        self.notes.append(text)

    def add_gap(self, text):
        self.product_gaps.append(text)

    def assert_true(self, name, expected, actual, ok):
        self.assertions.append({
            "name": name,
            "expected": _short(expected),
            "actual": _short(actual),
            "result": "PASS" if ok else "FAIL",
        })

    def assert_eq(self, name, expected, actual):
        same = expected == actual
        self.assertions.append({
            "name": name,
            "expected": _short(expected),
            "actual": _short(actual),
            "result": "PASS" if same else "FAIL",
        })

    def assert_http(self, label, status, payload, expected_status=200, expected_code=0):
        self.assert_eq("%s HTTP 状态" % label, expected_status, status)
        if expected_code is not None:
            code = payload.get("code") if isinstance(payload, dict) else None
            self.assert_eq("%s 业务 code" % label, expected_code, code)

    def assert_not_run(self, name, expected, actual):
        self.assertions.append({
            "name": name,
            "expected": _short(expected),
            "actual": _short(actual),
            "result": "NOT_RUN",
        })

    def assert_blocked(self, name, expected, actual):
        self.assertions.append({
            "name": name,
            "expected": _short(expected),
            "actual": _short(actual),
            "result": "BLOCKED",
        })

    def skip_not_run(self, reason):
        self.not_run_reason = reason
        self.add_note(reason)
        self.assert_not_run("步骤未执行", "执行并断言", reason)

    def result(self):
        states = [a["result"] for a in self.assertions]
        if "FAIL" in states:
            return "FAIL"
        if "BLOCKED" in states or self.blocked:
            return "BLOCKED"
        if self.not_run_reason:
            return "NOT_RUN"
        if not states or all(s == "NOT_RUN" for s in states):
            return "NOT_RUN"
        return "PASS"

    def as_dict(self):
        return {
            "id": self.id,
            "title": self.title,
            "account": self.account,
            "tenantId": self.tenant_id,
            "tenantCode": self.tenant_code,
            "result": self.result(),
            "calls": self.calls,
            "primary": self.primary,
            "db": self.db,
            "businessState": {"before": self.business_before, "after": self.business_after},
            "workflowState": {"before": self.workflow_before, "after": self.workflow_after},
            "assertions": self.assertions,
            "frontendExpectation": self.frontend_expectation,
            "notes": self.notes,
            "productGaps": self.product_gaps,
            "blocked": self.blocked,
            "blockedReason": self.blocked_reason,
            "notRunReason": self.not_run_reason,
        }


class DBProbe:
    def __init__(self, dsn):
        self.dsn = dsn or ""
        self.psql = shutil.which("psql") or ""
        self.enabled = bool(self.dsn and self.psql)
        if not self.dsn:
            self.note = "未提供 --dsn / ITSM_ACCEPTANCE_DSN，数据库前后状态记 NOT_RUN"
        elif not self.psql:
            self.note = "未找到 psql 可执行文件，数据库前后状态记 NOT_RUN"
        else:
            self.note = "psql 可用（DSN 已脱敏，不写入报告）"

    def query(self, sql):
        if not self.enabled:
            return {"available": False, "rows": None, "error": None, "note": self.note}
        cmd = [self.psql, "-w", "-d", self.dsn, "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-c", sql]
        try:
            proc = subprocess.run(cmd, capture_output=True, text=True, timeout=25)
        except FileNotFoundError:
            return {"available": False, "rows": None, "error": None, "note": "psql 不可用"}
        except subprocess.TimeoutExpired:
            return {"available": True, "rows": None, "error": "psql 查询超时（25s）", "note": ""}
        if proc.returncode != 0:
            return {"available": True, "rows": None, "error": (proc.stderr or proc.stdout or "").strip()[:400], "note": ""}
        text = (proc.stdout or "").strip()
        try:
            rows = json.loads(text) if text else []
        except ValueError:
            return {"available": True, "rows": None, "error": "无法解析 psql JSON 输出：%s" % text[:200], "note": ""}
        return {"available": True, "rows": rows, "error": None, "note": ""}


def sql_catalog_by_id(tenant_id, catalog_id):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, tenant_id, name, category, service_type, status, is_active, "
        "requires_approval, form_schema, sort_order "
        "FROM service_catalogs WHERE id = %d AND tenant_id = %d) t;"
        % (int(catalog_id), int(tenant_id))
    )


def sql_catalog_by_name(tenant_id, name):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, tenant_id, name, category, service_type, status, is_active "
        "FROM service_catalogs WHERE tenant_id = %d AND name = %s) t;"
        % (int(tenant_id), sql_literal(name))
    )


def sql_chain_by_id(tenant_id, chain_id):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, tenant_id, name, entity_type, chain, status, created_by "
        "FROM approval_chains WHERE id = %d AND tenant_id = %d) t;"
        % (int(chain_id), int(tenant_id))
    )


def sql_request_by_id(tenant_id, request_id):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, tenant_id, catalog_id, requester_id, processor_id, status, "
        "current_level, total_levels, title, compliance_ack, data_classification, "
        "cost_center, approved_at, started_at, completed_at, version, deleted_at "
        "FROM service_requests WHERE id = %d AND tenant_id = %d) t;"
        % (int(request_id), int(tenant_id))
    )


def sql_request_by_title(tenant_id, title):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, tenant_id, catalog_id, requester_id, processor_id, status, title "
        "FROM service_requests WHERE tenant_id = %d AND title = %s AND deleted_at IS NULL) t;"
        % (int(tenant_id), sql_literal(title))
    )


def sql_approvals(tenant_id, request_id):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, level, step, status, approver_id, approver_name, action, comment, "
        "processed_at, node FROM service_request_approvals "
        "WHERE service_request_id = %d AND tenant_id = %d ORDER BY level, id) t;"
        % (int(request_id), int(tenant_id))
    )


def sql_instances(tenant_id, request_id):
    business_key = "service_request:%d" % int(request_id)
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, process_instance_id, business_key, process_definition_key, status, "
        "current_activity_id, variables, start_time, end_time "
        "FROM process_instances WHERE tenant_id = %d AND business_key = %s ORDER BY id) t;"
        % (int(tenant_id), sql_literal(business_key))
    )


def sql_tasks(tenant_id, request_id):
    business_key = "service_request:%d" % int(request_id)
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, task_id, task_definition_key, task_name, task_type, status, assignee, "
        "process_instance_id, task_variables->>'taskPurpose' AS task_purpose "
        "FROM process_tasks WHERE tenant_id = %d AND process_instance_id IN ("
        "SELECT id FROM process_instances WHERE tenant_id = %d AND business_key = %s"
        ") ORDER BY id) t;"
        % (int(tenant_id), int(tenant_id), sql_literal(business_key))
    )


def sql_provisioning_tasks(tenant_id, request_id):
    return (
        "SELECT COALESCE(json_agg(row_to_json(t)), '[]'::json) FROM ("
        "SELECT id, service_request_id, provider, resource_type, status "
        "FROM provisioning_tasks WHERE tenant_id = %d AND service_request_id = %d) t;"
        % (int(tenant_id), int(request_id))
    )


def db_rows(query_result):
    if isinstance(query_result, dict) and query_result.get("available") and isinstance(query_result.get("rows"), list):
        return query_result["rows"]
    return None


def db_check(step, name, query_result, evaluate):
    if isinstance(query_result, dict) and query_result.get("error"):
        step.assertions.append({
            "name": "%s（DB）" % name,
            "expected": "查询成功",
            "actual": _short("psql 错误：" + str(query_result["error"])),
            "result": "NOT_RUN",
        })
        return
    rows = db_rows(query_result)
    if rows is None:
        step.assertions.append({
            "name": "%s（DB）" % name,
            "expected": "数据库探针可用",
            "actual": "未启用或不可用",
            "result": "NOT_RUN",
        })
        return
    expected, actual, ok = evaluate(rows)
    step.assertions.append({
        "name": "%s（DB）" % name,
        "expected": _short(expected),
        "actual": _short(actual),
        "result": "PASS" if ok else "FAIL",
    })


class Account:
    def __init__(self, label, role_hint=""):
        self.label = label
        self.role_hint = role_hint
        self.username = ""
        self.password = ""
        self.user_id = 0
        self.role = ""
        self.tenant_id = 0
        self.tenant_code = ""
        self.name = ""
        self.logged_in = False
        self.last_error = ""
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))

    def display(self):
        parts = [self.username or self.label]
        if self.role:
            parts.append(self.role)
        if self.user_id:
            parts.append("userId=%d" % self.user_id)
        if self.tenant_id:
            parts.append("tenantId=%d" % self.tenant_id)
        return " / ".join(parts)

    def summary(self):
        return {
            "label": self.label,
            "username": self.username,
            "userId": self.user_id,
            "role": self.role,
            "tenantId": self.tenant_id,
            "tenantCode": self.tenant_code,
            "name": self.name,
        }

    def _send(self, method, path, data, headers):
        url = BASE_URL.rstrip("/") + path
        req = urllib.request.Request(url, data=data, headers=headers or {}, method=method)
        start = time.monotonic()
        try:
            with self.opener.open(req, timeout=NETWORK_TIMEOUT) as resp:
                status = resp.status
                raw = resp.read().decode("utf-8", "replace")
                resp_headers = {k: v for k, v in resp.headers.items()}
        except urllib.error.HTTPError as exc:
            status = exc.code
            try:
                raw = exc.read().decode("utf-8", "replace")
            except Exception:
                raw = ""
            resp_headers = {k: v for k, v in (exc.headers or {}).items()}
        except (urllib.error.URLError, socket.timeout, TimeoutError, OSError) as exc:
            return 0, {"error": "network error: %s" % str(exc)[:300]}, time.monotonic() - start, {}
        elapsed = time.monotonic() - start
        payload = {}
        if raw:
            try:
                payload = json.loads(raw)
            except ValueError:
                payload = {"raw": raw[:500]}
        return status, payload, elapsed, resp_headers

    def fetch_csrf(self):
        status, payload, _, _ = self._send(
            "GET", API + "/csrf-token", None, {"Accept": "application/json"}
        )
        data = data_of(payload)
        if status == 200 and success_code(payload) and isinstance(data, dict):
            return str(data.get("csrfToken") or "")
        return ""

    def call(self, method, path, body=None, headers=None, csrf=False, retry_429=False, record=True, note=""):
        method = method.upper()
        request_headers = {"Accept": "application/json"}
        if headers:
            request_headers.update(headers)
        data = None
        if body is not None:
            data = json.dumps(body, ensure_ascii=False).encode("utf-8")
            request_headers.setdefault("Content-Type", "application/json")
        if csrf or (method in WRITE_METHODS and self.logged_in):
            token = self.fetch_csrf()
            if token:
                request_headers["X-CSRF-Token"] = token
        status = 0
        payload = {}
        elapsed = 0.0
        attempts = 0
        while True:
            attempts += 1
            status, payload, elapsed, resp_headers = self._send(method, path, data, request_headers)
            if status == 429 and retry_429 and attempts <= 4:
                time.sleep(retry_seconds(payload, resp_headers))
                continue
            break
        if record:
            suffix = "（限流重试 %d 次）" % attempts if attempts > 1 else ""
            append_call_record(method, path, request_headers, body, status, payload, elapsed, note=note + suffix)
        return status, payload, elapsed

    def login(self, username, password, tenant_code="", label="", record=True):
        body = {"username": username, "password": password}
        if tenant_code:
            body["tenantCode"] = tenant_code
        status, payload, _ = self.call(
            "POST", API + "/auth/login", body, csrf=False, retry_429=True,
            record=record, note="登录 %s" % (label or username),
        )
        data = data_of(payload)
        user = data.get("user") if isinstance(data, dict) else None
        self.password = password
        if status == 200 and success_code(payload) and isinstance(user, dict) and user.get("id"):
            self.logged_in = True
            self.username = str(user.get("username") or username)
            self.user_id = int(user.get("id") or 0)
            self.role = str(user.get("role") or "")
            self.tenant_id = int(user.get("tenantId") or 0)
            self.name = str(user.get("name") or "")
            self.tenant_code = tenant_code
            return True, user
        code = payload.get("code") if isinstance(payload, dict) else None
        self.last_error = "HTTP %s code=%s" % (status, code)
        return False, None


class State:
    def __init__(self, args, admin_password, db):
        self.args = args
        self.admin_password = admin_password
        self.db = db
        self.run_id = "%s-%s" % (datetime.now().strftime("%Y%m%d%H%M%S"), uuid.uuid4().hex[:6])
        self.ready = False
        self.admin = Account("admin", "admin")
        self.employee = None
        self.approver = None
        self.desk = None
        self.executor = None
        self.accounts = []
        self.user_password = "Vpn!Acc%s9x" % self.run_id[-6:]
        self.role_ids = {}
        self.scenario = getattr(args, "scenario", "vpn")
        self.cfg = SCENARIOS[self.scenario]
        self.catalog_name = "%s-%s" % (self.cfg["catalog_name"], self.run_id)
        self.catalog_category = self.cfg["catalog_category"]
        self.catalog_id = 0
        self.chain_id = 0
        self.sr_id = 0
        self.request_key = ""
        self.work_task = None
        self.approval_task = None
        self.not_run = []


def account_display(account):
    return account.display() if account is not None else "未创建"


def begin_step(step_id, title, state, account=""):
    step = Step(step_id, title, account)
    set_current(step)
    if state.admin is not None and state.admin.logged_in:
        step.tenant_id = state.admin.tenant_id
        step.tenant_code = state.admin.tenant_code or state.args.tenant_code or "default"
    return step


def step_s00(state):
    step = begin_step("S00", "平台与账号准备：管理员登录、会话、未认证拒绝、角色表与四类业务账号", state, "admin")
    admin = state.admin
    ok, user = admin.login(
        state.args.admin_username, state.admin_password, state.args.tenant_code, label="管理员"
    )
    step.account = account_display(admin)
    step.primary = {"admin": admin.summary()}
    step.assert_true("管理员登录成功", "HTTP 200 + data.user.id > 0", {"ok": ok, "userId": admin.user_id}, ok and admin.user_id > 0)
    if not ok:
        step.add_note("管理员登录失败：%s（请检查 --env-file ADMIN_PASSWORD 与 --base）" % admin.last_error)
        step.skip_not_run("管理员登录未成功，后续步骤无法执行")
        return step
    step.tenant_id = admin.tenant_id
    step.tenant_code = admin.tenant_code or state.args.tenant_code or "default"
    step.assert_true("管理员角色有效", "admin/super_admin/sysadmin 之一", admin.role, admin.role in ("admin", "super_admin", "sysadmin"))

    status, payload, _ = admin.call("GET", API + "/auth/session", note="读取当前会话")
    step.assert_http("GET /auth/session", status, payload)
    sdata = data_of(payload)
    suser = sdata.get("user") if isinstance(sdata, dict) else None
    step.assert_true(
        "会话用户与登录身份一致",
        {"userId": admin.user_id, "username": admin.username},
        {"userId": suser.get("id") if isinstance(suser, dict) else None, "username": suser.get("username") if isinstance(suser, dict) else None},
        isinstance(suser, dict) and int(suser.get("id") or 0) == admin.user_id and str(suser.get("username") or "") == admin.username,
    )

    anon = Account("未认证访问", "anonymous")
    astatus, apayload, _ = anon.call("GET", API + "/service-requests/me", note="未认证访问受保护接口")
    step.assert_eq("未认证访问 /service-requests/me 被拒绝", 401, astatus)

    required_roles = ("end_user", "manager", "agent", "technician")
    roles_deadline = time.monotonic() + min(15.0, float(state.args.poll_timeout))
    role_map = {}
    roles_status = 0
    roles_payload = {}
    roles_elapsed = 0.0
    roles_attempts = 0
    while True:
        roles_attempts += 1
        roles_status, roles_payload, roles_elapsed = admin.call(
            "GET", API + "/roles?page=1&pageSize=100", record=False
        )
        role_map = {}
        for item in list_items(roles_payload):
            if isinstance(item, dict) and item.get("code"):
                role_map[str(item["code"])] = item
        if all(code in role_map for code in required_roles) or time.monotonic() >= roles_deadline:
            break
        time.sleep(1.0)
    append_call_record(
        "GET", API + "/roles?page=1&pageSize=100", {"Accept": "application/json"}, None,
        roles_status, roles_payload, roles_elapsed,
        note="读取角色表（轮询 %d 次，等待异步租户角色基线）" % roles_attempts,
    )
    step.assert_eq("GET /roles HTTP 状态", 200, roles_status)
    step.assert_eq("GET /roles 业务 code", 0, roles_payload.get("code") if isinstance(roles_payload, dict) else None)
    missing_roles = [code for code in required_roles if code not in role_map]
    step.assert_eq("角色表包含验收所需角色", [], missing_roles)
    if missing_roles:
        step.skip_not_run("角色表缺少 %s，无法创建业务账号" % ",".join(missing_roles))
        return step

    specs = [
        ("employee", "vpn_emp", "end_user", "VPN 验收员工", "研发部"),
        ("approver", "vpn_apr", "manager", "VPN 验收审批人", "研发管理部"),
        ("desk", "vpn_desk", "agent", "VPN 验收服务台", "IT 服务台"),
        ("executor", "vpn_exec", "technician", "VPN 验收执行人", "基础设施运维部"),
    ]
    created_accounts = {}
    for attr, prefix, role_code, display_name, department in specs:
        username = "%s_%s" % (prefix, state.run_id)
        account = Account("%s:%s" % (role_code, username), role_code)
        body = {
            "username": username,
            "email": "%s@acceptance.invalid" % username,
            "name": display_name,
            "department": department,
            "password": state.user_password,
            "role": role_code,
            "roleIds": [role_map[role_code].get("id")],
        }
        cstatus, cpayload, _ = admin.call(
            "POST", API + "/users", body, csrf=True,
            note="创建验收账号 %s（%s）" % (username, role_code),
        )
        cdata = data_of(cpayload)
        created_id = int(cdata.get("id") or 0) if isinstance(cdata, dict) else 0
        step.assert_http("创建 %s 账号" % role_code, cstatus, cpayload)
        step.assert_true(
            "创建 %s 账号字段" % role_code,
            {"role": role_code, "tenantId": admin.tenant_id, "id>0": True},
            {
                "role": cdata.get("role") if isinstance(cdata, dict) else None,
                "tenantId": cdata.get("tenantId") if isinstance(cdata, dict) else None,
                "id": created_id,
            },
            isinstance(cdata, dict) and cdata.get("role") == role_code
            and int(cdata.get("tenantId") or 0) == admin.tenant_id and created_id > 0,
        )
        if cstatus != 200 or not success_code(cpayload) or created_id <= 0:
            continue
        lok, _ = account.login(username, state.user_password, tenant_code=state.args.tenant_code, label="%s 账号" % role_code)
        step.assert_true(
            "%s 账号登录" % role_code,
            {"ok": True, "role": role_code},
            {"ok": lok, "role": account.role, "error": account.last_error},
            lok and account.role == role_code,
        )
        if lok:
            if account.tenant_id == 0:
                account.tenant_id = admin.tenant_id
            setattr(state, attr, account)
            created_accounts[attr] = account
            state.accounts.append(account)
    state.admin = admin
    state.role_ids = {code: role_map[code].get("id") for code in role_map}
    state.ready = len(created_accounts) == len(specs) and all(
        getattr(state, attr) is not None and getattr(state, attr).logged_in for attr, _, _, _, _ in specs
    )
    step.primary["accounts"] = [acc.summary() for acc in state.accounts]
    step.assert_true("四类业务账号全部就绪", True, state.ready, state.ready)
    step.db = {
        "available": state.db.enabled,
        "before": None,
        "after": None,
        "note": state.db.note if not state.db.enabled else "账号创建前无专用快照；后续步骤按自建资源 ID 记录数据库前后状态",
    }
    step.set_business("租户无本次验收账号", "4 个验收账号已创建并登录（员工/审批人/服务台/执行人）")
    step.set_workflow("无流程实例", "无流程实例")
    step.frontend_expectation = "管理员可登录并管理用户；员工、审批人、服务台、执行人分别以独立账号登录各自工作台，等待后续步骤验证展示。"
    step.add_note("账号密码仅在脚本内存中使用，不写入 JSON/MD 报告；请求体中的 password 字段已脱敏。")
    return step


def step_s01(state):
    step = begin_step("S01", "管理员创建禁用草稿服务目录（%s）" % state.cfg["label"], state, account_display(state.admin))
    if not state.ready:
        step.skip_not_run("S00 账号准备未完成")
        return step
    admin = state.admin
    db_before = state.db.query(sql_catalog_by_name(admin.tenant_id, state.catalog_name)) if state.db.enabled else None
    body = {
        "name": state.catalog_name,
        "category": state.catalog_category,
        "description": state.cfg["catalog_description"],
        "serviceType": "custom",
        "deliveryTime": "1",
        "unit": "次",
        "requiresApproval": True,
        "approvalLevel": 1,
        "approvers": [state.approver.user_id],
        "status": "disabled",
        "sortOrder": 0,
    }
    status, payload, _ = admin.call("POST", API + "/service-catalogs", body, csrf=True, note="创建草稿服务目录")
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    step.assert_http("创建服务目录", status, payload)
    cat_id = int(data.get("id") or 0)
    state.catalog_id = cat_id
    step.primary["catalogId"] = cat_id
    step.assert_true("服务目录返回 ID", "id > 0", cat_id, cat_id > 0)
    step.assert_eq("草稿状态保持 disabled", "disabled", data.get("status"))
    step.assert_eq("草稿 isActive=false", False, data.get("isActive"))
    step.assert_eq("服务目录分类", state.catalog_category, data.get("category"))
    step.assert_eq("服务目录 serviceType=custom", "custom", data.get("serviceType"))
    step.assert_eq("服务目录 requiresApproval=true", True, data.get("requiresApproval"))
    step.assert_eq("服务目录 deliveryTime=1", "1", data.get("deliveryTime"))
    step.assert_true("草稿未配置 formSchema", "formSchema 缺省/为空", data.get("formSchema"), not data.get("formSchema"))

    sstatus, spayload, _ = admin.call("GET", API + "/service-catalogs/stats", note="读取服务目录统计分类")
    step.assert_http("GET /service-catalogs/stats", sstatus, spayload)
    stats = data_of(spayload) if isinstance(data_of(spayload), dict) else {}
    cats = stats.get("categories") if isinstance(stats.get("categories"), dict) else {}
    step.assert_true(
        "统计分类包含自建分类",
        "categories[%s] >= 1" % state.catalog_category,
        {"categoryCount": cats.get(state.catalog_category), "totalServices": stats.get("totalServices")},
        int(cats.get(state.catalog_category) or 0) >= 1,
    )

    if state.employee is not None:
        qs = urllib.parse.urlencode({"q": state.catalog_name, "page": 1, "pageSize": 20})
        estatus, epayload, _ = state.employee.call("GET", API + "/service-catalogs/search?" + qs, note="员工搜索草稿（反向断言）")
        step.assert_http("员工搜索草稿目录", estatus, epayload, expected_code=None)
        eitems = list_items(epayload)
        step.assert_true(
            "草稿目录员工搜索不可见",
            "items 不含 catalogId=%d" % cat_id,
            [it.get("id") for it in eitems if isinstance(it, dict)],
            find_by_id(eitems, cat_id) is None,
        )

    db_after = state.db.query(sql_catalog_by_id(admin.tenant_id, cat_id)) if state.db.enabled and cat_id > 0 else None
    step.db = {
        "available": state.db.enabled,
        "before": db_before,
        "after": db_after,
        "note": state.db.note if not state.db.enabled else "创建前后按 (tenant_id, name) / id 查询 service_catalogs",
    }
    db_check(
        step, "目录创建落库为 disabled",
        db_after,
        lambda rows: (
            {"count": 1, "status": "disabled", "is_active": False},
            {"count": len(rows), "status": rows[0].get("status") if rows else None, "is_active": rows[0].get("is_active") if rows else None},
            bool(rows) and rows[0].get("status") == "disabled" and rows[0].get("is_active") is False,
        ),
    )
    step.set_business("租户内无该验收服务目录", "服务目录创建为 disabled 草稿（未发布，员工不可见）")
    step.set_workflow("未创建流程实例", "未创建流程实例")
    step.frontend_expectation = "管理员『服务目录』管理页可见该禁用草稿；员工侧服务目录门户与搜索不展示草稿。"
    step.add_gap("服务分类（category）是服务目录上的自由文本字段，无独立分类实体/分类 API；分类 tab 与统计由目录记录派生，改名/合并分类需批量改目录。")
    step.add_note("草稿创建时同时传入 approvers=[approver.userId] 作为兼容字段；实际审批人由 S03 审批链与 S06 审批记录 node 决定。")
    return step


def step_s02(state):
    step = begin_step("S02", "管理员配置申请表单 formSchema 并回读验证", state, account_display(state.admin))
    if not state.ready or state.catalog_id <= 0:
        step.skip_not_run("S01 服务目录未创建")
        return step
    admin = state.admin
    schema = state.cfg["form_schema"]
    status, payload, _ = admin.call(
        "PUT", API + "/service-catalogs/%d" % state.catalog_id,
        {"formSchema": schema}, csrf=True, note="更新服务目录 formSchema",
    )
    step.assert_http("PUT 服务目录 formSchema", status, payload)
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    step.assert_eq("更新响应回传 formSchema", schema, data.get("formSchema"))
    step.assert_eq("更新未改变目录状态（仍 disabled）", "disabled", data.get("status"))

    gstatus, gpayload, _ = admin.call(
        "GET", API + "/service-catalogs/%d" % state.catalog_id, note="回读服务目录 formSchema"
    )
    step.assert_http("GET 服务目录详情", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    step.assert_eq("回读 formSchema 与写入一致", schema, gdata.get("formSchema"))
    step.assert_eq("回读 serviceType 保持 custom", "custom", gdata.get("serviceType"))
    step.assert_eq("回读 name 保持", state.catalog_name, gdata.get("name"))

    db_after = state.db.query(sql_catalog_by_id(admin.tenant_id, state.catalog_id)) if state.db.enabled else None
    step.db = {
        "available": state.db.enabled, "before": None, "after": db_after,
        "note": state.db.note if not state.db.enabled else "查询 form_schema JSONB 列",
    }
    db_check(
        step, "form_schema 落库",
        db_after,
        lambda rows: (
            "form_schema.version == 1 且 fields 数量 == %d" % len(state.cfg["form_schema"]["fields"]),
            {"version": (rows[0].get("form_schema") or {}).get("version") if rows else None,
             "fields": len((rows[0].get("form_schema") or {}).get("fields") or []) if rows else None},
            bool(rows) and isinstance(rows[0].get("form_schema"), dict)
            and (rows[0].get("form_schema") or {}).get("version") == 1
            and len((rows[0].get("form_schema") or {}).get("fields") or []) == len(state.cfg["form_schema"]["fields"]),
        ),
    )
    step.set_business("草稿目录无 formSchema", "草稿目录已持久化申请表单定义（%d 字段）" % len(state.cfg["form_schema"]["fields"]))
    step.set_workflow("未创建流程实例", "未创建流程实例")
    step.frontend_expectation = "管理员服务目录配置页可编辑 formSchema；员工申请页按 schema 渲染文本/数字/选项/日期/多行文本及必填校验。"
    step.add_note("P1-A 已由 #502 闭合：管理员页可可视化配置 version=1 formSchema，员工申请页按 schema 渲染，后端执行一致校验。")
    step.add_note("本步仅验证 formSchema 的 API 读写与持久化契约，不修改前端产品代码。")
    return step


def step_s03(state):
    step = begin_step("S03", "管理员配置 1 级 service_request 审批链（显式审批人）", state, account_display(state.admin))
    if not state.ready:
        step.skip_not_run("S00 账号准备未完成")
        return step
    admin = state.admin
    body = {
        "name": "VPN 权限申请验收审批链-%s" % state.run_id,
        "description": "黄金路径验收：service_request 1 级审批，显式指定审批人",
        "entityType": "service_request",
        "status": "active",
        "chain": [{
            "level": 1,
            "approverId": state.approver.user_id,
            "role": "manager",
            "name": "部门经理审批",
            "isRequired": True,
            "approvalType": "serial",
            "threshold": 1,
            "fallbackAction": "block",
        }],
    }
    status, payload, _ = admin.call("POST", API + "/approval-chains", body, csrf=True, note="创建 service_request 审批链")
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    chain_id = int(data.get("id") or 0)
    state.chain_id = chain_id
    step.primary["approvalChainId"] = chain_id
    step.assert_http("创建审批链", status, payload)
    step.assert_true("审批链返回 ID", "id > 0", chain_id, chain_id > 0)
    step.assert_eq("审批链状态 active", "active", data.get("status"))
    step.assert_eq("审批链 entityType", "service_request", data.get("entityType"))
    chain = data.get("chain") if isinstance(data.get("chain"), list) else []
    first = chain[0] if chain and isinstance(chain[0], dict) else {}
    step.assert_true(
        "审批链第 1 级显式审批人正确",
        {"levels": 1, "approverId": state.approver.user_id},
        {"levels": len(chain), "approverId": first.get("approverId")},
        len(chain) == 1 and int(first.get("approverId") or 0) == state.approver.user_id,
    )

    gstatus, gpayload, _ = admin.call("GET", API + "/approval-chains/%d" % chain_id, note="回读审批链")
    step.assert_http("GET 审批链详情", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    step.assert_eq("回读审批链 ID", chain_id, gdata.get("id"))
    step.assert_eq("回读审批链状态", "active", gdata.get("status"))

    db_after = state.db.query(sql_chain_by_id(admin.tenant_id, chain_id)) if state.db.enabled and chain_id > 0 else None
    step.db = {
        "available": state.db.enabled, "before": None, "after": db_after,
        "note": state.db.note if not state.db.enabled else "按 id/tenant_id 查询 approval_chains",
    }
    db_check(
        step, "审批链落库 active",
        db_after,
        lambda rows: (
            {"count": 1, "status": "active", "entity_type": "service_request"},
            {"count": len(rows), "status": rows[0].get("status") if rows else None, "entity_type": rows[0].get("entity_type") if rows else None},
            bool(rows) and rows[0].get("status") == "active" and rows[0].get("entity_type") == "service_request",
        ),
    )
    step.set_business("无本次验收审批链", "active 1 级 service_request 审批链（显式审批人=approver）")
    step.set_workflow("审批链配置阶段，无流程实例", "审批链配置阶段，无流程实例")
    step.frontend_expectation = "管理员审批链配置页可见该 1 级审批链及显式审批人；服务目录详情页无『关联审批流程』字段（缺口）。"
    step.add_gap("服务目录无目录级审批链绑定：租户内最新的 active service_request 审批链对所有服务请求生效，无法按服务项目独立选择审批流程；本脚本依靠新建链 created_at 最新来命中。")
    step.add_note("审批链步骤保存字段为 approverId/role；求值时显式 approverId 优先（解析为同租户 active 用户），role 仅作兼容字段保留。")
    return step


def step_s04(state):
    step = begin_step("S04", "管理员发布服务目录（disabled → enabled）", state, account_display(state.admin))
    if not state.ready or state.catalog_id <= 0:
        step.skip_not_run("S01/S02 服务目录未就绪")
        return step
    admin = state.admin
    db_before = state.db.query(sql_catalog_by_id(admin.tenant_id, state.catalog_id)) if state.db.enabled else None
    status, payload, _ = admin.call(
        "PUT", API + "/service-catalogs/%d" % state.catalog_id,
        {"status": "enabled"}, csrf=True, note="发布服务目录",
    )
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    step.assert_http("PUT 发布服务目录", status, payload)
    step.assert_eq("发布响应 status=enabled", "enabled", data.get("status"))
    step.assert_eq("发布响应 isActive=true", True, data.get("isActive"))
    step.assert_eq("发布后 formSchema 保留", len(state.cfg["form_schema"]["fields"]), len(((data.get("formSchema") or {}).get("fields")) or []))
    step.assert_eq("发布后 serviceType 保持 custom", "custom", data.get("serviceType"))

    gstatus, gpayload, _ = admin.call("GET", API + "/service-catalogs/%d" % state.catalog_id, note="回读已发布服务目录")
    step.assert_http("GET 已发布服务目录", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    step.assert_eq("回读 status=enabled", "enabled", gdata.get("status"))
    step.assert_eq("回读 isActive=true", True, gdata.get("isActive"))
    step.assert_eq("回读 requiresApproval=true", True, gdata.get("requiresApproval"))
    step.assert_eq("回读分类", state.catalog_category, gdata.get("category"))
    step.assert_eq("回读 formSchema 完整", len(state.cfg["form_schema"]["fields"]), len(((gdata.get("formSchema") or {}).get("fields")) or []))

    db_after = state.db.query(sql_catalog_by_id(admin.tenant_id, state.catalog_id)) if state.db.enabled else None
    step.db = {
        "available": state.db.enabled, "before": db_before, "after": db_after,
        "note": state.db.note if not state.db.enabled else "发布前后查询 service_catalogs.status/is_active",
    }
    db_check(
        step, "目录发布落库 enabled",
        db_after,
        lambda rows: (
            {"status": "enabled", "is_active": True},
            {"status": rows[0].get("status") if rows else None, "is_active": rows[0].get("is_active") if rows else None},
            bool(rows) and rows[0].get("status") == "enabled" and rows[0].get("is_active") is True,
        ),
    )
    step.set_business("disabled 草稿（未发布）", "enabled 已发布（员工可见）")
    step.set_workflow("未创建流程实例", "未创建流程实例")
    step.frontend_expectation = "员工服务目录门户分类 tab『网络与访问』展示『%s』卡片，状态为可申请。" % state.catalog_name
    return step


def step_s05(state):
    step = begin_step("S05", "普通员工检索并查看已发布服务（搜索 + 详情）", state, account_display(state.employee))
    if not state.ready or state.catalog_id <= 0:
        step.skip_not_run("S04 服务目录未发布")
        return step
    employee = state.employee
    qs = urllib.parse.urlencode({
        "q": state.cfg["search_keyword"], "category": state.catalog_category, "page": 1, "pageSize": 20,
    })
    status, payload, _ = employee.call("GET", API + "/service-catalogs/search?" + qs, note="员工搜索服务目录")
    step.assert_http("GET /service-catalogs/search", status, payload)
    data = page_data(payload)
    step.assert_eq("搜索响应分页五键完整", sorted(PAGE_KEYS), sorted(data.keys()))
    items = data.get("items") if isinstance(data.get("items"), list) else []
    found = find_by_id(items, state.catalog_id)
    step.assert_true("搜索结果包含自建服务", "catalogId=%d" % state.catalog_id, [it.get("id") for it in items if isinstance(it, dict)], found is not None)
    step.assert_true(
        "搜索结果只返回已启用服务",
        "全部 status == enabled",
        [it.get("status") for it in items if isinstance(it, dict)],
        all(isinstance(it, dict) and it.get("status") == "enabled" for it in items),
    )
    if found:
        step.assert_eq("搜索项 name", state.catalog_name, found.get("name"))
        step.assert_eq("搜索项 category", state.catalog_category, found.get("category"))
        step.assert_eq("搜索项 serviceType", "custom", found.get("serviceType"))
        step.assert_eq("搜索项 requiresApproval", True, found.get("requiresApproval"))
        step.assert_eq("搜索项 formSchema.version", 1, (found.get("formSchema") or {}).get("version"))
        step.primary["searchItem"] = {
            "id": found.get("id"), "name": found.get("name"), "category": found.get("category"),
            "serviceType": found.get("serviceType"), "requiresApproval": found.get("requiresApproval"),
        }

    dstatus, dpayload, _ = employee.call("GET", API + "/service-catalogs/%d" % state.catalog_id, note="员工查看服务目录详情")
    step.assert_http("GET /service-catalogs/{id}", dstatus, dpayload)
    ddata = data_of(dpayload) if isinstance(data_of(dpayload), dict) else {}
    step.assert_eq("详情 id", state.catalog_id, ddata.get("id"))
    step.assert_eq("详情 status", "enabled", ddata.get("status"))
    step.assert_eq("详情 serviceType", "custom", ddata.get("serviceType"))
    step.assert_eq("详情 formSchema.version", 1, (ddata.get("formSchema") or {}).get("version"))
    step.assert_eq("详情 formSchema.fields 数量", len(state.cfg["form_schema"]["fields"]), len(((ddata.get("formSchema") or {}).get("fields")) or []))
    step.set_business("已发布目录", "员工可检索并查看服务详情")
    step.set_workflow("无流程实例", "无流程实例")
    step.frontend_expectation = "员工服务目录页分类 tab 展示服务卡片，点击进入详情/申请页；申请页按 formSchema 渲染 %d 个配置字段。" % len(state.cfg["form_schema"]["fields"])
    return step


def fetch_instances(account, business_key, page_size=20):
    path = API + "/bpmn/process-instances?" + urllib.parse.urlencode(
        {"businessKey": business_key, "page": 1, "pageSize": page_size}
    )
    status, payload, elapsed = account.call("GET", path, record=False)
    return {"path": path, "status": status, "payload": payload, "elapsed": elapsed, "items": list_items(payload)}


def record_poll(obs, note):
    append_call_record(
        "GET", obs["path"], {"Accept": "application/json"}, None,
        obs["status"], obs["payload"], obs["elapsed"], note=note,
    )


def fetch_instance_tasks(account, instance_ref):
    path = API + "/bpmn/process-instances/%s/tasks?%s" % (
        urllib.parse.quote(str(instance_ref), safe=""), urllib.parse.urlencode({"page": 1, "pageSize": 50})
    )
    status, payload, elapsed = account.call("GET", path, record=False)
    return {"path": path, "status": status, "payload": payload, "elapsed": elapsed, "items": list_items(payload)}


def fetch_pending_approvals(account):
    path = API + "/service-requests/approvals/pending?page=1&pageSize=20"
    status, payload, elapsed = account.call("GET", path, record=False)
    return {"path": path, "status": status, "payload": payload, "elapsed": elapsed, "items": list_items(payload)}


def step_s06(state):
    step = begin_step("S06", "普通员工提交%s（负向/幂等/伪造身份/BPMN/待办富化）" % state.cfg["label"], state, account_display(state.employee))
    if not state.ready or state.catalog_id <= 0:
        step.skip_not_run("S05 服务目录未就绪")
        return step
    admin = state.admin
    employee = state.employee
    approver = state.approver
    desk = state.desk
    tenant_id = admin.tenant_id
    expire_iso = (datetime.now(timezone.utc) + timedelta(days=30)).strftime("%Y-%m-%dT%H:%M:%SZ")
    neg_title = state.cfg["negative_title"].format(run_id=state.run_id)
    neg_body = {
        "catalogId": state.catalog_id,
        "title": neg_title,
        "reason": "缺少 complianceAck 的负向用例",
        "formData": state.cfg["negative_form_data"],
        "costCenter": "IT-ACCEPTANCE",
        "dataClassification": "internal",
        "needsPublicIp": False,
        "sourceIpWhitelist": [],
        "expireAt": expire_iso,
        "complianceAck": False,
    }
    nstatus, npayload, _ = employee.call("POST", API + "/service-requests", neg_body, csrf=True, note="负向：缺少合规确认")
    step.assert_eq("缺少 complianceAck 返回 HTTP 400", 400, nstatus)
    step.assert_eq(
        "缺少合规确认业务 code=1001",
        1001, npayload.get("code") if isinstance(npayload, dict) else None,
    )
    mstatus, mpayload, _ = employee.call(
        "GET", API + "/service-requests/me?page=1&pageSize=50", note="负向提交后检查我的请求无残留"
    )
    step.assert_http("GET /service-requests/me（负向检查）", mstatus, mpayload, expected_code=None)
    residual = [it for it in list_items(mpayload) if isinstance(it, dict) and it.get("title") == neg_title]
    step.assert_eq("负向提交未落库", [], residual)

    title = state.cfg["title"].format(run_id=state.run_id)
    state.request_key = str(uuid.uuid4())
    main_body = {
        "catalogId": state.catalog_id,
        "title": title,
        "reason": "远程研发需要访问内网代码仓库与测试环境",
        "formData": {k: (v.format(run_id=state.run_id) if isinstance(v, str) else v) for k, v in state.cfg["form_data"].items()},
        "costCenter": "IT-ACCEPTANCE",
        "dataClassification": "internal",
        "needsPublicIp": False,
        "sourceIpWhitelist": [],
        "expireAt": expire_iso,
        "complianceAck": True,
        "requestId": state.request_key,
        "requesterId": 999999,
        "tenantId": 999999,
    }
    db_before = state.db.query(sql_request_by_title(tenant_id, title)) if state.db.enabled else None
    status, payload, _ = employee.call(
        "POST", API + "/service-requests", main_body, headers={"X-Tenant-ID": "999999"},
        csrf=True, note="员工提交%s（附伪造 requesterId/tenantId 与 X-Tenant-ID）" % state.cfg["label"],
    )
    step.assert_http("POST /service-requests", status, payload)
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    sr_id = int(data.get("id") or 0)
    state.sr_id = sr_id
    step.primary["serviceRequestId"] = sr_id
    step.primary["businessKey"] = "service_request:%d" % sr_id if sr_id > 0 else ""
    step.assert_true("服务请求返回 ID", "id > 0", sr_id, sr_id > 0)
    step.assert_eq("catalogId 与自建目录一致", state.catalog_id, data.get("catalogId"))
    step.assert_eq("requesterId 取认证上下文（忽略伪造 999999）", employee.user_id, data.get("requesterId"))
    step.assert_eq("初始状态 submitted", "submitted", data.get("status"))
    step.assert_eq("初始 currentLevel=1", 1, data.get("currentLevel"))
    step.assert_eq("初始 totalLevels=1", 1, data.get("totalLevels"))
    step.assert_eq("标题落库", title, data.get("title"))
    approvals = data.get("approvals") if isinstance(data.get("approvals"), list) else []
    step.assert_true(
        "生成 1 条 level=1 pending 审批记录",
        {"length": 1, "level": 1, "status": "pending"},
        {"length": len(approvals), "level": approvals[0].get("level") if approvals else None,
         "status": approvals[0].get("status") if approvals else None},
        len(approvals) == 1 and approvals[0].get("level") == 1 and approvals[0].get("status") == "pending",
    )
    if sr_id <= 0:
        step.skip_not_run("服务请求未创建，后续实例/待办断言无法执行")
        return step

    istatus, ipayload, _ = employee.call(
        "POST", API + "/service-requests", main_body, headers={"X-Tenant-ID": "999999"},
        csrf=True, note="同 requestId 重复提交幂等校验",
    )
    idata = data_of(ipayload) if isinstance(data_of(ipayload), dict) else {}
    step.assert_http("重复提交（幂等）", istatus, ipayload)
    step.assert_eq("重复提交返回同一服务请求 ID", sr_id, idata.get("id"))

    gstatus, gpayload, _ = employee.call("GET", API + "/service-requests/%d" % sr_id, note="员工查看自己提交的服务请求详情")
    step.assert_http("GET /service-requests/{id}（员工）", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    requester = gdata.get("requester") if isinstance(gdata.get("requester"), dict) else {}
    catalog = gdata.get("catalog") if isinstance(gdata.get("catalog"), dict) else {}
    step.assert_eq("详情 requester 字段集合（最小必要信息）", ["email", "id", "name", "role", "username"], sorted(requester.keys()))
    step.assert_true(
        "详情 requester 为当前员工",
        {"id": employee.user_id, "name": employee.name, "username": employee.username},
        {"id": requester.get("id"), "name": requester.get("name"), "username": requester.get("username")},
        int(requester.get("id") or 0) == employee.user_id and requester.get("name") == employee.name and requester.get("username") == employee.username,
    )
    step.assert_eq("详情 catalog.id", state.catalog_id, catalog.get("id"))
    step.assert_eq("详情 catalog.name", state.catalog_name, catalog.get("name"))
    step.assert_eq("详情 canApprove=false（员工非审批人）", False, gdata.get("canApprove"))
    step.assert_true("详情 manualDeliveryTarget 不向员工下发", "缺省/空", gdata.get("manualDeliveryTarget"), not gdata.get("manualDeliveryTarget"))
    step.assert_true(
        "详情包含申请表单数据",
        {k: (v.format(run_id=state.run_id) if isinstance(v, str) else v) for k, v in state.cfg["form_data"].items()},
        gdata.get("formData"),
        isinstance(gdata.get("formData"), dict)
        and all(
            str(gdata["formData"].get(k)) == str(v.format(run_id=state.run_id) if isinstance(v, str) else v)
            for k, v in state.cfg["form_data"].items()
        ),
    )

    business_key = "service_request:%d" % sr_id
    inst_deadline = float(state.args.poll_timeout)
    inst_interval = float(state.args.poll_interval)

    def fetch_inst():
        obs = fetch_instances(admin, business_key)
        matches = [it for it in obs["items"] if isinstance(it, dict) and it.get("businessKey") == business_key]
        obs["matches"] = matches
        return obs

    inst_obs, attempts = poll_until(
        fetch_inst,
        lambda obs: (
            obs["status"] == 200 and success_code(obs["payload"]) and len(obs["matches"]) == 1
            and obs["matches"][0].get("status") == "running"
            and obs["matches"][0].get("currentActivityId") == "Activity_Approval_L1"
        ),
        inst_deadline, inst_interval,
    )
    record_poll(inst_obs, "轮询 1：等待 service_request_flow 实例创建并停在 Activity_Approval_L1（%d 次）" % attempts)
    inst = inst_obs["matches"][0] if len(inst_obs["matches"]) == 1 else None
    step.assert_http("BPMN 流程实例查询", inst_obs["status"], inst_obs["payload"])
    step.assert_eq("按 businessKey 命中唯一流程实例", 1, len(inst_obs["matches"]))
    step.assert_eq("流程实例状态 running", "running", inst.get("status") if inst else None)
    step.assert_eq("流程实例停在 Activity_Approval_L1", "Activity_Approval_L1", inst.get("currentActivityId") if inst else None)
    variables = inst.get("variables") if isinstance(inst, dict) and isinstance(inst.get("variables"), dict) else {}
    plan = variables.get("approval_plan") if isinstance(variables.get("approval_plan"), list) else []
    plan_ids = []
    if plan and isinstance(plan[0], dict):
        plan_ids = plan[0].get("approver_ids") if isinstance(plan[0].get("approver_ids"), list) else []
    need_approval = variables.get("need_approval")
    step.assert_true(
        "流程变量 need_approval=true",
        True,
        need_approval,
        need_approval is True or str(need_approval).lower() == "true",
    )
    step.assert_true(
        "流程变量 total_levels=1",
        1,
        variables.get("total_levels"),
        int(variables.get("total_levels") or 0) == 1,
    )
    step.assert_true(
        "approval_plan 第 1 级包含审批人",
        [approver.user_id],
        plan_ids,
        len(plan) == 1 and [int(x) for x in plan_ids] == [approver.user_id],
    )
    step.primary["processInstanceId"] = inst.get("id") if inst else None
    step.primary["processInstanceKey"] = inst.get("instanceId") if inst else None
    if inst is None:
        step.skip_not_run("BPMN 流程实例未创建，无法继续校验任务与待办")
        return step
    instance_ref = inst.get("instanceId") or inst.get("id")

    def fetch_tasks():
        return fetch_instance_tasks(admin, instance_ref)

    tasks_obs, task_attempts = poll_until(
        fetch_tasks,
        lambda obs: obs["status"] == 200 and success_code(obs["payload"]) and any(
            isinstance(t, dict) and t.get("taskDefinitionKey") == "Activity_Approval_L1"
            and t.get("taskType") == "user_task" and str(t.get("taskPurpose") or "") == "approval"
            and str(t.get("status") or "") in OPEN_TASK_STATUSES
            for t in obs["items"]
        ),
        inst_deadline, inst_interval,
    )
    record_poll(tasks_obs, "轮询 2：等待审批 userTask Activity_Approval_L1 生成（%d 次）" % task_attempts)
    step.assert_http("BPMN 实例任务列表", tasks_obs["status"], tasks_obs["payload"])
    approval_task = None
    for t in tasks_obs["items"]:
        if isinstance(t, dict) and t.get("taskDefinitionKey") == "Activity_Approval_L1":
            approval_task = t
            break
    step.assert_true(
        "存在 pending 审批 userTask（Activity_Approval_L1）",
        {"taskDefinitionKey": "Activity_Approval_L1", "taskType": "user_task", "taskPurpose": "approval", "statusIn": sorted(OPEN_TASK_STATUSES)},
        approval_task,
        approval_task is not None and approval_task.get("taskType") == "user_task"
        and str(approval_task.get("taskPurpose") or "") == "approval"
        and str(approval_task.get("status") or "") in OPEN_TASK_STATUSES,
    )
    state.approval_task = approval_task
    if approval_task:
        step.primary["approvalTaskId"] = approval_task.get("taskId")

    pending_obs, pending_attempts = poll_until(
        lambda: fetch_pending_approvals(approver),
        lambda obs: obs["status"] == 200 and success_code(obs["payload"]) and find_by_id(obs["items"], sr_id) is not None,
        inst_deadline, inst_interval,
    )
    record_poll(pending_obs, "轮询 3：审批人待办列表出现该服务请求（%d 次）" % pending_attempts)
    step.assert_http("审批人 GET /service-requests/approvals/pending", pending_obs["status"], pending_obs["payload"])
    pending_data = page_data(pending_obs["payload"])
    step.assert_eq("待办响应分页五键完整", sorted(PAGE_KEYS), sorted(pending_data.keys()))
    pending_item = find_by_id(pending_obs["items"], sr_id)
    step.assert_true("待办列表包含新请求", "id=%d" % sr_id, [it.get("id") for it in pending_obs["items"] if isinstance(it, dict)], pending_item is not None)
    if pending_item:
        pcatalog = pending_item.get("catalog") if isinstance(pending_item.get("catalog"), dict) else {}
        prequester = pending_item.get("requester") if isinstance(pending_item.get("requester"), dict) else {}
        step.assert_eq("待办列表富化 catalog.name", state.catalog_name, pcatalog.get("name"))
        step.assert_eq("待办列表富化 catalog.category", state.catalog_category, pcatalog.get("category"))
        step.assert_eq("待办列表富化 requester.name", employee.name, prequester.get("name"))
        step.assert_eq("待办列表 requester 仅含最小字段", ["email", "id", "name", "role", "username"], sorted(prequester.keys()))
        step.assert_eq("待办项状态 submitted", "submitted", pending_item.get("status"))

    estatus, epayload, _ = employee.call("GET", API + "/service-requests/approvals/pending", note="反向：普通员工访问待办审批")
    step.assert_eq("普通员工 GET 待办审批返回 403", 403, estatus)
    self_status, self_payload, _ = employee.call(
        "POST", API + "/service-requests/%d/approval" % sr_id,
        {"action": "approve", "comment": "自批尝试"}, csrf=True, note="反向：发起人自审",
    )
    step.assert_eq("发起人自审返回 403", 403, self_status)
    dstatus, dpayload, _ = desk.call("GET", API + "/service-requests/%d" % sr_id, note="反向：服务台未受理前查看详情")
    step.assert_eq("服务台未受理前 GET 详情返回 404（行级可见性缺口证据）", 404, dstatus)

    db_after = None
    if state.db.enabled:
        db_after = {
            "request": state.db.query(sql_request_by_id(tenant_id, sr_id)),
            "approvals": state.db.query(sql_approvals(tenant_id, sr_id)),
            "instances": state.db.query(sql_instances(tenant_id, sr_id)),
            "tasks": state.db.query(sql_tasks(tenant_id, sr_id)),
        }
    step.db = {
        "available": state.db.enabled, "before": db_before, "after": db_after,
        "note": state.db.note if not state.db.enabled else "按自建请求 ID 查询 service_requests/service_request_approvals/process_instances/process_tasks",
    }
    if state.db.enabled:
        db_check(
            step, "请求落库 submitted 且生成审批记录",
            (db_after or {}).get("request"),
            lambda rows: (
                {"status": "submitted", "requester_id": employee.user_id, "catalog_id": state.catalog_id},
                {"status": rows[0].get("status") if rows else None, "requester_id": rows[0].get("requester_id") if rows else None,
                 "catalog_id": rows[0].get("catalog_id") if rows else None},
                bool(rows) and rows[0].get("status") == "submitted"
                and int(rows[0].get("requester_id") or 0) == employee.user_id
                and int(rows[0].get("catalog_id") or 0) == state.catalog_id,
            ),
        )
        db_check(
            step, "审批记录落库 pending",
            (db_after or {}).get("approvals"),
            lambda rows: (
                {"count": 1, "level": 1, "status": "pending"},
                {"count": len(rows), "level": rows[0].get("level") if rows else None, "status": rows[0].get("status") if rows else None},
                len(rows) == 1 and rows[0].get("level") == 1 and rows[0].get("status") == "pending",
            ),
        )
        db_check(
            step, "流程实例落库 running@Activity_Approval_L1",
            (db_after or {}).get("instances"),
            lambda rows: (
                {"count": 1, "status": "running", "current_activity_id": "Activity_Approval_L1"},
                {"count": len(rows), "status": rows[0].get("status") if rows else None,
                 "current_activity_id": rows[0].get("current_activity_id") if rows else None},
                len(rows) == 1 and rows[0].get("status") == "running"
                and rows[0].get("current_activity_id") == "Activity_Approval_L1",
            ),
        )
        db_check(
            step, "审批 userTask 落库开放",
            (db_after or {}).get("tasks"),
            lambda rows: (
                "存在 task_definition_key=Activity_Approval_L1 的开放 user_task",
                [{"task": r.get("task_definition_key"), "status": r.get("status"), "type": r.get("task_type")} for r in rows],
                any(r.get("task_definition_key") == "Activity_Approval_L1" and str(r.get("status") or "") in OPEN_TASK_STATUSES for r in rows),
            ),
        )
    step.set_business("目录已发布，员工无该申请", "服务请求 submitted，currentLevel=1/totalLevels=1，审批待办已生成")
    step.set_workflow("无流程实例", "service_request_flow 实例 running，停在 Activity_Approval_L1（approval userTask pending）")
    step.frontend_expectation = "员工『我的请求』出现新申请并显示服务名称/分类/申请人/待审批状态；审批人『待我审批』出现该请求及申请人姓名；服务台『待受理队列』出现该请求并可受理。"
    step.add_note("P0-A 队列与详情可见性已由 #482/#497 补齐：服务台经『待受理队列』（scope=queue）发现未分配请求，受理后成为 processor 可看详情；受理前 GET 详情仍为 404 属预期防枚举口径。")
    step.add_note("请求体中的 requesterId/tenantId 与请求头 X-Tenant-ID 均为伪造值，响应证明后端只认认证上下文。")
    step.add_note("服务请求创建必须先带合规确认 complianceAck=true 与未来 expireAt；负向用例同样携带合法 expireAt 以命中合规确认分支。")
    return step


def step_s07(state):
    step = begin_step("S07", "部门经理审批：越权/空意见拒绝负向 → 同意并推进流程", state, account_display(state.approver))
    if not state.ready or state.sr_id <= 0:
        step.skip_not_run("S06 服务请求未创建")
        return step
    admin = state.admin
    approver = state.approver
    desk = state.desk
    executor = state.executor
    employee = state.employee
    sr_id = state.sr_id
    tenant_id = admin.tenant_id

    gstatus, gpayload, _ = approver.call("GET", API + "/service-requests/%d" % sr_id, note="审批人查看待审请求详情")
    step.assert_http("GET /service-requests/{id}（审批人）", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    step.assert_eq("审批人详情 canApprove=true", True, gdata.get("canApprove"))
    step.assert_eq("审批人详情状态 submitted", "submitted", gdata.get("status"))

    dstatus, dpayload, _ = desk.call(
        "POST", API + "/service-requests/%d/approval" % sr_id,
        {"action": "approve", "comment": "非审批人越权审批尝试"}, csrf=True,
        note="反向：服务台 agent（不在 approver_ids）越权审批",
    )
    step.assert_eq("非审批人越权审批返回 403", 403, dstatus)
    vstatus, vpayload, _ = approver.call("GET", API + "/service-requests/%d" % sr_id, note="越权尝试后核对状态未变")
    step.assert_http("GET /service-requests/{id}（越权后核对）", vstatus, vpayload, expected_code=None)
    vdata = data_of(vpayload) if isinstance(data_of(vpayload), dict) else {}
    vapprovals = vdata.get("approvals") if isinstance(vdata.get("approvals"), list) else []
    step.assert_true(
        "越权尝试未改变状态与审批记录",
        {"status": "submitted", "approvalStatus": "pending"},
        {"status": vdata.get("status"), "approvalStatus": vapprovals[0].get("status") if vapprovals else None},
        vdata.get("status") == "submitted" and len(vapprovals) == 1 and vapprovals[0].get("status") == "pending",
    )

    rstatus, rpayload, _ = approver.call(
        "POST", API + "/service-requests/%d/approval" % sr_id,
        {"action": "reject", "comment": ""}, csrf=True, note="负向：拒绝但未填写审批意见",
    )
    step.assert_eq("拒绝但意见为空返回 400", 400, rstatus)
    if isinstance(rpayload, dict):
        step.assert_eq("拒绝空意见业务 code=1001", 1001, rpayload.get("code"))
    after_reject_status, after_reject_payload, _ = approver.call(
        "GET", API + "/service-requests/%d" % sr_id, note="拒绝空意见后核对状态未变"
    )
    ardata = data_of(after_reject_payload) if isinstance(data_of(after_reject_payload), dict) else {}
    arapprovals = ardata.get("approvals") if isinstance(ardata.get("approvals"), list) else []
    step.assert_true(
        "拒绝空意见未改变状态与审批记录",
        {"status": "submitted", "approvalStatus": "pending"},
        {"status": ardata.get("status"), "approvalStatus": arapprovals[0].get("status") if arapprovals else None},
        ardata.get("status") == "submitted" and len(arapprovals) == 1 and arapprovals[0].get("status") == "pending",
    )

    db_before = None
    if state.db.enabled:
        db_before = {
            "request": state.db.query(sql_request_by_id(tenant_id, sr_id)),
            "approvals": state.db.query(sql_approvals(tenant_id, sr_id)),
            "instances": state.db.query(sql_instances(tenant_id, sr_id)),
        }
    comment = "同意，符合 VPN 访问权限规范"
    status, payload, _ = approver.call(
        "POST", API + "/service-requests/%d/approval" % sr_id,
        {"action": "approve", "comment": comment}, csrf=True, note="审批人同意",
    )
    step.assert_http("POST /service-requests/{id}/approval", status, payload)
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    approvals = data.get("approvals") if isinstance(data.get("approvals"), list) else []
    first = approvals[0] if approvals and isinstance(approvals[0], dict) else {}
    step.assert_eq("审批后状态 security_approved", "security_approved", data.get("status"))
    step.assert_eq("审批记录数量", 1, len(approvals))
    step.assert_eq("审批记录 status=approved", "approved", first.get("status"))
    step.assert_eq("审批记录 action=approve", "approve", first.get("action"))
    step.assert_eq("审批记录 approverId", approver.user_id, first.get("approverId"))
    step.assert_eq("审批记录 approverName", approver.name, first.get("approverName"))
    step.assert_eq("审批记录 comment", comment, first.get("comment"))
    step.assert_true("审批记录 processedAt 已写入", "非空时间", first.get("processedAt"), bool(first.get("processedAt")))
    step.assert_true("审批响应未富化 catalog/requester（仅列表与详情富化）", "catalog/requester 缺省", {"catalog": data.get("catalog"), "requester": data.get("requester")}, not data.get("catalog") and not data.get("requester"))

    estatus, epayload, _ = employee.call(
        "POST", API + "/service-requests/%d/approval" % sr_id,
        {"action": "approve", "comment": "越权再次审批尝试"}, csrf=True, note="反向：员工审批已通过请求",
    )
    step.assert_eq("员工再次审批返回 403", 403, estatus)
    check_status, check_payload, _ = employee.call(
        "GET", API + "/service-requests/%d" % sr_id, note="反向审批后核对状态未变"
    )
    cdata = data_of(check_payload) if isinstance(data_of(check_payload), dict) else {}
    step.assert_eq("反向审批后状态仍 security_approved", "security_approved", cdata.get("status"))

    business_key = "service_request:%d" % sr_id

    def fetch_inst():
        obs = fetch_instances(admin, business_key)
        matches = [it for it in obs["items"] if isinstance(it, dict) and it.get("businessKey") == business_key]
        obs["matches"] = matches
        return obs

    inst_obs, attempts = poll_until(
        fetch_inst,
        lambda obs: (
            obs["status"] == 200 and success_code(obs["payload"]) and len(obs["matches"]) == 1
            and obs["matches"][0].get("status") == "running"
            and obs["matches"][0].get("currentActivityId") == "Activity_Execute"
        ),
        float(state.args.poll_timeout), float(state.args.poll_interval),
    )
    record_poll(inst_obs, "轮询 1：审批通过后等待实例进入 Activity_Execute（%d 次）" % attempts)
    inst = inst_obs["matches"][0] if len(inst_obs["matches"]) == 1 else None
    step.assert_http("审批后 BPMN 实例查询", inst_obs["status"], inst_obs["payload"])
    step.assert_eq("审批后实例状态 running", "running", inst.get("status") if inst else None)
    step.assert_eq("审批后实例停在 Activity_Execute", "Activity_Execute", inst.get("currentActivityId") if inst else None)

    work_task = None
    if inst is not None:
        instance_ref = inst.get("instanceId") or inst.get("id")
        tasks_obs, task_attempts = poll_until(
            lambda: fetch_instance_tasks(admin, instance_ref),
            lambda obs: obs["status"] == 200 and success_code(obs["payload"]) and any(
                isinstance(t, dict) and t.get("taskDefinitionKey") == "Activity_Execute"
                and t.get("taskType") == "user_task" and str(t.get("taskPurpose") or "") == "work"
                and str(t.get("status") or "") in OPEN_TASK_STATUSES
                for t in obs["items"]
            ),
            float(state.args.poll_timeout), float(state.args.poll_interval),
        )
        record_poll(tasks_obs, "轮询 2：等待履约 work userTask（Activity_Execute）生成（%d 次）" % task_attempts)
        step.assert_http("审批后 BPMN 任务列表", tasks_obs["status"], tasks_obs["payload"])
        for t in tasks_obs["items"]:
            if isinstance(t, dict) and t.get("taskDefinitionKey") == "Activity_Execute":
                work_task = t
                break
        step.assert_true(
            "存在 pending 履约 userTask（Activity_Execute）",
            {"taskDefinitionKey": "Activity_Execute", "taskType": "user_task", "taskPurpose": "work", "statusIn": sorted(OPEN_TASK_STATUSES)},
            work_task,
            work_task is not None and work_task.get("taskType") == "user_task"
            and str(work_task.get("taskPurpose") or "") == "work"
            and str(work_task.get("status") or "") in OPEN_TASK_STATUSES,
        )
        state.work_task = work_task
        if work_task:
            step.primary["workTaskId"] = work_task.get("taskId")

    db_after = None
    if state.db.enabled:
        db_after = {
            "request": state.db.query(sql_request_by_id(tenant_id, sr_id)),
            "approvals": state.db.query(sql_approvals(tenant_id, sr_id)),
            "instances": state.db.query(sql_instances(tenant_id, sr_id)),
        }
    step.db = {
        "available": state.db.enabled, "before": db_before, "after": db_after,
        "note": state.db.note if not state.db.enabled else "审批前后查询 service_requests/service_request_approvals/process_instances",
    }
    if state.db.enabled:
        db_check(
            step, "请求状态落库 security_approved",
            (db_after or {}).get("request"),
            lambda rows: (
                {"status": "security_approved"},
                {"status": rows[0].get("status") if rows else None},
                bool(rows) and rows[0].get("status") == "security_approved",
            ),
        )
        db_check(
            step, "审批记录落库 approved",
            (db_after or {}).get("approvals"),
            lambda rows: (
                {"status": "approved", "action": "approve", "approver_id": approver.user_id},
                {"status": rows[0].get("status") if rows else None, "action": rows[0].get("action") if rows else None,
                 "approver_id": rows[0].get("approver_id") if rows else None},
                bool(rows) and rows[0].get("status") == "approved" and rows[0].get("action") == "approve"
                and int(rows[0].get("approver_id") or 0) == approver.user_id,
            ),
        )
        db_check(
            step, "流程实例落库 running@Activity_Execute",
            (db_after or {}).get("instances"),
            lambda rows: (
                {"status": "running", "current_activity_id": "Activity_Execute"},
                {"status": rows[0].get("status") if rows else None, "current_activity_id": rows[0].get("current_activity_id") if rows else None},
                bool(rows) and rows[0].get("status") == "running" and rows[0].get("current_activity_id") == "Activity_Execute",
            ),
        )
    step.set_business("submitted（待经理审批）", "security_approved（审批通过，待服务台受理）")
    step.set_workflow("Activity_Approval_L1 approval userTask pending", "Activity_Execute work userTask pending")
    step.frontend_expectation = "审批人『待我审批』队列中该请求消失；员工『我的请求』状态更新为已审批/待交付（security_approved）。"
    step.add_note("审批动作在同一事务内完成审批记录与 BPMN 审批任务；越权/空意见拒绝均在状态变更前被拒绝。")
    return step


def step_s08(state):
    step = begin_step("S08", "服务台受理：待受理队列发现 + 受理进入 provisioning", state, account_display(state.desk))
    if not state.ready or state.sr_id <= 0:
        step.skip_not_run("S07 审批未完成")
        return step
    admin = state.admin
    desk = state.desk
    sr_id = state.sr_id
    tenant_id = admin.tenant_id

    lstatus, lpayload, _ = desk.call(
        "GET", API + "/service-requests?status=security_approved&page=1&pageSize=20",
        note="服务台查询 security_approved 列表（观察 DataScope 可见性）",
    )
    step.assert_http("服务台 GET /service-requests（安全审批通过）", lstatus, lpayload)
    ldata = page_data(lpayload)
    step.assert_eq("服务台列表分页五键完整", sorted(PAGE_KEYS), sorted(ldata.keys()))
    desk_ids = [it.get("id") for it in ldata.get("items", []) if isinstance(it, dict)]
    step.assert_true(
        "服务台列表不包含未分配请求（DataScopeOwnedOrAssigned 缺口证据）",
        "items 不含 id=%d" % sr_id,
        desk_ids,
        find_by_id(ldata.get("items"), sr_id) is None,
    )

    qstatus, qpayload, _ = desk.call(
        "GET", API + "/service-requests?scope=queue&page=1&pageSize=20",
        note="服务台从待受理队列发现未分配请求（无需预知 ID）",
    )
    step.assert_http("服务台 GET /service-requests?scope=queue", qstatus, qpayload)
    qdata = page_data(qpayload)
    step.assert_eq("待受理队列分页五键完整", sorted(PAGE_KEYS), sorted(qdata.keys()))
    qitem = find_by_id(list_items(qpayload), sr_id)
    step.assert_true(
        "服务台从待受理队列发现该请求（不依赖已知编号）",
        "scope=queue 包含 id=%d" % sr_id,
        [it.get("id") for it in list_items(qpayload) if isinstance(it, dict)],
        qitem is not None,
    )
    if qitem:
        step.assert_true("待受理队列未分配该请求前 processorId 为空", "processorId is None", qitem.get("processorId"), qitem.get("processorId") is None)

    astatus, apayload, _ = admin.call(
        "GET", API + "/service-requests?status=security_approved&page=1&pageSize=20",
        note="管理员确认请求在租户列表中",
    )
    step.assert_http("管理员 GET /service-requests（安全审批通过）", astatus, apayload)
    admin_item = find_by_id(list_items(apayload), sr_id)
    step.assert_true("管理员列表可见该请求", "id=%d" % sr_id, [it.get("id") for it in list_items(apayload) if isinstance(it, dict)], admin_item is not None)
    if admin_item:
        acatalog = admin_item.get("catalog") if isinstance(admin_item.get("catalog"), dict) else {}
        arequester = admin_item.get("requester") if isinstance(admin_item.get("requester"), dict) else {}
        step.assert_eq("管理员列表富化 catalog.name", state.catalog_name, acatalog.get("name"))
        step.assert_eq("管理员列表富化 requester.name", state.employee.name, arequester.get("name"))

    dstatus, dpayload, _ = desk.call("GET", API + "/service-requests/%d" % sr_id, note="反向：服务台受理前查看详情")
    step.assert_eq("服务台受理前 GET 详情返回 404", 404, dstatus)

    db_before = state.db.query(sql_request_by_id(tenant_id, sr_id)) if state.db.enabled else None
    status, payload, _ = desk.call(
        "PUT", API + "/service-requests/%d/status" % sr_id,
        {"status": "provisioning", "comment": "服务台已受理，准备人工履约"}, csrf=True,
        note="服务台受理并进入 provisioning",
    )
    step.assert_http("PUT /service-requests/{id}/status（provisioning）", status, payload)
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    step.assert_eq("受理响应状态 provisioning", "provisioning", data.get("status"))
    step.assert_eq("受理后 processorId=服务台账号", desk.user_id, data.get("processorId"))
    step.assert_true("受理后 startedAt 已写入", "非空时间", data.get("startedAt"), bool(data.get("startedAt")))

    gstatus, gpayload, _ = desk.call("GET", API + "/service-requests/%d" % sr_id, note="服务台受理后查看详情（人工履约目标）")
    step.assert_http("GET /service-requests/{id}（受理后）", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    gcatalog = gdata.get("catalog") if isinstance(gdata.get("catalog"), dict) else {}
    step.assert_eq("受理后详情状态 provisioning", "provisioning", gdata.get("status"))
    step.assert_eq("受理后详情 processorId", desk.user_id, gdata.get("processorId"))
    step.assert_eq("受理后详情 catalog.serviceType", "custom", gcatalog.get("serviceType"))
    step.assert_eq("受理后人工履约目标 manualDeliveryTarget=delivered", "delivered", gdata.get("manualDeliveryTarget"))
    step.assert_eq("受理后详情 requester.name", state.employee.name, (gdata.get("requester") or {}).get("name"))

    inst_obs = fetch_instances(admin, "service_request:%d" % sr_id)
    record_poll(inst_obs, "受理后读取 BPMN 流程实例")
    inst = None
    for it in inst_obs["items"]:
        if isinstance(it, dict) and it.get("businessKey") == "service_request:%d" % sr_id:
            inst = it
            break
    step.assert_true(
        "受理不推进流程实例（仍 running@Activity_Execute）",
        {"status": "running", "currentActivityId": "Activity_Execute"},
        {"status": inst.get("status") if inst else None, "currentActivityId": inst.get("currentActivityId") if inst else None},
        inst is not None and inst.get("status") == "running" and inst.get("currentActivityId") == "Activity_Execute",
    )

    db_after = state.db.query(sql_request_by_id(tenant_id, sr_id)) if state.db.enabled else None
    step.db = {
        "available": state.db.enabled, "before": db_before, "after": db_after,
        "note": state.db.note if not state.db.enabled else "受理前后查询 service_requests.processor_id/status/started_at",
    }
    db_check(
        step, "受理落库 provisioning 且 processor_id=服务台",
        db_after,
        lambda rows: (
            {"status": "provisioning", "processor_id": desk.user_id, "started_at": "非空"},
            {"status": rows[0].get("status") if rows else None, "processor_id": rows[0].get("processor_id") if rows else None,
             "started_at": rows[0].get("started_at") if rows else None},
            bool(rows) and rows[0].get("status") == "provisioning"
            and int(rows[0].get("processor_id") or 0) == desk.user_id and bool(rows[0].get("started_at")),
        ),
    )
    step.set_business("security_approved，无处理人", "provisioning，processor=服务台 agent")
    step.set_workflow("Activity_Execute work userTask pending", "Activity_Execute work userTask pending")
    step.frontend_expectation = "服务台『待受理队列』展示未分配请求并可将受理；受理后『履约队列』出现该请求，详情页展示人工履约面板与『确认已交付』入口及『分派』入口。"
    step.add_note("默认列表保持 OwnedOrAssigned，与统计卡片口径一致；服务台通过显式 scope=queue 的『待受理队列』发现未受理单据，不放宽 DataScopeAll。")
    step.add_gap("服务请求状态更新 PUT /service-requests/{id}/status 不校验行级可见性，只校验 operator 角色与状态机；任何 admin/super_admin/agent/technician 可凭 ID 受理/交付未分配请求（本脚本 S08 路径依赖此行为），需产品确认该越权风险是否接受。")
    step.add_note("UpdateStatus 成功响应为 h.toDTO(fullReq, approvals)，不含 catalog/requester/manualDeliveryTarget；人工履约目标需后续 GET 详情取得。")
    return step


def step_s09(state):
    step = begin_step("S09", "分派执行人员：越权校验 + 服务请求级分派 + 执行人可见性", state, account_display(state.desk))
    if not state.ready or state.sr_id <= 0:
        step.skip_not_run("S08 服务台受理未完成")
        return step
    admin = state.admin
    desk = state.desk
    executor = state.executor
    employee = state.employee
    sr_id = state.sr_id
    tenant_id = admin.tenant_id

    # 负向 1：无 provision 权限的申请人不得分派
    estatus, epayload, _ = employee.call(
        "POST", API + "/service-requests/%d/assign" % sr_id,
        {"assigneeId": executor.user_id}, csrf=True,
        note="反向：申请人尝试分派履约责任人",
    )
    step.assert_eq("申请人分派返回 403", 403, estatus)

    # 负向 2：分派目标不是具备履约资格的用户（end_user）必须被拒绝
    bstatus, bpayload, _ = desk.call(
        "POST", API + "/service-requests/%d/assign" % sr_id,
        {"assigneeId": employee.user_id}, csrf=True,
        note="反向：分派给不具备履约资格的普通员工",
    )
    step.assert_eq("分派给 end_user 返回 400", 400, bstatus)

    db_before = state.db.query(sql_request_by_id(tenant_id, sr_id)) if state.db.enabled else None

    # 正向：服务台把已受理请求的履约责任分派给执行人
    astatus, apayload, _ = desk.call(
        "POST", API + "/service-requests/%d/assign" % sr_id,
        {"assigneeId": executor.user_id, "reason": "转交执行人完成服务开通"}, csrf=True,
        note="服务台分派执行人（SR 级 assign）",
    )
    step.assert_http("POST /service-requests/{id}/assign", astatus, apayload)
    adata = data_of(apayload) if isinstance(data_of(apayload), dict) else {}
    step.assert_eq("分派响应状态仍 provisioning", "provisioning", adata.get("status"))
    step.assert_eq("分派响应 processorId=执行人", executor.user_id, adata.get("processorId"))

    # 执行人可见性：成为责任人后可以查看详情
    dstatus, dpayload, _ = executor.call(
        "GET", API + "/service-requests/%d" % sr_id,
        note="执行人查看已分派的服务请求详情",
    )
    step.assert_http("执行人 GET /service-requests/{id}", dstatus, dpayload)
    ddata = data_of(dpayload) if isinstance(data_of(dpayload), dict) else {}
    step.assert_eq("执行人详情 processorId=执行人", executor.user_id, ddata.get("processorId"))

    # 负向 3：转派后原受理人不再具备操作资格（admin 例外仅管理角色）
    tstatus, tpayload, _ = desk.call(
        "POST", API + "/service-requests/%d/assign" % sr_id,
        {"assigneeId": desk.user_id}, csrf=True,
        note="反向：已转派的服务台尝试抢回",
    )
    step.assert_eq("原受理人转派后再次分派返回 403", 403, tstatus)

    # 管理员按已确认规则可管理全租户已分派请求（复核幂等分派）
    mstatus, mpayload, _ = admin.call(
        "POST", API + "/service-requests/%d/assign" % sr_id,
        {"assigneeId": executor.user_id}, csrf=True,
        note="管理员复核分派（幂等同目标）",
    )
    step.assert_http("管理员 POST /service-requests/{id}/assign（幂等）", mstatus, mpayload)
    mdata = data_of(mpayload) if isinstance(data_of(mpayload), dict) else {}
    step.assert_eq("幂等复核后 processorId 仍为执行人", executor.user_id, mdata.get("processorId"))

    db_after = state.db.query(sql_request_by_id(tenant_id, sr_id)) if state.db.enabled else None
    step.db = {
        "available": state.db.enabled, "before": db_before, "after": db_after,
        "note": state.db.note if not state.db.enabled else "分派前后查询 service_requests.processor_id/status",
    }
    if state.db.enabled:
        db_check(
            step, "分派落库 processor_id=执行人 且状态仍 provisioning",
            db_after,
            lambda rows: (
                {"status": "provisioning", "processor_id": executor.user_id},
                {"status": rows[0].get("status") if rows else None, "processor_id": rows[0].get("processor_id") if rows else None},
                bool(rows) and rows[0].get("status") == "provisioning"
                and int(rows[0].get("processor_id") or 0) == executor.user_id,
            ),
        )
    step.set_business(
        "provisioning，processor=desk(agent)",
        "provisioning，processor=executor(technician)，执行人可见",
    )
    step.set_workflow(
        "Activity_Execute work userTask pending",
        "Activity_Execute work userTask pending（业务逻辑分派不改变流程实例）",
    )
    step.frontend_expectation = "服务台在『履约队列』对已受理请求点击『分派』，从同租户具备履约资格的执行人中选择目标；执行人登录后『履约队列』出现该请求并可查看/交付。"
    step.add_note("后端 POST /api/v1/service-requests/{id}/assign 由 #497 提供；本轮前端补齐分派弹窗与 API client，使该能力在真实页面可用。")
    step.primary["assignment"] = {
        "targetUserId": executor.user_id,
        "targetRole": executor.role,
        "http": astatus,
    }
    return step


def step_s10(state):
    step = begin_step("S10", "完成服务请求：越权反向 → 执行人提交交付证据并推进流程至 completed", state, account_display(state.executor))
    if not state.ready or state.sr_id <= 0:
        step.skip_not_run("S09 前置状态未就绪")
        return step
    admin = state.admin
    desk = state.desk
    executor = state.executor
    employee = state.employee
    sr_id = state.sr_id
    tenant_id = admin.tenant_id

    estatus, epayload, _ = employee.call(
        "PUT", API + "/service-requests/%d/status" % sr_id,
        {"status": "delivered", "comment": "越权交付尝试"}, csrf=True,
        note="反向：员工尝试将请求置为 delivered",
    )
    step.assert_eq("员工越权交付返回 403", 403, estatus)
    vstatus, vpayload, _ = admin.call("GET", API + "/service-requests/%d" % sr_id, note="越权交付后核对状态仍 provisioning")
    vdata = data_of(vpayload) if isinstance(data_of(vpayload), dict) else {}
    step.assert_eq("越权交付后状态仍 provisioning", "provisioning", vdata.get("status"))

    db_before = state.db.query(sql_request_by_id(tenant_id, sr_id)) if state.db.enabled else None
    status, payload, _ = executor.call(
        "PUT", API + "/service-requests/%d/status" % sr_id,
        {"status": "delivered", "comment": state.cfg["delivery_comment"]}, csrf=True,
        note="执行人完成人工交付（provisioning → delivered）",
    )
    step.assert_http("PUT /service-requests/{id}/status（delivered）", status, payload)
    data = data_of(payload) if isinstance(data_of(payload), dict) else {}
    approvals = data.get("approvals") if isinstance(data.get("approvals"), list) else []
    step.assert_eq("交付响应状态 delivered", "delivered", data.get("status"))
    step.assert_true("交付响应 completedAt 已写入", "非空时间", data.get("completedAt"), bool(data.get("completedAt")))
    step.assert_eq("交付后 processorId 仍为执行人", executor.user_id, data.get("processorId"))
    step.assert_eq("交付响应 approvals[0].status=approved", "approved", approvals[0].get("status") if approvals and isinstance(approvals[0], dict) else None)
    step.assert_true("交付响应无 catalog/requester/manualDeliveryTarget（UpdateStatus DTO）", "catalog/requester 缺省", {"catalog": data.get("catalog"), "requester": data.get("requester")}, not data.get("catalog") and not data.get("requester"))

    business_key = "service_request:%d" % sr_id

    def fetch_inst():
        obs = fetch_instances(admin, business_key)
        matches = [it for it in obs["items"] if isinstance(it, dict) and it.get("businessKey") == business_key]
        obs["matches"] = matches
        return obs

    inst_obs, attempts = poll_until(
        fetch_inst,
        lambda obs: obs["status"] == 200 and success_code(obs["payload"]) and len(obs["matches"]) == 1 and obs["matches"][0].get("status") == "completed",
        float(state.args.poll_timeout), float(state.args.poll_interval),
    )
    record_poll(inst_obs, "轮询：交付后等待流程实例完成（%d 次）" % attempts)
    inst = inst_obs["matches"][0] if len(inst_obs["matches"]) == 1 else None
    step.assert_http("交付后 BPMN 实例查询", inst_obs["status"], inst_obs["payload"])
    step.assert_eq("流程实例状态 completed", "completed", inst.get("status") if inst else None)
    if not inst or inst.get("status") != "completed":
        step.add_note(
            "流程实例未在超时内 completed：%s。advanceDeliveryWorkflow/CompleteBusinessWorkTasks 推进失败仅 Warnw 不回滚，需查后端日志；业务 delivered 已成立但流程未收敛。"
            % _short(inst)
        )

    tasks_summary = []
    if inst is not None:
        tasks_obs = fetch_instance_tasks(admin, inst.get("instanceId") or inst.get("id"))
        record_poll(tasks_obs, "交付后核对流程任务全部关闭")
        step.assert_http("交付后 BPMN 任务列表", tasks_obs["status"], tasks_obs["payload"])
        open_user_tasks = [
            t for t in tasks_obs["items"]
            if isinstance(t, dict) and t.get("taskType") == "user_task" and str(t.get("status") or "") in OPEN_TASK_STATUSES
        ]
        tasks_summary = [
            {"taskDefinitionKey": t.get("taskDefinitionKey"), "taskType": t.get("taskType"), "status": t.get("status")}
            for t in tasks_obs["items"] if isinstance(t, dict)
        ]
        step.assert_eq("无开放 userTask（履约任务全部关闭）", 0, len(open_user_tasks))
        step.primary["bpmnTasks"] = tasks_summary

    db_after = None
    if state.db.enabled:
        db_after = {
            "request": state.db.query(sql_request_by_id(tenant_id, sr_id)),
            "approvals": state.db.query(sql_approvals(tenant_id, sr_id)),
            "instances": state.db.query(sql_instances(tenant_id, sr_id)),
            "tasks": state.db.query(sql_tasks(tenant_id, sr_id)),
            "provisioningTasks": state.db.query(sql_provisioning_tasks(tenant_id, sr_id)),
        }
    step.db = {
        "available": state.db.enabled, "before": db_before, "after": db_after,
        "note": state.db.note if not state.db.enabled else "交付前后查询 service_requests/审批/流程实例/流程任务/provisioning_tasks",
    }
    if state.db.enabled:
        db_check(
            step, "请求交付落库 delivered 且 completed_at 写入",
            (db_after or {}).get("request"),
            lambda rows: (
                {"status": "delivered", "processor_id": executor.user_id, "completed_at": "非空"},
                {"status": rows[0].get("status") if rows else None, "processor_id": rows[0].get("processor_id") if rows else None,
                 "completed_at": rows[0].get("completed_at") if rows else None},
                bool(rows) and rows[0].get("status") == "delivered"
                and int(rows[0].get("processor_id") or 0) == executor.user_id and bool(rows[0].get("completed_at")),
            ),
        )
        db_check(
            step, "流程实例落库 completed",
            (db_after or {}).get("instances"),
            lambda rows: (
                {"status": "completed"},
                {"status": rows[0].get("status") if rows else None},
                bool(rows) and rows[0].get("status") == "completed",
            ),
        )
        db_check(
            step, "无 provisioning_tasks（人工交付路径）",
            (db_after or {}).get("provisioningTasks"),
            lambda rows: ("count == 0", len(rows), len(rows) == 0),
        )
    step.set_business("provisioning，待交付", "delivered（终态），completedAt 已写入")
    step.set_workflow(
        "Activity_Execute work userTask pending",
        "service_request_flow 实例 %s，work userTask 全部关闭（Gateway_Satisfaction → Activity_Complete）"
        % ("completed" if inst and inst.get("status") == "completed" else "未完成（见备注）"),
    )
    step.frontend_expectation = "服务请求详情状态显示已交付（delivered），完成时间与审批历史可见；人工履约面板按状态隐藏或提示已交付；员工『我的请求』状态更新为已交付。"
    step.add_note("人工履约链路：服务台 agent 受理（security_approved→provisioning）并经 S09 分派至执行人 technician，执行人提交交付证据调 PUT /status（provisioning→delivered）；自定义目录无 provisioning_tasks，assertManualDeliveryBacked 放行。")
    step.add_gap("交付推进流程 advanceDeliveryWorkflow 失败仅 Warnw 不回滚：若流程实例未在超时内 completed，业务已 delivered 而流程不收敛，需查日志处理。")
    return step


def step_s11(state):
    step = begin_step("S11", "员工查看结果与历史（我的请求/详情/审批历史/SLA）", state, account_display(state.employee))
    if not state.ready or state.sr_id <= 0:
        step.skip_not_run("S10 交付未完成")
        return step
    employee = state.employee
    approver = state.approver
    sr_id = state.sr_id

    lstatus, lpayload, _ = employee.call("GET", API + "/service-requests/me?page=1&pageSize=20", note="员工查看我的服务请求历史")
    step.assert_http("GET /service-requests/me", lstatus, lpayload)
    ldata = page_data(lpayload)
    step.assert_eq("我的请求分页五键完整", sorted(PAGE_KEYS), sorted(ldata.keys()))
    item = find_by_id(ldata.get("items"), sr_id)
    step.assert_true("我的请求列表包含已交付请求", "id=%d" % sr_id, [it.get("id") for it in ldata.get("items", []) if isinstance(it, dict)], item is not None)
    if item:
        icatalog = item.get("catalog") if isinstance(item.get("catalog"), dict) else {}
        irequester = item.get("requester") if isinstance(item.get("requester"), dict) else {}
        step.assert_eq("历史列表项 status=delivered", "delivered", item.get("status"))
        step.assert_eq("历史列表项富化 catalog.name", state.catalog_name, icatalog.get("name"))
        step.assert_eq("历史列表项富化 catalog.category", state.catalog_category, icatalog.get("category"))
        step.assert_eq("历史列表项富化 requester.name", employee.name, irequester.get("name"))
        step.assert_eq("历史列表项 requester 仅最小字段", ["email", "id", "name", "role", "username"], sorted(irequester.keys()))
        step.assert_true("历史列表项不向员工下发 manualDeliveryTarget", "缺省/空", item.get("manualDeliveryTarget"), not item.get("manualDeliveryTarget"))

    dstatus, dpayload, _ = employee.call("GET", API + "/service-requests/%d" % sr_id, note="员工查看已交付请求详情")
    step.assert_http("GET /service-requests/{id}（员工详情）", dstatus, dpayload)
    ddata = data_of(dpayload) if isinstance(data_of(dpayload), dict) else {}
    dcatalog = ddata.get("catalog") if isinstance(ddata.get("catalog"), dict) else {}
    drequester = ddata.get("requester") if isinstance(ddata.get("requester"), dict) else {}
    step.assert_eq("员工详情 status=delivered", "delivered", ddata.get("status"))
    step.assert_eq("员工详情 catalog.serviceType=custom", "custom", dcatalog.get("serviceType"))
    step.assert_eq("员工详情 requester.id=员工", employee.user_id, drequester.get("id"))
    step.assert_eq("员工详情 canApprove=false", False, ddata.get("canApprove"))
    step.assert_true("员工详情无 manualDeliveryTarget", "缺省/空", ddata.get("manualDeliveryTarget"), not ddata.get("manualDeliveryTarget"))
    step.assert_true("员工详情含 completedAt", "非空时间", ddata.get("completedAt"), bool(ddata.get("completedAt")))

    astatus, apayload, _ = employee.call("GET", API + "/service-requests/%d/approvals" % sr_id, note="员工查看审批历史")
    step.assert_http("GET /service-requests/{id}/approvals", astatus, apayload)
    alist = data_of(apayload) if isinstance(data_of(apayload), list) else []
    afirst = alist[0] if alist and isinstance(alist[0], dict) else {}
    step.assert_eq("审批历史条数", 1, len(alist))
    step.assert_eq("审批历史 status=approved", "approved", afirst.get("status"))
    step.assert_eq("审批历史 action=approve", "approve", afirst.get("action"))
    step.assert_eq("审批历史 approverId", approver.user_id, afirst.get("approverId"))
    step.assert_true("审批历史 approverName 非空", "非空姓名", afirst.get("approverName"), bool(afirst.get("approverName")))
    step.assert_true("审批历史 comment 保留", "包含『同意』", afirst.get("comment"), "同意" in str(afirst.get("comment") or ""))

    sstatus, spayload, _ = employee.call("GET", API + "/service-requests/%d/sla" % sr_id, note="员工查看服务请求 SLA 信息")
    step.assert_http("GET /service-requests/{id}/sla", sstatus, spayload)
    sdata = data_of(spayload) if isinstance(data_of(spayload), dict) else {}
    step.assert_eq("SLA.requestId", sr_id, sdata.get("requestId"))
    step.assert_eq("SLA.status=delivered", "delivered", sdata.get("status"))
    sla_status = sdata.get("slaStatus")
    step.assert_true(
        "SLA 响应包含 bound(bool) 与 slaStatus",
        {"bound": "bool", "slaStatus": "unbound 或非空状态字符串"},
        {"bound": sdata.get("bound"), "slaStatus": sla_status, "slaDefinitionId": sdata.get("slaDefinitionId")},
        isinstance(sdata.get("bound"), bool)
        and isinstance(sla_status, str) and bool(sla_status)
        and (sdata.get("bound") is True or sla_status == "unbound"),
    )
    step.primary["sla"] = {
        "bound": sdata.get("bound"),
        "slaStatus": sla_status,
        "slaDefinitionId": sdata.get("slaDefinitionId"),
    }

    step.set_business("delivered 已交付", "delivered 终态，员工结果/审批历史/SLA 可追溯")
    step.set_workflow("service_request_flow 实例运行/完成状态见 S10", "流程实例状态以 S10 与 S13 记录为准")
    step.frontend_expectation = "员工『我的请求』列表展示已交付服务名称/分类/申请人/状态；详情页展示申请理由、formData 字段、1 级审批通过记录（审批人姓名与意见）、交付结果与 SLA；审批历史完整可读。"
    step.add_note("列表与详情均返回 catalog 与最小化 requester（仅 id/username/name/email/role），不含 department/phone 等未确认敏感字段。")
    return step


def step_s12(state):
    step = begin_step("S12", "跨租户与身份欺骗反向断言", state, account_display(state.admin))
    if not state.ready or state.sr_id <= 0:
        step.skip_not_run("S11 前置未完成")
        return step
    admin = state.admin
    employee = state.employee
    executor = state.executor
    sr_id = state.sr_id

    anon = Account("未认证访问", "anonymous")
    astatus, _, _ = anon.call("GET", API + "/service-requests/%d" % sr_id, note="未认证访问服务请求详情")
    step.assert_eq("未认证 GET 服务请求详情返回 401", 401, astatus)

    desk = state.desk
    estatus, _, _ = desk.call("GET", API + "/service-requests/%d" % sr_id, note="反向：已转出服务台查看详情")
    step.assert_eq("已转出服务台 GET 服务请求详情返回 404", 404, estatus)
    e2status, _, _ = desk.call("GET", API + "/service-requests/%d/approvals" % sr_id, note="反向：已转出服务台查看审批历史")
    step.assert_eq("已转出服务台 GET 审批历史返回 404", 404, e2status)
    xstatus, _, _ = executor.call("GET", API + "/service-requests/%d" % sr_id, note="正向：当前履约执行人查看详情")
    step.assert_eq("当前履约执行人 GET 服务请求详情返回 200", 200, xstatus)

    gstatus, gpayload, _ = employee.call(
        "GET", API + "/service-requests/%d" % sr_id,
        headers={"X-Tenant-ID": "999999"}, note="身份欺骗：员工携带 X-Tenant-ID 读取自己请求",
    )
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    step.assert_true(
        "X-Tenant-ID 请求头不改变认证租户/数据",
        {"http": 200, "requesterId": employee.user_id, "tenantId": admin.tenant_id},
        {"http": gstatus, "requesterId": gdata.get("requesterId")},
        gstatus == 200 and int(gdata.get("requesterId") or 0) == employee.user_id,
    )

    if not state.args.with_cross_tenant:
        reason = "未启用 --with-cross-tenant；跨租户反向断言记 NOT_RUN。命令：python3 scripts/acceptance/service-catalog-vpn-golden-path.py --with-cross-tenant（需 super_admin 管理员账号）"
        step.assert_not_run("跨租户反向断言", "租户 B 对租户 A 目录/请求统一 404/空列表", "未启用 --with-cross-tenant")
        step.add_note(reason)
        state.not_run.append("跨租户反向断言：%s" % reason)
    elif admin.role != "super_admin":
        reason = "管理员角色为 %s，非 super_admin 无法创建跨租户租户与管理员夹具" % admin.role
        step.assert_blocked("跨租户反向断言", "使用 super_admin 管理员创建租户 B 夹具", reason)
        step.add_note(reason)
        state.not_run.append("跨租户反向断言：%s" % reason)
    else:
        tcode = "acc_t2_%s" % state.run_id.replace("-", "_")
        tstatus, tpayload, _ = admin.call(
            "POST", API + "/tenants",
            {"code": tcode, "name": "VPN 验收租户 B %s" % state.run_id, "type": "standard"},
            csrf=True, note="创建跨租户验收租户 B",
        )
        step.assert_http("创建租户 B", tstatus, tpayload)
        tdata = data_of(tpayload) if isinstance(data_of(tpayload), dict) else {}
        tenant2_id = int(tdata.get("id") or 0)
        step.assert_true("租户 B 返回 ID", "id > 0", tenant2_id, tenant2_id > 0)
        if tenant2_id <= 0:
            step.skip_not_run("租户 B 创建失败，跨租户断言未执行")
            return step
        t2_username = "vpn_t2admin_%s" % state.run_id
        ustatus, upayload, _ = admin.call(
            "POST", API + "/users",
            {
                "username": t2_username,
                "email": "%s@acceptance.invalid" % t2_username,
                "name": "VPN 验收租户 B 管理员",
                "password": state.user_password,
                "role": "super_admin",
                "tenantId": tenant2_id,
            },
            csrf=True, note="在租户 B 创建 super_admin 验收账号",
        )
        step.assert_http("创建租户 B 管理员", ustatus, upayload)
        udata = data_of(upayload) if isinstance(data_of(upayload), dict) else {}
        step.assert_true(
            "租户 B 管理员字段",
            {"role": "super_admin", "tenantId": tenant2_id},
            {"role": udata.get("role") if isinstance(udata, dict) else None, "tenantId": udata.get("tenantId") if isinstance(udata, dict) else None},
            isinstance(udata, dict) and udata.get("role") == "super_admin" and int(udata.get("tenantId") or 0) == tenant2_id,
        )
        t2admin = Account("租户B super_admin:%s" % t2_username, "super_admin")
        lok, _ = t2admin.login(t2_username, state.user_password, tenant_code=tcode, label="租户 B 管理员")
        step.assert_true(
            "租户 B 管理员登录（tenantCode）",
            {"ok": True, "role": "super_admin", "tenantId": tenant2_id},
            {"ok": lok, "role": t2admin.role, "tenantId": t2admin.tenant_id, "error": t2admin.last_error},
            lok and t2admin.role == "super_admin" and t2admin.tenant_id == tenant2_id,
        )
        if lok:
            state.accounts.append(t2admin)
            step.primary["tenant2"] = {"tenantId": tenant2_id, "tenantCode": tcode, "admin": t2admin.summary()}
            cstatus, cpayload, _ = t2admin.call(
                "GET", API + "/service-catalogs/%d" % state.catalog_id, note="跨租户：租户 B 读取租户 A 目录"
            )
            step.assert_eq("租户 B GET 租户 A 服务目录返回 404", 404, cstatus)
            sqs = urllib.parse.urlencode({"q": state.cfg["search_keyword"], "page": 1, "pageSize": 50})
            search_status, search_payload, _ = t2admin.call(
                "GET", API + "/service-catalogs/search?" + sqs, note="跨租户：租户 B 搜索服务目录"
            )
            step.assert_http("租户 B 搜索服务目录", search_status, search_payload)
            step.assert_true(
                "租户 B 搜索结果不含租户 A 目录",
                "不含 id=%d" % state.catalog_id,
                [it.get("id") for it in list_items(search_payload) if isinstance(it, dict)],
                find_by_id(list_items(search_payload), state.catalog_id) is None,
            )
            dstatus, _, _ = t2admin.call(
                "GET", API + "/service-requests/%d" % sr_id, note="跨租户：租户 B 读取租户 A 服务请求"
            )
            step.assert_eq("租户 B GET 租户 A 服务请求返回 404", 404, dstatus)
            a2status, _, _ = t2admin.call(
                "GET", API + "/service-requests/%d/approvals" % sr_id, note="跨租户：租户 B 读取租户 A 审批历史"
            )
            step.assert_eq("租户 B GET 租户 A 审批历史返回 404", 404, a2status)
            create_status, create_payload, _ = t2admin.call(
                "POST", API + "/service-requests",
                {
                    "catalogId": state.catalog_id,
                    "title": "跨租户引用租户 A 目录-%s" % state.run_id,
                    "reason": "跨租户引用负向",
                    "formData": state.cfg["negative_form_data"],
                    "costCenter": "IT-ACCEPTANCE",
                    "dataClassification": "internal",
                    "needsPublicIp": False,
                    "expireAt": (datetime.now(timezone.utc) + timedelta(days=7)).strftime("%Y-%m-%dT%H:%M:%SZ"),
                    "complianceAck": True,
                    "requestId": str(uuid.uuid4()),
                },
                csrf=True, note="跨租户：租户 B 引用租户 A 目录创建服务请求",
            )
            step.assert_eq("租户 B 引用租户 A 目录创建请求返回 404", 404, create_status)
            u2status, _, _ = t2admin.call(
                "PUT", API + "/service-requests/%d/status" % sr_id,
                {"status": "cancelled", "comment": "跨租户取消尝试"}, csrf=True,
                note="跨租户：租户 B 操作租户 A 服务请求状态",
            )
            step.assert_eq("租户 B 更新租户 A 请求状态返回 404", 404, u2status)
            step.primary["crossTenant"] = {
                "tenant2Id": tenant2_id,
                "catalogRead": cstatus,
                "requestRead": dstatus,
                "approvalsRead": a2status,
                "createWithForeignCatalog": create_status,
                "statusUpdate": u2status,
            }

    step.set_business("同租户状态正常（delivered）；跨租户与身份欺骗不改变数据", "同租户状态正常（delivered）；跨租户与身份欺骗请求全部被拒")
    step.set_workflow("流程实例状态以 S10 为准", "跨租户访问不触达流程实例")
    step.frontend_expectation = "租户 B 管理员登录后看不到租户 A 的服务目录、服务请求、审批记录与流程实例；跨租户 ID 访问统一 404 或空列表，不泄漏资源存在性。"
    step.add_gap("服务请求行级读面（详情/审批历史/列表）对非相关人员统一 404；但 operator 角色 PUT /status 不检查行级可见性（S08/S10 受理交付依赖该路径），需产品确认是否接受该越权风险。")
    step.add_note("身份欺骗字段：请求体 requesterId/tenantId（S06）与请求头 X-Tenant-ID 均不生效，租户/申请人只取认证上下文。")
    return step


def step_s13(state):
    step = begin_step("S13", "可选 PostgreSQL 最终一致性核对（--dsn / ITSM_ACCEPTANCE_DSN）", state, account_display(state.admin))
    if not state.db.enabled:
        step.skip_not_run(state.db.note)
        state.not_run.append("PostgreSQL 最终一致性核对：%s" % state.db.note)
        step.db = {"available": False, "before": None, "after": None, "note": state.db.note}
        step.frontend_expectation = "数据库事实与 HTTP 读面一致性待统一验收环境执行。"
        return step
    if not state.ready or state.sr_id <= 0 or not state.admin.logged_in:
        step.skip_not_run("缺少自建服务请求 ID，无法核对数据库")
        return step
    tenant_id = state.admin.tenant_id
    catalog_id = state.catalog_id
    sr_id = state.sr_id

    db_catalog = state.db.query(sql_catalog_by_id(tenant_id, catalog_id))
    db_request = state.db.query(sql_request_by_id(tenant_id, sr_id))
    db_approvals = state.db.query(sql_approvals(tenant_id, sr_id))
    db_instances = state.db.query(sql_instances(tenant_id, sr_id))
    db_tasks = state.db.query(sql_tasks(tenant_id, sr_id))
    db_provisioning = state.db.query(sql_provisioning_tasks(tenant_id, sr_id))
    step.db = {
        "available": True,
        "before": None,
        "after": {
            "service_catalogs": db_catalog,
            "service_requests": db_request,
            "service_request_approvals": db_approvals,
            "process_instances": db_instances,
            "process_tasks": db_tasks,
            "provisioning_tasks": db_provisioning,
        },
        "note": "最终快照（各步骤已记录 before/after）；DSN 不写入报告",
    }
    db_check(
        step, "最终目录 enabled 且保留 form_schema",
        db_catalog,
        lambda rows: (
            {"status": "enabled", "is_active": True, "form_schema.fields": len(state.cfg["form_schema"]["fields"])},
            {"status": rows[0].get("status") if rows else None,
             "is_active": rows[0].get("is_active") if rows else None,
             "fields": len(((rows[0].get("form_schema") or {}).get("fields")) or []) if rows else None},
            bool(rows) and rows[0].get("status") == "enabled" and rows[0].get("is_active") is True
            and len(((rows[0].get("form_schema") or {}).get("fields")) or []) == len(state.cfg["form_schema"]["fields"]),
        ),
    )
    db_check(
        step, "最终服务请求 delivered 且归属正确",
        db_request,
        lambda rows: (
            {"status": "delivered", "catalog_id": catalog_id, "requester_id": state.employee.user_id,
             "processor_id": state.executor.user_id, "started_at": "非空", "completed_at": "非空"},
            {"status": rows[0].get("status") if rows else None, "catalog_id": rows[0].get("catalog_id") if rows else None,
             "requester_id": rows[0].get("requester_id") if rows else None, "processor_id": rows[0].get("processor_id") if rows else None,
             "started_at": rows[0].get("started_at") if rows else None, "completed_at": rows[0].get("completed_at") if rows else None},
            bool(rows) and rows[0].get("status") == "delivered"
            and int(rows[0].get("catalog_id") or 0) == catalog_id
            and int(rows[0].get("requester_id") or 0) == state.employee.user_id
            and int(rows[0].get("processor_id") or 0) == state.executor.user_id
            and bool(rows[0].get("started_at")) and bool(rows[0].get("completed_at")),
        ),
    )
    db_check(
        step, "最终审批记录 approved 且审批人正确",
        db_approvals,
        lambda rows: (
            {"count": 1, "status": "approved", "action": "approve", "approver_id": state.approver.user_id},
            {"count": len(rows), "status": rows[0].get("status") if rows else None,
             "action": rows[0].get("action") if rows else None, "approver_id": rows[0].get("approver_id") if rows else None},
            len(rows) == 1 and rows[0].get("status") == "approved" and rows[0].get("action") == "approve"
            and int(rows[0].get("approver_id") or 0) == state.approver.user_id,
        ),
    )
    db_check(
        step, "最终流程实例 completed",
        db_instances,
        lambda rows: (
            {"count": 1, "status": "completed"},
            {"count": len(rows), "status": rows[0].get("status") if rows else None},
            len(rows) == 1 and rows[0].get("status") == "completed",
        ),
    )
    db_check(
        step, "最终无开放流程 userTask",
        db_tasks,
        lambda rows: (
            "open_user_task_count == 0",
            [{"task": r.get("task_definition_key"), "status": r.get("status")} for r in rows if str(r.get("status") or "") in OPEN_TASK_STATUSES and r.get("task_type") == "user_task"],
            not any(str(r.get("status") or "") in OPEN_TASK_STATUSES and r.get("task_type") == "user_task" for r in rows),
        ),
    )
    db_check(
        step, "最终无 provisioning_tasks（人工履约）",
        db_provisioning,
        lambda rows: ("count == 0", len(rows), len(rows) == 0),
    )
    step.set_business("delivered 终态", "数据库最终一致：目录 enabled、请求 delivered、审批 approved、流程 completed、无 provisioning_tasks")
    step.set_workflow("流程实例 completed（以本步查询为准）", "流程实例 completed，所有 userTask 关闭")
    step.frontend_expectation = "数据库事实与 HTTP 读面一致，前端展示的已交付状态、审批历史、目录与申请人信息均有落库依据。"
    step.add_note("所有 DB 查询为只读 SELECT；DSN 仅通过 psql -d 参数传入，不写入报告/日志。")
    return step


def step_s14(state):
    step = begin_step("S14", "可选清理自建验收资源（--cleanup）", state, account_display(state.admin))
    if not state.args.cleanup:
        reason = "未启用 --cleanup；使用 --cleanup 可删除本脚本自建审批链与目录（保留服务请求与验收账号作为证据）"
        step.skip_not_run(reason)
        state.not_run.append("清理自建资源：%s" % reason)
        step.frontend_expectation = "清理步骤未执行；服务目录门户仍展示该验收服务。"
        return step
    if not state.admin.logged_in or state.chain_id <= 0 or state.catalog_id <= 0:
        step.skip_not_run("缺少管理员会话或自建审批链/目录 ID")
        return step
    admin = state.admin
    db_before = None
    if state.db.enabled:
        db_before = {
            "catalog": state.db.query(sql_catalog_by_id(admin.tenant_id, state.catalog_id)),
            "chain": state.db.query(sql_chain_by_id(admin.tenant_id, state.chain_id)),
        }
    cstatus, cpayload, _ = admin.call(
        "DELETE", API + "/approval-chains/%d" % state.chain_id, csrf=True, note="删除自建验收审批链"
    )
    step.assert_http("DELETE /approval-chains/{id}", cstatus, cpayload)
    clstatus, clpayload, _ = admin.call(
        "GET", API + "/approval-chains/%d" % state.chain_id, note="核对审批链已删除"
    )
    step.assert_eq("被删除审批链 GET 返回 404", 404, clstatus)
    dstatus, dpayload, _ = admin.call(
        "DELETE", API + "/service-catalogs/%d" % state.catalog_id, csrf=True, note="软删除自建验收服务目录"
    )
    step.assert_http("DELETE /service-catalogs/{id}", dstatus, dpayload)
    gstatus, gpayload, _ = admin.call(
        "GET", API + "/service-catalogs/%d" % state.catalog_id, note="核对目录软删后状态"
    )
    step.assert_http("GET 已删除服务目录", gstatus, gpayload)
    gdata = data_of(gpayload) if isinstance(data_of(gpayload), dict) else {}
    step.assert_eq("目录软删后 status=disabled", "disabled", gdata.get("status"))
    step.assert_eq("目录软删后 isActive=false", False, gdata.get("isActive"))
    db_after = None
    if state.db.enabled:
        db_after = {
            "catalog": state.db.query(sql_catalog_by_id(admin.tenant_id, state.catalog_id)),
            "chain": state.db.query(sql_chain_by_id(admin.tenant_id, state.chain_id)),
        }
        step.db = {
            "available": True, "before": db_before, "after": db_after,
            "note": "清理前后查询 approval_chains 与 service_catalogs",
        }
        db_check(
            step, "审批链记录已删除",
            (db_after or {}).get("chain"),
            lambda rows: ("count == 0", len(rows), len(rows) == 0),
        )
        db_check(
            step, "目录记录保留且软删 disabled",
            (db_after or {}).get("catalog"),
            lambda rows: (
                {"status": "disabled", "is_active": False},
                {"status": rows[0].get("status") if rows else None, "is_active": rows[0].get("is_active") if rows else None},
                bool(rows) and rows[0].get("status") == "disabled" and rows[0].get("is_active") is False,
            ),
        )
    step.set_business("目录 enabled + 审批链 active", "目录 disabled（软删），审批链已删除；服务请求与账号保留")
    step.set_workflow("无流程实例变更", "服务请求流程实例保留已完成记录")
    step.frontend_expectation = "服务目录门户不再展示该服务；已有服务请求历史仍可查看目录名称与申请人（软删目录仍可被富化查询）。"
    step.add_note("清理仅删除本脚本自建审批链与目录；服务请求（含审批/流程证据）与 4 个验收账号保留，不触碰其他执行器资源。")
    return step


def render_markdown(report):
    lines = []
    lines.append("# 服务目录与服务请求「%s」黄金路径验收报告" % SCENARIOS[report["meta"].get("scenario", "vpn")]["label"])
    lines.append("")
    lines.append("- 生成时间：%s" % report["meta"]["generatedAt"])
    lines.append("- 后端地址：%s" % report["meta"]["base"])
    lines.append("- 前端地址：%s" % report["meta"]["frontendBase"])
    lines.append("- 租户：tenantId=%s，tenantCode=%s" % (report["meta"]["tenantId"], report["meta"]["tenantCode"]))
    lines.append("- 总体结果：**%s**（PASS %d / FAIL %d / BLOCKED %d / NOT_RUN %d）" % (
        report["overall"],
        report["summary"]["PASS"], report["summary"]["FAIL"], report["summary"]["BLOCKED"], report["summary"]["NOT_RUN"],
    ))
    lines.append("- 数据源：HTTP 契约实测；DB 探针=%s；跨租户=%s；清理=%s" % (
        "启用" if report["meta"]["dbProbeEnabled"] else "未启用（NOT_RUN）",
        "启用" if report["meta"]["withCrossTenant"] else "未启用（NOT_RUN）",
        "启用" if report["meta"]["cleanup"] else "未启用（NOT_RUN）",
    ))
    lines.append("")
    lines.append("## 判定矩阵")
    lines.append("")
    lines.append("| 步骤 | 场景 | 操作账号 | 结果 |")
    lines.append("|:--|:--|:--|:--|")

    def cell(value):
        if value is None:
            return "-"
        if not isinstance(value, str):
            value = json.dumps(value, ensure_ascii=False, default=str)
        return value.replace("|", "\\|").replace("\n", " ")

    for step in report["steps"]:
        lines.append("| %s | %s | %s | %s |" % (cell(step["id"]), cell(step["title"]), cell(step["account"]), cell(step["result"])))
    lines.append("")
    if report["notRun"]:
        lines.append("## NOT_RUN / 待统一验收环境执行")
        lines.append("")
        for item in report["notRun"]:
            lines.append("- %s" % item)
        lines.append("")
    if report["productGaps"]:
        lines.append("## 产品缺口与风险登记")
        lines.append("")
        for idx, gap in enumerate(report["productGaps"], 1):
            lines.append("%d. %s" % (idx, gap))
        lines.append("")
    lines.append("## 验收账号")
    lines.append("")
    lines.append("| 标签 | 用户名 | 角色 | userId | tenantId | 姓名 |")
    lines.append("|:--|:--|:--|:--|:--|:--|")
    for acc in report["accounts"]:
        lines.append("| %s | %s | %s | %s | %s | %s |" % (
            cell(acc.get("label")), cell(acc.get("username")), cell(acc.get("role")),
            cell(acc.get("userId")), cell(acc.get("tenantId")), cell(acc.get("name")),
        ))
    lines.append("")
    for step in report["steps"]:
        lines.append("## %s %s — %s" % (step["id"], step["title"], step["result"]))
        lines.append("")
        lines.append("- 操作账号：%s" % step["account"])
        lines.append("- 租户：tenantId=%s / tenantCode=%s" % (step["tenantId"], step["tenantCode"]))
        if step["blockedReason"]:
            lines.append("- BLOCKED 原因：%s" % step["blockedReason"])
        if step["notRunReason"]:
            lines.append("- NOT_RUN 原因：%s" % step["notRunReason"])
        lines.append("- 业务状态：before=%s → after=%s" % (step["businessState"]["before"], step["businessState"]["after"]))
        lines.append("- 工作流状态：before=%s → after=%s" % (step["workflowState"]["before"], step["workflowState"]["after"]))
        lines.append("- 前端预期展示：%s" % step["frontendExpectation"])
        if step["primary"]:
            lines.append("- 关键标识：`%s`" % json.dumps(step["primary"], ensure_ascii=False, default=str))
        lines.append("")
        lines.append("### 断言")
        lines.append("")
        lines.append("| 断言 | 预期 | 实际 | 结果 |")
        lines.append("|:--|:--|:--|:--|")
        for a in step["assertions"]:
            lines.append("| %s | %s | %s | %s |" % (cell(a["name"]), cell(a["expected"]), cell(a["actual"]), cell(a["result"])))
        lines.append("")
        if step["calls"]:
            lines.append("### HTTP 调用")
            lines.append("")
            lines.append("| 说明 | 方法 | URL | HTTP | code | 耗时(ms) |")
            lines.append("|:--|:--|:--|:--|:--|:--|")
            for c in step["calls"]:
                req = c.get("request", {})
                resp = c.get("response", {})
                code = resp.get("code") if isinstance(resp, dict) else None
                lines.append("| %s | %s | %s | %s | %s | %s |" % (
                    cell(c.get("note")), cell(req.get("method")), cell(req.get("url")),
                    cell(c.get("http")), cell(code), cell(c.get("elapsedMs")),
                ))
            lines.append("")
            lines.append("<details><summary>请求/响应详情（已脱敏）</summary>")
            lines.append("")
            lines.append("```json")
            lines.append(json.dumps(step["calls"], ensure_ascii=False, indent=2, default=str))
            lines.append("```")
            lines.append("")
            lines.append("</details>")
            lines.append("")
        lines.append("### 数据库前后状态")
        lines.append("")
        lines.append("- available=%s；%s" % (step["db"].get("available"), step["db"].get("note") or ""))
        lines.append("")
        lines.append("```json")
        lines.append(json.dumps({"before": step["db"].get("before"), "after": step["db"].get("after")}, ensure_ascii=False, indent=2, default=str))
        lines.append("```")
        lines.append("")
        if step["notes"]:
            lines.append("### 说明")
            lines.append("")
            for note in step["notes"]:
                lines.append("- %s" % note)
            lines.append("")
        if step["productGaps"]:
            lines.append("### 产品缺口")
            lines.append("")
            for gap in step["productGaps"]:
                lines.append("- %s" % gap)
            lines.append("")
    return "\n".join(lines) + "\n"


def resolve_json_path(value):
    path = Path(value)
    if not path.is_absolute():
        path = Path.cwd() / path
    return path


def load_admin_password(args):
    if args.admin_password:
        return args.admin_password
    env_password = os.environ.get("ITSM_ACCEPTANCE_ADMIN_PASSWORD")
    if env_password:
        return env_password.strip()
    env_file = Path(args.env_file)
    if not env_file.is_absolute():
        env_file = Path.cwd() / env_file if (Path.cwd() / env_file).exists() else REPO_DIR / env_file
    if env_file.exists():
        for raw_line in env_file.read_text(encoding="utf-8", errors="replace").splitlines():
            line = raw_line.strip()
            if not line or line.startswith("#") or "=" not in line:
                continue
            key, value = line.split("=", 1)
            if key.strip() == "ADMIN_PASSWORD":
                value = value.strip()
                if len(value) >= 2 and value[0] == value[-1] and value[0] in ("'", '"'):
                    value = value[1:-1]
                if value:
                    return value
    return ""


def parse_args():
    parser = argparse.ArgumentParser(description="服务目录与服务请求黄金路径验收脚本（纯标准库）")
    parser.add_argument("--scenario", choices=sorted(SCENARIOS.keys()), default="vpn", help="业务场景：vpn=VPN 权限申请，vm=虚拟机申请")
    parser.add_argument("--base", default="http://127.0.0.1", help="后端 API 基地址，默认 http://127.0.0.1")
    parser.add_argument("--frontend-base", default="http://127.0.0.1:3000", help="前端基地址（仅记录到报告，不启动浏览器）")
    parser.add_argument("--env-file", default=".env.prod", help="读取 ADMIN_PASSWORD 的环境文件，默认 .env.prod")
    parser.add_argument("--admin-username", default="admin", help="管理员账号，默认 admin")
    parser.add_argument("--admin-password", default="", help="管理员密码（也可用 ITSM_ACCEPTANCE_ADMIN_PASSWORD 或 --env-file）")
    parser.add_argument("--tenant-code", default="", help="可选登录租户 code（跨租户/多租户登录用）")
    parser.add_argument("--json", default="output/service-catalog-vpn-golden-path.json", help="JSON 报告路径")
    parser.add_argument("--md", default="output/service-catalog-vpn-golden-path.md", help="Markdown 报告路径")
    parser.add_argument("--timeout", type=float, default=30.0, help="单次 HTTP 超时（秒），默认 30")
    parser.add_argument("--poll-timeout", type=float, default=20.0, help="异步轮询超时（秒），默认 20")
    parser.add_argument("--poll-interval", type=float, default=0.5, help="异步轮询间隔（秒），默认 0.5")
    parser.add_argument("--dsn", default="", help="可选 PostgreSQL DSN（也可用 ITSM_ACCEPTANCE_DSN）；不打印/不写入报告")
    parser.add_argument("--with-cross-tenant", action="store_true", help="启用跨租户反向断言（需要 super_admin 管理员）")
    parser.add_argument("--cleanup", action="store_true", help="结束时删除自建审批链与服务目录（保留请求与账号）")
    return parser.parse_args()


def main():
    global BASE_URL, NETWORK_TIMEOUT
    args = parse_args()
    BASE_URL = args.base.rstrip("/")
    NETWORK_TIMEOUT = max(1.0, float(args.timeout))
    admin_password = load_admin_password(args)
    if not admin_password:
        print("缺少管理员密码：请通过 --env-file 的 ADMIN_PASSWORD、--admin-password 或 ITSM_ACCEPTANCE_ADMIN_PASSWORD 提供（不会打印密码）。", file=sys.stderr)
        return 2
    dsn = args.dsn or os.environ.get("ITSM_ACCEPTANCE_DSN", "")
    db = DBProbe(dsn)
    state = State(args, admin_password, db)
    state.not_run.append(
        "真实浏览器/Playwright 验收：本脚本不启动浏览器与前端依赖，等待统一验收环境；"
        "现有 Playwright 用例位于 itsm-frontend/tests/e2e/（如 service-catalog.spec.ts），报告中的『前端预期展示』供浏览器验收对照。"
    )
    steps = []
    for fn in (step_s00, step_s01, step_s02, step_s03, step_s04, step_s05, step_s06, step_s07,
               step_s08, step_s09, step_s10, step_s11, step_s12, step_s13, step_s14):
        try:
            step = fn(state)
        except Exception as exc:  # noqa: BLE001 - 验收脚本需把未预期异常落到步骤结果而非丢失报告
            step = Step("ERR", "未预期异常：%s" % fn.__name__, "unknown")
            step.assert_true("步骤执行异常", "无异常", "%s: %s" % (type(exc).__name__, str(exc)[:500]), False)
            step.add_note("脚本内部异常，后续步骤可能缺少前置状态。")
        steps.append(step)
        print("[%s] %s %s" % (step.result(), step.id, step.title))
        if step.blocked_reason:
            print("          BLOCKED: %s" % step.blocked_reason)
        if step.not_run_reason:
            print("          NOT_RUN: %s" % step.not_run_reason)

    serialized = [s.as_dict() for s in steps]
    counts = {key: 0 for key in ("PASS", "FAIL", "BLOCKED", "NOT_RUN")}
    for item in serialized:
        counts[item["result"]] += 1
    results = [item["result"] for item in serialized]
    if "FAIL" in results:
        overall = "FAIL"
    elif "BLOCKED" in results:
        overall = "BLOCKED"
    elif all(r == "NOT_RUN" for r in results):
        overall = "NOT_RUN"
    else:
        overall = "PASS"

    gaps = []
    for item in serialized:
        for gap in item.get("productGaps", []):
            if gap not in gaps:
                gaps.append(gap)
    accounts = [acc.summary() for acc in state.accounts]
    report = {
        "meta": {
            "generatedAt": now_iso(),
            "scenario": state.scenario,
            "base": BASE_URL,
            "frontendBase": args.frontend_base,
            "tenantId": state.admin.tenant_id,
            "tenantCode": state.admin.tenant_code or args.tenant_code or "default",
            "dbProbeEnabled": db.enabled,
            "withCrossTenant": bool(args.with_cross_tenant),
            "cleanup": bool(args.cleanup),
            "pollTimeoutSeconds": args.poll_timeout,
            "pollIntervalSeconds": args.poll_interval,
            "script": str(Path(__file__).resolve()),
        },
        "overall": overall,
        "summary": counts,
        "primary": {
            "catalogId": state.catalog_id,
            "approvalChainId": state.chain_id,
            "serviceRequestId": state.sr_id,
        },
        "accounts": accounts,
        "notRun": state.not_run,
        "productGaps": gaps,
        "steps": serialized,
    }
    json_path = resolve_json_path(args.json)
    md_path = resolve_json_path(args.md)
    json_path.parent.mkdir(parents=True, exist_ok=True)
    md_path.parent.mkdir(parents=True, exist_ok=True)
    json_path.write_text(json.dumps(report, ensure_ascii=False, indent=2, default=str) + "\n", encoding="utf-8")
    md_path.write_text(render_markdown(report), encoding="utf-8")
    print("")
    print("Overall: %s (PASS %d / FAIL %d / BLOCKED %d / NOT_RUN %d)" % (
        overall, counts["PASS"], counts["FAIL"], counts["BLOCKED"], counts["NOT_RUN"],
    ))
    print("JSON: %s" % json_path)
    print("Markdown: %s" % md_path)
    for gap in gaps:
        print("GAP: %s" % gap)
    return 0 if overall in ("PASS", "BLOCKED", "NOT_RUN") else 1


if __name__ == "__main__":
    sys.exit(main())
