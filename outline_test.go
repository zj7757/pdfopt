package main

import (
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"testing"

	"github.com/gen2brain/go-fitz"
)

func TestPageMappingAndRemapOutline(t *testing.T) {
	m := NewPageMapping()
	m.Add(0)
	m.Add(0)
	m.Add(0) // 源第 1 页被重排成 3 页
	m.Add(1)
	m.Add(2) // 只导出前 3 个源页

	if got, ok := m.First(0); !ok || got != 0 {
		t.Fatalf("源页 0 映射 = %d,%v，期望 0,true", got, ok)
	}
	if got, ok := m.First(1); !ok || got != 3 {
		t.Fatalf("源页 1 映射 = %d,%v，期望 3,true", got, ok)
	}
	if got, ok := m.First(2); !ok || got != 4 {
		t.Fatalf("源页 2 映射 = %d,%v，期望 4,true", got, ok)
	}
	if _, ok := m.First(9); ok {
		t.Fatal("未导出的源页不应有映射")
	}

	toc := []fitz.Outline{
		{Level: 1, Title: "第一章", Page: 0},
		{Level: 2, Title: "第一节", Page: 1},
		{Level: 1, Title: "第二章", Page: 2},
		{Level: 1, Title: "被截断的章", Page: 9},
		{Level: 1, Title: "外部链接", Page: -1, URI: "https://example.com/book"},
		{Level: 1, Title: "内部 URI", Page: -1, URI: "file.pdf#page=2&zoom=1"},
	}
	got := RemapOutline(toc, m)
	if len(got) != 5 {
		t.Fatalf("重映射后书签数 = %d，期望 5（丢弃未导出页）", len(got))
	}
	wantPage := []int{0, 3, 4, -1, 3}
	wantLevel := []int{1, 2, 1, 1, 1}
	for i, item := range got {
		if item.Page != wantPage[i] {
			t.Errorf("书签 %d (%s) 页 = %d，期望 %d", i, item.Title, item.Page, wantPage[i])
		}
		if item.Level != wantLevel[i] {
			t.Errorf("书签 %d (%s) 层级 = %d，期望 %d", i, item.Title, item.Level, wantLevel[i])
		}
	}
	if got[3].URI != "https://example.com/book" {
		t.Errorf("外部 URI 未保留: %q", got[3].URI)
	}
	if got[4].URI != "" || got[4].Page != 3 {
		t.Errorf("内部 URI 应换算为输出页 3，得到 page=%d uri=%q", got[4].Page, got[4].URI)
	}
}

func TestPDFWriterOutlineRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outline.pdf")
	w, err := NewPDFWriter(path, 3, 144, 100)
	if err != nil {
		t.Fatal(err)
	}
	blank := image.NewGray(image.Rect(0, 0, 20, 20))
	for i := 0; i < 3; i++ {
		if err := w.AddPage(PageResult{Gray: blank}); err != nil {
			t.Fatal(err)
		}
	}
	w.SetOutline([]OutlineItem{
		{Title: "第一章", Level: 1, Page: 0},
		{Title: "第一节", Level: 2, Page: 1},
		{Title: "第二节", Level: 2, Page: 2},
		{Title: "第二章", Level: 1, Page: 2},
	})
	if err := w.Close("outline test"); err != nil {
		t.Fatal(err)
	}

	doc, err := fitz.New(path)
	if err != nil {
		t.Fatalf("无法打开写出的 PDF: %v", err)
	}
	defer doc.Close()
	if n := doc.NumPage(); n != 3 {
		t.Fatalf("输出页数 = %d，期望 3", n)
	}
	toc, err := doc.ToC()
	if err != nil {
		t.Fatalf("无法读取目录: %v", err)
	}
	if len(toc) != 4 {
		t.Fatalf("目录条目数 = %d，期望 4", len(toc))
	}
	wantTitle := []string{"第一章", "第一节", "第二节", "第二章"}
	wantPage := []int{0, 1, 2, 2}
	wantLevel := []int{1, 2, 2, 1}
	for i, o := range toc {
		if o.Title != wantTitle[i] {
			t.Errorf("条目 %d 标题 = %q，期望 %q", i, o.Title, wantTitle[i])
		}
		if o.Page != wantPage[i] {
			t.Errorf("条目 %d (%s) 页 = %d，期望 %d", i, o.Title, o.Page, wantPage[i])
		}
		if o.Level != wantLevel[i] {
			t.Errorf("条目 %d (%s) 层级 = %d，期望 %d", i, o.Title, o.Level, wantLevel[i])
		}
	}
}

// 端到端：源 PDF 带书签，重排把一个源页拆成多页后，导出 PDF 的书签必须指到新页。
func TestCLIExportRemapsOutlineAfterReflow(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.pdf")
	out := filepath.Join(dir, "out.pdf")
	cfgPath := filepath.Join(dir, "cfg.json")

	w, err := NewPDFWriter(src, 2, 144, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := w.AddPage(PageResult{Gray: textPage()}); err != nil {
			t.Fatal(err)
		}
	}
	w.SetOutline([]OutlineItem{
		{Title: "第一章", Level: 1, Page: 0},
		{Title: "第二章", Level: 1, Page: 1},
	})
	if err := w.Close("source"); err != nil {
		t.Fatal(err)
	}

	cfg := reflowTestConfig()
	cfg.DPI = 144
	cfg.OutputDPI = 144
	cfg.JPEGQuality = 100
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, b, 0644); err != nil {
		t.Fatal(err)
	}
	firstSourcePages := len(RenderPages(cfg, image.Image(textPage()), 0))
	if firstSourcePages < 2 {
		t.Fatalf("测试前置条件失败：源页应被重排成多页，得到 %d", firstSourcePages)
	}

	if err := runCLI(src, out, cfgPath, "", 0, 0, false); err != nil {
		t.Fatalf("CLI 导出失败: %v", err)
	}
	doc, err := fitz.New(out)
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Close()
	if got := doc.NumPage(); got != 2*firstSourcePages {
		t.Fatalf("输出页数 = %d，期望 %d", got, 2*firstSourcePages)
	}
	toc, err := doc.ToC()
	if err != nil {
		t.Fatalf("输出 PDF 目录读取失败: %v", err)
	}
	if len(toc) != 2 {
		t.Fatalf("输出目录条目数 = %d，期望 2", len(toc))
	}
	if toc[0].Title != "第一章" || toc[0].Page != 0 {
		t.Errorf("第一章书签 = %q/%d，期望 第一章/0", toc[0].Title, toc[0].Page)
	}
	if toc[1].Title != "第二章" || toc[1].Page != firstSourcePages {
		t.Errorf("第二章书签 = %q/%d，期望 第二章/%d", toc[1].Title, toc[1].Page, firstSourcePages)
	}
}

func TestPDFWriterWithoutOutline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plain.pdf")
	w, err := NewPDFWriter(path, 1, 144, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.AddPage(PageResult{Gray: image.NewGray(image.Rect(0, 0, 8, 8))}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close("plain"); err != nil {
		t.Fatal(err)
	}
	doc, err := fitz.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Close()
	if doc.NumPage() != 1 {
		t.Fatalf("页数 = %d，期望 1", doc.NumPage())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
