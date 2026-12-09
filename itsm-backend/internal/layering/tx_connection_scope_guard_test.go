package layering

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 事务内二次借连接静态守卫（V4.0 r30）。
//
// 背景：r25 修掉 handlers/change.TransitionStatus 的两处「开了事务后又调用
// database.WithTenantSQL 向池借第二条连接」——池容量=1 时静默挂死，池容量=N
// 时并发占满池退化成「高峰期很慢」。集成用例只能守住已修的那条路径，下一个
// 把 WithTenantSQL 包进事务的人会重新引入同一种挂死。
//
// 判据：函数持有事务句柄（*sql.Tx / *ent.Tx，或由 BeginTx/Begin/Tx/RawTx 赋值）
// 且同一函数体内出现**精确命名**为 WithTenantSQL 的调用 → FAIL。
//
// 用 AST 而非字符串匹配的原因：
//   - 注释/设计文档里满是 "WithTenantSQL(" 文本，grep 会全量误报；
//   - WithTenantSQLTx 是「复用调用方 tx」的正确形态，前缀匹配会误报；
//   - SelectorExpr.Sel 之外的 x.SelectorExpr.Sel 不能算包名（既有 AST 扫描坑：
//     time.Now 会被误读成包级 Now）——这里只认调用位置的标识符名。
//
// 本文件先用已知阳性/阴性夹具自证分析器有效，再扫全仓生产文件。

type txBorrowViolation struct {
	File string
	Func string
	Line int
}

func (v txBorrowViolation) String() string {
	return fmt.Sprintf("%s:%d (%s)", v.File, v.Line, v.Func)
}

// isTxTypeExpr 识别 *sql.Tx / *ent.Tx 这类指针到 SelectorExpr.Tx 的类型。
// 限定符只要是标识符即可（sql/ent/别名），保守收窄会漏而非误放。
func isTxTypeExpr(e ast.Expr) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	_, identOK := sel.X.(*ast.Ident)
	return identOK && sel.Sel.Name == "Tx"
}

// isTxAcquireCall 识别「取得事务句柄」的调用：db.BeginTx / db.Begin /
// client.Tx / wrapper.RawTx / database.WithTenantTx（其回调收到 *sql.Tx）。
// 这类调用一旦出现，后续池借连接即自锁。
func isTxAcquireCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	switch sel.Sel.Name {
	case "BeginTx", "Begin", "Tx", "RawTx", "WithTenantTx":
		return true
	default:
		return false
	}
}

func exprContainsTxAcquire(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if found {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok && isTxAcquireCall(call) {
			found = true
		}
		return !found
	})
	return found
}

// analyzeTxScopeFunc 返回单个函数在「持有事务句柄」期间借用池连接的调用点。
// 嵌套 FuncLit 一并纳入（它捕获外层 tx 上下文），但每个 FuncLit 单独判定，
// 避免外层无 tx、内层有 tx 时把外层误标成违规。
func analyzeTxScopeFunc(fset *token.FileSet, fn *ast.FuncDecl, file string) []txBorrowViolation {
	if fn.Body == nil {
		return nil
	}

	holdsTx := false
	for _, list := range []*ast.FieldList{fn.Type.Params, fn.Type.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			if isTxTypeExpr(field.Type) {
				holdsTx = true
			}
		}
	}
	if fn.Recv != nil {
		for _, field := range fn.Recv.List {
			if isTxTypeExpr(field.Type) {
				holdsTx = true
			}
		}
	}

	var calls []*ast.CallExpr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncLit:
			// WithTenantTx / WithTenantSQLTx 的回调参数就是事务句柄；
			// 回调体里再借池连接同样是自锁（r25 缺陷形态的闭包版本）。
			for _, field := range node.Type.Params.List {
				if isTxTypeExpr(field.Type) {
					holdsTx = true
				}
			}
		case *ast.ValueSpec:
			if isTxTypeExpr(node.Type) {
				holdsTx = true
			}
			for _, v := range node.Values {
				if exprContainsTxAcquire(v) {
					holdsTx = true
				}
			}
		case *ast.AssignStmt:
			for _, rhs := range node.Rhs {
				if exprContainsTxAcquire(rhs) {
					holdsTx = true
				}
			}
		case *ast.CallExpr:
			name := ""
			switch fun := node.Fun.(type) {
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			case *ast.Ident:
				name = fun.Name
			}
			if name == "WithTenantSQL" {
				calls = append(calls, node)
			}
		}
		return true
	})

	if !holdsTx || len(calls) == 0 {
		return nil
	}
	out := make([]txBorrowViolation, 0, len(calls))
	for _, call := range calls {
		out = append(out, txBorrowViolation{
			File: file,
			Func: fn.Name.Name,
			Line: fset.Position(call.Pos()).Line,
		})
	}
	return out
}

// analyzeTxScopeFile 解析一个 Go 文件并返回全部违规点。
func analyzeTxScopeFile(path string) ([]txBorrowViolation, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, err
	}
	var out []txBorrowViolation
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		out = append(out, analyzeTxScopeFunc(fset, fn, path)...)
	}
	return out, nil
}

func analyzeTxScopeSource(name, src string) ([]txBorrowViolation, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil, err
	}
	var out []txBorrowViolation
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		out = append(out, analyzeTxScopeFunc(fset, fn, name)...)
	}
	return out, nil
}

