#!/bin/bash
#
# ITSM Production Deployment Script v3.0
#
# Production-grade deployment following open-source best practices:
#   - 5-phase pipeline: validate → backup → build → deploy → verify
#   - Deploy lock to prevent concurrent deploys
#   - Automatic rollback on failure
#   - Timed operations with clear progress
#   - Build output suppression (clean by default, --verbose for full)
#   - Trap-based cleanup on SIGINT/SIGTERM
#   - Pre-flight security checks (no default passwords)
#   - Smoke test after deploy
#   - Backup rotation (keep last 5)
#
# Usage:
#   ./scripts/deploy-prod.sh [command] [options]
#
# Commands:
#   init        Create .env.prod with generated secrets
#   deploy      Full deploy (validate → backup → build → deploy → verify)
#   rollback    Rollback to previous deployment
#   backup      Backup database only
#   status      Show production service status
#   health      Run production health checks
#   logs        Tail production logs
#   down        Stop production environment
#   help        Show help
#
# Options:
#   --skip-backup    Skip database backup before deploy
#   --skip-build     Use existing images (no rebuild)
#   --dry-run        Preview without executing
#   --verbose        Show full build output
#   -h, --help       Show help
#

set -euo pipefail

# Enable BuildKit so the multi-stage Dockerfiles can use cache mounts +
# inline layer caching (faster, smaller rebuilds).
export DOCKER_BUILDKIT=1

# ============================================================
# Bootstrap: load shared library
# ============================================================
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib/common.sh
source "${SCRIPT_DIR}/lib/common.sh"

PROJECT_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# ============================================================
# Constants
# ============================================================
COMPOSE_PROD="$PROJECT_ROOT/docker-compose.prod.yml"
ENV_FILE="$PROJECT_ROOT/.env.prod"
BACKUP_DIR="$PROJECT_ROOT/backups"
LOG_DIR="$PROJECT_ROOT/logs"

BACKEND_URL="http://localhost:8090"
HEALTH_PATH="/api/v1/health"
# Frontend port 3000 is NOT published to the host (see docker-compose.prod.yml):
# browser traffic must go through nginx so audit logs keep the real client IP.
# A host-side curl can therefore never see the frontend, so health is judged
# from the container's Docker healthcheck instead.
FRONTEND_CONTAINER="itsm-frontend-prod"
NGINX_URL="http://localhost"

DEPLOY_STATE_DIR="$PROJECT_ROOT/.deploy"
CURRENT_STATE="$DEPLOY_STATE_DIR/current"
PREVIOUS_STATE="$DEPLOY_STATE_DIR/previous"
DEPLOY_LOCK="$DEPLOY_STATE_DIR/deploy.lock"

# ============================================================
# Parse arguments
# ============================================================
COMMAND="deploy"
SKIP_BACKUP=false
SKIP_BUILD=false
DRY_RUN=false
VERBOSE=false
LOG_SERVICE=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        init|deploy|rollback|backup|status|health|logs|down|help)
            COMMAND="$1"; shift ;;
        --skip-backup) SKIP_BACKUP=true; shift ;;
        --skip-build)  SKIP_BUILD=true;  shift ;;
        --dry-run)     DRY_RUN=true;     shift ;;
        --verbose)     VERBOSE=true;     shift ;;
        -h|--help)     COMMAND="help";   shift ;;
        *)
            if [[ "$COMMAND" == "logs" && -z "$LOG_SERVICE" ]]; then
                LOG_SERVICE="$1"
                shift
            else
                log_error "Unknown option: $1"
                COMMAND="help"
                shift
            fi
            ;;
    esac
done

export VERBOSE

# ============================================================
# Deploy lock + trap cleanup
# ============================================================
mkdir -p "$DEPLOY_STATE_DIR" "$BACKUP_DIR" "$LOG_DIR"

acquire_lock() {
    $DRY_RUN && return 0
    deploy_lock_acquire "$DEPLOY_LOCK" || return 1
    on_exit "deploy_lock_release"
}

# ============================================================
# Utility: run or dry-run
# ============================================================
run() {
    if $DRY_RUN; then
        echo -e "  ${YELLOW}[DRY-RUN]${NC} $*"
    else
        "$@"
    fi
}

