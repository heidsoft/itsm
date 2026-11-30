package service

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"itsm-backend/dto"
	"itsm-backend/ent"
	"itsm-backend/ent/cmdbexporttask"
	"itsm-backend/ent/cmdbimporttask"
	"itsm-backend/ent/configurationitem"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/operationalcommand"
	"itsm-backend/internal/commandbus"

	"entgo.io/ent/dialect"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func cmdbJobFixture(t *testing.T) (*ent.Client, context.Context, *CMDBImportExportService, int, int, int) {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-"))
	client := enttest.Open(t, dialect.SQLite, dsn)
	ctx := context.Background()
	tenantEntity, err := client.Tenant.Create().SetName("CMDB Tenant").SetCode("cmdb-job").
		SetDomain("cmdb-job.example.com").SetStatus("active").Save(ctx)
	require.NoError(t, err)
	operator, err := client.User.Create().SetUsername("cmdb-operator").SetEmail("cmdb@example.com").
		SetName("CMDB Operator").SetPasswordHash("hash").SetRole("admin").SetTenantID(tenantEntity.ID).Save(ctx)
	require.NoError(t, err)
	ciType, err := client.CIType.Create().SetName("Server").SetTenantID(tenantEntity.ID).Save(ctx)
	require.NoError(t, err)
	logger := zap.NewNop().Sugar()
	history := NewCIHistoryService(client, logger)
	tags := NewCITagService(client, logger)
	ciService := NewConfigurationItemService(client, logger, history, tags)
	return client, ctx, NewCMDBImportExportService(client, logger, ciService, tags), tenantEntity.ID, operator.ID, ciType.ID
}

func TestCreateImportTaskAndWorkerProcessAreDurable(t *testing.T) {
	client, ctx, service, tenantID, operatorID, ciTypeID := cmdbJobFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Content-Type", "text/csv")
		_, _ = fmt.Fprintf(response, "Name,CI Type ID,Status,Asset Tag\napi-server,%d,active,asset-001\n", ciTypeID)
	}))
	defer server.Close()

	created, err := service.CreateImportTask(ctx, &dto.ImportCIRequest{
		FileURL: server.URL, FileType: "csv", UpdateMode: "skip",
	}, tenantID, operatorID, "CMDB Operator")
	require.NoError(t, err)
	require.Equal(t, "pending", created.Status)
	ciCount, err := client.ConfigurationItem.Query().Count(ctx)
	require.NoError(t, err)
	require.Zero(t, ciCount)
	command, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandProcessCMDBImport),
	).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "cmdb_import_task", command.AggregateType)

	registry := commandbus.NewRegistry()
	require.NoError(t, registry.Register(commandbus.CommandProcessCMDBImport, service.HandleImportCommand))
	worker := commandbus.NewWorker(client, registry, zap.NewNop().Sugar(), "cmdb-worker")
	processed, err := worker.RunOnce(ctx)
	require.NoError(t, err)
	require.True(t, processed)
	ciCount, err = client.ConfigurationItem.Query().Where(
		configurationitem.TenantIDEQ(tenantID), configurationitem.AssetTagEQ("asset-001"),
	).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, ciCount)
	task, err := client.CMDBImportTask.Query().Where(
		cmdbimporttask.TaskIDEQ(created.TaskID), cmdbimporttask.TenantIDEQ(tenantID),
	).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "completed", task.Status)
	require.Equal(t, 1, task.SuccessCount)
	storedCommand, err := client.OperationalCommand.Get(ctx, command.ID)
	require.NoError(t, err)
	require.Equal(t, commandbus.StatusSucceeded, storedCommand.Status)

	// Simulate recovery after an ambiguous worker outcome. The stable asset key
	// reconciles the row instead of creating a duplicate CI.
	_, err = client.CMDBImportTask.UpdateOneID(task.ID).SetStatus("pending").Save(ctx)
	require.NoError(t, err)
	require.NoError(t, service.HandleImportCommand(ctx, command))
	ciCount, err = client.ConfigurationItem.Query().Where(
		configurationitem.TenantIDEQ(tenantID), configurationitem.AssetTagEQ("asset-001"),
	).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, ciCount)
}

