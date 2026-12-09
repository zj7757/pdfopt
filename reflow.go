package main

import (
	"image"
	"math"
	"sort"
)

// 文字重排：字级位图提取 + 固定字格流式排版。
//
// 1) 提取：水平投影找文字行，行内按字符步进栅格逐字切出字形位图，每个字形
//    裁到自身墨迹外框（去掉周围白边）。不依赖 OCR，原字形 100% 保真。
// 2) 段落：按「相对上一行的缩进跳变 / 行距突变 / 段末短行 / 插图」还原原段落。
// 3) 排版：字号决定每个字的目标高度，字号 + 字距构成固定字格，行高决定每行
//    占位高度；段内所有字串成一条连续字流，按可用宽度填满一行再换行（流式），
//    不再拉伸字距做两端对齐；每段第一行空 ReflowIndentChars 个字格。
// 4) 输出：按左/右/上/下边距与目标画布分页绘制，一个源页可生成多个输出页。
//
// 所有步骤只依赖 Config 与输入像素，因此预览 / 导出 / CLI / 自检四条路径
// 的结果完全一致。

// ReflowInfo 是本页重排的真实执行结果，只用于响应头 / 自检 / 界面提示。
type ReflowInfo struct {
	Applied        bool
	Pages          int
	Scale          float64
	SourceColumns  int
	OutputColumns  int
	Truncated      bool
	Paragraphs     int // 本源页识别出的段落数
	FontSize       int // 实际采用的输出字号（版面 px）
	LineHeight     int // 实际采用的行高（版面 px）
	IndentChars    int // 段首缩进字数
	Glyphs         int // 本源页提取出的字形数
}

// reflowGlyph 是从扫描图里抠出的一个字，坐标为 tight 墨迹外框。
type reflowGlyph struct {
	x0, y0, x1, y1 int
	space           bool // 空白占位：不绘制，但占一个字格
	figure          bool // 插图整块
}

// reflowSrcLine 是源页上的一行墨带及其字序列。
type reflowSrcLine struct {
	glyphs []reflowGlyph
	figure bool
	x0, x1 int // 源页墨迹水平范围，用于段落边界判断
	y0, y1 int
	h      int // 逐列墨迹高度中位数（实际字高）
}

// reflowParagraph 是一段连续文字；段内所有字会串成一条字流重新排版。
type reflowParagraph struct {
	glyphs []reflowGlyph
	figure bool
	fig    reflowGlyph
}

// reflowLine 是排版后的一行；w/h 为「缩放系数=1 时」的版面 px。
type reflowLine struct {
	glyphs      []reflowGlyph
	indentCells int // 仅段落首行非 0
	figure      bool
	fig         reflowGlyph
	w, h        int
}

type reflowSlot struct {
	line  reflowLine
	page  int
	col   int
	y     int
	w, h  int
	scale float64
}

type reflowBand struct {
	y0, y1 int
}

// reflowMetrics 是本次重排实际采用的版面参数（scale=1 时的像素值）。
type reflowMetrics struct {
	fontSize    int
	lineHeight  int
	cellW       int
	indentCells int
	colW        int
	left        int
	right       int
	top         int
	bottom      int
}

// reflowMargins 返回有效四边距：四边独立字段 <=0 时跟随旧的 marginX/marginY，
// 这样旧配置与旧预设的行为完全不变。
func reflowMargins(cfg *Config) (int, int, int, int) {
	l, r := cfg.ReflowMarginLeft, cfg.ReflowMarginRight
	t, b := cfg.ReflowMarginTop, cfg.ReflowMarginBottom
	if l <= 0 {
		l = cfg.ReflowMarginX
	}
	if r <= 0 {
		r = cfg.ReflowMarginX
	}
	if t <= 0 {
		t = cfg.ReflowMarginY
	}
	if b <= 0 {
		b = cfg.ReflowMarginY
	}
	return l, r, t, b
}

