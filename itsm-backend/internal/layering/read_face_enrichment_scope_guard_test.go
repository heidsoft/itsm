package layering

import (
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// 读面用户富化「裸主键反查」棘轮守卫（V6.11 r139 / QA-0374）。
//
// 背景：读面富化越权已在 QA-0346/0350/0351/0352/0368/0369/0370/0371/0372/0373
// 十次复发——主查询带 TenantID 谓词，但姓名/邮箱/头像等展示字段用裸
// `User.Get(ctx, id)` 或无谓词 `WithUser()` 反查，历史跨租脏引用使租户 A 以
// HTTP 200 看到租户 B 的身份信息。逐函数修复只能堵住已发现的那个点，
// 下一个人写同样的富化代码时没有任何机制拦住。
//
// 判据（保守、零误放）：
//   - 只扫生产 Go 文件（handlers/、internal/services/、service/ 下的 .go，
//     排除 _test.go）；
//   - 只认精确形态 `.User.Get(`（任意 receiver）与零参数 `WithUser()` /
//     `WithUploader()`；带谓词的 `WithUser(func(q *ent.UserQuery){...})`
//     与 `User.Query().Where(...)` 不计入；
//   - 总数只允许下降，不允许上升（棘轮）。新增调用必须先把已有调用改成
//     租户收窄并在同一 commit 降低 baseline，附带理由。
//
// 本文件先用已知阳性/阴性夹具自证扫描器有效，再扫全仓生产文件。
// 注释先用 go/scanner 精确抹除（保留偏移），避免「修复后在注释里写
// WithUser() 说明旧缺陷」被误计为新增违规；字符串字面量中的调用串仍计入。

const (
	readFaceBaselineHits     = 23  // origin/main@29eb9a34d（#359 合入）实测 23 处真实调用
	readFaceBaselineScanned  = 494 // 同批实测生产文件数
	readFaceMinScannedFiles  = 400 // 防假绿：目录缺失/过滤过宽时扫描器会失败
	readFaceMinFilesWithHits = 10  // 防假绿：全仓零命中时扫描器亦不可用
	readFaceGuardDir         = "read-face-enrichment-fixture"
	readFaceGuardProdSubdir  = "handlers/fixture"
)

var (
	readFaceBareUserGetRE = regexp.MustCompile(`\bUser\.Get\(`)
	readFaceBareWithRE    = regexp.MustCompile(`\bWith(?:User|Uploader)\(\)`)
)

// stripGoComments 用 Go 词法扫描器把注释 token 覆盖为空格，保持字节偏移不变。
// 不做字符串解析的土办法：注释里的 `//` / `/*` 会让简单状态机误伤字符串字面量。
func stripGoComments(src string) string {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, []byte(src), nil, scanner.ScanComments)
	out := []byte(src)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.COMMENT {
			continue
		}
		start := file.Offset(pos)
		end := start + len(lit)
		for i := start; i < end && i < len(out); i++ {
			out[i] = ' '
		}
	}
	return string(out)
}

// readFaceEnrichmentHits 返回每个生产文件里裸富化调用的次数。
// root 为仓库根（扫 handlers/、internal/services/、service/），
// 测试中亦可直接指向临时夹具目录。
func readFaceEnrichmentHits(root string) (map[string]int, int, error) {
	hits := make(map[string]int)
	scanned := 0
	dirs := []string{
		filepath.Join(root, "handlers"),
		filepath.Join(root, "internal", "services"),
		filepath.Join(root, "service"),
	}
	for _, dir := range dirs {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, 0, err
		}
		err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			scanned++
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := stripGoComments(string(data))
			n := len(readFaceBareUserGetRE.FindAllStringIndex(text, -1)) +
				len(readFaceBareWithRE.FindAllStringIndex(text, -1))
			if n > 0 {
				hits[path] = n
			}
			return nil
		})
		if err != nil {
			return nil, 0, err
		}
	}
	return hits, scanned, nil
}

// writeReadFaceFixture 在 t.TempDir 内造一个生产形状的文件。
func writeReadFaceFixture(t *testing.T, content string) (string, string) {
	t.Helper()
	root := t.TempDir()
	fixtureRoot := filepath.Join(root, readFaceGuardDir)
	dir := filepath.Join(fixtureRoot, readFaceGuardProdSubdir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create fixture dir: %v", err)
	}
	path := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return fixtureRoot, path
}

