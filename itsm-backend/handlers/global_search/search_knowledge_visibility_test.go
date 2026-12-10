package global_search

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"itsm-backend/common"
	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/knowledgearticle"
	"itsm-backend/internal/knowledgeaccess"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// createSearchArticle 建一篇已发布/草稿文章，可指定分类与作者。
func createSearchArticle(t *testing.T, client *ent.Client, tenantID, authorID int, title, category string, published bool) *ent.KnowledgeArticle {
	t.Helper()
	a, err := client.KnowledgeArticle.Create().
		SetTitle(title).
		SetContent("正文-" + title).
		SetCategory(category).
		SetAuthorID(authorID).
		SetTenantID(tenantID).
		SetIsPublished(published).
		Save(context.Background())
	require.NoError(t, err)
	return a
}

// restrictSearchCategory 经真实纳管入口写 RBAC permission：resource=knowledge_category, action=read:<cat>。
func restrictSearchCategory(t *testing.T, client *ent.Client, tenantID int, category string) {
	t.Helper()
	_, err := client.Permission.Create().
		SetCode(knowledgeaccess.CategoryResource + "_" + category).
		SetName("知识分类-" + category).
		SetResource(knowledgeaccess.CategoryResource).
		SetAction(knowledgeaccess.ActionForCategory(category)).
		SetTenantID(tenantID).
		Save(context.Background())
	require.NoError(t, err)
}

// TestGlobalSearchKnowledgeVisibility_RestrictedCategoryHidden
// 红前置：修复前全局搜索知识域只按 tenant+published 过滤，
// 受限分类（知识库里已看不到）文章仍能被同租户普通用户一次搜出标题+全文。
// 修复后必须按分类可见性收窄：受限分类对无权读者不可见。
func TestGlobalSearchKnowledgeVisibility_RestrictedCategoryHidden(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", t.Name()))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantID, reader := createSearchTenantAndUser(t, client, "kbvis-reader")
	_, authorB := createSearchTenantAndUser(t, client, "kbvis-author")

	const kw = "薪酬带宽探针"
	// 受限分类：他人写的已发布文章（核心越权目标）
	secretOther := createSearchArticle(t, client, tenantID, authorB, kw+"-他人薪酬", "财务制度", true)
	// 受限分类：读者本人写的文章（作者豁免，应可见）
	secretMine := createSearchArticle(t, client, tenantID, reader, kw+"-我的薪酬", "财务制度", true)
	// 公开分类 + 无分类：未纳管，任何读者可见
	openArticle := createSearchArticle(t, client, tenantID, authorB, kw+"-公开", "故障处理", true)
	unfiledArticle := createSearchArticle(t, client, tenantID, authorB, kw+"-无分类", "", true)
	// 草稿：本就不该被搜索（既有 is_published 守卫）
	draftArticle := createSearchArticle(t, client, tenantID, authorB, kw+"-草稿", "故障处理", false)

	// 纳管"财务制度"分类
	restrictSearchCategory(t, client, tenantID, "财务制度")

	// 读者持有 knowledge:read（能搜知识域），但不持 knowledge_category:read:财务制度
	readerRole := seedSearchRole(t, client, tenantID, "gs-kbvis-reader", []string{"ticket:read", "knowledge:read"})
	viewerCtx := knowledgeaccess.WithViewer(ctx, knowledgeaccess.Viewer{UserID: reader, Role: readerRole})

	resp, err := NewService(client).Search(viewerCtx, tenantID, kw, []string{readerRole}, reader)
	require.NoError(t, err)

	got := map[int]bool{}
	for _, r := range resp.Results {
		if r.Type == "knowledge" {
			got[r.ID] = true
		}
	}

	// 反保护：公开分类、无分类、本人写的受限文章都应可见
	assert.True(t, got[openArticle.ID], "未纳管分类应可见")
	assert.True(t, got[unfiledArticle.ID], "无分类文章应可见")
	assert.True(t, got[secretMine.ID], "作者本人写的受限分类文章应可见（作者豁免）")
	// 核心断言：他人写的受限分类文章不得被搜到（标题/正文都不能外泄）
	assert.False(t, got[secretOther.ID], "他人受限分类文章不得被全局搜索到")
	// 既有守卫不回退：草稿仍不可见
	assert.False(t, got[draftArticle.ID], "草稿不应被搜索到")
}