generate_secret() {
    local bytes="${1:-32}"
    if command -v openssl &>/dev/null; then
        openssl rand -base64 "$bytes" | tr -d '\n'
    elif command -v python3 &>/dev/null; then
        python3 - "$bytes" <<'PY'
import secrets
import string
import sys

size = int(sys.argv[1])
alphabet = string.ascii_letters + string.digits + "_@%+=:,.~-"
print("".join(secrets.choice(alphabet) for _ in range(size)), end="")
PY
    else
        date "+%s%N"
    fi
}

generate_hex() {
    local bytes="${1:-16}"
    if command -v openssl &>/dev/null; then
        openssl rand -hex "$bytes"
    elif command -v python3 &>/dev/null; then
        python3 - "$bytes" <<'PY'
import secrets
import sys
print(secrets.token_hex(int(sys.argv[1])), end="")
PY
    else
        date "+%s%N"
    fi
}

set_env_value() {
    local file="$1" key="$2" value="$3"
    local tmp
    tmp="$(mktemp)"
    awk -v key="$key" -v value="$value" '
        BEGIN { replaced = 0 }
        $0 ~ "^" key "=" {
            print key "=" value
            replaced = 1
            next
        }
        { print }
        END {
            if (replaced == 0) {
                print key "=" value
            }
        }
    ' "$file" > "$tmp"
    mv "$tmp" "$file"
}

init_prod_env() {
    log_phase "Production Environment Initialization"

    if [[ -f "$ENV_FILE" ]]; then
        log_warn ".env.prod already exists: $ENV_FILE"
        log_info "Edit it directly, or move it away before running init again."
        return 0
    fi

    if [[ ! -f "$PROJECT_ROOT/.env.prod.example" ]]; then
        log_error ".env.prod.example not found"
        return 1
    fi

    cp "$PROJECT_ROOT/.env.prod.example" "$ENV_FILE"
    set_env_value "$ENV_FILE" "DB_PASSWORD" "$(generate_secret 36)"
    set_env_value "$ENV_FILE" "REDIS_PASSWORD" "$(generate_secret 36)"
    set_env_value "$ENV_FILE" "JWT_SECRET" "$(generate_secret 48)"
    set_env_value "$ENV_FILE" "ADMIN_PASSWORD" "$(generate_secret 24)"
    set_env_value "$ENV_FILE" "MINIO_ACCESS_KEY" "itsm_$(generate_hex 12)"
    set_env_value "$ENV_FILE" "MINIO_SECRET_KEY" "$(generate_secret 36)"
    set_env_value "$ENV_FILE" "GRAFANA_ADMIN_PASSWORD" "$(generate_secret 24)"

    chmod 600 "$ENV_FILE"
    mkdir -p "$BACKUP_DIR" "$LOG_DIR" "$PROJECT_ROOT/uploads" "$PROJECT_ROOT/config"

    log_success "Created .env.prod with generated secrets"
    log_warn "Review CORS_ALLOWED_ORIGINS, domain/SSL settings, and LLM provider before deploy."
    log_info "Next: ./scripts/deploy-prod.sh deploy"
}

