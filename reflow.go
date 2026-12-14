package main

import (
	"image"
	"math"
	"sort"
)

// 文字重排：OCR 风格字符提取 + 可变字宽流式排版。
//
// 1) 提取（只抠位图，不做识别），按 OCR 字符定位的通行四步走：
//   a. 行切分：水平投影找文字行，用逐列墨迹高度中位数估出真实字高。
//   b. 倾斜校正：对行内字符中心做最小二乘拟合，把整行拉平，使同一行的
//      字符共享一个 y 基准；否则倾斜页每个字都要按自身位置偏移，输出仍歪。
//   c. 连通域 + 粘连切分：8 邻域标记连通块；明显宽于一个字的块只在
//      「真实空白列」下刀，避免把横画切成两半。
//   d. 聚类成字符：间隙阈值不再写死，而是对行内相邻块间隙做一维二分聚类
//      （小簇=部件内部间隙、大簇=字间间隙）自适应取得；随后做偏旁吸附
//      与重叠归并两道收尾。
// 2) 段落：按「相对上一行的缩进跳变 / 行距突变 / 段末短行 / 插图」还原原段落。
// 3) 排版：每个字符按同一缩放系数缩放到「字号」高度，宽度自然等于真实墨迹宽度
//     —— 中文近方块、西文半角、数字窄体各自保真，不会把「51」撑成「5 1」。
//     标点识别后按全角宽度推进（中文标点本身占一个全角字位），位图仍按真实
//     尺寸绘制并保持在行内的垂直位置（逗号句号落在底部、引号落在顶部）。
//     换行处做避头尾：标点不落行首。行高 = 字号 + 行间距，段首空若干个字。
// 4) 输出：按四边空白排进目标画布（左/右空白决定可用行宽，上/下空白决定
//     每页能放几行），一个源页可生成多个输出页。
//
// 所有步骤只依赖 Config 与输入像素，因此预览 / 导出 / CLI / 自检四条路径的
// 结果完全一致。

// 内部策略常量：这些不暴露为界面参数，改为固定策略，避免用户配出
// 互相矛盾或必然失效的组合。
const (
	reflowInkThreshold = 170 // 判定墨迹的灰度阈值：二值图为 0/255，灰度件文字通常远低于此
	reflowMinLineH     = 8   // 源页墨带高度小于它的当作噪点行丢弃
	reflowMaxPageCap   = 200 // 单个源页输出页数硬上限，只用于防止内存爆掉
)

// 字符提取的几何先验（以字高的百分比表示）。中文方块字的墨迹外框宽度通常
// 在 0.75~1.0 字高之间；偏旁只有 0.2~0.45；西文字母与数字 0.3~0.65。
const (
	reflowMaxCharW   = 115 // 一个字符最宽不超过 1.15 字高，否则是两个字粘在一起
	reflowNarrowW    = 50  // 窄于 0.50 字高的组视为「可能是偏旁，需要吸附」
	reflowFullW      = 58  // 够宽的组（≥0.58 字高）才有资格吸附偏旁
	reflowPunctMaxW  = 80  // 标点墨迹宽度上限（占字高%）
	reflowPunctMaxH  = 62  // 标点墨迹高度上限（占字高%）
	reflowStackYGap  = 12  // 上下结构部件之间的最大垂直间隙（占字高%）
	reflowSlantLimit = 35  // 倾斜校正斜率上限（百分之一），0.35 ≈ 19°
)

// ReflowInfo 是本页重排的真实执行结果，只用于响应头 / 自检 / 界面提示。
type ReflowInfo struct {
	Applied       bool
	Pages         int
	Scale         float64 // 已不提供缩放参数，恒为 1（保留字段供响应头使用）
	SourceColumns int     // 自动识别出的源栏数
	OutputColumns int     // 固定单栏输出
	Truncated     bool
	Paragraphs    int // 本源页识别出的段落数
	FontSize      int // 实际采用的输出字号（px）
	LineHeight    int // 实际采用的行高 = 字号 + 行间距（px）
	IndentChars   int // 段首缩进字数
	MarginTop     int // 实际上边空白（px）
	MarginBottom  int // 实际下边空白（px）
	MarginLeft    int // 实际左边空白（px）
	MarginRight   int // 实际右边空白（px）
	Glyphs        int // 本源页提取出的字符数（不含标点与空格）
	Puncts        int // 其中识别为中文标点的数量
	Attached      int // 因偏旁吸附而合并的碎片数（越多说明原算法越容易切碎）
}

// 字符类型
const (
	reflowCharInk uint8 = iota
	reflowCharSpace
	reflowCharFigure
)

// reflowChar 是从扫描图里抠出的一个字符位图外框，坐标为源图像素。
//
// x0..y1 是该字符墨迹的紧外框（不受行墨带影响，标点的下垂位置因此得以保留）；
// s0..s1 是它所在行的「字高窗口」，同一行所有字符共用。排版时用
// s1-s0 作为缩放基准、用 y0-s0 作为字框内的垂直偏移，于是：
//   - 所有字符缩放比例一致（不会有的字被拉高、有的被压扁）；
//   - 标点、横画、上下结构的字保持各自的相对位置，不会被拉伸成黑块。
type reflowChar struct {
	x0, y0, x1, y1 int
	s0, s1         int
	kind           uint8
	punct          bool
}

// reflowBlob 是一个连通块的外框与像素数。
type reflowBlob struct {
	x0, y0, x1, y1 int
	area           int
}

// reflowSrcLine 是源页上的一行墨带及其字符序列。
type reflowSrcLine struct {
	chars  []reflowChar
	figure bool
	x0, x1 int // 源页墨迹水平范围，用于段落边界判断
	y0, y1 int
	h      int // 逐列墨迹高度中位数（实际字高）
}

