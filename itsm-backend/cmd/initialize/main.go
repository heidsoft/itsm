package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"itsm-backend/common/tenantctx"
	"itsm-backend/config"
	"itsm-backend/database"
	"itsm-backend/ent/tenant"
	"itsm-backend/internal/initialization"
	"itsm-backend/pkg/bootstrap"
	"itsm-backend/pkg/seeder"

	"go.uber.org/zap"
)

func main() {
	action := flag.String("action", "status", "plan|apply|status|verify|retry|audit-tenants|install-industrial|disable-industrial|generate-bootstrap-token")
	releaseVersion := flag.String("release-version", os.Getenv("ITSM_RELEASE_VERSION"), "release version")
	requestedBy := flag.String("requested-by", "operator", "audited requester identity")
	bootstrapToken := flag.String("bootstrap-token", "", "bootstrap token for first admin creation (used with apply action)")
	tenantStatus := flag.String("tenant-status", "active", "filter tenants by status for audit-tenants (use \"all\" to include every status)")
	targetTenantID := flag.Int("target-tenant-id", 0, "tenant ID for industrial template operations")
	flag.Parse()

	cfg, err := config.LoadConfig()
	if err != nil {
		exitf("load config: %v", err)
	}
	logger, err := zap.NewProduction()
	if err != nil {
		exitf("initialize logger: %v", err)
	}
	defer logger.Sync()
	sugar := logger.Sugar()
	client, err := database.InitDatabaseWithRLS(&cfg.Database, &cfg.RLS, sugar)
	if err != nil {
		exitf("connect database: %v", err)
	}
	defer client.Close()

	assembly, err := seeder.NewProductionAssembly(database.GetRawDB(), client, sugar, cfg)
	if err != nil {
		exitf("assemble production initialization: %v", err)
	}
	engine := assembly.Engine
	store := assembly.Store
	components := assembly.Components
	productSeeder := assembly.Seeder
	scope := seeder.PlatformScope()
	ctx := tenantctx.SystemContext(
		context.Background(),
		"initialization:cli",
		"operator requested "+*action,
	)

	switch strings.ToLower(strings.TrimSpace(*action)) {
	case "generate-bootstrap-token":
		// Generate a new bootstrap token for first admin creation.
		tenantID := flag.Int("tenant-id", 1, "tenant ID for the bootstrap token")
		flag.Parse()
		tokenMgr := bootstrap.NewBootstrapTokenManager(client, sugar)
		rawToken, err := tokenMgr.GenerateToken(ctx, *tenantID)
		if err != nil {
			exitf("generate bootstrap token: %v", err)
		}
		// Output only the raw token (shown once).
		fmt.Printf("=== BOOTSTRAP TOKEN (shown only once) ===\n%s\n=== USE THIS TOKEN TO CREATE FIRST ADMIN ===\n", rawToken)
		writeJSON(map[string]any{
			"token":     rawToken,
			"tenant_id": *tenantID,
			"ttl_hours": "24",
			"usage":     "POST /api/v1/bootstrap/create-admin with {\"token\": \"<token>\", \"password\": \"<admin_password>\"}",
		})

	case "plan":
		plans, err := engine.Plan(ctx, scope)
		if err != nil {
			exitf("plan initialization: %v", err)
		}
		writeJSON(plans)
	case "apply", "retry":
		request, err := seeder.PlatformRequest(*requestedBy, *releaseVersion, false)
		if err != nil {
			exitf("prepare initialization request: %v", err)
		}

		// If bootstrap token is provided, consume it to create admin.
		if *bootstrapToken != "" {
			tokenMgr := bootstrap.NewBootstrapTokenManager(client, sugar)
			adminPassword := os.Getenv("ADMIN_PASSWORD")
			if adminPassword == "" {
				exitf("ADMIN_PASSWORD env var is required when using bootstrap token")
			}
			// Get default tenant ID.
			t, err := client.Tenant.Query().Where(tenant.CodeEQ("default")).First(ctx)
			if err != nil {
				exitf("get default tenant: %v", err)
			}
			userID, err := tokenMgr.ConsumeToken(ctx, *bootstrapToken, t.ID, adminPassword)
			if err != nil {
				exitf("consume bootstrap token: %v", err)
			}
			writeJSON(map[string]any{"user_id": userID, "status": "admin_created_via_bootstrap_token"})
			return
		}

		runID, err := engine.Apply(ctx, request)
		if err != nil {
			exitf("initialization run %d failed: %v", runID, err)
		}
		writeJSON(map[string]any{"runId": runID, "status": "succeeded"})
	case "install-industrial", "disable-industrial":
		disable := strings.EqualFold(strings.TrimSpace(*action), "disable-industrial")
		runID, err := assembly.ApplyIndustrialTemplate(ctx, *targetTenantID, *requestedBy, *releaseVersion, disable)
		if err != nil {
			exitf("industrial template run %d: %v", runID, err)
		}
		writeJSON(map[string]any{"runId": runID, "tenantId": *targetTenantID, "disabled": disable})
	case "audit-tenants":
		// 只读：逐租户跑产品基线的逐组件验证，输出差异报告；
		// 这是前滚修复方案的输入，不做任何写入。
		statusFilter := *tenantStatus
		if strings.EqualFold(statusFilter, "all") {
			statusFilter = ""
		}
		audits, err := productSeeder.AuditTenantBaselines(ctx, statusFilter)
		if err != nil {
			exitf("audit tenant baselines: %v", err)
		}
		writeJSON(audits)
	case "status":
		status, err := store.Status(ctx, scope)
		if err != nil {
			exitf("read initialization status: %v", err)
		}
		writeJSON(status)
	case "verify":
		plans, err := engine.Plan(ctx, scope)
		if err != nil {
			exitf("plan verification: %v", err)
		}
		componentByName := make(map[string]initialization.Initializer, len(components))
		for _, component := range components {
			componentByName[component.Name()] = component
		}
		for _, plan := range plans {
			if err := componentByName[plan.Component].Verify(ctx, scope, plan); err != nil {
				exitf("verify %s: %v", plan.Component, err)
			}
		}
		writeJSON(map[string]any{"status": "verified", "components": len(plans)})
	default:
		exitf("unsupported action %q", *action)
	}
}

func writeJSON(value any) {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(value); err != nil {
		exitf("encode output: %v", err)
	}
}

func exitf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