# ============================================================
# Phase 1: Pre-flight validation
# ============================================================
preflight_checks() {
    log_phase "Phase 1/5: Pre-flight Validation"
    local errors=0

    # Docker
    if ! command -v docker &>/dev/null; then
        log_error "Docker is not installed"; errors=$((errors + 1))
    elif ! docker info &>/dev/null 2>&1; then
        log_error "Docker daemon is not running"; errors=$((errors + 1))
    else
        log_success "Docker available"
    fi

    if ! $DRY_RUN && ! command -v jq >/dev/null; then
        log_error "jq is required for API login verification"; errors=$((errors + 1))
    fi

    # Docker Compose
    if ! dc version &>/dev/null 2>&1; then
        log_error "Docker Compose v2 not available"; errors=$((errors + 1))
    else
        log_success "Docker Compose v2 available"
    fi

    # Compose file
    if [[ ! -f "$COMPOSE_PROD" ]]; then
        log_error "docker-compose.prod.yml not found"; errors=$((errors + 1))
    else
        log_success "docker-compose.prod.yml found"
    fi

    # .env.prod
    if [[ ! -f "$ENV_FILE" ]]; then
        log_error ".env.prod not found. Run: ./scripts/deploy-prod.sh init"
        errors=$((errors + 1))
    else
        log_success ".env.prod found"
        source_env_file "$ENV_FILE"

        # Required variables
        local required=("DB_PASSWORD" "REDIS_PASSWORD" "JWT_SECRET" "ADMIN_PASSWORD" "MINIO_ACCESS_KEY" "MINIO_SECRET_KEY")
        for var in "${required[@]}"; do
            if [[ -z "${!var:-}" ]]; then
                log_error "$var not set in .env.prod"; errors=$((errors + 1))
            else
                log_success "$var is set"
            fi
        done

        # Security: no default/dev values
        if ! check_prod_secrets; then
            errors=$((errors + 1))
        fi

        if [[ "${#JWT_SECRET}" -lt 32 ]]; then
            log_error "JWT_SECRET must be at least 32 characters"
            errors=$((errors + 1))
        fi

        if ! dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" config >/dev/null; then
            log_error "docker-compose.prod.yml validation failed"
            errors=$((errors + 1))
        else
            log_success "docker-compose.prod.yml config is valid"
        fi
    fi

    # Disk space
    if ! require_disk_space 2; then
        errors=$((errors + 1))
    fi

    # Ports
    for port in 8090 3000; do
        if port_in_use "$port"; then
            log_warn "Port $port is in use (will fail if container can't bind)"
        fi
    done

    if [[ $errors -gt 0 ]]; then
        log_error "Pre-flight failed with $errors error(s)"
        return 1
    fi
    log_success "All pre-flight checks passed"
}

# ============================================================
# Phase 2: Backup
# ============================================================
backup_database() {
    log_phase "Phase 2/5: Database Backup"

    if $SKIP_BACKUP; then
        log_warn "Backup skipped (--skip-backup)"
        return 0
    fi

    local timestamp; timestamp=$(date +%Y%m%d_%H%M%S)
    local backup_file="$BACKUP_DIR/itsm_prod_${timestamp}.sql.gz"

    local running_containers
    if ! running_containers=$(docker ps --format '{{.Names}}'); then
        log_error "Unable to determine whether PostgreSQL is running"
        return 1
    fi
    if grep -Fxq "itsm-postgres-prod" <<< "$running_containers"; then
        log_info "Creating database backup..."
        if $DRY_RUN; then
            run echo "Would backup to $backup_file"
        else
            local start; start=$(timer_start)
            local pending_backup
            if ! pending_backup=$(mktemp "${backup_file}.XXXXXX"); then
                log_error "Unable to create temporary database backup"
                return 1
            fi
            if ! (set -o pipefail; docker exec itsm-postgres-prod pg_dump -U "${DB_USER:-itsm}" -d "${DB_NAME:-itsm_prod}" \
                | gzip > "$pending_backup") || ! gzip -t "$pending_backup" || ! mv "$pending_backup" "$backup_file"; then
                rm -f "$pending_backup"
                log_error "Database backup failed"
                return 1
            fi
            local size; size=$(du -h "$backup_file" | cut -f1)
            timer_end "$start" "Database backup"
            log_success "Backup: $backup_file ($size)"

            # Rotate: keep last 5
            ls -t "$BACKUP_DIR"/itsm_prod_*.sql.gz 2>/dev/null | tail -n +6 | xargs -r rm -f
            log_info "Rotated old backups (keeping last 5)"
        fi
    else
        log_warn "PostgreSQL container not running, skipping backup"
    fi
}

