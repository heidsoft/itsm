package knowledge

import (
	"context"
	"fmt"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"itsm-backend/ent"
	"itsm-backend/ent/enttest"
	"itsm-backend/ent/user"
	"itsm-backend/internal/knowledgeaccess"
)

// 知识文章作者展示名的租户边界（QA-0351）。
//
// 根因（真实缺陷）：author_id 是指向 User 主键的裸整数字段，只保证用户存在、
// 不保证与文章同租。历史脏数据（跨租导入 / 数据修复遗留）会让本租文章的
// author_id 指向他租用户；仓储层的 userDisplayNames 原实现只按 ID 批量查用户，
// 于是把他租用户的姓名回显进本租文章的作者列——一条**读面跨租身份泄漏**路径。
//
// 与 handlers/ticket_comment、handlers/ticket_attachment 同构
// （PR #327 / QA-0350 已修该族，本文件覆盖尚未被修的知识域）。
//
// 本文件锁四类断言：
//  1. 同租户正向：作者名正常回填；
//  2. 跨租户负向：脏数据下不得回显他租用户名；
//  3. 无副作用：查询不产生任何写入；
//  4. 历史脏数据：文章本身仍可正常读取（作者名退化为空，不阻断主流程）。

// newAuthorScopeFixture 造两个租户各一个用户。
func newAuthorScopeFixture(t *testing.T) (*ent.Client, int, int, int, int) {
	t.Helper()
	ctx := context.Background()
	client := enttest.Open(t, "sqlite3",
		fmt.Sprintf("file:knowledge_author_scope_%s?mode=memory&cache=shared&_fk=1", t.Name()))
	t.Cleanup(func() { _ = client.Close() })

	tenantIDs := make(map[string]int)
	for _, spec := range []struct {
		key  string
		code string
	}{
		{"a", "kb-author-a"},
		{"b", "kb-author-b"},
	} {
		tn, err := client.Tenant.Create().
			SetName("知识租户 " + spec.code).
			SetCode(spec.code).
			SetDomain(spec.code + ".example.com").
			SetStatus("active").
			Save(ctx)
		require.NoError(t, err)
		tenantIDs[spec.key] = tn.ID
	}

	userA, err := client.User.Create().
		SetUsername("kb-author-a").
		SetEmail("kb-author-a@example.com").
		SetName("本租作者").
		SetPasswordHash("hash").
		SetTenantID(tenantIDs["a"]).
		SetActive(true).
		Save(ctx)
	require.NoError(t, err)

	userB, err := client.User.Create().
		SetUsername("kb-author-b").
		SetEmail("kb-author-b@example.com").
		SetName("他租机密姓名").
		SetPasswordHash("hash").
		SetTenantID(tenantIDs["b"]).
		SetActive(true).
		Save(ctx)
	require.NoError(t, err)

	return client, tenantIDs["a"], tenantIDs["b"], userA.ID, userB.ID
}

// seedArticleWithAuthor 造一篇本租文章，其 author_id 指向指定用户（可为脏数据）。
func seedArticleWithAuthor(t *testing.T, client *ent.Client, tenantID, authorID int, title string) int {
	t.Helper()
	ctx := context.Background()
	article, err := client.KnowledgeArticle.Create().
		SetTitle(title).
		SetContent("正文").
		// category 留空：Visibility{DenyAllSentinel} 语义是「只允许无分类文章」，
		// 列表用例要用这个可见性口径，正文用例不依赖分类。
		SetCategory("").
		SetAuthorID(authorID).
		SetTenantID(tenantID).
		SetIsPublished(false).
		Save(ctx)
	require.NoError(t, err)
	return article.ID
}

// 跨租负向：文章在本租、author_id 指向他租用户（历史脏数据）时，
// 不得回显他租用户名。
func TestAuthorDisplayName_ExcludesForeignTenantAuthor(t *testing.T) {
	client, tenantA, _, _, userB := newAuthorScopeFixture(t)
	repo := NewEntRepository(client)

	// 脏数据：本租文章引用了他租用户作为作者。
	articleID := seedArticleWithAuthor(t, client, tenantA, userB, "脏数据文章")
	t.Logf("DEBUG articleID=%d userB=%d", articleID, userB)

	article, err := repo.Get(context.Background(), articleID, tenantA)
	require.NoError(t, err, "文章本身应可正常读取")
	require.NotNil(t, article)
	_ = article

	assert.Empty(t, article.AuthorName,
		"他租作者姓名不得回显到本租文章的作者列（读面跨租身份泄漏）")
	assert.NotContains(t, article.AuthorName, "他租机密姓名")
}