func reflowContentWidth(cfg *Config) int {
	cols := cfg.ReflowTargetColumns
	if cols < 1 {
		cols = 1
	}
	l, r, _, _ := reflowMargins(cfg)
	w := cfg.TargetW - l - r - (cols-1)*cfg.ReflowColumnGap
	if w < 32 {
		w = 32
	}
	return w / cols
}

// reflowGray 返回重排后的输出页列表；无有效文字时返回 nil 表示不改动原图。
func reflowGray(g *image.Gray, cfg *Config) ([]*image.Gray, ReflowInfo) {
	info := ReflowInfo{Applied: true, Pages: 1, Scale: cfg.ReflowScale,
		OutputColumns: cfg.ReflowTargetColumns}
	th := byte(cfg.ReflowThreshold)
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	if w < 16 || h < 16 {
		return nil, info
	}

	srcCols := detectReflowColumns(g, th, cfg.ReflowSourceColumns)
	info.SourceColumns = srcCols

	// 第一遍：逐栏逐行提取字形（文字提取）。
	cols := make([][]reflowSrcLine, srcCols)
	var heights []int
	for c := 0; c < srcCols; c++ {
		x0 := c * w / srcCols
		x1 := (c + 1) * w / srcCols
		bands := detectReflowBands(g, th, x0, x1, max(2, (x1-x0)/160))
		kept := bands[:0]
		for _, b := range bands {
			if b.y1-b.y0 >= cfg.ReflowMinLineHeight {
				kept = append(kept, b)
			}
		}
		bands = kept
		if len(bands) == 0 {
			continue
		}
		colHeights := make([]int, 0, len(bands))
		for _, b := range bands {
			colHeights = append(colHeights, b.y1-b.y0)
		}
		medianH := medianInt(colHeights)
		for _, b := range bands {
			bh := b.y1 - b.y0
			ix0, ix1 := reflowInkXRange(g, th, b, x0, x1)
			if ix1 <= ix0 {
				continue
			}
			// 高块（插图、表格）整体保留，不拆成字。
			if cfg.ReflowKeepFigures && bh > medianH*2+2 {
				cols[c] = append(cols[c], reflowSrcLine{
					glyphs: []reflowGlyph{{x0: ix0, y0: b.y0, x1: ix1, y1: b.y1, figure: true}},
					figure: true, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: bh,
				})
				continue
			}
			// 倾斜扫描会让整条墨带远高于实际字高；用逐列墨迹高度中位数估字高。
			inkH := reflowInkHeight(g, th, b, ix0, ix1)
			glyphs := extractReflowGlyphs(g, th, b, ix0, ix1, inkH, cfg)
			if len(glyphs) == 0 {
				continue
			}
			cols[c] = append(cols[c], reflowSrcLine{
				glyphs: glyphs, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: inkH,
			})
			heights = append(heights, inkH)
			for _, gl := range glyphs {
				if !gl.space && !gl.figure {
					info.Glyphs++
				}
			}
		}
	}

	srcFontH := medianInt(heights)
	if srcFontH < 1 {
		srcFontH = 1
	}

	// 版面参数：字号 / 行高 / 字格 / 段首缩进 / 四边距。
	m := &reflowMetrics{}
	m.fontSize = cfg.ReflowFontSize
	if m.fontSize <= 0 {
		m.fontSize = srcFontH // 0=自动：沿用源页字高
	}
	if m.fontSize < 4 {
		m.fontSize = 4
	}
	m.lineHeight = cfg.ReflowLineHeight
	if m.lineHeight <= 0 {
		m.lineHeight = m.fontSize + cfg.ReflowLineGap // 0=自动：字号 + 旧行间距
	}
	if m.lineHeight < m.fontSize {
		m.lineHeight = m.fontSize
	}
	m.cellW = m.fontSize + max(0, cfg.ReflowWordGap)
	if m.cellW < 1 {
		m.cellW = 1
	}
	m.indentCells = max(0, cfg.ReflowIndentChars)
	m.left, m.right, m.top, m.bottom = reflowMargins(cfg)
	m.colW = reflowContentWidth(cfg)
	if m.indentCells*m.cellW > m.colW/2 {
		m.indentCells = m.colW / 2 / m.cellW
	}

	info.FontSize = m.fontSize
	info.LineHeight = m.lineHeight
	info.IndentChars = m.indentCells

	// 第二遍：还原原段落 + 段内流式排版。
	var lines []reflowLine
	for c := range cols {
		paras := groupReflowParagraphs(cols[c], srcFontH)
		info.Paragraphs += len(paras)
		for _, p := range paras {
			lines = append(lines, layoutReflowParagraph(p, m)...)
		}
	}
	if len(lines) == 0 {
		return nil, info
	}

	scale := cfg.ReflowScale
	if cfg.ReflowMode == "fit" {
		scale = fitReflowScale(lines, cfg, m)
	}
	slots, total := reflowSlots(lines, scale, cfg, m)
	limit := total
	if limit > cfg.ReflowMaxPages {
		limit = cfg.ReflowMaxPages
		info.Truncated = true
	}
	pages := drawReflowPages(g, slots, cfg, m, limit)
	if len(pages) == 0 {
		return nil, info
	}
	info.Applied = true
	info.Pages = len(pages)
	info.Scale = scale
	return pages, info
}