func TestCreateExportTaskSchedulesCommandAndCompletedJobIsIdempotent(t *testing.T) {
	client, ctx, service, tenantID, operatorID, _ := cmdbJobFixture(t)
	created, err := service.CreateExportTask(ctx, &dto.ExportCIRequest{ExportType: "csv"}, tenantID, operatorID, "CMDB Operator")
	require.NoError(t, err)
	command, err := client.OperationalCommand.Query().Where(
		operationalcommand.TenantIDEQ(tenantID),
		operationalcommand.CommandTypeEQ(commandbus.CommandProcessCMDBExport),
	).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "cmdb_export_task", command.AggregateType)
	_, err = client.CMDBExportTask.Update().Where(
		cmdbexporttask.TaskIDEQ(created.TaskID), cmdbexporttask.TenantIDEQ(tenantID),
	).SetStatus("completed").Save(ctx)
	require.NoError(t, err)
	require.NoError(t, service.HandleExportCommand(ctx, command))
}

func TestCMDBJobCommandRejectsCrossTenantAggregate(t *testing.T) {
	client, ctx, service, tenantID, operatorID, _ := cmdbJobFixture(t)
	created, err := service.CreateImportTask(ctx, &dto.ImportCIRequest{
		FileURL: "https://example.invalid/import.csv", FileType: "csv", UpdateMode: "skip",
	}, tenantID, operatorID, "CMDB Operator")
	require.NoError(t, err)
	task, err := client.CMDBImportTask.Query().Where(cmdbimporttask.TaskIDEQ(created.TaskID)).Only(ctx)
	require.NoError(t, err)
	command := &ent.OperationalCommand{
		TenantID: tenantID + 1, CommandType: commandbus.CommandProcessCMDBImport,
		AggregateType: "cmdb_import_task", AggregateID: task.ID,
		Payload: map[string]interface{}{"taskId": task.TaskID},
	}
	require.Error(t, service.HandleImportCommand(ctx, command))
	task, err = client.CMDBImportTask.Get(ctx, task.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", task.Status)
}

func TestParseCIRowRequiresStableReconciliationIdentity(t *testing.T) {
	service := &CMDBImportExportService{}
	request, fieldErrors := service.parseCIRow(
		map[string]string{"Name": "api-server", "CI Type ID": "42"},
		service.buildFieldMap(), map[string]int{"42": 42},
	)
	require.Equal(t, "api-server", request.Name)
	require.Contains(t, fieldErrors, &FieldError{
		Field:   "资产标签/序列号/云资源标识",
		Message: "至少提供资产标签、序列号，或云厂商与云资源ID，以支持幂等导入",
	})
}

func TestSafeCMDBTaskErrorDoesNotPersistProviderDetails(t *testing.T) {
	require.Equal(t, "下载文件失败", safeCMDBTaskError(
		"下载文件失败: Get https://storage.example/file?token=secret: timeout",
	))
	require.Equal(t, "任务执行失败", safeCMDBTaskError("  "))
}

func TestCMDBImportIdentityAndDatesRejectUnsafeRows(t *testing.T) {
	for _, scenario := range []string{"ambiguousAsset", "conflictingCloud", "invalidDates", "uniqueReplay"} {
		t.Run(scenario, func(t *testing.T) {
			client, ctx, service, tenantID, operatorID, ciTypeID := cmdbJobFixture(t)
			t.Cleanup(func() { client.Close() })
			first := client.ConfigurationItem.Create().SetName("first").SetCiType("server").SetCiTypeID(ciTypeID).SetTenantID(tenantID).SetAssetTag("shared").SetSerialNumber("serial-first").SetCloudProvider("aliyun").SetCloudResourceID("cloud-first").SaveX(ctx)
			secondTag := "other"
			if scenario == "ambiguousAsset" {
				secondTag = "shared"
			}
			second := client.ConfigurationItem.Create().SetName("second").SetCiType("server").SetCiTypeID(ciTypeID).SetTenantID(tenantID).SetAssetTag(secondTag).SetSerialNumber("serial-second").SetCloudProvider("aliyun").SetCloudResourceID("cloud-second").SaveX(ctx)
			header := "Name,CI Type ID,Asset Tag,Cloud Provider,Cloud Resource ID,Effective At,Expire At"
			row := fmt.Sprintf("updated,%d,shared,,,,", ciTypeID)
			if scenario == "conflictingCloud" {
				row = fmt.Sprintf("updated,%d,shared,aliyun,cloud-second,,", ciTypeID)
			}
			if scenario == "invalidDates" {
				row = fmt.Sprintf("updated,%d,shared,,,bad-effective,bad-expire", ciTypeID)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, "%s\n%s\n", header, row) }))
			defer server.Close()
			created, err := service.CreateImportTask(ctx, &dto.ImportCIRequest{FileURL: server.URL, FileType: "csv", UpdateMode: "merge"}, tenantID, operatorID, "operator")
			require.NoError(t, err)
			command := client.OperationalCommand.Query().Where(operationalcommand.TenantIDEQ(tenantID)).OnlyX(ctx)
			for attempt := 0; attempt < 2; attempt++ {
				require.NoError(t, service.HandleImportCommand(ctx, command))
				task := client.CMDBImportTask.Query().Where(cmdbimporttask.TaskIDEQ(created.TaskID)).OnlyX(ctx)
				if scenario == "uniqueReplay" {
					require.Equal(t, 1, task.SuccessCount)
					require.Zero(t, task.FailedCount)
					require.Equal(t, "updated", client.ConfigurationItem.GetX(ctx, first.ID).Name)
				} else {
					require.Equal(t, 1, task.FailedCount)
					require.Zero(t, task.SuccessCount)
					require.NotEmpty(t, task.Errors)
					require.EqualValues(t, 2, task.Errors[0]["row_number"])
					details := fmt.Sprint(task.Errors)
					switch scenario {
					case "ambiguousAsset":
						require.Contains(t, details, "身份歧义")
					case "conflictingCloud":
						require.Contains(t, details, "身份冲突")
					case "invalidDates":
						require.Contains(t, details, "effective_at")
						require.Contains(t, details, "bad-effective")
						require.Contains(t, details, "expire_at")
						require.Contains(t, details, "bad-expire")
					}
					require.Equal(t, "first", client.ConfigurationItem.GetX(ctx, first.ID).Name)
				}
				require.Equal(t, "second", client.ConfigurationItem.GetX(ctx, second.ID).Name)
				require.Equal(t, 2, client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).CountX(ctx))
				client.CMDBImportTask.UpdateOneID(task.ID).SetStatus("pending").ExecX(ctx)
			}
		})
	}
}

