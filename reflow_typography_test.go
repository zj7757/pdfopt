package main

import (
	"image"
	"testing"
)

// 排版类测试：字号、段首缩进、两端对齐、段落合并。
// 这些断言直接检查输出像素几何，而不是只比较配置文件。

type inkBand struct {
	x0, x1 int
	y0, y1 int
}

// inkBands 扫描输出页的水平墨带，返回每行的左右边界。
func inkBands(g *image.Gray) []inkBand {
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	var out []inkBand
	in := false
	var cur inkBand
	for y := 0; y < h; y++ {
		lo, hi := -1, -1
		for x := 0; x < w; x++ {
			if g.Pix[y*g.Stride+x] < 128 {
				if lo < 0 {
					lo = x
				}
				hi = x + 1
			}
		}
		active := lo >= 0
		if active && !in {
			in, cur = true, inkBand{x0: lo, x1: hi, y0: y, y1: y + 1}
		} else if active && in {
			if lo < cur.x0 {
				cur.x0 = lo
			}
			if hi > cur.x1 {
				cur.x1 = hi
			}
			cur.y1 = y + 1
		} else if !active && in {
			out = append(out, cur)
			in = false
		}
	}
	if in {
		out = append(out, cur)
	}
	return out
}

// shortLinePage 生成 11 行短行（每行 12 个字块），用于验证段落合并后
// 输出行会填满目标栏宽，而不是保留源页的短行长度。
func shortLinePage() *image.Gray {
	const w, h = 900, 1200
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for y0 := 120; y0 < 660; y0 += 44 {
		for x0 := 90; x0 < 90+12*22; x0 += 22 {
			for yy := y0; yy < y0+9; yy++ {
				for xx := x0; xx < x0+14; xx++ {
					g.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	return g
}

// paragraphPage 首行缩进 2 字，其余行顶格，末行较短。
func paragraphPage() *image.Gray {
	const w, h = 900, 1200
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for i, y0 := 0, 120; i < 8; i, y0 = i+1, y0+44 {
		start := 90
		if i == 0 {
			start += 44 // 段首缩进两字
		}
		chars := 30
		if i == 7 {
			chars = 12 // 自然段末
		}
		for k := 0; k < chars; k++ {
			x0 := start + k*22
			for yy := y0; yy < y0+9; yy++ {
				for xx := x0; xx < x0+14 && xx < w; xx++ {
					g.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	return g
}

// 字号：设为 24px 后，输出行高应接近 24，且明显大于自动字号（源页中位行高 9px）。
func TestReflowFontSizeScalesGlyphs(t *testing.T) {
	base := reflowTestConfig()
	a := RenderPages(base, image.Image(textPage()), 0)
	d := *base
	d.ReflowFontSize = 24
	d.ReflowScale = 1.0
	b := RenderPages(&d, image.Image(textPage()), 0)
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("字号测试无输出")
	}
	if b[0].Reflow.FontSize != 24 {
		t.Fatalf("ReflowInfo.FontSize=%d，期望 24", b[0].Reflow.FontSize)
	}
	ba, bb := inkBands(a[0].Gray), inkBands(b[0].Gray)
	if len(ba) == 0 || len(bb) == 0 {
		t.Fatal("输出页没有可测量的文字行")
	}
	if ba[0].y1-ba[0].y0 > 12 {
		t.Fatalf("自动字号行高异常: %d", ba[0].y1-ba[0].y0)
	}
	if h := bb[0].y1 - bb[0].y0; h < 18 || h > 28 {
		t.Fatalf("字号 24px 的输出行高=%d，应接近 24", h)
	}
	if sigPages(a) == sigPages(b) {
		t.Fatal("字号改变后输出未变化")
	}
}

// 段首缩进：每段第一行墨迹起点应右移 indent 像素，后续行不受影响。
func TestReflowParagraphIndent(t *testing.T) {
	base := reflowTestConfig()
	base.TargetW, base.TargetH = 600, 400
	base.ReflowFontSize = 12 // 字号固定，缩进以版面 px 计
	a := RenderPages(base, image.Image(paragraphPage()), 0)
	d := *base
	d.ReflowIndent = 24
	b := RenderPages(&d, image.Image(paragraphPage()), 0)
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("缩进测试无输出")
	}
	ba, bb := inkBands(a[0].Gray), inkBands(b[0].Gray)
	if len(ba) == 0 || len(bb) == 0 {
		t.Fatal("输出页没有可测量的文字行")
	}
	firstA, firstB := ba[0].x0, bb[0].x0
	if firstB-firstA < 18 {
		t.Fatalf("段首缩进 24px 未生效: 首行起点 %d→%d", firstA, firstB)
	}
	// 第二行属于同一段但非首行，不应缩进。
	if len(ba) > 1 && len(bb) > 1 {
		if absInt(bb[1].x0-ba[1].x0) > 2 {
			t.Fatalf("非首行不应缩进: %d→%d", ba[1].x0, bb[1].x0)
		}
	}
}

// 两端对齐：同一段的所有输出行右端应对齐到栏宽右边界，长短差不超过 4px。
func TestReflowJustifiesParagraphLines(t *testing.T) {
	c := reflowTestConfig()
	c.TargetW, c.TargetH = 600, 400
	pages := RenderPages(c, image.Image(shortLinePage()), 0)
	if len(pages) == 0 {
		t.Fatal("齐行测试无输出")
	}
	bands := inkBands(pages[0].Gray)
	if len(bands) < 2 {
		t.Fatalf("需要至少两行输出才能验证齐行，得到 %d 行", len(bands))
	}
	wantRight := c.ReflowMarginX + reflowContentWidth(c)
	// 段末只剩一两个字时会主动放弃对齐（避免夸张字缝），因此只检查前面的行。
	for i, b := range bands[:len(bands)-1] {
		if absInt(b.x1-wantRight) > 4 {
			t.Fatalf("第 %d 行右端 %d，期望 %d（长短不齐）", i+1, b.x1, wantRight)
		}
	}
}

// 段落合并：若源页每行都很短，重排后应合并成一条文本流重新断行，
// 输出行数应少于源行数（而不是一行源行对应一行输出行）。
func TestReflowMergesShortSourceLines(t *testing.T) {
	c := reflowTestConfig()
	c.TargetW, c.TargetH = 600, 400
	pages := RenderPages(c, image.Image(shortLinePage()), 0)
	if len(pages) == 0 {
		t.Fatal("段落合并测试无输出")
	}
	bands := inkBands(pages[0].Gray)
	if len(bands) >= 11 {
		t.Fatalf("短行未被合并，输出仍有 %d 行", len(bands))
	}
	if pages[0].Reflow.Paragraphs != 1 {
		t.Fatalf("期望识别出 1 段，实际 %d", pages[0].Reflow.Paragraphs)
	}
}