// groupReflowParagraphs 按四种信号还原原段落：
//  1. 行首相对【上一行】明显右跳（中文书刊段首两字）；用相对值而非固定左边界，
//     扫描件轻微倾斜导致行起点逐行漂移时不会被误判成大量单段落。
//  2. 与上一行的垂直间距明显大于本栏中位行距；
//  3. 上一行右端明显短于正文右边界（自然段末）；
//  4. 插图/高块单独成段。
func groupReflowParagraphs(lines []reflowSrcLine, fontH int) []reflowParagraph {
	if len(lines) == 0 {
		return nil
	}
	lefts, rights := []int{}, []int{}
	for _, ln := range lines {
		if ln.figure || len(ln.glyphs) == 0 {
			continue
		}
		lefts = append(lefts, ln.x0)
		rights = append(rights, ln.x1)
	}
	bodyLeft := medianInt(lefts)
	sortedRight := append([]int(nil), rights...)
	sort.Ints(sortedRight)
	bodyRight := 0
	if len(sortedRight) > 0 {
		bodyRight = sortedRight[len(sortedRight)*3/4]
	}
	gaps := []int{}
	for i := 1; i < len(lines); i++ {
		if lines[i].figure || lines[i-1].figure {
			continue
		}
		gaps = append(gaps, lines[i].y0-lines[i-1].y1)
	}
	medianGap := medianInt(gaps)
	if medianGap < 0 {
		medianGap = 0
	}
	bigGap := max(4, medianGap*2+2)
	indentLimit := max(3, fontH*4/5)
	shortEnd := max(3*fontH, (bodyRight-bodyLeft)/8)

	var paras []reflowParagraph
	cur := make([]reflowSrcLine, 0, 4)
	flush := func() {
		if len(cur) == 0 {
			return
		}
		p := reflowParagraph{}
		if len(cur) == 1 && cur[0].figure {
			p.figure = true
			if len(cur[0].glyphs) > 0 {
				p.fig = cur[0].glyphs[0]
			}
		} else {
			for _, ln := range cur {
				p.glyphs = append(p.glyphs, ln.glyphs...)
			}
		}
		if p.figure || len(p.glyphs) > 0 {
			paras = append(paras, p)
		}
		cur = make([]reflowSrcLine, 0, 4)
	}
	for i, ln := range lines {
		if i > 0 && len(cur) > 0 {
			prev := cur[len(cur)-1]
			brk := false
			if ln.figure || prev.figure {
				brk = true
			} else {
				brk = ln.y0-prev.y1 > bigGap ||
					ln.x0-prev.x0 > indentLimit ||
					prev.x1 < bodyRight-shortEnd
			}
			if brk {
				flush()
			}
		}
		cur = append(cur, ln)
	}
	flush()
	return paras
}