func TestImportIdentitySaveRegression(t *testing.T) {
	for _, mode := range []string{"create", "overwrite", "merge"} {
		for _, identity := range []string{"asset", "cloud", "success"} {
			t.Run(mode+"/"+identity, func(t *testing.T) {
				client, ctx, service, tenantID, operatorID, ciTypeID := cmdbJobFixture(t)
				_, err := client.ConfigurationItem.Create().SetTenantID(tenantID).SetName("occupied").SetCiTypeID(ciTypeID).SetAssetTag("occupied").SetCloudProvider("aliyun").SetCloudAccountID("account").SetCloudResourceID("occupied").Save(ctx)
				require.NoError(t, err)
				targetID := 0
				if mode != "create" {
					target, err := client.ConfigurationItem.Create().SetTenantID(tenantID).SetName("original").SetCiTypeID(ciTypeID).SetAssetTag("incoming").Save(ctx)
					require.NoError(t, err)
					targetID = target.ID
				}
				db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", strings.ReplaceAll(t.Name(), "/", "-")))
				require.NoError(t, err)
				defer db.Close()
				_, err = db.ExecContext(ctx, `CREATE UNIQUE INDEX ci_asset_tag_tenant_unique ON configuration_items (tenant_id, asset_tag) WHERE asset_tag IS NOT NULL AND asset_tag <> ''`)
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `CREATE UNIQUE INDEX ci_cloud_identity_unique ON configuration_items (tenant_id, cloud_provider, cloud_account_id, cloud_resource_id) WHERE cloud_provider <> '' AND cloud_resource_id <> ''`)
				require.NoError(t, err)
				// Change the identity after lookup to reproduce a competing identity write.
				// The real SQLite index rejects it, and the service transaction must roll back.
				if identity != "success" {
					client.ConfigurationItem.Use(func(next ent.Mutator) ent.Mutator {
						return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
							mutation := m.(*ent.ConfigurationItemMutation)
							if identity == "asset" {
								mutation.SetAssetTag("occupied")
							} else {
								mutation.SetCloudProvider("aliyun")
								mutation.SetCloudAccountID("account")
								mutation.SetCloudResourceID("occupied")
							}
							return next.Mutate(ctx, m)
						})
					})
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = fmt.Fprintf(w, "Name,CI Type ID,Status,Asset Tag\nupdated,%d,active,incoming\n", ciTypeID)
				}))
				defer server.Close()
				updateMode := mode
				if mode == "create" {
					updateMode = "overwrite"
				}
				_, err = service.CreateImportTask(ctx, &dto.ImportCIRequest{FileURL: server.URL, FileType: "csv", UpdateMode: updateMode}, tenantID, operatorID, "operator")
				require.NoError(t, err)
				command, err := client.OperationalCommand.Query().Where(operationalcommand.CommandTypeEQ(commandbus.CommandProcessCMDBImport)).Only(ctx)
				require.NoError(t, err)
				require.NoError(t, service.HandleImportCommand(ctx, command))
				task, err := client.CMDBImportTask.Query().Only(ctx)
				require.NoError(t, err)
				if identity == "success" {
					require.Zero(t, task.FailedCount)
					require.Equal(t, 1, task.SuccessCount)
				} else {
					require.Equal(t, 1, task.FailedCount)
					require.Zero(t, task.SuccessCount)
					require.Len(t, task.Errors, 1)
					expected := "asset_tag 已被其他 CI 占用（同租户）"
					if identity == "cloud" {
						expected = "云身份已被其他 CI 占用"
					}
					require.Equal(t, expected, task.Errors[0]["message"])
				}
				count, err := client.ConfigurationItem.Query().Count(ctx)
				require.NoError(t, err)
				expectedCount := 2
				if mode == "create" && identity != "success" {
					expectedCount = 1
				}
				require.Equal(t, expectedCount, count)
				if targetID != 0 {
					target, err := client.ConfigurationItem.Get(ctx, targetID)
					require.NoError(t, err)
					expectedName := "original"
					if identity == "success" {
						expectedName = "updated"
					}
					require.Equal(t, expectedName, target.Name)
				}
			})
		}
	}
}