# ============================================================
# Phase 3: Build images
# ============================================================
build_images() {
    log_phase "Phase 3/5: Build Images"

    if $SKIP_BUILD; then
        log_warn "Build skipped (--skip-build)"
        return 0
    fi

    # Backend
    log_step "Building backend image"
    local start; start=$(timer_start)
    if $DRY_RUN; then
        run echo "Would build itsm-backend:prod"
    elif ! dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" build --build-arg BUILDKIT_INLINE_CACHE=1 itsm-backend; then
        log_error "Backend image build failed"
        return 1
    fi
    timer_end "$start" "Backend image build"
    if $DRY_RUN; then
        log_info "Backend image build planned"
    else
        log_success "Backend image built"
    fi

    # Frontend
    log_step "Building frontend image"
    start=$(timer_start)
    if $DRY_RUN; then
        run echo "Would build itsm-frontend:prod"
    elif ! dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" build --build-arg BUILDKIT_INLINE_CACHE=1 itsm-frontend; then
        log_error "Frontend image build failed"
        return 1
    fi
    timer_end "$start" "Frontend image build"
    if $DRY_RUN; then
        log_info "Frontend image build planned"
    else
        log_success "Frontend image built"
    fi

}

# ============================================================
# Phase 4: Deploy services
# ============================================================
deploy_services() {
    log_phase "Phase 4/5: Deploy Services"
    local start; start=$(timer_start)

    # Pull infrastructure images (with retry)
    log_step "Pulling infrastructure images"
    if ! $DRY_RUN; then
        local pull_retries=0
        while [ $pull_retries -lt 3 ]; do
            if dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" pull postgres redis 2>/dev/null; then
                break
            fi
            pull_retries=$((pull_retries + 1))
            log_warn "Pull attempt $pull_retries failed, retrying..."
            sleep 5
        done
    fi

    # Start infrastructure
    log_step "Starting infrastructure (PostgreSQL, Redis, MinIO)"
    if ! run dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" up -d postgres redis; then
        log_error "Failed to start production infrastructure"
        return 1
    fi

    log_info "Waiting for infrastructure..."
    if ! $DRY_RUN; then
        local infra_ok=true
        for svc in itsm-postgres-prod itsm-redis-prod; do
            if ! wait_for_container_healthy "$svc" 45; then
                log_error "$svc not healthy after 45s"
                infra_ok=false
            fi
        done
        if ! $infra_ok; then
            dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=30 postgres redis
            return 1
        fi
        log_success "Infrastructure healthy"
    fi

    # Start backend
    log_step "Starting backend service"
    if ! run dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" up -d itsm-backend; then
        log_error "Failed to start backend or complete database initialization"
        dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=50 itsm-init itsm-backend
        return 1
    fi

    log_info "Waiting for backend health check (up to 120s)..."
    if ! $DRY_RUN; then
        if wait_for_http "${BACKEND_URL}${HEALTH_PATH}" "backend" 120; then
            log_success "Backend is healthy"
        else
            log_error "Backend failed to start within 120s"
            dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=50 itsm-backend
            return 1
        fi
    fi

    # Start frontend
    log_step "Starting frontend service"
    if ! run dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" up -d itsm-frontend; then
        log_error "Failed to start frontend"
        return 1
    fi

    log_info "Waiting for frontend..."
    if ! $DRY_RUN; then
        if wait_for_container_healthy "$FRONTEND_CONTAINER" 60; then
            log_success "Frontend is healthy"
        else
            log_error "Frontend failed to start"
            dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=50 itsm-frontend
            return 1
        fi
    fi

    # Start nginx (public entrypoint on :80/:443) and the background worker.
    # Historically these were never started by the main deploy path, so a
    # "successful" deployment served no traffic and ran no SLA / escalation /
    # indexing schedules. Both must be part of the main flow.
    log_step "Starting nginx and background worker"
    if ! run dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" up -d nginx itsm-worker; then
        log_error "Failed to start nginx or itsm-worker"
        dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=50 nginx itsm-worker
        return 1
    fi

    if ! $DRY_RUN; then
        # nginx is the public entrypoint: verify it actually serves traffic
        # through :80 rather than trusting the direct backend/frontend probes.
        if wait_for_http "http://localhost/health" "nginx" 60; then
            log_success "Nginx is healthy"
        else
            log_error "Nginx did not serve /health on :80 within 60s"
            dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=50 nginx
            return 1
        fi

        # The worker exposes a container healthcheck.
        if wait_for_container_healthy "itsm-worker-prod" 60; then
            log_success "Worker is healthy"
        else
            log_error "Worker did not reach healthy state; background work may be unavailable"
            dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs --tail=50 itsm-worker
            return 1
        fi
    fi

    timer_end "$start" "Service deployment"
    if $DRY_RUN; then
        log_info "Service deployment plan generated"
    else
        log_success "All services deployed"
    fi
}

