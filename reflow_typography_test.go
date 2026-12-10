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

// 书眉过滤：贴在页面上下边缘、且字高明显小于正文的行（书眉、页码、页脚）
// 应被丢弃，否则每页重复的页眉会混进正文流打乱段落还原。
func TestDropRunningHead(t *testing.T) {
	const pageH, bodyH = 2132, 42
	lines := []reflowSrcLine{
		{y0: 126, y1: 160, h: 34, x0: 484, x1: 1230}, // 书眉：贴顶 + 字高偏小 → 丢弃
		{y0: 235, y1: 277, h: 39, x0: 66, x1: 1278},  // 正文首行：虽靠近顶部但字高正常 → 保留
		{y0: 2000, y1: 2030, h: 30, x0: 600, x1: 800}, // 页脚页码 → 丢弃
	}
	out := dropReflowEdgeLines(lines, pageH, bodyH)
	if len(out) != 1 {
		t.Fatalf("应只保留正文首行，实际保留 %d 行", len(out))
	}
	if out[0].y0 != 235 {
		t.Fatalf("保留的行应为正文首行（y0=235），实际 y0=%d", out[0].y0)
	}
}

// 边缘行的字高与正文相同时不丢弃：正文首行常常就贴着页面顶部。
func TestDropRunningHeadKeepsFullSizeEdgeLine(t *testing.T) {
	const pageH, bodyH = 2132, 42
	lines := []reflowSrcLine{{y0: 126, y1: 168, h: 42, x0: 66, x1: 1278}}
	out := dropReflowEdgeLines(lines, pageH, bodyH)
	if len(out) != 1 {
		t.Fatal("与正文同字高的贴边行不应被丢弃")
	}
}

// 按真实字宽排版：全角占一字高宽、半角占一半，不再强行等宽。
// 缩放基准是「字高窗口」s1-s0（同一行字符共用），不是字符自身的墨迹高度，
// 这样标点、横画等矮部件不会被放大成整行高。
func TestCharOutWKeepsRealWidth(t *testing.T) {
	const inkH = 20
	full := reflowChar{x0: 0, x1: 20, y0: 0, y1: inkH, s0: 0, s1: inkH, kind: reflowCharInk} // 全角：宽 ≈ 字高
	half := reflowChar{x0: 0, x1: 10, y0: 0, y1: inkH, s0: 0, s1: inkH, kind: reflowCharInk} // 半角：宽 ≈ 半字高
	if w := charOutW(full, 40); w != 40 {
		t.Fatalf("全角字符在字号 40 下应占 40px，得到 %d", w)
	}
	if w := charOutW(half, 40); w != 20 {
		t.Fatalf("半角字符在字号 40 下应占 20px（真实字宽），得到 %d", w)
	}
}

// 中文标点按全角宽度推进：只按墨迹宽度推进会让「文字，文字」挤成「文字,文字」。
func TestPunctTakesFullWidth(t *testing.T) {
	const inkH = 20
	// 逗号：墨迹只有 4px 宽、6px 高，落在行底部
	comma := reflowChar{x0: 0, x1: 4, y0: 14, y1: 20, s0: 0, s1: inkH, kind: reflowCharInk, punct: true}
	if !isReflowPunct(comma, inkH) {
		t.Fatal("底部窄小墨迹应被识别为标点")
	}
	if w := charOutW(comma, 40); w != 40 {
		t.Fatalf("标点应占一个全角宽度 40px，得到 %d", w)
	}
	// 正文方块字不应被判为标点
	body := reflowChar{x0: 0, x1: 18, y0: 0, y1: 20, s0: 0, s1: inkH, kind: reflowCharInk}
	if isReflowPunct(body, inkH) {
		t.Fatal("满格方块字被误判为标点")
	}
	// 数字等窄体字符高度接近字高，也不应是标点（否则会被撑成全角）
	digit := reflowChar{x0: 0, x1: 10, y0: 1, y1: 19, s0: 0, s1: inkH, kind: reflowCharInk}
	if isReflowPunct(digit, inkH) {
		t.Fatal("高度接近字高的窄字符被误判为标点")
	}
}

