package main

import (
	"image"
	"math"
	"sort"
)

// 文字重排：OCR 风格字符提取 + 可变字宽流式排版。
//
// 1) 提取（只抠位图，不做识别）：对每个文字行做 8 邻域连通域分析，把墨迹拆成
//    连通块；过宽的粘连块按列投影谷再切；最后按「水平间隙很小 + 合并后宽度
//    不超过约一个字高」把连通块聚成一个字符。汉字常由多个连通块组成
//    （「川」3 块、「明」2 块、「章」上下 2 块），合并后宽度正好约一字高；
//    两个相邻汉字即使贴得很近，合并后会达到约两字高而被拒绝，因此既不会
//    把汉字竖着切碎，也不会把两个字吞成一个。
// 2) 段落：按「相对上一行的缩进跳变 / 行距突变 / 段末短行 / 插图」还原原段落。
// 3) 排版：每个字符位图等比缩放到「字号」高度，宽度按真实比例 —— 中文近方块、
//    西文半角、数字窄体各自保持原样；行内累加宽度决定换行（流式），
//    行高 = 字号 + 行间距；每段第一行按「字号 × 段首缩进字数」留白。
// 4) 输出：按左/右/上/下边距分页绘制，一个源页可生成多个输出页。
//
// 所有步骤只依赖 Config 与输入像素，因此预览 / 导出 / CLI / 自检四条路径的
// 结果完全一致。

// 内部策略常量：这些已从界面参数中移除，改为固定策略，避免用户配出
// 互相矛盾或必然失效的组合。
const (
	reflowInkThreshold = 170 // 判定墨迹的灰度阈值：二值图为 0/255，灰度件文字通常远低于此
	reflowMinLineH     = 8   // 源页墨带高度小于它的当作噪点行丢弃
	reflowMaxPageCap   = 200 // 单个源页输出页数硬上限，只用于防止内存爆掉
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
	Glyphs        int // 本源页提取出的字符数
}

// 字符类型
const (
	reflowCharInk uint8 = iota
	reflowCharSpace
	reflowCharFigure
)

// reflowChar 是从扫描图里抠出的一个字符位图外框，坐标为源图像素。
// y0/y1 统一取整行墨带范围（同一行所有字符共用），这样所有字符的缩放比例
// 一致；若按每个字符自身的墨迹高度裁切，只含一两笔横画的块会被拉伸成黑块。
type reflowChar struct {
	x0, y0, x1, y1 int
	kind           uint8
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
type reflowMetrics struct {
	fontSize   int
	lineGap    int
	lineHeight int
	indentW    int // 段首缩进宽度 = 字号 × 缩进字数
	colW       int // 可用行宽
	left       int
	right      int
	top        int
	bottom     int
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
func reflowGray(g *image.Gray, cfg *Config) ([]*image.Gray, ReflowInfo) {
	info := ReflowInfo{Applied: true, Pages: 1, Scale: 1, OutputColumns: 1}
	th := byte(reflowInkThreshold)
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	if w < 16 || h < 16 {
		return nil, info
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
					chars:  []reflowChar{{x0: ix0, y0: b.y0, x1: ix1, y1: b.y1, kind: reflowCharFigure}},
					figure: true, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: bh,
				})
				continue
			}
			// 倾斜扫描会让整条墨带远高于实际字高；用逐列墨迹高度中位数估字高，
			// 供连通块聚类时判断「一个字大概多宽」。
			inkH := reflowInkHeight(g, th, b, ix0, ix1)
			chars := extractReflowChars(g, th, b, ix0, ix1, inkH)
			if len(chars) == 0 {
				continue
			}
			cols[c] = append(cols[c], reflowSrcLine{
				chars: chars, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: inkH,
			})
			heights = append(heights, inkH)
			for _, ch := range chars {
				if ch.kind == reflowCharInk {
					info.Glyphs++
				}
			}
		}
	}

	srcFontH := medianInt(heights)
	if srcFontH < 1 {
		srcFontH = 1
	}

	// 版面参数：字号、行间距、四边距、段首缩进。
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
	m.left = max(0, cfg.ReflowMarginLeft)
	m.right = max(0, cfg.ReflowMarginRight)
	m.top = max(0, cfg.ReflowMarginTop)
	m.bottom = max(0, cfg.ReflowMarginBottom)
	m.colW = cfg.TargetW - m.left - m.right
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

	slots, total := reflowSlots(lines, cfg, m)
	limit := total
	if limit > reflowMaxPageCap {
		limit = reflowMaxPageCap
		info.Truncated = true
	}
	pages := drawReflowPages(g, slots, cfg, m, limit)
	if len(pages) == 0 {
		return nil, info
	}
	info.Applied = true
	info.Pages = len(pages)
	return pages, info
}