// layoutReflowParagraph 把一段的字序列串成连续字流，按固定字格填满一行再换行。
// 段末行自然短（流式，不做两端对齐拉伸）；每段首行空 indentCells 个字格。
func layoutReflowParagraph(p reflowParagraph, m *reflowMetrics) []reflowLine {
	if p.figure {
		fw, fh := p.fig.x1-p.fig.x0, p.fig.y1-p.fig.y0
		if fw < 1 || fh < 1 {
			return nil
		}
		w := min(m.colW, fw)
		h := max(1, int(math.Round(float64(fh)*float64(w)/float64(fw))))
		return []reflowLine{{figure: true, fig: p.fig, w: w, h: h}}
	}
	if len(p.glyphs) == 0 {
		return nil
	}
	capFull := max(1, m.colW/m.cellW)
	capFirst := max(1, (m.colW-m.indentCells*m.cellW)/m.cellW)
	var out []reflowLine
	idx, first := 0, true
	for idx < len(p.glyphs) {
		cap, ind := capFull, 0
		if first {
			cap, ind = capFirst, m.indentCells
		}
		end := min(len(p.glyphs), idx+cap)
		gs := p.glyphs[idx:end]
		out = append(out, reflowLine{
			glyphs: gs, indentCells: ind,
			w: (ind + len(gs)) * m.cellW, h: m.lineHeight,
		})
		idx = end
		first = false
	}
	return out
}

// extractReflowGlyphs 把一行逐字切成 tight 字形位图（文字提取的核心）。
// 先用列投影的周期性求出「字符步进 + 起始相位」，再按该栅格下刀：切点落在
// 所有字共同的笔画间隙上，而不是被汉字内部的部件间隙带偏。每个字块只裁
// tight 的 x 范围，y 统一取整行墨带范围，保证所有字块等比缩放。
func extractReflowGlyphs(g *image.Gray, th byte, band reflowBand, x0, x1, inkH int, cfg *Config) []reflowGlyph {
	_, _, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	width := x1 - x0
	if width < 1 {
		return nil
	}
	counts := make([]int, width)
	for x := x0; x < x1; x++ {
		n := 0
		for y := band.y0; y < band.y1; y++ {
			if g.Pix[y*stride+x] < th {
				n++
			}
		}
		counts[x-x0] = n
	}
	pitch, off := estimateReflowGrid(counts, inkH)
	_ = cfg // 保留参数以兼容调用点；字级提取只依赖像素与版面参数

	// 按周期栅格下刀。理想切点已落在字间，只需在附近把它吸附到真正的
	// 空白列：优先取「离理想点最近的低墨列」，这样既不会跑进汉字内部
	// （部件间隙离理想点更远），又能跨过半个西文字符避免把字母/数字腰斩。
	cut := []int{x0}
	r := max(3, pitch/5)
	blankLimit := max(1, inkH/18)
	for xx := off + pitch; xx < width; xx += pitch {
		center := x0 + xx
		if center >= x1 {
			break
		}
		lo, hi := max(x0+1, center-r), min(x1-1, center+r)
		best := -1
		for d := 0; d <= r && best < 0; d++ {
			for _, c := range [2]int{center - d, center + d} {
				if c < lo || c > hi {
					continue
				}
				if counts[c-x0] <= blankLimit {
					best = c
					break
				}
			}
		}
		if best < 0 {
			// 倾斜扫描里可能没有完全空白的列，退化为窗口内墨量最小处。
			best = center
			bestVal := 1 << 30
			for c := lo; c <= hi; c++ {
				v := counts[c-x0]
				if v < bestVal || (v == bestVal && absInt(c-center) < absInt(best-center)) {
					best, bestVal = c, v
				}
			}
		}
		if best <= cut[len(cut)-1]+1 {
			continue
		}
		cut = append(cut, best)
	}
	// 尾段过短只会得到一个残缺字，并入前一段。
	if len(cut) > 1 && x1-cut[len(cut)-1] < pitch*35/100 {
		cut = cut[:len(cut)-1]
	}
	cut = append(cut, x1)
	sort.Ints(cut)

	var out []reflowGlyph
	for i := 0; i+1 < len(cut); i++ {
		a, b := cut[i], cut[i+1]
		if a < x0 {
			a = x0
		}
		if b > x1 {
			b = x1
		}
		if b <= a {
			continue
		}
		// 只裁 tight 的 x 范围；y 统一取整行墨带范围。
		// 若按每个字块自身的墨迹高度裁切，只含一两笔横画的字块会被
		// 拉伸成大方块，造成黑块与「重影」。统一行高后所有字块等比缩放。
		lo, hi := -1, -1
		for x := a; x < b; x++ {
			for y := band.y0; y < band.y1; y++ {
				if g.Pix[y*stride+x] < th {
					if lo < 0 || x < lo {
						lo = x
					}
					if x+1 > hi {
						hi = x + 1
					}
				}
			}
		}
		if lo < 0 {
			out = append(out, reflowGlyph{space: true})
			continue
		}
		out = append(out, reflowGlyph{x0: lo, y0: band.y0, x1: hi, y1: band.y1})
	}
	if len(out) == 0 {
		out = append(out, reflowGlyph{x0: x0, y0: band.y0, x1: x1, y1: band.y1})
	}
	return out
}