// 同租户正向：作者与文章同租时，作者名必须正常回填（防止「一律清空」的假修复）。
func TestAuthorDisplayName_KeepsSameTenantAuthor(t *testing.T) {
	client, tenantA, _, userA, _ := newAuthorScopeFixture(t)
	repo := NewEntRepository(client)

	articleID := seedArticleWithAuthor(t, client, tenantA, userA, "正常文章")

	article, err := repo.Get(context.Background(), articleID, tenantA)
	require.NoError(t, err)
	require.NotNil(t, article)

	assert.Equal(t, "本租作者", article.AuthorName, "同租作者姓名必须正常回填")
}

// 列表读面同样要收窄：批量富化不能让一个他租作者污染整页。
func TestAuthorDisplayName_ListExcludesForeignTenantAuthor(t *testing.T) {
	client, tenantA, _, userA, userB := newAuthorScopeFixture(t)
	repo := NewEntRepository(client)

	seedArticleWithAuthor(t, client, tenantA, userA, "正常文章")
	seedArticleWithAuthor(t, client, tenantA, userB, "脏数据文章")

	articles, total, err := repo.List(context.Background(), tenantA, 1, 20, ArticleFilter{}, Visibility{
		DeniedCategories: []string{knowledgeaccess.DenyAllSentinel},
	})
	require.NoError(t, err)
	assert.Equal(t, 2, total)

	for _, a := range articles {
		assert.NotContains(t, a.AuthorName, "他租机密姓名",
			"列表读面不得回显他租作者姓名")
	}
	// 正控制：本租作者仍要出现，避免「全部清空」的假修复。
	found := false
	for _, a := range articles {
		if a.AuthorName == "本租作者" {
			found = true
		}
	}
	assert.True(t, found, "列表中本租作者姓名必须存在")
}

// 无副作用：作者富化是纯读，不得产生任何写入。
func TestAuthorDisplayName_ReadHasNoSideEffect(t *testing.T) {
	client, tenantA, _, _, userB := newAuthorScopeFixture(t)
	repo := NewEntRepository(client)

	articleID := seedArticleWithAuthor(t, client, tenantA, userB, "脏数据文章")

	before, err := client.KnowledgeArticle.Query().Where().Count(context.Background())
	require.NoError(t, err)
	usersBefore, err := client.User.Query().Where().Count(context.Background())
	require.NoError(t, err)

	_, err = repo.Get(context.Background(), articleID, tenantA)
	require.NoError(t, err)

	after, err := client.KnowledgeArticle.Query().Where().Count(context.Background())
	require.NoError(t, err)
	usersAfter, err := client.User.Query().Where().Count(context.Background())
	require.NoError(t, err)

	assert.Equal(t, before, after, "读文章不得改变文章条数")
	assert.Equal(t, usersBefore, usersAfter, "读文章不得改变用户条数")
}

// 历史脏数据不被"静默修复"：本文件只锁读面收窄，不动存量数据。
// 他租作者的行必须原样保留（否则以"清理数据"之名做无审计的破坏性操作）。
func TestForeignTenantAuthorRowIsNotMutated(t *testing.T) {
	client, tenantA, tenantB, _, userB := newAuthorScopeFixture(t)
	repo := NewEntRepository(client)

	articleID := seedArticleWithAuthor(t, client, tenantA, userB, "脏数据文章")

	_, err := repo.Get(context.Background(), articleID, tenantA)
	require.NoError(t, err)

	// 直接查库确认 author_id 未被"自动纠正"。
	stored, err := client.KnowledgeArticle.Get(context.Background(), articleID)
	require.NoError(t, err)
	assert.Equal(t, userB, stored.AuthorID, "读面不得改写存量 author_id")

	// 他租用户记录本身也必须完好。
	u, err := client.User.Query().Where(user.ID(userB)).Only(context.Background())
	require.NoError(t, err)
	assert.Equal(t, tenantB, u.TenantID)
	assert.Equal(t, "他租机密姓名", u.Name)
}

// 版本历史的作者富化同样要收窄（同一仓储方法的另一条调用路径）。
func TestAuthorDisplayName_VersionListExcludesForeignTenantAuthor(t *testing.T) {
	client, tenantA, _, userA, userB := newAuthorScopeFixture(t)
	repo := NewEntRepository(client)

	articleID := seedArticleWithAuthor(t, client, tenantA, userA, "正常文章")

	ctx := context.Background()
	_, err := client.KnowledgeArticleVersion.Create().
		SetArticleID(articleID).
		SetVersion(1).
		SetTitle("v1").
		SetContent("正文").
		SetCategory("kb").
		SetAuthorID(userB). // 脏数据版本：他租作者（版本表无 tenant_id，租户经 article_id 间接确定）
		Save(ctx)
	require.NoError(t, err)

	versions, total, err := repo.ListVersions(ctx, articleID, tenantA, 1, 20)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Len(t, versions, 1)

	assert.Empty(t, versions[0].CreatedByName, "版本列表不得回显他租作者姓名")
}