// reflowParagraph 是一段连续文字；段内所有字符会串成一条字流重新排版。
type reflowParagraph struct {
	chars  []reflowChar
	figure bool
	fig    reflowChar
}

// reflowLine 是排版后的一行，w/h 为版面 px。
type reflowLine struct {
	chars   []reflowChar
	indentW int // 仅段落首行非 0
	w, h    int
}

// reflowMetrics 是本次重排实际采用的版面参数。
//
// padL/padT/padR/padB 是重排后输出页的四边空白（px）：文字流只排在
// [padL, TargetW-padR] × [padT, TargetH-padB] 的可用区域内，四周留白。
// 它们与切边节点不重复——切边决定「从扫描页取哪块内容」，边距决定
// 「取来的内容在输出页上怎么摆」。
type reflowMetrics struct {
	fontSize   int
	lineGap    int
	lineHeight int
	indentW    int // 段首缩进宽度 = 字号 × 缩进字数
	colW       int // 可用行宽 = 画布宽 - 左右空白
	padL       int // 左空白
	padR       int // 右空白
	padT       int // 上空白
	padB       int // 下空白
}

type reflowSlot struct {
	line reflowLine
	page int
	y    int
}

type reflowBand struct {
	y0, y1 int
}

// reflowGray 返回重排后的输出页列表；无有效文字时返回 nil 表示不改动原图。
func reflowGray(g *image.Gray, cfg *Config) ([]*image.Gray, ReflowInfo, [][]TextLineBox) {
	info := ReflowInfo{Applied: true, Pages: 1, Scale: 1, OutputColumns: 1}
	th := byte(reflowInkThreshold)
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	if w < 16 || h < 16 {
		return nil, info, nil
	}

	// 源栏自动识别（双栏书刊需要按栏读，否则左右栏会被串成一行）。
	srcCols := detectReflowColumns(g, th)
	info.SourceColumns = srcCols

	// 第一遍：逐栏逐行提取字符位图。
	cols := make([][]reflowSrcLine, srcCols)
	var heights []int
	for c := 0; c < srcCols; c++ {
		x0 := c * w / srcCols
		x1 := (c + 1) * w / srcCols
		bands := detectReflowBands(g, th, x0, x1, max(2, (x1-x0)/160))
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
			if bh < reflowMinLineH {
				continue
			}
			ix0, ix1 := reflowInkXRange(g, th, b, x0, x1)
			if ix1 <= ix0 {
				continue
			}
			// 高块（插图、表格、公式）整块保留，不拆成字符。
			if bh > medianH*2+2 {
				cols[c] = append(cols[c], reflowSrcLine{
					chars:  []reflowChar{{x0: ix0, y0: b.y0, x1: ix1, y1: b.y1, s0: b.y0, s1: b.y1, kind: reflowCharFigure}},
					figure: true, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: bh,
				})
				continue
			}
			// 字高由 extract 内部从实际墨迹测得（见 measureReflowInkH），
			// 它同时是字符聚类的宽度先验与输出的缩放基准。
			chars, puncts, attached, inkH := extractReflowChars(g, th, b, ix0, ix1)
			if len(chars) == 0 {
				continue
			}
			cols[c] = append(cols[c], reflowSrcLine{
				chars: chars, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: inkH,
			})
			heights = append(heights, inkH)
			info.Puncts += puncts
			info.Attached += attached
			for _, ch := range chars {
				if ch.kind == reflowCharInk && !ch.punct {
					info.Glyphs++
				}
			}
		}
	}

	srcFontH := medianInt(heights)
	if srcFontH < 1 {
		srcFontH = 1
	}

	// 丢弃书眉 / 页码 / 页脚：它们位于页面上下边缘且字高明显小于正文，
	// 每页重复出现，混进正文流会打乱段落还原（表现为正文第一段多出一行）。
	for c := range cols {
		cols[c] = dropReflowEdgeLines(cols[c], h, srcFontH)
	}

	// 版面参数：字号、行间距、段首缩进、四边空白。
	m := &reflowMetrics{}
	m.fontSize = cfg.ReflowFontSize
	if m.fontSize <= 0 {
		m.fontSize = srcFontH // 0=自动：沿用源页字高
	}
	if m.fontSize < 4 {
		m.fontSize = 4
	}
	m.lineGap = max(0, cfg.ReflowLineGap)
	m.lineHeight = m.fontSize + m.lineGap
	// 四边空白：Normalize 已夹到画布的 40%/60% 上限内，这里再兜一层，
	// 保证可用宽高至少 32px（画布被改得很小时也不至于排不出字）。
	m.padL, m.padR = max(0, cfg.ReflowMarginLeft), max(0, cfg.ReflowMarginRight)
	m.padT, m.padB = max(0, cfg.ReflowMarginTop), max(0, cfg.ReflowMarginBottom)
	if cfg.TargetW-m.padL-m.padR < 32 {
		m.padL, m.padR = 0, 0
	}
	if cfg.TargetH-m.padT-m.padB < 32 {
		m.padT, m.padB = 0, 0
	}
	m.colW = cfg.TargetW - m.padL - m.padR
	if m.colW < 32 {
		m.colW = 32
	}
	m.indentW = max(0, cfg.ReflowIndentChars) * m.fontSize
	if m.indentW > m.colW/2 {
		m.indentW = m.colW / 2
	}

	info.FontSize = m.fontSize
	info.LineHeight = m.lineHeight
	info.IndentChars = cfg.ReflowIndentChars
	info.MarginTop, info.MarginBottom = m.padT, m.padB
	info.MarginLeft, info.MarginRight = m.padL, m.padR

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
		return nil, info, nil
	}

	slots, total := reflowSlots(lines, cfg, m)
	limit := total
	if limit > reflowMaxPageCap {
		limit = reflowMaxPageCap
		info.Truncated = true
	}
	pages, lineBoxes := drawReflowPages(g, slots, cfg, m, limit)
	if len(pages) == 0 {
		return nil, info, nil
	}
	info.Applied = true
	info.Pages = len(pages)
	return pages, info, lineBoxes
}