// detectReflowColumns：0=自动时，在页面中部找一条低墨量竖带作为双栏订口。
func detectReflowColumns(g *image.Gray, th byte, forced int) int {
	if forced == 1 || forced == 2 {
		return forced
	}
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	if w < 120 {
		return 1
	}
	y0, y1 := h/10, h-h/10
	col := make([]int, w)
	total := 0
	for y := y0; y < y1; y++ {
		row := g.Pix[y*g.Stride : y*g.Stride+w]
		for x, v := range row {
			if v < th {
				col[x]++
				total++
			}
		}
	}
	if total == 0 {
		return 1
	}
	avg := float64(total) / float64(w)
	win := max(4, w/40)
	best := math.MaxFloat64
	for x := w * 35 / 100; x+win <= w*65/100; x++ {
		sum := 0
		for k := 0; k < win; k++ {
			sum += col[x+k]
		}
		valley := float64(sum) / float64(win)
		centerPenalty := math.Abs(float64(x+win/2)-float64(w)/2) / float64(w)
		score := valley/(avg+1) + centerPenalty*0.08
		if score < best {
			best = score
		}
	}
	// 订口墨量需明显低于全页平均，才判定为双栏；0.25 避免单栏页中间空格误判。
	if best < 0.25 {
		return 2
	}
	return 1
}

// detectReflowBands 用行投影定位文字行；相邻 ≤2px 的断口合并。
func detectReflowBands(g *image.Gray, th byte, x0, x1, minInk int) []reflowBand {
	w, h, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	rows := make([]int, h)
	for y := 0; y < h; y++ {
		row := g.Pix[y*stride : y*stride+w]
		n := 0
		for x := x0; x < x1; x++ {
			if row[x] < th {
				n++
			}
		}
		rows[y] = n
	}
	var out []reflowBand
	in := false
	start := 0
	for y := 0; y < h; y++ {
		active := rows[y] >= minInk
		if active && !in {
			in, start = true, y
		} else if !active && in {
			out = append(out, reflowBand{start, y})
			in = false
		}
	}
	if in {
		out = append(out, reflowBand{start, h})
	}
	merged := make([]reflowBand, 0, len(out))
	for _, b := range out {
		if len(merged) > 0 && b.y0-merged[len(merged)-1].y1 <= 2 {
			merged[len(merged)-1].y1 = b.y1
		} else {
			merged = append(merged, b)
		}
	}
	return merged
}