// 标点不落行首：换行时若标点放不下，应把上一字符一并移到下一行。
func TestNoPunctAtLineStart(t *testing.T) {
	m := &reflowMetrics{fontSize: 10, lineHeight: 14, colW: 50}
	body := func(x int) reflowChar {
		return reflowChar{x0: x, x1: x + 12, y0: 0, y1: 10, s0: 0, s1: 10, kind: reflowCharInk}
	}
	comma := reflowChar{x0: 500, x1: 503, y0: 8, y1: 10, s0: 0, s1: 10, kind: reflowCharInk, punct: true}
	p := reflowParagraph{}
	// 4 个正文（每个 12px，合计 48，栏宽 50）+ 1 个标点（10px）→ 标点放不下，
	// 应把行尾的正文一并带到下一行，而不是让标点独占行首。
	for i := 0; i < 4; i++ {
		p.chars = append(p.chars, body(i*12))
	}
	p.chars = append(p.chars, comma)
	lines := layoutReflowParagraph(p, m)
	if len(lines) != 2 {
		t.Fatalf("应排成 2 行，得到 %d 行", len(lines))
	}
	if len(lines[1].chars) == 0 {
		t.Fatal("第二行为空")
	}
	if lines[1].chars[0].punct {
		t.Fatal("标点落在行首（避头尾失效）")
	}
	if len(lines[0].chars) != 3 {
		t.Fatalf("避头尾应把行尾字一并带到下一行，首行应为 3 字，实际 %d", len(lines[0].chars))
	}
}

// 连通域聚类：一个汉字的多个左右部件应合并成一个字符。
func TestGroupReflowCharsMergesParts(t *testing.T) {
	const inkH = 20
	// 前两块是一个汉字的左右部件（间隙 2px），第三块是下一个独立汉字（间隙 20px）
	blobs := []reflowBlob{
		{x0: 0, y0: 0, x1: 9, y1: 20, area: 120},
		{x0: 11, y0: 0, x1: 20, y1: 20, area: 110},
		{x0: 40, y0: 0, x1: 59, y1: 20, area: 220},
	}
	groups, _ := groupReflowChars(blobs, inkH)
	if len(groups) != 2 {
		t.Fatalf("应聚成 2 个字符（前两部件合并），实际 %d", len(groups))
	}
	if w := groups[0].x1 - groups[0].x0; w != 20 {
		t.Fatalf("合并后字符宽应为 20，实际 %d", w)
	}
}

// 连通域聚类：两个相邻汉字即使贴得很近，也不能被吞成一个字符。
func TestGroupReflowCharsNoSwallowNeighbors(t *testing.T) {
	const inkH = 20
	// 间隙只有 1px：合并后会达 41px ≈ 两字高，必须被宽度约束拒绝
	blobs := []reflowBlob{
		{x0: 0, y0: 0, x1: 20, y1: 20, area: 400},
		{x0: 21, y0: 0, x1: 41, y1: 20, area: 400},
	}
	groups, _ := groupReflowChars(blobs, inkH)
	if len(groups) != 2 {
		t.Fatalf("相邻两字不应被吞成一个，实际聚成 %d 个", len(groups))
	}
}

// 偏旁吸附：窄偏旁与够宽的主体虽然间隙大于聚类阈值，仍应被合并回一个字。
func TestAttachNarrowPartsToNeighbor(t *testing.T) {
	const inkH = 20
	// 三组「偏旁 7px + 间隙 4px + 主体 12px」，字间间隙 12px。
	// 间隙 4 大于聚类退化阈值 3，第一轮不会合并，必须靠吸附。
	var blobs []reflowBlob
	for k := 0; k < 3; k++ {
		base := k * 35
		blobs = append(blobs,
			reflowBlob{x0: base, y0: 0, x1: base + 7, y1: inkH, area: 70},
			reflowBlob{x0: base + 11, y0: 0, x1: base + 23, y1: inkH, area: 200},
		)
	}
	groups, attached := groupReflowChars(blobs, inkH)
	if len(groups) != 3 {
		t.Fatalf("应吸附成 3 个字，实际 %d 组（attached=%d）", len(groups), attached)
	}
	if attached != 3 {
		t.Fatalf("应记录 3 处偏旁吸附，实际 %d", attached)
	}
	for i, grp := range groups {
		if w := grp.x1 - grp.x0; w != 23 {
			t.Fatalf("第 %d 字合并后宽应为 23，实际 %d", i+1, w)
		}
	}
}