// dropReflowEdgeLines 去掉书眉、页码、页脚。
//
// 它们有三个稳定特征：贴在页面上下边缘、字高明显小于正文、每页重复。
// 只按位置过滤会误删贴着页边的正文首行，因此还要同时满足「字高偏小」，
// 两条都成立才丢弃。插图/高块不受影响。
func dropReflowEdgeLines(lines []reflowSrcLine, pageH, bodyH int) []reflowSrcLine {
	if len(lines) == 0 || pageH <= 0 || bodyH <= 0 {
		return lines
	}
	topEdge := pageH * 12 / 100
	bottomEdge := pageH * 88 / 100
	out := make([]reflowSrcLine, 0, len(lines))
	for _, ln := range lines {
		if !ln.figure && (ln.y1 < topEdge || ln.y0 > bottomEdge) && ln.h*100 < bodyH*90 {
			continue
		}
		out = append(out, ln)
	}
	return out
}

// ---------------------------------------------------------------- 字符提取

// extractReflowChars 把一个文字行拆成按阅读顺序排列的字符位图序列。
// 返回值依次是字符序列、标点数、偏旁吸附次数、以及实测字高。
func extractReflowChars(g *image.Gray, th byte, band reflowBand, x0, x1 int) ([]reflowChar, int, int, int) {
	blobs := findReflowBlobs(g, th, x0, x1, band.y0, band.y1)
	blobs = filterReflowNoise(blobs, band.y1-band.y0)
	if len(blobs) == 0 {
		return nil, 0, 0, 0
	}
	// 倾斜校正：把整行字符的中心线拉平，之后所有字符共享同一个 y 基准。
	slantCorrectBlobs(blobs, band.y1-band.y0)
	// 字高必须在倾斜校正、噪点过滤之后从实际墨迹测量：逐列墨迹高度的
	// 中位数会把汉字严重低估（很多列只穿过个别笔画），一旦低估，
	// 聚类的宽度上限也随之偏小，偏旁与主体就会被拒绝合并而各自成字。
	inkH := measureReflowInkH(blobs, band.y1-band.y0)
	// 粘连切分：粗体/连笔会让相邻字连成一块。
	blobs = splitWideBlobs(g, th, blobs, inkH)
	// 聚类成字符：自适应间隙 + 偏旁吸附 + 重叠归并。
	groups, attached := groupReflowChars(blobs, inkH)
	if len(groups) == 0 {
		return nil, 0, 0, inkH
	}
	// 统一字高窗口：所有字符用同一个 s0/s1 归一化，缩放比例才一致。
	s0, s1 := reflowLineWindow(groups)
	chars := make([]reflowChar, 0, len(groups))
	puncts := 0
	for _, grp := range groups {
		c := reflowChar{
			x0: grp.x0, y0: grp.y0, x1: grp.x1, y1: grp.y1,
			s0: s0, s1: s1, kind: reflowCharInk,
		}
		if isReflowPunct(c, inkH) {
			c.punct = true
			puncts++
		}
		chars = append(chars, c)
	}
	return insertReflowSpaces(chars, inkH), puncts, attached, inkH
}

// measureReflowInkH 从连通块的实际墨迹范围测量字高。
//
// 取所有块顶边的 5 分位与底边的 95 分位之差：汉字墨迹几乎满格，因此这个
// 跨度就是字高；用分位而不是极值，是为了让个别噪点或上下伸笔画不把窗口撑大。
// 下限取行墨带高度的 55%，保证整行都是矮部件（横画、标点）时不至于缩成一条线。
func measureReflowInkH(blobs []reflowBlob, bandH int) int {
	if len(blobs) == 0 {
		return max(1, bandH)
	}
	tops := make([]int, len(blobs))
	bots := make([]int, len(blobs))
	for i, b := range blobs {
		tops[i] = b.y0
		bots[i] = b.y1
	}
	sort.Ints(tops)
	sort.Ints(bots)
	lo := tops[len(tops)*5/100]
	hi := bots[min(len(bots)-1, len(bots)*95/100)]
	h := max(1, hi-lo)
	if bandH > 0 {
		if minH := bandH * 55 / 100; h < minH {
			h = minH
		}
		if h > bandH {
			h = bandH
		}
	}
	return max(1, h)
}

// findReflowBlobs 在指定矩形内做 8 邻域连通域标记，返回每个连通块的外框。
func findReflowBlobs(g *image.Gray, th byte, x0, x1, y0, y1 int) []reflowBlob {
	w, h := x1-x0, y1-y0
	if w <= 0 || h <= 0 {
		return nil
	}
	stride := g.Stride
	seen := make([]bool, w*h)
	stack := make([]int, 0, 512)
	var out []reflowBlob
	for sy := 0; sy < h; sy++ {
		for sx := 0; sx < w; sx++ {
			start := sy*w + sx
			if seen[start] || g.Pix[(y0+sy)*stride+x0+sx] >= th {
				continue
			}
			seen[start] = true
			stack = stack[:0]
			stack = append(stack, start)
			b := reflowBlob{x0: sx, x1: sx + 1, y0: sy, y1: sy + 1}
			for len(stack) > 0 {
				cur := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				cx, cy := cur%w, cur/w
				b.area++
				if cx < b.x0 {
					b.x0 = cx
				}
				if cx+1 > b.x1 {
					b.x1 = cx + 1
				}
				if cy < b.y0 {
					b.y0 = cy
				}
				if cy+1 > b.y1 {
					b.y1 = cy + 1
				}
				for dy := -1; dy <= 1; dy++ {
					ny := cy + dy
					if ny < 0 || ny >= h {
						continue
					}
					for dx := -1; dx <= 1; dx++ {
						nx := cx + dx
						if nx < 0 || nx >= w {
							continue
						}
						ni := ny*w + nx
						if seen[ni] || g.Pix[(y0+ny)*stride+x0+nx] >= th {
							continue
						}
						seen[ni] = true
						stack = append(stack, ni)
					}
				}
			}
			b.x0 += x0
			b.x1 += x0
			b.y0 += y0
			b.y1 += y0
			out = append(out, b)
		}
	}
	return out
}