# ============================================================
# Phase 5: Verify deployment
# ============================================================
verify_deployment() {
    log_phase "Phase 5/5: Verify Deployment"
    local errors=0

    # Verify readiness with the exact HTTP status.
    local ready_status
    if ready_status=$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "${BACKEND_URL}/api/v1/readyz") && [[ "$ready_status" == 200 ]]; then
        log_success "Backend: ready"
    else
        log_error "Backend: readiness check failed (HTTP=${ready_status:-000})"; errors=$((errors + 1))
    fi

    # Frontend
    if wait_for_container_healthy "$FRONTEND_CONTAINER" 5; then
        log_success "Frontend: healthy"
    else
        log_error "Frontend: unhealthy"; errors=$((errors + 1))
    fi

    # Containers
    for c in itsm-postgres-prod itsm-redis-prod itsm-nginx-prod itsm-worker-prod; do
        if wait_for_container_healthy "$c" 5; then
            log_success "$c: healthy"
        else
            log_error "$c: unhealthy"; errors=$((errors + 1))
        fi
    done

    # Preflight loads ADMIN_PASSWORD from the deployment environment.
    log_info "Running API smoke test..."
    local login_payload login_response
    if [[ -n "${ADMIN_PASSWORD:-}" ]] &&
        login_payload=$(jq -nc --arg password "$ADMIN_PASSWORD" '{username: "admin", password: $password}') &&
        login_response=$(curl -sS --max-time 10 -w '\n%{http_code}' \
            -X POST "${BACKEND_URL}/api/v1/auth/login" \
            -H "Content-Type: application/json" --data "$login_payload") &&
        [[ "${login_response##*$'\n'}" == "200" ]] &&
        jq -e '.code == 0' <<< "${login_response%$'\n'*}" >/dev/null; then
        log_success "API login: passed"
    else
        log_error "API login: failed"; errors=$((errors + 1))
    fi

    [[ $errors -gt 0 ]] && return 1
    log_success "All verification checks passed"
}