// ---------------------------------------------------------------- 字符提取

// extractReflowChars 把一个文字行拆成按阅读顺序排列的字符位图序列。
func extractReflowChars(g *image.Gray, th byte, band reflowBand, x0, x1, inkH int) []reflowChar {
	blobs := findReflowBlobs(g, th, x0, x1, band.y0, band.y1)
	if len(blobs) == 0 {
		return nil
	}
	// 滤掉扫描噪点：面积小于约 1/60 字高见方的块。
	minArea := max(2, inkH*inkH/60)
	var kept []reflowBlob
	for _, b := range blobs {
		if b.area < minArea {
			continue
		}
		kept = append(kept, b)
	}
	if len(kept) == 0 {
		return nil
	}
	// 粘连切分：粗体/连笔会让相邻字连成一块。
	var split []reflowBlob
	for _, b := range kept {
		split = append(split, splitWideBlob(g, th, b, inkH)...)
	}
	chars := groupReflowChars(split, inkH, band)
	return insertReflowSpaces(chars, inkH)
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

// splitWideBlob 把一个明显宽于一个字的连通块按列投影谷切成多块。
// 汉字宽高比接近 1，宽度超过 1.45 倍字高基本可确定是多个字粘在一起。
func splitWideBlob(g *image.Gray, th byte, b reflowBlob, inkH int) []reflowBlob {
	limit := max(4, inkH*145/100)
	queue := []reflowBlob{b}
	var out []reflowBlob
	for len(queue) > 0 && len(out) < 64 {
		cur := queue[0]
		queue = queue[1:]
		width := cur.x1 - cur.x0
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
		lo, hi := width*25/100, width*78/100
		if lo < 1 {
			lo = 1
		}
		if hi > width-1 {
			hi = width - 1
		}
		best, bestV := -1, 1<<30
		for i := lo; i < hi; i++ {
			if cnt[i] < bestV {
				best, bestV = i, cnt[i]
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

// groupReflowChars 把连通块按阅读顺序聚成字符。
//
// 合并的三个条件缺一不可：
//  1. 水平间隙 ≤ 约 0.16 字高（真正的字内部件间隙）；
//  2. 两块在水平或垂直方向明显重叠（覆盖左右结构 / 上下结构）；
//  3. 合并后总宽 ≤ 约 1.08 字高 —— 这条是关键：两个相邻汉字合并后会达到
//     约两字高而被拒绝，因此不会把两个字吞成一个。
func groupReflowChars(blobs []reflowBlob, inkH int, band reflowBand) []reflowChar {
	if len(blobs) == 0 {
		return nil
	}
	sort.Slice(blobs, func(i, j int) bool {
		if blobs[i].x0 != blobs[j].x0 {
			return blobs[i].x0 < blobs[j].x0
		}
		return blobs[i].y0 < blobs[j].y0
	})
	mergeGap := max(1, inkH*16/100)
	maxW := max(4, inkH*108/100)
	mk := func(b reflowBlob) reflowChar {
		return reflowChar{x0: b.x0, y0: band.y0, x1: b.x1, y1: band.y1, kind: reflowCharInk}
	}
	var out []reflowChar
	cur := blobs[0]
	for _, b := range blobs[1:] {
		gap := b.x0 - cur.x1
		xOverlap := min(cur.x1, b.x1) - max(cur.x0, b.x0)
		yOverlap := min(cur.y1, b.y1) - max(cur.y0, b.y0)
		sameRow := yOverlap > 0 && yOverlap*2 >= min(cur.y1-cur.y0, b.y1-b.y0)
		sameCol := xOverlap > 0 && xOverlap*2 >= min(cur.x1-cur.x0, b.x1-b.x0)
		mergedW := max(cur.x1, b.x1) - min(cur.x0, b.x0)
		if gap <= mergeGap && (sameRow || sameCol) && mergedW <= maxW {
			cur.x0 = min(cur.x0, b.x0)
			cur.x1 = max(cur.x1, b.x1)
			cur.y0 = min(cur.y0, b.y0)
			cur.y1 = max(cur.y1, b.y1)
			continue
		}
		out = append(out, mk(cur))
		cur = b
	}
	return append(out, mk(cur))
}

// insertReflowSpaces 在「西文/数字」之间补回源页的空格。
// 中文之间不补：中文靠字距天然分词，源页缩进还会与段首缩进叠加成双重缩进。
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
		if hasLast {
			gap := c.x0 - last.x1
			if gap >= spaceGap && last.x1-last.x0 < narrow && c.x1-c.x0 < narrow {
				out = append(out, reflowChar{kind: reflowCharSpace})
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

// detectReflowColumns：在页面中部找一条低墨量竖带作为双栏订口。
// 源栏数已不再暴露为参数，这里只做自动识别；输出固定单栏。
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

// charOutW 返回一个字符在输出页上的宽度：等比缩放到字号高度后按真实比例取宽。
// 这是「按字符真实宽度流式排版」的核心 —— 中文近方块、西文半角、数字窄体
// 各自保持原样，不再强行塞进统一字格。
func charOutW(c reflowChar, fontSize int) int {
	switch c.kind {
	case reflowCharSpace:
		return max(1, fontSize/3)
	case reflowCharFigure:
		return max(1, c.x1-c.x0)
	}
	h := max(1, c.y1-c.y0)
	return max(1, int(math.Round(float64(c.x1-c.x0)*float64(fontSize)/float64(h))))
}

// layoutReflowParagraph 把一段的字符序列按真实宽度串成连续字流，
// 累加宽度填满可用行宽后换行；段末行自然短，不做两端对齐拉伸；
// 每段首行预留「字号 × 缩进字数」的空白。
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
			flush()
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
func reflowSlots(lines []reflowLine, cfg *Config, m *reflowMetrics) ([]reflowSlot, int) {
	bottomY := cfg.TargetH - m.bottom
	page, y := 0, m.top
	slots := make([]reflowSlot, 0, len(lines))
	for _, ln := range lines {
		h := max(1, ln.h)
		if y+h > bottomY && y > m.top {
			page++
			y = m.top
		}
		if y+h > bottomY {
			h = max(1, bottomY-m.top) // 单行比整页还高：截断，避免死循环
		}
		slots = append(slots, reflowSlot{line: ln, page: page, y: y})
		y += h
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
			pasteGray(dst, patch, m.left, s.y)
			continue
		}
		x := m.left + ln.indentW
		for _, c := range ln.chars {
			w := charOutW(c, m.fontSize)
			if c.kind == reflowCharSpace {
				x += w
				continue
			}
			patch := cropRect(src, c.x0, c.y0, c.x1, c.y1, 255)
			patch = resizeReflowPatch(patch, w, m.fontSize, th)
			pasteGray(dst, patch, x, s.y)
			x += w
		}
	}
	return pages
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
