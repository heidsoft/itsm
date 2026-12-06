// Command tenant-write-audit 是 P0-2b 的只读审计脚本：扫描后端业务代码里
// 的 Ent 更新/删除链，报告「同一条语句链上没有租户谓词」的位置。
//
// 背景：Ent 的 hook 层看不到 Update/Delete 的 WHERE 谓词（ent.Mutation 接口
// 不暴露 Where()），所以租户行级隔离只能靠业务层显式 TenantIDEQ。这个命令
// 不修改任何代码，只回答「哪些写语句链看起来没有租户谓词」，用来盘点存量、
// 阻止新增。
//
// 判定是**启发式**的：
//   - 只认 AST 里以 UpdateOneID/DeleteOneID/.Update()/.Delete() 起始的调用链；
//   - 链文本里出现 TenantID…( 即视为已带租户谓词（含 TenantIDEQ/TenantIDIn 等）；
//   - 把 builder 先赋给变量、后续再 Save 的写法无法跨语句追踪，会漏报；
//   - 用原生 SQL 或 predicate 闭包手写租户条件的写法会被误报。
//
// 因此默认只报告（退出码 0），用 -strict 才在出现「基线之外的新发现」时退出 1。
//
// 用法：
//
//	go run ./cmd/tenant-write-audit                        # 报告全部发现
//	go run ./cmd/tenant-write-audit -strict                # 基线外新增即失败
//	go run ./cmd/tenant-write-audit -write-baseline        # 重写基线（需人工审阅）
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// finding 是一条「写语句链没有租户谓词」的记录。
type finding struct {
	File   string // 相对扫描根的 slash 路径
	Line   int
	Method string // UpdateOneID / DeleteOneID / Update / Delete
	Chain  string // 归一化后的语句链文本
}

// key 是基线去重键：文件 + 方法 + 语句链内容哈希。
//
// 不用行号：插入/删除无关代码会让行号整体漂移，基线会被迫频繁重写，
// 真正的「新增无租户写语句」反而被噪声淹没。
func (f finding) key() string {
	sum := sha256.Sum256([]byte(f.Chain))
	return fmt.Sprintf("%s|%s|%s", f.File, f.Method, hex.EncodeToString(sum[:])[:16])
}

var (
	mutatorChainRe = regexp.MustCompile(`\.(UpdateOneID|DeleteOneID|Update\(\)|Delete\(\))`)
	tenantPredRe   = regexp.MustCompile(`\bTenantID[A-Za-z]*\s*\(`)
	whitespaceRe   = regexp.MustCompile(`\s+`)
)

// scanSource 解析单个 Go 源文件并返回其中的无租户写语句链。
//
// 只检查「链的根」：`.SetX(...)` 这类内层调用不单独出报告，否则一条链会
// 产生多条重复发现。
func scanSource(path string, src []byte) ([]finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}

	// 标记作为另一条链接收者的 CallExpr（即非根调用）。
	inner := map[*ast.CallExpr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if recv, ok := sel.X.(*ast.CallExpr); ok {
				inner[recv] = true
			}
		}
		return true
	})

	var findings []finding
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || inner[call] {
			return true
		}
		start := fset.Position(call.Pos())
		end := fset.Position(call.End())
		if start.Offset < 0 || end.Offset > len(src) || end.Offset < start.Offset {
			return true
		}
		chain := normalizeChain(string(src[start.Offset:end.Offset]))
		m := mutatorChainRe.FindStringSubmatch(chain)
		if m == nil {
			return true
		}
		if tenantPredRe.MatchString(chain) {
			return true
		}
		findings = append(findings, finding{
			File:   filepath.ToSlash(path),
			Line:   start.Line,
			Method: strings.TrimSuffix(strings.TrimSuffix(m[1], "()"), "("),
			Chain:  chain,
		})
		return true
	})
	return findings, nil
}

// normalizeChain 压平空白，让同一语句在不同排版下得到同一个哈希。
func normalizeChain(s string) string {
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
}

