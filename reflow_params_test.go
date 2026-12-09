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
	// 仅比较黑像素数会漏掉「像素总数相同但位置不同」的情况（断行模式尤其明显）。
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

// twoColumnPage 左右两栏，中间 100px 订口。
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

// spacedWordsPage 每行 5 个长词、词间 60px 空白：按词断与按字断的结果必然不同，
// 因为按字断会在词内部按估算字宽切分。
func spacedWordsPage() *image.Gray {
	g := image.NewGray(image.Rect(0, 0, 900, 1200))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for y0 := 120; y0 < 600; y0 += 44 {
		x := 90
		for word := 0; word < 5; word++ {
			for k := 0; k < 8; k++ {
				x0 := x + k*22
				for yy := y0; yy < y0+9; yy++ {
					for xx := x0; xx < x0+14; xx++ {
						g.Pix[yy*900+xx] = 0
					}
				}
			}
			x += 8*22 + 60
		}
	}
	return g
}

// twoColumnDistinctPage 左右两栏内容宽度不同，验证源栏数改变读取顺序后输出确实不同。
func twoColumnDistinctPage() *image.Gray {
	g := image.NewGray(image.Rect(0, 0, 900, 1200))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	draw := func(xbase, chars int) {
		for y0 := 120; y0 < 700; y0 += 44 {
			for k := 0; k < chars; k++ {
				x0 := xbase + k*22
				for yy := y0; yy < y0+9; yy++ {
					for xx := x0; xx < x0+14; xx++ {
						g.Pix[yy*900+xx] = 0
					}
				}
			}
		}
	}
	draw(60, 12)
	draw(500, 6)
	return g
}

// noisyLinePage 在文字行之间插入 4px 高的噪点带，用于验证最小行高过滤：
// 阈值 3 时会保留（当作一行），阈值 8 时会被过滤。
func noisyLinePage() *image.Gray {
	g := textPage()
	for y0 := 120 + 22; y0 < 1200-120; y0 += 44 {
		for yy := y0; yy < y0+4; yy++ {
			for x := 200; x < 700; x++ {
				g.Pix[yy*900+x] = 0
			}
		}
	}
	return g
}

// figurePage 在正文中插入高 50px 的实心插图块（约为普通行高 9px 的 5 倍）。
func figurePage() *image.Gray {
	g := textPage()
	yBase := 120 + 4*44
	for yy := yBase; yy < yBase+50; yy++ {
		for xx := 90; xx < 290; xx++ {
			g.Pix[yy*900+xx] = 0
		}
	}
	return g
}

// grayTextPage 把黑字改成灰字（200），用于验证墨迹阈值。
func grayTextPage() *image.Gray {
	g := textPage()
	for i, v := range g.Pix {
		if v == 0 {
			g.Pix[i] = 200
		}
	}
	return g
}

func TestParamMarginX(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowMarginX = 40
	b := RenderPages(&d, image.Image(textPage()), 0)
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("重排无输出")
	}
	xa, xb := firstInkX(a[0].Gray), firstInkX(b[0].Gray)
	if xb <= xa {
		t.Fatalf("左边距 12→40，首行墨迹起点应右移，实际 %d→%d", xa, xb)
	}
}

func TestParamMarginY(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowMarginY = 60 // < TargetH/3
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("上边距 12→60 输出未变化: %s", sigPages(a))
	}
	if len(b) <= len(a) {
		t.Fatalf("上边距增大应减少每页容量、页数不减，实际 %d→%d", len(a), len(b))
	}
}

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
		t.Fatalf("行间距增大应使页数不减，实际 %d→%d", len(a), len(b))
	}
}

func TestParamWordGap(t *testing.T) {
	base := reflowTestConfig()
	base.ReflowBreakMode = "word"
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowWordGap = 12
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("词间距 2→12（按词模式）输出未变化: %s", sigPages(a))
	}
}