func TestCMDBImportWorkerPersistsFailedRowOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		validRow  bool
		status    string
		succeeded int
	}{
		{name: "mixed", validRow: true, status: "partial_success", succeeded: 1},
		{name: "all_failed", status: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, ctx, service, tenantID, operatorID, ciTypeID := cmdbJobFixture(t)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				fmt.Fprintf(w, "Name,CI Type ID,Status,Asset Tag\n,%d,active,invalid\n", ciTypeID)
				if tc.validRow {
					fmt.Fprintf(w, "valid,%d,active,valid\n", ciTypeID)
				}
			}))
			defer server.Close()
			created, err := service.CreateImportTask(ctx, &dto.ImportCIRequest{
				FileURL: server.URL, FileType: "csv", UpdateMode: "skip",
			}, tenantID, operatorID, "CMDB Operator")
			require.NoError(t, err)
			require.Nil(t, created.CompletedAt)

			registry := commandbus.NewRegistry()
			require.NoError(t, registry.Register(commandbus.CommandProcessCMDBImport, service.HandleImportCommand))
			worker := commandbus.NewWorker(client, registry, zap.NewNop().Sugar(), "cmdb-worker")
			processed, err := worker.RunOnce(ctx)
			require.NoError(t, err)
			require.True(t, processed)

			result, err := service.GetImportTaskStatus(ctx, created.TaskID, tenantID)
			require.NoError(t, err)
			require.Equal(t, tc.status, result.Status)
			require.Equal(t, tc.succeeded, result.SuccessCount)
			require.Equal(t, 1, result.FailedCount)
			require.Len(t, result.Errors, 1)
			require.Equal(t, 2, result.Errors[0].RowNumber)
			require.Equal(t, "invalid_row", result.Errors[0].Code)
			require.NotNil(t, result.CompletedAt)
			count, err := client.ConfigurationItem.Query().Where(configurationitem.TenantIDEQ(tenantID)).Count(ctx)
			require.NoError(t, err)
			require.Equal(t, tc.succeeded, count)

			command, err := client.OperationalCommand.Query().Only(ctx)
			require.NoError(t, err)
			require.Equal(t, commandbus.StatusSucceeded, command.Status)
			require.NoError(t, service.HandleImportCommand(ctx, command))
			require.Equal(t, int32(1), requests.Load())
		})
	}
}