// 窄+窄：数字/西文串里相邻两个窄字符之间是正常字距，不能被误吸附成一个。
func TestNoAttachBetweenNarrowChars(t *testing.T) {
	const inkH = 20
	// 「窄 7px + 正常字距 8px + 窄 13px」重复三组，组间也是 8px 正常字距
	var blobs []reflowBlob
	for k := 0; k < 3; k++ {
		base := k * 36
		blobs = append(blobs,
			reflowBlob{x0: base, y0: 0, x1: base + 7, y1: inkH, area: 70},
			reflowBlob{x0: base + 15, y0: 0, x1: base + 28, y1: inkH, area: 180},
		)
	}
	groups, attached := groupReflowChars(blobs, inkH)
	if len(groups) != 6 {
		t.Fatalf("窄字符之间是正常字距，不应吸附；期望 6 组，实际 %d（attached=%d）", len(groups), attached)
	}
}

// 重叠归并：水平范围明显重叠的两组必须合并，否则同一笔会被画两次（重复）。
func TestMergeOverlappingGroups(t *testing.T) {
	const inkH = 20
	groups := []reflowBlob{
		{x0: 0, x1: 12, y0: 0, y1: inkH, area: 100},
		{x0: 8, x1: 20, y0: 0, y1: inkH, area: 100}, // 与上一组重叠 4px
		{x0: 40, x1: 52, y0: 0, y1: inkH, area: 100},
	}
	out := mergeOverlapGroups(groups, inkH)
	if len(out) != 2 {
		t.Fatalf("重叠的两组应合并，期望 2 组，实际 %d", len(out))
	}
	if out[0].x0 != 0 || out[0].x1 != 20 {
		t.Fatalf("合并后外框应为 0..20，实际 %d..%d", out[0].x0, out[0].x1)
	}
}

// 倾斜校正：同一条斜线上的字符块应被拉平到同一 y，输出不再保留倾斜。
func TestSlantCorrectFlattensLine(t *testing.T) {
	const inkH = 20
	var blobs []reflowBlob
	for k := 0; k < 10; k++ {
		y := 100 + k*4 // 斜率 0.4px/px，明显倾斜
		blobs = append(blobs, reflowBlob{x0: k * 20, y0: y, x1: k*20 + 16, y1: y + inkH, area: 200})
	}
	slantCorrectBlobs(blobs, inkH)
	lo := (blobs[0].y0 + blobs[0].y1) / 2
	hi := lo
	for _, b := range blobs {
		c := (b.y0 + b.y1) / 2
		lo = min(lo, c)
		hi = max(hi, c)
	}
	if hi-lo > 3 {
		t.Fatalf("倾斜校正后各行中心仍相差 %d px，未拉平", hi-lo)
	}
}

// 倾斜校正的保守性：块中心本来不在一条线上（残差大）时不应强行校正。
func TestSlantCorrectSkipsScattered(t *testing.T) {
	const inkH = 20
	blobs := []reflowBlob{
		{x0: 0, y0: 100, x1: 16, y1: 120, area: 200},
		{x0: 20, y0: 60, x1: 36, y1: 80, area: 200},
		{x0: 40, y0: 140, x1: 56, y1: 160, area: 200},
		{x0: 60, y0: 40, x1: 76, y1: 60, area: 200},
	}
	orig := append([]reflowBlob(nil), blobs...)
	slantCorrectBlobs(blobs, inkH)
	for i := range blobs {
		if blobs[i].y0 != orig[i].y0 {
			t.Fatal("块中心散乱（残差超过半个字高）时不应做倾斜校正")
		}
	}
}

