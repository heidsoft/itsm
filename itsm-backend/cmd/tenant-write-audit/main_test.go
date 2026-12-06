package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

const header = `package sample

import "context"

func f(ctx context.Context) error {
`

func TestScanSourceFlagsWriteChainWithoutTenantPredicate(t *testing.T) {
	src := header + `	return client.Ticket.UpdateOneID(1).SetTitle("x").Exec(ctx)
}
`
	found, err := scanSource("a.go", []byte(src))
	if err != nil {
		t.Fatalf("scanSource: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("期望 1 条发现，实际 %d：%+v", len(found), found)
	}
	if found[0].Method != "UpdateOneID" {
		t.Errorf("method = %q，期望 UpdateOneID", found[0].Method)
	}
	if found[0].Line != 6 {
		t.Errorf("line = %d，期望 6", found[0].Line)
	}
}

func TestScanSourceAcceptsTenantPredicateAcrossLines(t *testing.T) {
	src := header + `	return client.Ticket.Update().
		Where(ticket.ID(1)).
		Where(ticket.TenantIDEQ(7)).
		SetTitle("x").
		Save(ctx)
}
`
	found, err := scanSource("a.go", []byte(src))
	if err != nil {
		t.Fatalf("scanSource: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("带 TenantIDEQ 的链不应报告，实际 %+v", found)
	}
}

func TestScanSourceFlagsDeleteWithoutTenantPredicate(t *testing.T) {
	src := header + `	return client.Ticket.Delete().Where(ticket.StatusEQ("closed")).Exec(ctx)
}
`
	found, err := scanSource("a.go", []byte(src))
	if err != nil {
		t.Fatalf("scanSource: %v", err)
	}
	if len(found) != 1 || found[0].Method != "Delete" {
		t.Fatalf("期望 1 条 Delete 发现，实际 %+v", found)
	}
}

func TestScanSourceIgnoresNonEntDeleteSignatures(t *testing.T) {
	src := header + `	return store.Delete(ctx, 1)
}
`
	found, err := scanSource("a.go", []byte(src))
	if err != nil {
		t.Fatalf("scanSource: %v", err)
	}
	if len(found) != 0 {
		t.Fatalf("store.Delete(ctx,id) 不是 Ent 写链，不应报告：%+v", found)
	}
}

func TestScanSourceDoesNotDuplicateChainNodes(t *testing.T) {
	src := header + `	return client.Ticket.UpdateOneID(1).SetTitle("x").SetPriority("high").Exec(ctx)
}
`
	found, err := scanSource("a.go", []byte(src))
	if err != nil {
		t.Fatalf("scanSource: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("一条语句链只应报告一次，实际 %d：%+v", len(found), found)
	}
}

func TestRunStrictGatesOnlyNewFindings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(header+`	return client.Ticket.UpdateOneID(1).Exec(ctx)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	baseline := filepath.Join(dir, "baseline.txt")

	// 基线为空：报告模式退出 0，strict 退出 1。
	var out, errOut bytes.Buffer
	if code := run([]string{"-root", dir, "-baseline", baseline}, &out, &errOut); code != 0 {
		t.Fatalf("报告模式应退出 0，实际 %d：%s", code, out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte("new findings: 1")) {
		t.Fatalf("报告应包含新发现计数：%s", out.String())
	}
	out.Reset()
	if code := run([]string{"-root", dir, "-baseline", baseline, "-strict"}, &out, &errOut); code != 1 {
		t.Fatalf("strict 模式应退出 1，实际 %d：%s", code, out.String())
	}

	// 写入基线后 strict 应通过同一份代码。
	out.Reset()
	if code := run([]string{"-root", dir, "-baseline", baseline, "-write-baseline"}, &out, &errOut); code != 0 {
		t.Fatalf("写基线失败 %d：%s / %s", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := run([]string{"-root", dir, "-baseline", baseline, "-strict"}, &out, &errOut); code != 0 {
		t.Fatalf("基线覆盖后 strict 应退出 0，实际 %d：%s", code, out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte("no new findings")) {
		t.Fatalf("应报告 no new findings：%s", out.String())
	}

	// 新增第二条无租户写语句 → strict 必须只把新增那条报出来。
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte(header+`	return client.Ticket.DeleteOneID(2).Exec(ctx)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run([]string{"-root", dir, "-baseline", baseline, "-strict"}, &out, &errOut); code != 1 {
		t.Fatalf("新增发现后 strict 应退出 1，实际 %d：%s", code, out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte("new findings: 1")) {
		t.Fatalf("只应报告 1 条新增：%s", out.String())
	}
	if bytes.Contains(out.Bytes(), []byte("a.go")) {
		t.Errorf("基线内的既有发现不应重复报告：%s", out.String())
	}
}

func TestFindingKeyIsLineIndependent(t *testing.T) {
	a := finding{File: "a.go", Line: 1, Method: "Update", Chain: "client.Ticket.Update().Exec(ctx)"}
	b := finding{File: "a.go", Line: 99, Method: "Update", Chain: "client.Ticket.Update().Exec(ctx)"}
	if a.key() != b.key() {
		t.Errorf("基线键不应包含行号：%q vs %q", a.key(), b.key())
	}
	c := finding{File: "a.go", Line: 1, Method: "Update", Chain: "client.Ticket.Update().Where(ticket.TenantIDEQ(7)).Exec(ctx)"}
	if a.key() == c.key() {
		t.Error("语句链内容变化必须改变基线键")
	}
}