// scanTree 递归扫描 root 下的非测试 Go 文件。
func scanTree(root string) ([]finding, error) {
	var findings []finding
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || entry.Name() == "vendor" || entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		found, scanErr := scanSource(filepath.ToSlash(rel), src)
		if scanErr != nil {
			return fmt.Errorf("parse %s: %w", path, scanErr)
		}
		findings = append(findings, found...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sortFindings(findings)
	return findings, nil
}

func sortFindings(fs []finding) {
	sort.Slice(fs, func(i, j int) bool {
		if fs[i].File != fs[j].File {
			return fs[i].File < fs[j].File
		}
		if fs[i].Line != fs[j].Line {
			return fs[i].Line < fs[j].Line
		}
		return fs[i].Chain < fs[j].Chain
	})
}

// readBaseline 读取基线键集合（`#` 开头为注释）。
func readBaseline(path string) (map[string]bool, error) {
	keys := map[string]bool{}
	body, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return keys, nil
		}
		return nil, err
	}
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keys[line] = true
	}
	return keys, nil
}

func writeBaseline(path string, findings []finding, w io.Writer) error {
	var b strings.Builder
	b.WriteString("# tenant-write-audit baseline（P0-2b）\n")
	b.WriteString("# 每行：<相对路径>|<方法>|<语句链 sha256 前 16 位>\n")
	b.WriteString("# 这些是存量「写语句链未见租户谓词」位置，已人工确认或待逐条清理；\n")
	b.WriteString("# 新增行（-strict）必须先在代码里补 TenantIDEQ，或经评审后重写基线。\n")
	keys := make([]string, 0, len(findings))
	for _, f := range findings {
		keys = append(keys, f.key())
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('\n')
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil && filepath.Dir(path) != "." {
		return err
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "baseline written: %s (%d findings)\n", path, len(keys))
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tenant-write-audit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var roots multiFlag
	fs.Var(&roots, "root", "扫描根目录（可重复，默认 handlers / internal/services）")
	baselinePath := fs.String("baseline", "scripts/tenant-write-audit-baseline.txt", "基线文件路径")
	strict := fs.Bool("strict", false, "基线之外出现新发现时退出 1")
	writeBL := fs.Bool("write-baseline", false, "按当前扫描结果重写基线文件")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(roots) == 0 {
		roots = multiFlag{"handlers", "internal/services"}
	}

	var findings []finding
	seenRoots := map[string]bool{}
	for _, root := range roots {
		if seenRoots[root] {
			continue
		}
		seenRoots[root] = true
		found, err := scanTree(root)
		if err != nil {
			fmt.Fprintf(stderr, "scan %s: %v\n", root, err)
			return 2
		}
		findings = append(findings, found...)
	}
	sortFindings(findings)

	if *writeBL {
		if err := writeBaseline(*baselinePath, findings, stdout); err != nil {
			fmt.Fprintf(stderr, "write baseline: %v\n", err)
			return 2
		}
		return 0
	}

	baseline, err := readBaseline(*baselinePath)
	if err != nil {
		fmt.Fprintf(stderr, "read baseline: %v\n", err)
		return 2
	}

	fmt.Fprintf(stdout, "== tenant write audit ==\n")
	fmt.Fprintf(stdout, "scanned roots: %s\n", strings.Join(roots, ", "))
	fmt.Fprintf(stdout, "findings without tenant predicate: %d\n", len(findings))
	if len(baseline) > 0 {
		fmt.Fprintf(stdout, "baseline entries: %d\n", len(baseline))
	}

	var fresh []finding
	for _, f := range findings {
		if !baseline[f.key()] {
			fresh = append(fresh, f)
		}
	}
	if len(fresh) == 0 {
		fmt.Fprintf(stdout, "no new findings\n")
		return 0
	}
	fmt.Fprintf(stdout, "new findings: %d\n", len(fresh))
	for _, f := range fresh {
		fmt.Fprintf(stdout, "  %s:%d  %s  %s\n", f.File, f.Line, f.Method, truncate(f.Chain, 160))
	}
	if *strict {
		fmt.Fprintf(stderr, "\n新发现的无租户写语句链必须补 TenantIDEQ，或经评审后更新基线（-write-baseline）。\n")
		return 1
	}
	fmt.Fprintf(stdout, "\n（报告模式：未失败；加 -strict 作为门禁）\n")
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