func TestReadFaceEnrichmentScanner_DetectsBareCalls(t *testing.T) {
	root, _ := writeReadFaceFixture(t, `package fixture
import "context"
func f(ctx context.Context, id int) {
    _ = s.client.User.Get(ctx, id)
    _ = q.WithUser()
    _ = q.WithUploader()
}
`)
	hits, scanned, err := readFaceEnrichmentHits(root)
	if err != nil {
		t.Fatalf("scan fixture: %v", err)
	}
	if scanned != 1 {
		t.Fatalf("scanned files = %d, want 1", scanned)
	}
	if got := hits[hitsFileKey(root, "sample.go")]; got != 3 {
		t.Fatalf("bare-call hits = %d, want 3 (%v)", got, hits)
	}
}

func TestReadFaceEnrichmentScanner_IgnoresScopedCallsAndTests(t *testing.T) {
	root, _ := writeReadFaceFixture(t, `package fixture
import (
    "context"
    "itsm-backend/ent/user"
)
// 注释里也写 User.Get(ctx, id) 与 WithUser()：必须被词法扫描抹除。
func f(ctx context.Context, id, tenantID int) {
    _ = s.client.User.Query().Where(user.ID(id), user.TenantID(tenantID)).Only(ctx)
    _ = q.WithUser(func(uq *ent.UserQuery) { uq.Where(user.TenantID(tenantID)) })
}
`)
	// 带谓词调用与注释均不计入 → 期望 0。
	hits, _, err := readFaceEnrichmentHits(root)
	if err != nil {
		t.Fatalf("scan fixture: %v", err)
	}
	if got := hits[hitsFileKey(root, "sample.go")]; got != 0 {
		t.Fatalf("scoped-call fixture hits = %d, want 0 (comments + scoped calls ignored) (%v)", got, hits)
	}

	// _test.go 必须完全排除：再写一个测试文件，命中数不应变化。
	testPath := filepath.Join(root, readFaceGuardProdSubdir, "sample_test.go")
	if err := os.WriteFile(testPath, []byte("package fixture\nfunc g(){ _ = s.client.User.Get(ctx, id); _ = q.WithUser() }\n"), 0o644); err != nil {
		t.Fatalf("write test fixture: %v", err)
	}
	hits2, scanned2, err := readFaceEnrichmentHits(root)
	if err != nil {
		t.Fatalf("rescan fixture: %v", err)
	}
	if scanned2 != 1 {
		t.Fatalf("scanned files after adding _test.go = %d, want 1", scanned2)
	}
	if got := hits2[hitsFileKey(root, "sample.go")]; got != 0 {
		t.Fatalf("hits after adding _test.go = %d, want 0", got)
	}
}

func hitsFileKey(root, name string) string {
	return filepath.Join(root, readFaceGuardProdSubdir, name)
}

func TestReadFaceEnrichmentScopeRatchet(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	hits, scanned, err := readFaceEnrichmentHits(root)
	if err != nil {
		t.Fatalf("scan production tree: %v", err)
	}
	if scanned < readFaceMinScannedFiles {
		t.Fatalf("scanned %d production files < floor %d; guard would be vacuous", scanned, readFaceMinScannedFiles)
	}
	total := 0
	files := make([]string, 0, len(hits))
	for file, n := range hits {
		total += n
		files = append(files, fmt.Sprintf("%s(%d)", file, n))
	}
	if len(hits) < readFaceMinFilesWithHits {
		t.Fatalf("only %d files with hits < floor %d; guard would be vacuous", len(hits), readFaceMinFilesWithHits)
	}
	sort.Strings(files)
	if total > readFaceBaselineHits {
		t.Fatalf("unscoped read-face user enrichment grew to %d (baseline %d); "+
			"scope the new call to the tenant and lower the baseline in the same commit.\n%s",
			total, readFaceBaselineHits, strings.Join(files, "\n"))
	}
	if total < readFaceBaselineHits {
		t.Logf("ratchet improved: %d -> %d hits; tighten readFaceBaselineHits in a follow-up with rationale", readFaceBaselineHits, total)
	}
	t.Logf("scanned %d production files, %d hit files, %d total hits (baseline %d)", scanned, len(hits), total, readFaceBaselineHits)
}