func reflowInkXRange(g *image.Gray, th byte, b reflowBand, x0, x1 int) (int, int) {
	_, _, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	lo, hi := -1, -1
	for x := x0; x < x1; x++ {
		hit := false
		for y := b.y0; y < b.y1; y++ {
			if g.Pix[y*stride+x] < th {
				hit = true
				break
			}
		}
		if hit {
			if lo < 0 {
				lo = x
			}
			hi = x + 1
		}
	}
	return lo, hi
}

// reflowInkHeight 用逐列墨迹高度的中位数估计实际字高。
func reflowInkHeight(g *image.Gray, th byte, b reflowBand, x0, x1 int) int {
	_, _, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	heights := make([]int, 0, x1-x0)
	for x := x0; x < x1; x++ {
		lo, hi := -1, -1
		for y := b.y0; y < b.y1; y++ {
			if g.Pix[y*stride+x] < th {
				if lo < 0 {
					lo = y
				}
				hi = y + 1
			}
		}
		if lo >= 0 {
			heights = append(heights, hi-lo)
		}
	}
	if len(heights) == 0 {
		return max(1, b.y1-b.y0)
	}
	return max(1, medianInt(heights))
}

// estimateReflowGrid 用列投影的周期性估计「字符步进 + 起始相位」。
//
// 中文方块字（含字距）的步进约为字高的 1.05~1.4 倍。遍历候选步进 P 与
// 相位 off，把 x0+off+k*P 作为一组周期切点，取切点处列墨量均值最小的组合。
// 汉字内部的竖间隙（如「明」「川」「代」的部件之间）只出现在个别字上，
// 无法让所有周期切点同时变低；而真正的字间间隙具有全局周期性，会让整组
// 切点一起变低。因此该方法天然区分二者，不会像「空白带间距估计」那样
// 把部件间隙当成字间、把步进低估，进而把汉字竖着切碎。
func estimateReflowGrid(counts []int, inkH int) (int, int) {
	width := len(counts)
	fallback := max(4, int(math.Round(float64(inkH)*1.2)))
	if inkH < 4 || width < inkH*3 {
		return fallback, 0
	}
	pMin := max(4, inkH*105/100)
	pMax := max(pMin+2, inkH*140/100)
	bestScore := math.MaxFloat64
	bestP, bestOff := fallback, 0
	for P := pMin; P <= pMax; P++ {
		for off := -P / 3; off <= P/3; off++ {
			sum, n := 0, 0
			for xx := off + P; xx < width; xx += P {
				if xx <= 0 || xx >= width {
					continue
				}
				// 切点允许 ±1 列微调，抗单列噪声与轻微倾斜。
				v := counts[xx]
				if xx > 0 && counts[xx-1] < v {
					v = counts[xx-1]
				}
				if xx+1 < width && counts[xx+1] < v {
					v = counts[xx+1]
				}
				sum += v
				n++
			}
			if n < 3 {
				continue
			}
			avg := float64(sum) / float64(n)
			// 轻微偏好接近 1.2 倍字高的步进，避免为压低均值选到过大的 P
			// （P 越大切点越少，均值天然更容易偏低）。
			score := avg + 0.03*float64(absInt(P-inkH*12/10))
			if score < bestScore {
				bestScore, bestP, bestOff = score, P, off
			}
		}
	}
	return bestP, bestOff
}

func fitReflowScale(lines []reflowLine, cfg *Config, m *reflowMetrics) float64 {
	lo, hi := 0.02, 1.0
	best := lo
	for i := 0; i < 24; i++ {
		mid := (lo + hi) / 2
		_, n := reflowSlots(lines, mid, cfg, m)
		if n <= 1 {
			best, lo = mid, mid
		} else {
			hi = mid
		}
	}
	return best
}