# ============================================================
# Rollback
# ============================================================
record_verified_deployment() {
    local backend frontend worker pending
    backend=$(docker inspect --format='{{.Image}}' itsm-backend-prod) || return 1
    frontend=$(docker inspect --format='{{.Image}}' "$FRONTEND_CONTAINER") || return 1
    worker=$(docker inspect --format='{{.Image}}' itsm-worker-prod) || return 1
    [[ "$worker" == "$backend" ]] || return 1
    [[ "$backend" =~ ^sha256:[0-9a-f]{64}$ && "$frontend" =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
    pending=$(mktemp "${CURRENT_STATE}.XXXXXX") || return 1
    if ! {
        printf 'deploy_time=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
        printf 'git_commit=%s\n' "$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
        printf 'version=%s\nbackend_digest=%s\nfrontend_digest=%s\n' "$VERSION" "$backend" "$frontend"
    } > "$pending" || ! mv "$pending" "$CURRENT_STATE"; then
        rm -f "$pending"
        return 1
    fi
}

do_rollback() {
    log_phase "Rollback"
    if [[ ! -f "$PREVIOUS_STATE" ]]; then
        log_error "No previous deployment state found for rollback"
        return 1
    fi

    local version backend frontend
    version=$(sed -n 's/^version=//p' "$PREVIOUS_STATE")
    backend=$(sed -n 's/^backend_digest=//p' "$PREVIOUS_STATE")
    frontend=$(sed -n 's/^frontend_digest=//p' "$PREVIOUS_STATE")
    if [[ ! "$version" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ||
          ! "$backend" =~ ^sha256:[0-9a-f]{64}$ || ! "$frontend" =~ ^sha256:[0-9a-f]{64}$ ]]; then
        log_error "Previous deployment state has no verified application image identities"
        return 1
    fi
    if $DRY_RUN; then
        log_info "Rollback plan: restore application images for $version"
        return 0
    fi

    # Ensure local tags still identify the exact images in the verified record.
    if [[ "$(docker image inspect --format='{{.Id}}' "itsm-backend:$version")" != "$backend" ||
          "$(docker image inspect --format='{{.Id}}' "itsm-frontend:$version")" != "$frontend" ]]; then
        log_error "Previous application images are unavailable under their recorded tags"
        return 1
    fi
    if ! (export VERSION="$version"; dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" \
        up -d --no-build --pull never itsm-backend itsm-worker itsm-frontend nginx); then
        log_error "Rollback could not start the recorded application version"
        return 1
    fi
    if ! verify_deployment ||
        [[ "$(docker inspect --format='{{.Image}}' itsm-backend-prod)" != "$backend" ||
           "$(docker inspect --format='{{.Image}}' itsm-worker-prod)" != "$backend" ||
           "$(docker inspect --format='{{.Image}}' "$FRONTEND_CONTAINER")" != "$frontend" ]]; then
        log_error "Rollback failed application image or readiness verification"
        return 1
    fi
    cp "$PREVIOUS_STATE" "$CURRENT_STATE" || return 1
    log_success "Rollback verified: $version"
}

# ============================================================
# Status / health / logs
# ============================================================
show_status() {
    echo ""
    if [[ -f "$CURRENT_STATE" ]]; then
        local _deploy_time _git_commit
        _deploy_time=$(grep '^deploy_time=' "$CURRENT_STATE" | cut -d= -f2-)
        _git_commit=$(grep '^git_commit=' "$CURRENT_STATE" | cut -d= -f2-)
        print_banner "ITSM Production Environment" \
            "Deploy: ${CYAN}${_deploy_time}${NC}  Commit: ${CYAN}${_git_commit}${NC}"
    else
        print_banner "ITSM Production Environment"
    fi
    dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" ps 2>/dev/null || echo "  No containers running"
    echo ""
}

show_health() {
    log_step "Production health checks"
    echo ""

    # HTTP endpoints
    if wait_for_http "${BACKEND_URL}${HEALTH_PATH}" "backend" 5; then
        log_success "Backend: healthy"
    else
        log_error "Backend: unreachable"
    fi

    local fe_health; fe_health=$(docker inspect --format='{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$FRONTEND_CONTAINER" 2>/dev/null || echo "missing")
    if [[ "$fe_health" == "healthy" ]]; then
        log_success "Frontend: healthy ($FRONTEND_CONTAINER)"
    else
        log_error "Frontend: $fe_health ($FRONTEND_CONTAINER)"
    fi

    local ng_code; ng_code=$(curl -sf -o /dev/null -w '%{http_code}' "$NGINX_URL/" 2>/dev/null || echo "000")
    if [[ "$ng_code" == 2?? || "$ng_code" == 3?? ]]; then
        log_success "nginx -> frontend: HTTP $ng_code"
    else
        log_error "nginx -> frontend: HTTP $ng_code"
    fi

    # Containers
    for c in itsm-postgres-prod itsm-redis-prod itsm-backend-prod itsm-frontend-prod itsm-nginx-prod itsm-worker-prod; do
        if container_running "$c"; then
            local started; started=$(docker inspect --format='{{.State.StartedAt}}' "$c" 2>/dev/null | cut -d'.' -f1 || echo "?")
            log_success "$c: running since $started"
        else
            log_error "$c: not running"
        fi
    done

    # Disk
    log_info "Docker disk usage:"
    docker system df 2>/dev/null || true
}

show_logs() {
    local service="${1:-}"
    if [[ -n "$service" ]]; then
        dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs -f --tail=100 "$service"
    else
        dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" logs -f --tail=100
    fi
}

stop_production() {
    log_step "Stopping production environment"
    dc --env-file "$ENV_FILE" -f "$COMPOSE_PROD" down
    log_success "Production environment stopped"
}

# ============================================================
# Full deploy pipeline
# ============================================================
full_deploy() {
    local total_start; total_start=$(timer_start)

    print_banner "ITSM Production Deployment" \
        "Time: $(date -u +%Y-%m-%dT%H:%M:%SZ)" \
        "Commit: $(git rev-parse --short HEAD 2>/dev/null || echo unknown)"

    # Acquire lock
    acquire_lock || return 1

    # Phase 1
    if ! preflight_checks; then
        log_error "Deployment aborted: pre-flight checks failed"
        exit 1
    fi

    # Phase 2
    if ! backup_database; then
        log_error "Deployment aborted: backup failed"
        exit 1
    fi

    if ! $DRY_RUN && [[ -f "$CURRENT_STATE" ]]; then
        cp "$CURRENT_STATE" "$PREVIOUS_STATE" || return 1
    fi

    # Phase 3
    if ! build_images; then
        log_error "Deployment aborted: build failed"
        exit 1
    fi

    # Phase 4
    if ! deploy_services; then
        log_error "Deploy failed! Attempting rollback..."
        do_rollback || true
        exit 1
    fi

    if $DRY_RUN; then
        local dry_duration; dry_duration=$(( $(date +%s) - total_start ))
        print_banner "Production Dry Run Complete" \
            "Configuration and deployment plan validated." \
            "No images, containers, volumes, or deployment state were changed." \
            "" \
            "Duration: ${CYAN}${dry_duration}s${NC}"
        return 0
    fi

    # Phase 5
    if ! verify_deployment; then
        log_error "Verification failed! Attempting rollback..."
        do_rollback || true
        exit 1
    fi

    if ! record_verified_deployment; then
        log_error "Deployment verification passed but the running image state could not be recorded"
        return 1
    fi

    local duration; duration=$(( $(date +%s) - total_start ))
    local mins=$((duration / 60)) secs=$((duration % 60))

    print_banner "Deployment Successful!" \
        "$(status_row "Frontend" "running" "$NGINX_URL (via nginx)")" \
        "$(status_row "Backend" "running" "$BACKEND_URL")" \
        "$(status_row "API Docs" "running" "${BACKEND_URL}/swagger")" \
        "" \
        "Duration: ${CYAN}${mins}m ${secs}s${NC}" \
        "" \
        "${YELLOW}Configure DNS and SSL for public access${NC}"
}

# ============================================================
# Help
# ============================================================
show_help() {
    print_banner "ITSM Production Deployment Script v${ITSM_SCRIPT_VERSION}"
    cat <<EOF
Usage: $(basename "$0") [command] [options]

${BOLD}Commands:${NC}
  init        Create .env.prod with generated secrets
  deploy      Full deploy (validate → backup → build → deploy → verify)
  rollback    Rollback to previous deployment
  backup      Backup database only
  status      Show production service status
  health      Run production health checks
  logs [svc]  Tail production logs
  down        Stop production environment
  help        Show this help

${BOLD}Options:${NC}
  --skip-backup    Skip database backup before deploy
  --skip-build     Use existing images (no rebuild)
  --dry-run        Preview without executing
  --verbose        Show full build output
  -h, --help       Show help

${BOLD}Prerequisites:${NC}
  1. ./scripts/deploy-prod.sh init
  2. Review .env.prod and set domain/SSL/LLM values
  3. Ensure ports 3000 and 8090 are available

${BOLD}Examples:${NC}
  $(basename "$0") init                      # Generate .env.prod secrets
  $(basename "$0") deploy                    # Full production deploy
  $(basename "$0") deploy --dry-run          # Preview without deploying
  $(basename "$0") deploy --skip-build       # Deploy with existing images
  $(basename "$0") deploy --verbose          # Full build output
  $(basename "$0") rollback                  # Rollback to previous version
  $(basename "$0") health                    # Check service health
  $(basename "$0") logs itsm-backend-prod    # View backend logs
  $(basename "$0") backup                    # Backup database only
EOF
}

# ============================================================
# Entry point
# ============================================================
case "$COMMAND" in
    init)     init_prod_env ;;
    deploy)   full_deploy ;;
    rollback)
        acquire_lock || exit 1
        source_env_file "$ENV_FILE" || exit 1
        do_rollback
        ;;
    backup)   backup_database ;;
    status)   show_status ;;
    health)   show_health ;;
    logs)     show_logs "$LOG_SERVICE" ;;
    down)     stop_production ;;
    help)     show_help ;;
    *)
        log_error "Unknown command: $COMMAND"
        show_help
        exit 1
        ;;
esac