func TestParamColumnGap(t *testing.T) {
	base := reflowTestConfig()
	base.ReflowTargetColumns = 2
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowColumnGap = 48
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("栏间距 8→48（双栏）输出未变化: %s", sigPages(a))
	}
	// 单栏时栏间距不应生效
	single := reflowTestConfig()
	s1 := RenderPages(single, image.Image(textPage()), 0)
	s2cfg := *single
	s2cfg.ReflowColumnGap = 48
	s2 := RenderPages(&s2cfg, image.Image(textPage()), 0)
	if sigPages(s1) != sigPages(s2) {
		t.Fatalf("单栏时栏间距不应影响输出")
	}
}

func TestParamMinLineHeight(t *testing.T) {
	base := reflowTestConfig()
	base.ReflowMinLineHeight = 3 // 4px 噪点会被当作行
	a := RenderPages(base, image.Image(noisyLinePage()), 0)
	d := *base
	d.ReflowMinLineHeight = 8 // 4px 噪点被过滤
	b := RenderPages(&d, image.Image(noisyLinePage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("最小行高 3→8 输出未变化，噪点过滤未生效: %s", sigPages(a))
	}
}

func TestParamThreshold(t *testing.T) {
	base := reflowTestConfig()
	base.Binarize = false // 保留灰度，让墨迹阈值真正起作用
	base.ReflowThreshold = 180
	a := RenderPages(base, image.Image(grayTextPage()), 0)
	d := *base
	d.ReflowThreshold = 230
	b := RenderPages(&d, image.Image(grayTextPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("墨迹阈值 180→230 输出未变化: %s", sigPages(a))
	}
	if !a[0].Reflow.Applied && !b[0].Reflow.Applied {
		t.Fatal("两种阈值下都未触发重排，阈值语义异常")
	}
}

func TestParamScale(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowScale = 0.6
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("缩放 1.0→0.6 输出未变化: %s", sigPages(a))
	}
	if len(b) >= len(a) {
		t.Fatalf("缩小应使页数减少，实际 %d→%d", len(a), len(b))
	}
}

func TestParamTargetColumns(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowTargetColumns = 2
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("输出栏 1→2 输出未变化: %s", sigPages(a))
	}
	if a[0].Reflow.OutputColumns != 1 || b[0].Reflow.OutputColumns != 2 {
		t.Fatal("OutputColumns 未反映输出栏数")
	}
}

func TestParamSourceColumns(t *testing.T) {
	base := reflowTestConfig()
	base.ReflowSourceColumns = 1
	a := RenderPages(base, image.Image(twoColumnDistinctPage()), 0)
	d := *base
	d.ReflowSourceColumns = 2
	b := RenderPages(&d, image.Image(twoColumnDistinctPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("源栏数 1→2 输出未变化: %s", sigPages(a))
	}
	if a[0].Reflow.SourceColumns != 1 || b[0].Reflow.SourceColumns != 2 {
		t.Fatal("SourceColumns 未反映源栏数")
	}
}

// 行高：给定值直接决定每行占位高度，应改变输出与页数。
func TestParamLineHeight(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowLineHeight = 26
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("行高 自动→26 输出未变化: %s", sigPages(a))
	}
	if len(b) < len(a) {
		t.Fatalf("行高增大应使页数不减，实际 %d→%d", len(a), len(b))
	}
	if b[0].Reflow.LineHeight != 26 {
		t.Fatalf("ReflowInfo.LineHeight=%d，期望 26", b[0].Reflow.LineHeight)
	}
}

// 右侧、下侧独立边距：与左/上分开生效。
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

// 段首缩进字数改变输出（字级流式重排按字格缩进）。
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

// 字级提取后，旧版的「断行模式 / px 缩进」已停用，不应再影响输出。
// 保留字段只是为了兼容旧配置，不代表仍参与运算。
func TestReflowDeprecatedParamsIgnored(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowBreakMode = "word"
	d.ReflowIndent = 40
	b := RenderPages(&d, image.Image(textPage()), 0)
	if sigPages(a) != sigPages(b) {
		t.Fatal("已停用的断行模式/px 缩进不应影响输出")
	}
}

func TestParamKeepFigures(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(figurePage()), 0)
	d := *base
	d.ReflowKeepFigures = false
	b := RenderPages(&d, image.Image(figurePage()), 0)
	if sigPages(a) == sigPages(b) {
		t.Fatalf("插图整块保留 开→关 输出未变化: %s", sigPages(a))
	}
}