// filterReflowNoise 滤掉扫描噪点：面积小于约 1/120 参考字高见方的块。
// 参考高度用行墨带高度（此时字高还没测出来），它偏大，因此阈值偏宽松；
// 中文标点（、。，）面积也只有几十像素，宁可放进来交给标点识别，
// 也不要在这一步把它们当成噪点丢掉。
func filterReflowNoise(blobs []reflowBlob, refH int) []reflowBlob {
	minArea := max(2, refH*refH/400)
	out := make([]reflowBlob, 0, len(blobs))
	for _, b := range blobs {
		if b.area < minArea {
			continue
		}
		out = append(out, b)
	}
	return out
}

// slantCorrectBlobs 用最小二乘拟合行内字符中心线，把整行拉平。
//
// 倾斜扫描时，同一行左侧字与右侧字在源图里的 y 相差可达半个字高。若不校正，
// 每个字都要按自身 y 位置偏移绘制，输出会保留原来的倾斜；校正后统一到行中线。
// 只有在斜率明显、且拟合残差足够小（说明这些块确实排成一条斜线）时才动手，
// 否则无倾斜页面会被无谓地拉偏。
func slantCorrectBlobs(blobs []reflowBlob, inkH int) {
	n := len(blobs)
	if n < 4 {
		return
	}
	var sx, sy, sxx, sxy float64
	for _, b := range blobs {
		x := float64(b.x0+b.x1) / 2
		y := float64(b.y0+b.y1) / 2
		sx += x
		sy += y
		sxx += x * x
		sxy += x * y
	}
	fn := float64(n)
	den := fn*sxx - sx*sx
	if math.Abs(den) < 1e-6 {
		return
	}
	b := (fn*sxy - sx*sy) / den
	a := (sy - b*sx) / fn
	if math.Abs(b) > float64(reflowSlantLimit)/100 || math.Abs(b) < 0.004 {
		return
	}
	// 残差检查：块中心偏离拟合线的均方根若超过半个字高，说明这些块其实
	// 不在一条线上（例如同一墨带里混了上下两行），校正会制造新错误。
	var se float64
	for _, bl := range blobs {
		x := float64(bl.x0+bl.x1) / 2
		y := float64(bl.y0+bl.y1) / 2
		d := y - (a + b*x)
		se += d * d
	}
	if math.Sqrt(se/fn) > float64(inkH)/2 {
		return
	}
	cs := make([]int, 0, n)
	for _, bl := range blobs {
		cs = append(cs, (bl.y0+bl.y1)/2)
	}
	midY := medianInt(cs)
	for i := range blobs {
		x := float64(blobs[i].x0+blobs[i].x1) / 2
		dy := int(math.Round(float64(midY) - (a + b*x)))
		// 平移幅度不应超过身高，防止把字推到行外。
		lim := inkH
		if dy > lim {
			dy = lim
		}
		if dy < -lim {
			dy = -lim
		}
		blobs[i].y0 += dy
		blobs[i].y1 += dy
	}
}

// measureBlob 重新测量矩形内墨迹的紧外框（切分后子块用）。
func measureBlob(g *image.Gray, th byte, x0, x1, y0, y1 int) reflowBlob {
	stride := g.Stride
	b := reflowBlob{x0: x1, x1: x0, y0: y1, y1: y0}
	for x := x0; x < x1; x++ {
		for y := y0; y < y1; y++ {
			if g.Pix[y*stride+x] >= th {
				continue
			}
			if x < b.x0 {
				b.x0 = x
			}
			if x+1 > b.x1 {
				b.x1 = x + 1
			}
			if y < b.y0 {
				b.y0 = y
			}
			if y+1 > b.y1 {
				b.y1 = y + 1
			}
			b.area++
		}
	}
	if b.x1 <= b.x0 || b.y1 <= b.y0 {
		return reflowBlob{}
	}
	return b
}

// splitWideBlobs 把明显宽于一个字的连通块按列投影谷切成多块。
//
// 汉字宽高比接近 1，宽度超过 1.15 倍字高基本可确定是多个字粘在一起。
// 切点优先选块中部附近的「真实空白列」（该列完全没有墨迹）；只有整行都没有
// 空白时才退化为墨量最小的列，并要求它足够低。若切点落在笔画内部，同一笔会
// 被左右两块各带走一半，排版后看起来像同一个字被画了两次（重复）。
func splitWideBlobs(g *image.Gray, th byte, blobs []reflowBlob, inkH int) []reflowBlob {
	limit := max(4, inkH*reflowMaxCharW/100)
	out := make([]reflowBlob, 0, len(blobs)+4)
	for _, b := range blobs {
		out = append(out, splitOneWideBlob(g, th, b, inkH, limit)...)
	}
	return out
}

