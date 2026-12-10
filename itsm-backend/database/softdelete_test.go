package database

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/entc/load"
	"itsm-backend/ent/enttest"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// TestSoftDeleteRegistryCoversEveryDeletedAtSchema 锁定「软删实体清单」与
// ent/schema 的一致性。
//
// 本次缺陷的根因就是清单分裂：database/security.go 与 database/softdelete.go
// 各维护一份，User/Change 只在其中一份里。后来者新增一个带 deleted_at 的
// schema 时，如果忘记登记，读路径会静默返回墓碑行——本用例让这种遗漏在
// 单元测试阶段就失败，而不是等到生产数据泄漏。
func TestSoftDeleteRegistryCoversEveryDeletedAtSchema(t *testing.T) {
	spec, err := (&load.Config{Path: "../ent/schema"}).Load()
	require.NoError(t, err)
	require.NotEmpty(t, spec.Schemas, "schema load returned nothing; check ../ent/schema path")

	registered := make(map[string]bool, len(softDeleteFilters))
	for typ := range softDeleteFilters {
		registered[strings.TrimSuffix(typ.Elem().Name(), "Query")] = true
	}

	var withDeletedAt []string
	for _, s := range spec.Schemas {
		for _, f := range s.Fields {
			if f.Name == "deleted_at" {
				withDeletedAt = append(withDeletedAt, s.Name)
				break
			}
		}
	}
	require.NotEmpty(t, withDeletedAt, "no schema declares deleted_at; the probe would pass vacuously")

	for _, name := range withDeletedAt {
		require.Truef(t, registered[name],
			"schema %s declares deleted_at but is missing from softDeleteFilters in database/softdelete.go; "+
				"reading it would silently return soft-deleted rows", name)
	}

	// CI 没有 deleted_at，用 lifecycle_status=scrapped 表达退役，必须单独登记。
	require.True(t, registered["ConfigurationItem"],
		"ConfigurationItem retirement filter must stay registered in softDeleteFilters")
}

// TestSoftDeleteInterceptorHasSingleRuntimeCallSite 是「单点注册」的静态门禁。
//
// 软删过滤只能由 web 运行时入口显式注册一次：
//   - 连接层（database/database.go 的 InitDatabase*）只装写守卫，保持
//     init/seed/provision_tenant/migrate 全量可见；
//   - 多注册一次会给同一查询叠加重复谓词，并重新制造「第二份装配清单」。
//
// 这里直接扫非测试源码而不是只测运行时行为，因为漏点/重复点恰恰是静默的：
// 多调用一次不会报错，只会让实体覆盖情况再次分裂。
func TestSoftDeleteInterceptorHasSingleRuntimeCallSite(t *testing.T) {
	root := ".." // database/ -> itsm-backend/
	skipDirs := map[string]bool{
		".git": true, "ent": true, "node_modules": true, "vendor": true,
		".workbuddy": true, "migrations": true, "docs": true,
	}

	var sites []string
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if skipDirs[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		for _, line := range strings.Split(string(source), "\n") {
			trimmed := strings.TrimSpace(line)
			// 跳过定义行本身与纯注释提及。
			if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "func RegisterSoftDeleteInterceptors(") {
				continue
			}
			if strings.Contains(trimmed, "RegisterSoftDeleteInterceptors(") {
				rel, relErr := filepath.Rel(root, path)
				if relErr != nil {
					return relErr
				}
				sites = append(sites, rel)
			}
		}
		return nil
	})
	require.NoError(t, walkErr)
	require.Equal(t, []string{filepath.Join("internal", "bootstrap", "app.go")}, sites,
		"soft-delete filter must be registered exactly once, by the web runtime entry point; "+
			"connection-layer registration would make init/seed unable to see tombstones")
}

// TestSoftDeleteFilterAppliesToDepartmentUserChange 锁住本次收敛的行为变化：
// Department / User / Change 都在一次 RegisterSoftDeleteInterceptors 之后
// 默认不可见。修复前 Department 只挂在旧的 security 清单、User/Change 只挂在
// 旧的 softdelete 清单，任何单点注册都无法同时覆盖三者。
func TestSoftDeleteFilterAppliesToDepartmentUserChange(t *testing.T) {
	dsn := fmt.Sprintf("file:softdelete_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano())
	client := enttest.Open(t, "sqlite3", dsn)
	defer client.Close()

	// 生产运行时入口：软删过滤 + 租户写守卫一次装好。
	RegisterSoftDeleteInterceptors(client)
	ctx := context.Background()

	tenant, err := client.Tenant.Create().
		SetName("软删收敛租户").
		SetCode("soft-del-unify").
		SetStatus("active").
		Save(ctx)
	require.NoError(t, err)

	_, err = client.Department.Create().
		SetName("已删部门").
		SetCode("GONE-DEPT").
		SetTenantID(tenant.ID).
		SetDeletedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.User.Create().
		SetUsername("gone-user").
		SetEmail("gone-user@x.test").
		SetName("gone-user").
		SetPasswordHash("x").
		SetTenantID(tenant.ID).
		SetDeletedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// created_by 是普通 int 字段（Change 上没有必需的用户边），用固定 ID 即可。
	_, err = client.Change.Create().
		SetTitle("已删变更").
		SetCreatedBy(1).
		SetTenantID(tenant.ID).
		SetDeletedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	count := func(name string, q interface {
		Count(context.Context) (int, error)
	},
	) int {
		n, err := q.Count(ctx)
		require.NoErrorf(t, err, "count %s", name)
		return n
	}

	require.Equal(t, 0, count("department default", client.Department.Query()),
		"soft-deleted department must be invisible on the default read path")
	require.Equal(t, 0, count("user default", client.User.Query()),
		"soft-deleted user must be invisible on the default read path")
	require.Equal(t, 0, count("change default", client.Change.Query()),
		"soft-deleted change must be invisible on the default read path")
}