// reflowSlots 先算几何排布，不绘制像素；fit 模式的二分与最终绘制共用它。
func reflowSlots(lines []reflowLine, baseScale float64, cfg *Config, m *reflowMetrics) ([]reflowSlot, int) {
	colW := m.colW
	bottom := cfg.TargetH - m.bottom
	page, col := 0, 0
	y := m.top
	slots := make([]reflowSlot, 0, len(lines))
	for _, ln := range lines {
		s := baseScale
		w := max(1, int(math.Round(float64(ln.w)*s)))
		h := max(1, int(math.Round(float64(ln.h)*s)))
		if w > colW {
			s *= float64(colW) / float64(w)
			w = colW
			h = max(1, int(math.Round(float64(ln.h)*s)))
		}
		if y+h > bottom {
			col++
			y = m.top
			if col >= cfg.ReflowTargetColumns {
				col, page = 0, page+1
			}
		}
		slots = append(slots, reflowSlot{line: ln, page: page, col: col, y: y, w: w, h: h, scale: s})
		y += h // 行高已包含行间留白，不再额外叠加行间距
	}
	return slots, page + 1
}

func drawReflowPages(src *image.Gray, slots []reflowSlot, cfg *Config, m *reflowMetrics, count int) []*image.Gray {
	if count < 1 {
		return nil
	}
	pages := make([]*image.Gray, count)
	for i := range pages {
		pages[i] = image.NewGray(image.Rect(0, 0, cfg.TargetW, cfg.TargetH))
		for k := range pages[i].Pix {
			pages[i].Pix[k] = 255
		}
	}
	colW := m.colW
	th := byte(cfg.ReflowThreshold)
	for _, s := range slots {
		if s.page >= count {
			break
		}
		dst := pages[s.page]
		x := m.left + s.col*(colW+cfg.ReflowColumnGap)
		ln := s.line
		if ln.figure {
			p := ln.fig
			patch := cropRect(src, p.x0, p.y0, p.x1, p.y1, 255)
			patch = resizeReflowPatch(patch, s.w, s.h, th)
			pasteGray(dst, patch, x, s.y)
			continue
		}
		cw := max(1, int(math.Round(float64(m.cellW)*s.scale)))
		fh := max(1, int(math.Round(float64(m.fontSize)*s.scale)))
		ind := int(math.Round(float64(ln.indentCells*m.cellW) * s.scale))
		for i, gl := range ln.glyphs {
			if gl.space {
				continue
			}
			sw, sh := gl.x1-gl.x0, gl.y1-gl.y0
			if sw < 1 || sh < 1 {
				continue
			}
			// 字高严格等于字号；宽度按原比例但不超过字格（极宽字形会被轻微压窄）。
			gw := max(1, int(math.Round(float64(sw)*float64(fh)/float64(sh))))
			if gw > cw {
				gw = cw
			}
			gh := fh
			gx := x + ind + i*cw
			gy := s.y + (s.h-gh)/2
			patch := cropRect(src, gl.x0, gl.y0, gl.x1, gl.y1, 255)
			patch = resizeReflowPatch(patch, gw, gh, th)
			pasteGray(dst, patch, gx, gy)
		}
	}
	return pages
}

// resizeReflowPatch 缩放字形；二值输入缩放后重新二值化，避免插值灰边进入输出。
func resizeReflowPatch(patch *image.Gray, w, h int, th byte) *image.Gray {
	srcW, srcH := patch.Bounds().Dx(), patch.Bounds().Dy()
	if srcW == w && srcH == h {
		return patch
	}
	binary := true
	for _, v := range patch.Pix {
		if v != 0 && v != 255 {
			binary = false
			break
		}
	}
	out := resizeGray(patch, w, h)
	if binary {
		binarizeFixed(out.Pix, w, h, w, th)
	}
	return out
}

func pasteGray(dst, src *image.Gray, dx, dy int) {
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	for y := 0; y < sh; y++ {
		yy := dy + y
		if yy < 0 || yy >= dh {
			continue
		}
		for x := 0; x < sw; x++ {
			xx := dx + x
			if xx < 0 || xx >= dw {
				continue
			}
			dst.Pix[yy*dst.Stride+xx] = src.Pix[y*src.Stride+x]
		}
	}
}

func medianInt(vals []int) int {
	if len(vals) == 0 {
		return 1
	}
	b := append([]int(nil), vals...)
	sort.Ints(b)
	return b[len(b)/2]
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