func splitOneWideBlob(g *image.Gray, th byte, b reflowBlob, inkH, limit int) []reflowBlob {
	queue := []reflowBlob{b}
	var out []reflowBlob
	for len(queue) > 0 && len(out) < 64 {
		cur := queue[0]
		queue = queue[1:]
		width := cur.x1 - cur.x0
		height := max(1, cur.y1-cur.y0)
		if width <= limit {
			out = append(out, cur)
			continue
		}
		cnt := make([]int, width)
		stride := g.Stride
		for x := cur.x0; x < cur.x1; x++ {
			n := 0
			for y := cur.y0; y < cur.y1; y++ {
				if g.Pix[y*stride+x] < th {
					n++
				}
			}
			cnt[x-cur.x0] = n
		}
		// 切点搜索范围取块的中间三分之一：块宽最多约两倍上限，一半左右最安全。
		lo, hi := width*35/100, width*66/100
		if lo < 1 {
			lo = 1
		}
		if hi > width-1 {
			hi = width - 1
		}
		mid := width / 2
		best, bestV := -1, 1<<30
		for i := lo; i < hi; i++ {
			if cnt[i] != 0 {
				continue // 优先找完全空白的列
			}
			if d := absInt(i - mid); d < bestV {
				best, bestV = i, d
			}
		}
		if best < 0 {
			// 没有空白列：退回墨量最小的列，但必须明显低于块高，否则是在切笔画。
			floor := max(1, height*20/100)
			bestV = 1 << 30
			for i := lo; i < hi; i++ {
				if cnt[i] <= floor && (cnt[i] < bestV || (cnt[i] == bestV && absInt(i-mid) < absInt(best-mid))) {
					best, bestV = i, cnt[i]
				}
			}
		}
		if best < 0 {
			out = append(out, cur)
			continue
		}
		cut := cur.x0 + best
		// 切出来的两半都不能太窄，否则是在切笔画而不是切字。
		if cut-cur.x0 < inkH*30/100 || cur.x1-cut < inkH*30/100 {
			out = append(out, cur)
			continue
		}
		left := measureBlob(g, th, cur.x0, cut, cur.y0, cur.y1)
		right := measureBlob(g, th, cut, cur.x1, cur.y0, cur.y1)
		if left.x1 <= left.x0 || right.x1 <= right.x0 {
			out = append(out, cur)
			continue
		}
		queue = append(queue, left, right)
	}
	return append(out, queue...)
}