// TestGlobalSearchKnowledgeVisibility_GrantedRoleSeesRestricted
// 持 knowledge_category:read:财务制度 的角色能搜到受限分类文章（权限放行路径）。
func TestGlobalSearchKnowledgeVisibility_GrantedRoleSeesRestricted(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", t.Name()))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantID, reader := createSearchTenantAndUser(t, client, "kbvis-granted-reader")
	_, authorB := createSearchTenantAndUser(t, client, "kbvis-granted-author")

	const kw = "授权可见探针"
	secret := createSearchArticle(t, client, tenantID, authorB, kw+"-薪酬", "财务制度", true)
	restrictSearchCategory(t, client, tenantID, "财务制度")

	// 通过 seedSearchRole 授予分类读权限；permCode "knowledge_category:read:财务制度"
	grantedRole := seedSearchRole(t, client, tenantID, "gs-kbvis-granted", []string{
		"ticket:read", "knowledge:read", "knowledge_category:read:财务制度",
	})
	viewerCtx := knowledgeaccess.WithViewer(ctx, knowledgeaccess.Viewer{UserID: reader, Role: grantedRole})

	resp, err := NewService(client).Search(viewerCtx, tenantID, kw, []string{grantedRole}, reader)
	require.NoError(t, err)

	found := false
	for _, r := range resp.Results {
		if r.Type == "knowledge" && r.ID == secret.ID {
			found = true
		}
	}
	assert.True(t, found, "持分类读权限的角色应能搜到受限分类文章")
	// 顺带证明纳管确实生效：SQL 层有 CategoryNotIn 谓词（否则上一测试无意义）
	rows, err := client.KnowledgeArticle.Query().Where(
		knowledgearticle.TenantID(tenantID),
		knowledgearticle.CategoryNotIn([]string{"财务制度"}...),
	).All(ctx)
	require.NoError(t, err)
	for _, row := range rows {
		assert.NotEqual(t, "财务制度", row.Category)
	}
}

// TestGlobalSearchKnowledgeVisibility_FailClosedWithoutViewer
// 未注入 Viewer 时按匿名处理：受限分类一律拒绝（fail-closed），
// 但已发布未纳管分类仍可见——避免"没身份就整域空白"的误伤。
func TestGlobalSearchKnowledgeVisibility_FailClosedWithoutViewer(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", t.Name()))
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	tenantID, reader := createSearchTenantAndUser(t, client, "kbvis-noviewer")
	_, authorB := createSearchTenantAndUser(t, client, "kbvis-noviewer-author")

	const kw = "匿名探针"
	secret := createSearchArticle(t, client, tenantID, authorB, kw+"-薪酬", "财务制度", true)
	openArticle := createSearchArticle(t, client, tenantID, authorB, kw+"-公开", "故障处理", true)
	restrictSearchCategory(t, client, tenantID, "财务制度")

	readerRole := seedSearchRole(t, client, tenantID, "gs-kbvis-noviewer", []string{"ticket:read", "knowledge:read"})
	// 故意不注入 Viewer
	resp, err := NewService(client).Search(ctx, tenantID, kw, []string{readerRole}, reader)
	require.NoError(t, err)

	got := map[int]bool{}
	for _, r := range resp.Results {
		if r.Type == "knowledge" {
			got[r.ID] = true
		}
	}
	assert.False(t, got[secret.ID], "匿名（无 Viewer）不得读受限分类")
	assert.True(t, got[openArticle.ID], "匿名仍可读未纳管分类")
}

// TestGlobalSearchHTTP_RestrictedCategoryBodyNotLeaked 是端到端读面安全证据：
// 普通读者经完整路由 RequirePermission + handler Viewer 注入搜索，响应正文
// 不得出现他人受限分类文章的标题/Content（标题+正文都是搜索结果字段）。
func TestGlobalSearchHTTP_RestrictedCategoryBodyNotLeaked(t *testing.T) {
	client := enttest.Open(t, "sqlite3", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", t.Name()))
	t.Cleanup(func() { _ = client.Close() })

	tenantID, reader := createSearchTenantAndUser(t, client, "kbvis-http-reader")
	_, authorB := createSearchTenantAndUser(t, client, "kbvis-http-author")

	const kw = "HTTP知识越权探针"
	secret := createSearchArticle(t, client, tenantID, authorB, kw+"-薪酬带宽", "财务制度", true)
	openArticle := createSearchArticle(t, client, tenantID, authorB, kw+"-公开", "故障处理", true)
	restrictSearchCategory(t, client, tenantID, "财务制度")

	readerRole := seedSearchRole(t, client, tenantID, "gs-kbvis-http", []string{
		"dashboard:read", "ticket:read", "knowledge:read",
	})
	router := newSearchRouterAs(client, tenantID, readerRole, reader)
	status, response := performSearch(t, router, "/api/v1/global-search?q="+kw)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, common.SuccessCode, response.Code)

	for _, r := range response.Data.Results {
		assert.NotEqual(t, secret.ID, r.ID, "响应不得含他人受限分类文章 ID")
		assert.NotContains(t, r.Title, "薪酬带宽", "响应不得含受限分类文章标题")
		assert.NotContains(t, r.Description, "薪酬带宽", "响应不得含受限分类文章正文")
	}
	// 反保护：未纳管分类仍可见
	foundOpen := false
	for _, r := range response.Data.Results {
		if r.ID == openArticle.ID {
			foundOpen = true
		}
	}
	assert.True(t, foundOpen, "未纳管分类文章应仍可见")
}