// 先自证分析器：阳性夹具必须红，阴性夹具必须绿。
// 若把分析器改弱（例如只认字符串、或漏掉 BeginTx 赋值），本用例立即红。
func TestTxScopeGuardAnalyzerFixtures(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want int
	}{
		{
			name: "positive: sql.Tx param + WithTenantSQL",
			src: `package fixture
import ("context"; "database/sql"; "itsm-backend/database")
func f(ctx context.Context, tx *sql.Tx) error {
	_, err := database.WithTenantSQL(ctx, nil, 1, func(q database.SQLExecutor) (struct{}, error) { return struct{}{}, nil })
	return err
}`,
			want: 1,
		},
		{
			name: "positive: BeginTx local + WithTenantSQL",
			src: `package fixture
import ("context"; "database/sql")
func f(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil { return err }
	_ = tx
	WithTenantSQL(ctx, db, 1, nil)
	return nil
}`,
			want: 1,
		},
		{
			name: "positive: ent.Tx param + WithTenantSQL",
			src: `package fixture
import ("context"; "ent"; "itsm-backend/database")
func (s *S) f(ctx context.Context, tx *ent.Tx) error {
	return database.WithTenantSQL(ctx, nil, 1, nil)
}`,
			want: 1,
		},
		{
			name: "positive: RawTx wrapper + WithTenantSQL",
			src: `package fixture
import "context"
func f(ctx context.Context, w *WorkflowTx) error {
	tx := w.RawTx()
	_ = tx
	return WithTenantSQL(ctx, nil, 1, nil)
}`,
			want: 1,
		},
		{
			name: "positive: WithTenantTx closure + pool read",
			src: `package fixture
import ("context"; "database/sql"; "itsm-backend/database")
func f(ctx context.Context, db *sql.DB) error {
	_, err := database.WithTenantTx(ctx, db, 1, func(tx *sql.Tx) (struct{}, error) {
		return database.WithTenantSQL(ctx, db, 1, nil)
	})
	return err
}`,
			want: 1,
		},
		{
			name: "positive: r25 exact shape (tx held then pool read)",
			src: `package fixture
import "context"
func (s *Service) TransitionStatus(ctx context.Context, wt *WorkflowTx) error {
	tx := wt.RawTx()
	_ = tx
	_, err := s.repo.GetApprovalChain(ctx, 1) // 内部走 WithTenantSQL
	if err != nil { return err }
	return WithTenantSQL(ctx, nil, 1, nil)
}`,
			want: 1,
		},
		{
			name: "negative: pool read without any transaction",
			src: `package fixture
import "context"
func f(ctx context.Context) error { return WithTenantSQL(ctx, nil, 1, nil) }`,
			want: 0,
		},
		{
			name: "negative: WithTenantSQLTx reuses caller tx",
			src: `package fixture
import ("context"; "database/sql"; "itsm-backend/database")
func f(ctx context.Context, tx *sql.Tx) error {
	return database.WithTenantSQLTx(ctx, tx, 1, nil)
}`,
			want: 0,
		},
		{
			name: "negative: comment mentioning WithTenantSQL( is not a call",
			src: `package fixture
import ("context"; "database/sql")
// 设计文档写的是 WithTenantSQL( 不得出现在事务内；这里只有注释。
func f(ctx context.Context, tx *sql.Tx) error { return nil }`,
			want: 0,
		},
		{
			name: "negative: other selector suffix must not match",
			src: `package fixture
import ("context"; "database/sql")
func f(ctx context.Context, tx *sql.Tx) error {
	return database.WithTenantSQLTx(ctx, tx, 1, nil)
}`,
			want: 0,
		},
		{
			name: "negative: tx in a different function does not leak",
			src: `package fixture
import ("context"; "database/sql")
func withTx(ctx context.Context, tx *sql.Tx) error { return nil }
func poolOnly(ctx context.Context) error { return WithTenantSQL(ctx, nil, 1, nil) }`,
			want: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := analyzeTxScopeSource(tc.name+".go", tc.src)
			if err != nil {
				t.Fatalf("夹具解析失败：%v", err)
			}
			if len(got) != tc.want {
				t.Fatalf("判据失准：want %d violation(s), got %d (%v)", tc.want, len(got), got)
			}
		})
	}
}

// 生产代码守卫：全仓零「持有事务句柄时借池连接」。
func TestProductionCodeHasNoTxScopePoolBorrow(t *testing.T) {
	root := filepath.Join("..", "..")
	var violations []txBorrowViolation
	files := 0
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			base := info.Name()
			if base == ".cache" || base == ".git" || base == "vendor" || base == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(info.Name(), ".go") || strings.HasSuffix(info.Name(), "_test.go") {
			return nil
		}
		files++
		found, err := analyzeTxScopeFile(path)
		if err != nil {
			return fmt.Errorf("解析 %s 失败：%w", path, err)
		}
		violations = append(violations, found...)
		return nil
	})
	if err != nil {
		t.Fatalf("扫描失败：%v", err)
	}
	if files < 200 {
		t.Fatalf("扫描器零命中保护：仅扫描 %d 个生产 Go 文件", files)
	}
	if len(violations) != 0 {
		t.Errorf("发现 %d 处事务内二次借连接（池=1 会静默挂死）：", len(violations))
		for _, v := range violations {
			t.Errorf("  %s", v)
		}
	}
}
