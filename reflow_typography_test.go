package main

import (
	"image"
	"testing"
)

// 排版类测试：字号、段首缩进、按真实字宽流式排版、段落合并、连通域字符提取。
// 这些断言直接检查输出像素几何或提取结果，而不是只比较配置文件。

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

// 段首缩进：每段第一行按「字」缩进，后续行顶格。
func TestReflowParagraphIndent(t *testing.T) {
	base := reflowTestConfig()
	base.TargetW, base.TargetH = 600, 400
	base.ReflowFontSize = 12
	base.ReflowIndentChars = 0
	a := RenderPages(base, image.Image(paragraphPage()), 0)
	d := *base
	d.ReflowIndentChars = 2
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
		t.Fatalf("段首空两个字未生效: 首行起点 %d→%d", firstA, firstB)
	}
	// 第二行属于同一段但非首行，不应缩进。
	if len(ba) > 1 && len(bb) > 1 {
		if absInt(bb[1].x0-ba[1].x0) > 2 {
			t.Fatalf("非首行不应缩进: %d→%d", ba[1].x0, bb[1].x0)
		}
	}
}

// 按真实字宽流式排版：非末行都填到接近可用行宽，左端对齐，段末行自然短。
func TestReflowFlowLinesAreUniform(t *testing.T) {
	c := reflowTestConfig()
	c.TargetW, c.TargetH = 600, 400
	c.ReflowFontSize = 12  // 使字数不能整除每行容量，段末行自然短
	c.ReflowIndentChars = 0 // 本测试只验证流式齐行，缩进由单独用例覆盖
	pages := RenderPages(c, image.Image(shortLinePage()), 0)
	if len(pages) == 0 {
		t.Fatal("流式排版测试无输出")
	}
	bands := inkBands(pages[0].Gray)
	if len(bands) < 3 {
		t.Fatalf("需要至少 3 行输出（含段末短行），得到 %d 行", len(bands))
	}
	// 可变字宽下行宽按字符累加，末字的宽度决定余量，容差取两个字宽。
	tol := c.ReflowFontSize*2 + 4
	full := bands[:len(bands)-1]
	for i := 1; i < len(full); i++ {
		if absInt(full[i].x1-full[0].x1) > tol {
			t.Fatalf("第 %d 行右端 %d 与首行 %d 相差超过容差（长短不齐）", i+1, full[i].x1, full[0].x1)
		}
		if absInt(full[i].x0-full[0].x0) > 2 {
			t.Fatalf("第 %d 行起点 %d 与首行 %d 不对齐", i+1, full[i].x0, full[0].x0)
		}
	}
	// 段末行自然短，不做两端对齐拉伸。
	if bands[len(bands)-1].x1 >= full[0].x1 {
		t.Fatal("段末行应自然短于满行（流式，非两端对齐）")
	}
}

// 字符提取：应真的从扫描图里抠出大量独立字符，而不是整行搬过来。
func TestReflowExtractsGlyphs(t *testing.T) {
	c := reflowTestConfig()
	pages := RenderPages(c, image.Image(textPage()), 0)
	if pages[0].Reflow.Glyphs < 100 {
		t.Fatalf("字符提取数量异常: %d，期望 >=100", pages[0].Reflow.Glyphs)
	}
	if pages[0].Reflow.Paragraphs < 1 {
		t.Fatal("未识别出段落")
	}
	if pages[0].Reflow.FontSize < 4 || pages[0].Reflow.LineHeight < pages[0].Reflow.FontSize {
		t.Fatalf("字号/行高异常: font=%d lineH=%d",
			pages[0].Reflow.FontSize, pages[0].Reflow.LineHeight)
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

// 按真实字宽排版：全角占一字高宽、半角占一半，不再强行等宽。
func TestCharOutWKeepsRealWidth(t *testing.T) {
	const inkH = 20
	full := reflowChar{x0: 0, x1: 20, y0: 0, y1: inkH, kind: reflowCharInk} // 全角：宽 ≈ 字高
	half := reflowChar{x0: 0, x1: 10, y0: 0, y1: inkH, kind: reflowCharInk} // 半角：宽 ≈ 半字高
	if w := charOutW(full, 40); w != 40 {
		t.Fatalf("全角字符在字号 40 下应占 40px，得到 %d", w)
	}
	if w := charOutW(half, 40); w != 20 {
		t.Fatalf("半角字符在字号 40 下应占 20px（真实字宽），得到 %d", w)
	}
}

// 连通域聚类：一个汉字的多个部件应合并成一个字符，且 y 范围统一取整行墨带。
func TestGroupReflowCharsMergesParts(t *testing.T) {
	const inkH = 20
	band := reflowBand{y0: 0, y1: inkH}
	// 前两块是一个汉字的左右部件（间隙 2px），第三块是下一个独立汉字（间隙 20px）
	blobs := []reflowBlob{
		{x0: 0, y0: 0, x1: 9, y1: 20, area: 120},
		{x0: 11, y0: 0, x1: 20, y1: 20, area: 110},
		{x0: 40, y0: 0, x1: 59, y1: 20, area: 220},
	}
	chars := groupReflowChars(blobs, inkH, band)
	if len(chars) != 2 {
		t.Fatalf("应聚成 2 个字符（前两部件合并），实际 %d", len(chars))
	}
	if w := chars[0].x1 - chars[0].x0; w != 20 {
		t.Fatalf("合并后字符宽应为 20，实际 %d", w)
	}
	if chars[0].y0 != band.y0 || chars[0].y1 != band.y1 {
		t.Fatal("字符 y 范围应统一取整行墨带，避免缩放变形")
	}
}

// 连通域聚类：两个相邻汉字即使贴得很近，也不能被吞成一个字符。
func TestGroupReflowCharsNoSwallowNeighbors(t *testing.T) {
	const inkH = 20
	band := reflowBand{y0: 0, y1: inkH}
	// 间隙只有 1px：合并后会达 41px ≈ 两字高，必须被宽度约束拒绝
	blobs := []reflowBlob{
		{x0: 0, y0: 0, x1: 20, y1: 20, area: 400},
		{x0: 21, y0: 0, x1: 41, y1: 20, area: 400},
	}
	chars := groupReflowChars(blobs, inkH, band)
	if len(chars) != 2 {
		t.Fatalf("相邻两字不应被吞成一个，实际聚成 %d 个", len(chars))
	}
}