// adaptiveReflowGap 自适应求「部件间隙」与「字间间隙」的分界阈值。
//
// 固定阈值（旧版的 0.16 字高）在两类页面之间无法兼顾：印刷清晰时部件间隙
// 只有 1~2px，扫描模糊时部件会粘成 0px、而字距被撑到 0.3 字高。这里对行内
// 相邻块的间隙做一维二分聚类，小簇是部件间隙、大簇是字间间隙，取两簇中点；
// 若两簇分不开（间隙几乎同一值），退回经验值。
func adaptiveReflowGap(blobs []reflowBlob, inkH int) int {
	fallback := max(1, inkH*16/100)
	if len(blobs) < 4 {
		return fallback
	}
	gaps := make([]int, 0, len(blobs))
	for i := 1; i < len(blobs); i++ {
		gp := blobs[i].x0 - blobs[i-1].x1
		if gp < 0 {
			gp = 0
		}
		if gp <= inkH*2 {
			gaps = append(gaps, gp)
		}
	}
	if len(gaps) < 8 {
		return fallback
	}
	lo, hi := gaps[0], gaps[0]
	for _, v := range gaps {
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	if hi == lo {
		return fallback
	}
	c1, c2 := float64(lo), float64(hi)
	for it := 0; it < 12; it++ {
		var s1, s2 float64
		var n1, n2 int
		for _, v := range gaps {
			fv := float64(v)
			if math.Abs(fv-c1) <= math.Abs(fv-c2) {
				s1 += fv
				n1++
			} else {
				s2 += fv
				n2++
			}
		}
		if n1 == 0 || n2 == 0 {
			return fallback
		}
		c1, c2 = s1/float64(n1), s2/float64(n2)
	}
	// 两簇靠得太近说明行内间隙是单一分布（例如等宽网格），没有可分性。
	if c2-c1 < float64(inkH)*0.06 {
		return fallback
	}
	mid := (c1 + c2) / 2
	loL := float64(max(1, inkH*8/100))
	hiL := float64(max(2, inkH*32/100))
	return int(math.Round(math.Max(loL, math.Min(hiL, mid))))
}

// groupReflowChars 把连通块聚成字符，返回字符组与因偏旁吸附合并的碎片数。
//
// 三步：先按阅读顺序线性聚类（自适应间隙 + 上下/左右结构判据 + 宽度上限），
// 再做偏旁吸附（补上间隙略大而漏合并的部首），最后做重叠归并（消除切分点
// 落在笔画内部造成的重复）。
func groupReflowChars(blobs []reflowBlob, inkH int) ([]reflowBlob, int) {
	if len(blobs) == 0 {
		return nil, 0
	}
	sort.Slice(blobs, func(i, j int) bool {
		if blobs[i].x0 != blobs[j].x0 {
			return blobs[i].x0 < blobs[j].x0
		}
		return blobs[i].y0 < blobs[j].y0
	})
	mergeGap := adaptiveReflowGap(blobs, inkH)
	maxW := max(4, inkH*reflowMaxCharW/100)
	stackGap := max(1, inkH*reflowStackYGap/100)
	var out []reflowBlob
	cur := blobs[0]
	for _, b := range blobs[1:] {
		gap := b.x0 - cur.x1
		xOv := min(cur.x1, b.x1) - max(cur.x0, b.x0)
		yOv := min(cur.y1, b.y1) - max(cur.y0, b.y0)
		// 上下结构（「章」的立+早、「京」的亠+口）：水平重叠充分且垂直间隙极小。
		stacked := xOv > 0 && xOv*3 >= min(cur.x1-cur.x0, b.x1-b.x0)*2
		if stacked {
			yGap := 0
			if b.y0 >= cur.y1 {
				yGap = b.y0 - cur.y1
			} else if cur.y0 >= b.y1 {
				yGap = cur.y0 - b.y1
			}
			if yGap > stackGap {
				stacked = false
			}
		}
		// 左右结构（「明」的日+月）：垂直重叠充分且水平间隙在字内部件范围内。
		sideBySide := yOv > 0 && yOv*2 >= min(cur.y1-cur.y0, b.y1-b.y0) && gap <= mergeGap
		mergedW := max(cur.x1, b.x1) - min(cur.x0, b.x0)
		if mergedW <= maxW && (stacked || sideBySide) {
			cur.x0 = min(cur.x0, b.x0)
			cur.x1 = max(cur.x1, b.x1)
			cur.y0 = min(cur.y0, b.y0)
			cur.y1 = max(cur.y1, b.y1)
			cur.area += b.area
			continue
		}
		out = append(out, cur)
		cur = b
	}
	out = append(out, cur)

	attached := 0
	out, attached = attachReflowParts(out, inkH)
	out = mergeOverlapGroups(out, inkH)
	return out, attached
}

// attachReflowParts 把「被误判成独立字符的偏旁/部首」吸附回原字。
//
// 偏旁（讠 氵 忄 纟 扌 亻）与右侧部件在连通域上天然分离，一旦间隙略大于
// 聚类阈值就会各成一个字符；排版后半个字与原字并排出现，看起来像「重复」。
//
// 判据（四条同时满足，避免把相邻的两个窄字符——如数字「15」——吞成一块）：
//  1. 本组明显窄于一个字（< 0.50 字高）；
//  2. 相邻组够宽（≥ 0.58 字高），因此不会出现「窄+窄」的错误合并；
//  3. 间隙明显小于本行平均字距（或极小），说明它在字内部而不是字之间；
//  4. 合并后宽度仍在一个字以内。
func attachReflowParts(groups []reflowBlob, inkH int) ([]reflowBlob, int) {
	if len(groups) < 2 {
		return groups, 0
	}
	var gaps []int
	for i := 1; i < len(groups); i++ {
		gp := groups[i].x0 - groups[i-1].x1
		if gp >= 0 && gp < inkH {
			gaps = append(gaps, gp)
		}
	}
	// 用 75 分位而不是中位数估「字间间隙」：上一阶段没合并的偏旁碎片会让
	// 一半以上的间隙都是部件间隙，中位数会被它们拉低，吸附判据就失效了。
	meanGap := 0
	if len(gaps) > 0 {
		sort.Ints(gaps)
		meanGap = gaps[len(gaps)*3/4]
	}
	narrowW := max(2, inkH*reflowNarrowW/100)
	fullW := max(3, inkH*reflowFullW/100)
	maxW := max(4, inkH*reflowMaxCharW/100)
	gapLimit := int(math.Round(float64(meanGap) * 0.75))
	if gapLimit < max(2, inkH/5) {
		gapLimit = max(2, inkH/5)
	}
	attached := 0
	for round := 0; round < len(groups); round++ {
		didMerge := false
		for i := 0; i < len(groups); i++ {
			if groups[i].x1-groups[i].x0 >= narrowW {
				continue
			}
			best, bestGap := -1, 1<<30
			for _, j := range [2]int{i - 1, i + 1} {
				if j < 0 || j >= len(groups) || j == i {
					continue
				}
				gp := groups[j].x0 - groups[i].x1
				if j == i-1 {
					gp = groups[i].x0 - groups[j].x1
				}
				if gp < 0 {
					gp = 0
				}
				if groups[j].x1-groups[j].x0 < fullW {
					continue
				}
				if gp > gapLimit {
					continue
				}
				merged := max(groups[i].x1, groups[j].x1) - min(groups[i].x0, groups[j].x0)
				if merged > maxW {
					continue
				}
				if gp < bestGap {
					best, bestGap = j, gp
				}
			}
			if best < 0 {
				continue
			}
			lo, hi := min(i, best), max(i, best)
			groups[lo] = unionBlob(groups[lo], groups[hi])
			groups = append(groups[:hi], groups[hi+1:]...)
			attached++
			didMerge = true
			break
		}
		if !didMerge {
			break
		}
	}
	return groups, attached
}

// mergeOverlapGroups 合并水平范围明显重叠的相邻组。
// 切分点若落在笔画内部，同一笔会被左右两块各带走一半，并排绘制就成了
// 「重复的半字」；这类组的水平范围必然重叠，合并回去即可消除。
func mergeOverlapGroups(groups []reflowBlob, inkH int) []reflowBlob {
	if len(groups) < 2 {
		return groups
	}
	maxW := max(4, inkH*(reflowMaxCharW+15)/100)
	out := []reflowBlob{groups[0]}
	for _, b := range groups[1:] {
		cur := &out[len(out)-1]
		ov := cur.x1 - b.x0
		minW := min(cur.x1-cur.x0, b.x1-b.x0)
		// 正常相邻字之间不会水平重叠；出现重叠只可能是切点落进了笔画内部，
		// 于是同一笔被左右两块各带走一半。阈值取 25% 宽度即可识别这类情况。
		if ov > 0 && ov*4 >= minW {
			if merged := max(cur.x1, b.x1) - min(cur.x0, b.x0); merged <= maxW {
				*cur = unionBlob(*cur, b)
				continue
			}
		}
		out = append(out, b)
	}
	return out
}

func unionBlob(a, b reflowBlob) reflowBlob {
	return reflowBlob{
		x0: min(a.x0, b.x0), x1: max(a.x1, b.x1),
		y0: min(a.y0, b.y0), y1: max(a.y1, b.y1),
		area: a.area + b.area,
	}
}

// reflowLineWindow 由字符组的实际墨迹范围推出本行的「字高窗口」，供所有字符共用。
// 取顶边的 5 分位与底边的 95 分位，因此汉字正好填满窗口、标点自然偏下、
// 横画居中——垂直位置关系被完整保留，所有字符的缩放比例也一致。
func reflowLineWindow(groups []reflowBlob) (int, int) {
	cs := make([]int, 0, len(groups))
	tops := make([]int, 0, len(groups))
	bots := make([]int, 0, len(groups))
	for _, b := range groups {
		cs = append(cs, (b.y0+b.y1)/2)
		tops = append(tops, b.y0)
		bots = append(bots, b.y1)
	}
	sort.Ints(tops)
	sort.Ints(bots)
	mid := medianInt(cs)
	s0 := tops[len(tops)*5/100]
	s1 := bots[min(len(bots)-1, len(bots)*95/100)]
	if s1-s0 < 2 {
		s0, s1 = mid-1, mid+1
	}
	return s0, s1
}

// isReflowPunct 判断一个字符组是否中文标点（含只占底部/顶部的窄部件）。
//
// 不需要识别出具体是哪一个标点，只要区分「墨迹又窄又矮」与「正文方块字」：
// 逗号句号顿号只有 0.2~0.3 字高、横画「一」只有 0.1 字高且宽度接近满格。
// 判定为标点的字符在排版时按全角宽度推进（中文标点本身占一个全角字位），
// 位图仍按真实尺寸绘制并保持其垂直位置，因此逗号不会被拉伸成方块。
func isReflowPunct(c reflowChar, inkH int) bool {
	w, hh := c.x1-c.x0, c.y1-c.y0
	if w <= 0 || hh <= 0 {
		return false
	}
	if w > max(2, inkH*reflowPunctMaxW/100) {
		return false // 满格宽：是正文方块字或全角横画
	}
	return hh <= max(2, inkH*reflowPunctMaxH/100)
}

// insertReflowSpaces 在「西文/数字」之间补回源页的空格。
// 中文之间不补：中文靠字距天然分词，源页缩进还会与段首缩进叠加成双重缩进。
// 标点前后也不补，标点自己已经占了一个全角字位。
func insertReflowSpaces(chars []reflowChar, inkH int) []reflowChar {
	if len(chars) < 2 {
		return chars
	}
	spaceGap := max(3, inkH*45/100)
	narrow := inkH * 85 / 100
	out := make([]reflowChar, 0, len(chars)+4)
	var last reflowChar
	hasLast := false
	for _, c := range chars {
		if hasLast && !last.punct && !c.punct {
			gap := c.x0 - last.x1
			if gap >= spaceGap && last.x1-last.x0 < narrow && c.x1-c.x0 < narrow {
				out = append(out, reflowChar{kind: reflowCharSpace, s0: c.s0, s1: c.s1})
			}
		}
		out = append(out, c)
		last, hasLast = c, true
	}
	return out
}

// ---------------------------------------------------------------- 行与段落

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

// reflowInkXRange 返回一行墨迹的水平范围。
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

// detectReflowColumns：在页面中部找一条低墨量竖带作为双栏订口。
// 源栏数不暴露为参数，这里只做自动识别；输出固定单栏。
func detectReflowColumns(g *image.Gray, th byte) int {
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
		if ln.figure || len(ln.chars) == 0 {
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
			if len(cur[0].chars) > 0 {
				p.fig = cur[0].chars[0]
			}
		} else {
			for _, ln := range cur {
				p.chars = append(p.chars, ln.chars...)
			}
		}
		if p.figure || len(p.chars) > 0 {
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

// ---------------------------------------------------------------- 排版与绘制

// reflowScaleOf 返回该字符的缩放系数：字号 ÷ 字高窗口。
// 同一行所有字符共用同一个字高窗口，因此缩放比例一致，不会变形。
func reflowScaleOf(c reflowChar, fontSize int) float64 {
	h := max(1, c.s1-c.s0)
	return float64(fontSize) / float64(h)
}

// charOutW 返回一个字符在输出页上占的推进宽度。
// 位图按真实墨迹宽度等比缩放，中文近方块、西文半角、数字窄体各自保真；
// 标点额外按全角宽度推进 —— 中文标点在字库里本就占一个全角字位，
// 只按墨迹宽度推进会让「文字，文字」挤成「文字,文字」。
func charOutW(c reflowChar, fontSize int) int {
	switch c.kind {
	case reflowCharSpace:
		return max(1, fontSize/3)
	case reflowCharFigure:
		return max(1, c.x1-c.x0)
	}
	s := reflowScaleOf(c, fontSize)
	w := int(math.Round(float64(c.x1-c.x0) * s))
	if c.punct && w < fontSize {
		w = fontSize
	}
	return max(1, w)
}

// layoutReflowParagraph 把一段的字符序列按真实宽度串成连续字流，
// 累加宽度填满可用行宽后换行；段末行自然短，不做两端对齐拉伸；
// 每段首行预留「字号 × 缩进字数」的空白；换行处做避头尾。
func layoutReflowParagraph(p reflowParagraph, m *reflowMetrics) []reflowLine {
	if p.figure {
		fw, fh := p.fig.x1-p.fig.x0, p.fig.y1-p.fig.y0
		if fw < 1 || fh < 1 {
			return nil
		}
		w := min(m.colW, fw)
		h := max(1, int(math.Round(float64(fh)*float64(w)/float64(fw))))
		return []reflowLine{{chars: []reflowChar{p.fig}, w: w, h: h}}
	}
	if len(p.chars) == 0 {
		return nil
	}
	var out []reflowLine
	var cur reflowLine
	used := 0
	capW := m.colW
	first := true
	flush := func() {
		if len(cur.chars) == 0 {
			return
		}
		cur.w, cur.h = used, m.lineHeight
		out = append(out, cur)
		cur = reflowLine{}
		used = 0
		capW = m.colW
		first = false
	}
	for _, c := range p.chars {
		if c.kind == reflowCharSpace && len(cur.chars) == 0 {
			continue // 行首空白丢弃，避免与段首缩进叠加
		}
		cw := charOutW(c, m.fontSize)
		if len(cur.chars) > 0 && used+cw > capW {
			// 避头尾：标点不落行首。行尾放不下就把上一字一并挪到下一行，
			// 让标点跟着它走；若挪下来也放不下（栏宽极小），只能硬换行。
			moved := false
			if c.punct && len(cur.chars) > 1 {
				last := cur.chars[len(cur.chars)-1]
				lw := charOutW(last, m.fontSize)
				if lw+cw <= m.colW {
					cur.chars = cur.chars[:len(cur.chars)-1]
					used -= lw
					flush()
					cur.chars = append(cur.chars, last)
					used = lw
					moved = true
				}
			}
			if !moved {
				flush()
			}
		}
		if first && len(cur.chars) == 0 {
			cur.indentW = m.indentW
			capW = m.colW - m.indentW
		}
		cur.chars = append(cur.chars, c)
		used += cw
	}
	if len(cur.chars) > 0 {
		cur.w, cur.h = used, m.lineHeight
		out = append(out, cur)
	}
	return out
}

// reflowSlots 只算几何排布，不绘制像素。
// 每页从 (padL, padT) 起排，行只能落到 y+行高 ≤ TargetH-padB 的范围内，
// 于是四周留白是硬边界：正文不会挤进上下空白。
func reflowSlots(lines []reflowLine, cfg *Config, m *reflowMetrics) ([]reflowSlot, int) {
	top, bottomY := m.padT, cfg.TargetH-m.padB
	if bottomY-top < 32 { // 兜底：可用高度不足时退回满画布
		top, bottomY = 0, cfg.TargetH
	}
	page, y := 0, top
	slots := make([]reflowSlot, 0, len(lines))
	for _, ln := range lines {
		h := max(1, ln.h)
		if y+h > bottomY && y > top {
			page++
			y = top
		}
		if y+h > bottomY {
			h = max(1, bottomY-y) // 单行比整页还高：截断，避免死循环
		}
		slots = append(slots, reflowSlot{line: ln, page: page, y: y})
		y += h
	}
	return slots, page + 1
}

func drawReflowPages(src *image.Gray, slots []reflowSlot, cfg *Config, m *reflowMetrics, count int) ([]*image.Gray, [][]TextLineBox) {
	if count < 1 {
		return nil, nil
	}
	pages := make([]*image.Gray, count)
	boxes := make([][]TextLineBox, count)
	for i := range pages {
		pages[i] = image.NewGray(image.Rect(0, 0, cfg.TargetW, cfg.TargetH))
		for k := range pages[i].Pix {
			pages[i].Pix[k] = 255
		}
		boxes[i] = make([]TextLineBox, 0, len(slots)/count+1)
	}
	th := byte(reflowInkThreshold)
	for _, s := range slots {
		if s.page >= count {
			break
		}
		dst := pages[s.page]
		ln := s.line
		if len(ln.chars) == 1 && ln.chars[0].kind == reflowCharFigure {
			c := ln.chars[0]
			patch := cropRect(src, c.x0, c.y0, c.x1, c.y1, 255)
			patch = resizeReflowPatch(patch, max(1, ln.w), max(1, ln.h), th)
			pasteGray(dst, patch, m.padL, s.y)
			boxes[s.page] = append(boxes[s.page], TextLineBox{X: m.padL, Y: s.y, W: max(1, ln.w), H: max(1, ln.h)})
			continue
		}
		x := m.padL + ln.indentW
		lineStart := x
		for _, c := range ln.chars {
			w := charOutW(c, m.fontSize)
			if c.kind == reflowCharSpace {
				x += w
				continue
			}
			// 位图按同一缩放系数等比缩放；y 偏移保留字符在本行中的真实位置
			// （标点偏低、横画居中、上下结构的字各就各位）。
			scl := reflowScaleOf(c, m.fontSize)
			dw := max(1, int(math.Round(float64(c.x1-c.x0)*scl)))
			dh := max(1, int(math.Round(float64(c.y1-c.y0)*scl)))
			dy := int(math.Round(float64(c.y0-c.s0) * scl))
			// 字高窗口取的是分位范围，个别离群字符可能略高于窗口；此时压到
			// 字框内，避免位图溢出到下一行造成行间重叠。
			if dh > m.fontSize {
				dh = m.fontSize
				dy = 0
			} else {
				if dy < 0 {
					dy = 0
				}
				if dy+dh > m.fontSize {
					dy = max(0, m.fontSize-dh)
				}
			}
			patch := cropRect(src, c.x0, c.y0, c.x1, c.y1, 255)
			patch = resizeReflowPatch(patch, dw, dh, th)
			pasteGray(dst, patch, x, s.y+dy)
			x += w
		}
		boxes[s.page] = append(boxes[s.page], TextLineBox{
			X: lineStart, Y: s.y, W: max(1, x-lineStart), H: max(1, ln.h),
		})
	}
	return pages, boxes
}

// resizeReflowPatch 缩放字符位图；二值输入缩放后重新二值化，避免插值灰边。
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
