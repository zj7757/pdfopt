package main

import (
	"fmt"
	"hash/fnv"
	"image"
	"strings"
	"testing"
)

// 参数敏感性测试：逐一改变重排参数，确认输出确实随之变化，且变化方向符合语义。
// 这样可证明每个参数"真的生效"，而不是界面上的摆设。
// 当前重排只暴露 6 个可调参数：字号、行间距、四边距、段首缩进。

func sigPages(pages []PageResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "n=%d;", len(pages))
	h := fnv.New64a()
	for i, p := range pages {
		if i >= 4 {
			fmt.Fprintf(&b, "...;")
			break
		}
		fmt.Fprintf(&b, "%dx%d:k%d;", p.Width(), p.Height(), countBlack(p.Gray))
		h.Write(p.Gray.Pix)
	}
	// 仅比较黑像素数会漏掉「像素总数相同但位置不同」的情况（断行位置尤其明显）。
	fmt.Fprintf(&b, "hash=%x", h.Sum64())
	return b.String()
}

func firstInkX(g *image.Gray) int {
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			if g.Pix[y*g.Stride+x] < 128 {
				return x
			}
		}
	}
	return -1
}

// twoColumnPage 左右两栏，中间 100px 订口，用于验证源栏自动识别。
func twoColumnPage() *image.Gray {
	const w, h = 900, 1200
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for _, xbase := range []int{60, 500} {
		for y0 := 120; y0 < h-120; y0 += 44 {
			for x0 := xbase; x0 < xbase+320; x0 += 22 {
				for yy := y0; yy < y0+9; yy++ {
					for xx := x0; xx < x0+14; xx++ {
						g.Pix[yy*w+xx] = 0
					}
				}
			}
		}
	}
	return g
}

// figurePage 在正文上方的空白区插入一块 200×70 的实心插图（普通行高只有 9px）。
// 放在 y<120 的空白处，避免与文字行连成同一条墨带而被当成普通行。
func figurePage() *image.Gray {
	g := textPage()
	for yy := 20; yy < 90; yy++ {
		for xx := 90; xx < 290; xx++ {
			g.Pix[yy*900+xx] = 0
		}
	}
	return g
}

func TestParamFontSize(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowFontSize = 20
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("字号 自动→20 输出未变化: %s", sigPages(a))
	}
	if b[0].Reflow.FontSize != 20 {
		t.Fatalf("ReflowInfo.FontSize=%d，期望 20", b[0].Reflow.FontSize)
	}
	if len(b) < len(a) {
		t.Fatalf("字号增大应使页数不减，实际 %d→%d", len(a), len(b))
	}
}

// 行间距：行高 = 字号 + 行间距，增大行间距必然减少每页行数。
func TestParamLineGap(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowLineGap = 20
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("行间距 4→20 输出未变化: %s", sigPages(a))
	}
	if len(b) <= len(a) {
		t.Fatalf("行间距增大应使页数增加，实际 %d→%d", len(a), len(b))
	}
	wantLH := b[0].Reflow.FontSize + 20
	if b[0].Reflow.LineHeight != wantLH {
		t.Fatalf("ReflowInfo.LineHeight=%d，期望 字号+行间距=%d", b[0].Reflow.LineHeight, wantLH)
	}
}

func TestParamMarginLeft(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowMarginLeft = 40 // < TargetW/3
	b := RenderPages(&d, image.Image(textPage()), 0)
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("重排无输出")
	}
	xa, xb := firstInkX(a[0].Gray), firstInkX(b[0].Gray)
	if xb <= xa {
		t.Fatalf("左边距 12→40，首行墨迹起点应右移，实际 %d→%d", xa, xb)
	}
}

func TestParamMarginRight(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowMarginRight = 60 // < TargetW/3
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("右边距 12→60 输出未变化: %s", sigPages(a))
	}
}

func TestParamMarginTop(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowMarginTop = 60 // < TargetH/3
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("上边距 12→60 输出未变化: %s", sigPages(a))
	}
	if len(b) < len(a) {
		t.Fatalf("上边距增大应使页数不减，实际 %d→%d", len(a), len(b))
	}
}

func TestParamMarginBottom(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowMarginBottom = 60 // < TargetH/3
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("下边距 12→60 输出未变化: %s", sigPages(a))
	}
}

// 段首缩进字数改变输出（缩进宽度 = 字号 × 字数）。
func TestParamIndentChars(t *testing.T) {
	base := reflowTestConfig()
	base.TargetW, base.TargetH = 600, 400
	base.ReflowFontSize = 12
	base.ReflowIndentChars = 0
	a := RenderPages(base, image.Image(paragraphPage()), 0)
	d := *base
	d.ReflowIndentChars = 3
	b := RenderPages(&d, image.Image(paragraphPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("段首缩进 0→3 字输出未变化: %s", sigPages(a))
	}
	if b[0].Reflow.IndentChars != 3 {
		t.Fatalf("ReflowInfo.IndentChars=%d，期望 3", b[0].Reflow.IndentChars)
	}
}

// 源栏数已不再暴露为参数，改为自动识别：双栏页应被识别为 2 栏并按栏读取。
func TestAutoSourceColumnsDetected(t *testing.T) {
	c := reflowTestConfig()
	pages := RenderPages(c, image.Image(twoColumnPage()), 0)
	if len(pages) == 0 {
		t.Fatal("双栏页重排无输出")
	}
	if pages[0].Reflow.SourceColumns != 2 {
		t.Fatalf("双栏页应自动识别为 2 栏，实际 %d", pages[0].Reflow.SourceColumns)
	}
	if pages[0].Reflow.OutputColumns != 1 {
		t.Fatalf("输出固定单栏，实际 %d", pages[0].Reflow.OutputColumns)
	}
}

// 插图/表格固定整块保留：输出页里应出现明显高于行高的墨带。
func TestFigureKeptWhole(t *testing.T) {
	c := reflowTestConfig()
	pages := RenderPages(c, image.Image(figurePage()), 0)
	if len(pages) == 0 {
		t.Fatal("插图页重排无输出")
	}
	lineH := pages[0].Reflow.LineHeight
	maxH := 0
	for _, p := range pages {
		for _, b := range inkBands(p.Gray) {
			if b.y1-b.y0 > maxH {
				maxH = b.y1 - b.y0
			}
		}
	}
	if maxH <= lineH*2 {
		t.Fatalf("插图未被整块保留：最高墨带 %d，行高 %d", maxH, lineH)
	}
}
