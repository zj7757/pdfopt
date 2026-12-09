package main

import (
	"image"
	"math"
	"sort"
)

// 文字重排（参照 k2pdfopt 的位图级 wrap / col / 输出尺寸思路）。
//
// 不依赖 OCR：用水平投影找文字行，用垂直投影在行内找空白/字符间隙，
// 把片段按目标页宽重新换行，再按目标栏数、边距和行距排到输出页。
// 一页源页可能排成多页（ReflowMode="paginate"），也可整体缩小到一页
// （ReflowMode="fit"）。所有步骤只依赖 Config 与输入像素，
// 因此预览、导出、CLI、自检四条路径结果完全一致。
//
// 段落处理：连续源行先按「缩进 / 行距突变 / 上行明显偏短 / 插图」切成段落，
// 段内所有片段拼成一条连续文本流再按目标栏宽重新断行；这样不会把源页每行
// 原样搬过来造成「长长短短」，段内各行（含末行，片段足够时）均匀拉开字距
// 两端对齐。ReflowFontSize 控制输出字号，ReflowIndent 控制段首缩进。

// ReflowInfo 是本页重排的真实执行结果，只用于响应头 / 自检 / 界面提示，
// 不参与 PDF 编码。Pages 为实际输出页数，Scale 为最终缩放系数。
type ReflowInfo struct {
	Applied        bool
	Pages          int
	Scale          float64
	SourceColumns  int
	OutputColumns  int
	Truncated      bool
	Paragraphs     int // 本源页识别出的段落数
	FontSize       int // 实际采用的字号（版面 px）
}

type reflowPiece struct {
	x0, y0, x1, y1 int
	kind           int // 0=文字片段，1=插图块
}

// reflowSrcLine 是源页上的一行墨带（尚未做字号缩放）。
type reflowSrcLine struct {
	pieces   []reflowPiece
	figure   bool
	x0, x1   int // 源页墨迹水平范围，用于段落边界判断
	y0, y1   int // 源页墨带垂直范围
	h        int
}

// reflowParagraph 是一段连续文字，段内片段会被串成一条文本流重新换行。
type reflowParagraph struct {
	lines  []reflowSrcLine
	figure bool
}

// reflowLine 是排版后的输出行；w/h/pw/gaps/indent 均为「缩放系数=1 时」的版面 px，
// reflowSlots 会再乘以整体缩放系数（ReflowScale 或 fit 计算结果）。
type reflowLine struct {
	pieces []reflowPiece
	pw     []int // 各片段缩放后宽度，与 pieces 一一对应
	gaps   []int // 片段间水平留白，len = len(pieces)-1
	w, h   int
	indent int  // 段首缩进（仅每段第一行非 0）
	figure bool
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

func reflowContentWidth(cfg *Config) int {
	cols := cfg.ReflowTargetColumns
	if cols < 1 {
		cols = 1
	}
	w := cfg.TargetW - 2*cfg.ReflowMarginX - (cols-1)*cfg.ReflowColumnGap
	if w < 32 {
		w = 32
	}
	return w / cols
}

// reflowGray 返回重排后的输出页列表；无有效文字行时返回 nil 表示不改动原图。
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
	colW := reflowContentWidth(cfg)

	// 第一遍：逐栏识别墨带、切成片段，并收集源页行高用于字号与段落判断。
	cols := make([][]reflowSrcLine, srcCols)
	var heights []int
	for c := 0; c < srcCols; c++ {
		x0 := c * w / srcCols
		x1 := (c + 1) * w / srcCols
		bands := detectReflowBands(g, th, x0, x1, max(2, (x1-x0)/160))
		// 过滤掉高度过小的行（噪点/装订线杂点），让 reflowMinLineHeight 真正生效。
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
			// 高块（插图、表格）整体保留，避免把公式/图片拆成碎行。
			if cfg.ReflowKeepFigures && bh > medianH*2+2 {
				cols[c] = append(cols[c], reflowSrcLine{
					pieces: []reflowPiece{{x0: ix0, y0: b.y0, x1: ix1, y1: b.y1, kind: 1}},
					figure: true, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: bh,
				})
				continue
			}
			// 倾斜扫描会让整条墨带远高于实际字高；用逐列墨迹高度的中位数
			// 作为字高，避免按 47px 字高估算字宽而把汉字从中间切断。
			inkH := reflowInkHeight(g, th, b, ix0, ix1)
			pieces := splitReflowLine(g, th, b, ix0, ix1, inkH, colW, cfg)
			cols[c] = append(cols[c], reflowSrcLine{
				pieces: pieces, x0: ix0, x1: ix1, y0: b.y0, y1: b.y1, h: inkH,
			})
			heights = append(heights, inkH)
		}
	}

	srcFontH := medianInt(heights)
	if srcFontH < 1 {
		srcFontH = 1
	}
	// 字号：0=自动，沿用源页中位行高（再由 ReflowScale 整体缩放）；
	// 非 0 时按「目标字号 / 源页中位行高」缩放每个片段，行高同步变为目标字号。
	glyphScale := 1.0
	if cfg.ReflowFontSize > 0 {
		glyphScale = float64(cfg.ReflowFontSize) / float64(srcFontH)
	}
	fontSize := int(math.Round(float64(srcFontH) * glyphScale))
	info.FontSize = fontSize

	indentPx := cfg.ReflowIndent
	if indentPx < 0 {
		indentPx = 0
	}
	if indentPx > colW/2 {
		indentPx = colW / 2
	}

	// 第二遍：段落切分 + 段内重新换行（两端对齐）。
	var lines []reflowLine
	for c := range cols {
		paras := groupReflowParagraphs(cols[c], srcFontH)
		info.Paragraphs += len(paras)
		for _, p := range paras {
			lines = append(lines, layoutReflowParagraph(p, cfg, colW, glyphScale, fontSize, indentPx)...)
		}
	}
	if len(lines) == 0 {
		return nil, info
	}

	scale := cfg.ReflowScale
	if cfg.ReflowMode == "fit" {
		scale = fitReflowScale(lines, cfg)
	}
	slots, total := reflowSlots(lines, scale, cfg)
	limit := total
	if limit > cfg.ReflowMaxPages {
		limit = cfg.ReflowMaxPages
		info.Truncated = true
	}
	pages := drawReflowPages(g, slots, cfg, limit)
	if len(pages) == 0 {
		return nil, info
	}
	info.Applied = true
	info.Pages = len(pages)
	info.Scale = scale
	return pages, info
}

// groupReflowParagraphs 按四种信号切段：
//  1. 行首相对【上一行】明显右跳（中文书刊段首两字）；用相对值而非固定正文左边界，
//     这样扫描件轻微倾斜导致行起点逐行漂移时不会被误判成大量单段落。
//  2. 与上一行的垂直间距明显大于本栏中位行距；
//  3. 上一行右端明显短于正文右边界（自然段末）；
//  4. 插图/高块单独成段。
// 这些条件都偏保守：宁可少切段，也不要把一句话拆成多段而出现大量短行。
func groupReflowParagraphs(lines []reflowSrcLine, fontH int) []reflowParagraph {
	if len(lines) == 0 {
		return nil
	}
	lefts, rights := []int{}, []int{}
	for _, ln := range lines {
		if ln.figure || len(ln.pieces) == 0 {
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
		bodyRight = sortedRight[len(sortedRight)*3/4] // 75 分位，避免个别长行抬高右边界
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
		paras = append(paras, reflowParagraph{lines: cur, figure: len(cur) == 1 && cur[0].figure})
		cur = make([]reflowSrcLine, 0, 4)
	}
	for i, ln := range lines {
		if i > 0 {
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

// layoutReflowParagraph 把一段的文字片段串成连续文本流，按 colW 重新断行。
// 每行（含末行，只要片段数 >= 2）把多余宽度均匀分配到片段之间，做到两端对齐；
// 超出上限的空隙会被截断，避免末行只剩一两个字时出现夸张的大缝。
func layoutReflowParagraph(p reflowParagraph, cfg *Config, colW int, glyphScale float64, lineH, indentPx int) []reflowLine {
	if len(p.lines) == 0 {
		return nil
	}
	if p.figure {
		ln := p.lines[0]
		if len(ln.pieces) == 0 {
			return nil
		}
		pc := ln.pieces[0]
		pw, ph := max(1, pc.x1-pc.x0), max(1, pc.y1-pc.y0)
		if pw > colW {
			ph = max(1, int(math.Round(float64(ph)*float64(colW)/float64(pw))))
			pw = colW
		}
		return []reflowLine{{pieces: ln.pieces, pw: []int{pw}, w: pw, h: ph, figure: true}}
	}

	type span struct {
		p reflowPiece
		w int
	}
	spans := make([]span, 0, 64)
	for _, ln := range p.lines {
		for _, pc := range ln.pieces {
			pw := max(1, int(math.Round(float64(pc.x1-pc.x0)*glyphScale)))
			spans = append(spans, span{p: pc, w: pw})
		}
	}
	if len(spans) == 0 {
		return nil
	}
	baseGap := cfg.ReflowWordGap
	if baseGap < 0 {
		baseGap = 0
	}
	maxGap := max(baseGap*3, lineH)

	var out []reflowLine
	cur := make([]span, 0, 32)
	first := true
	emit := func() {
		n := len(cur)
		if n == 0 {
			return
		}
		avail := colW
		if first {
			avail -= indentPx
		}
		if avail < 1 {
			avail = 1
		}
		pw := make([]int, n)
		sumW := 0
		for i, s := range cur {
			pw[i] = s.w
			sumW += s.w
		}
		// 单个片段或累计宽度超出可用宽度时等比压缩，保证不越出栏宽。
		if sumW > avail {
			f := float64(avail) / float64(sumW)
			sumW = 0
			for i := range pw {
				pw[i] = max(1, int(math.Round(float64(pw[i])*f)))
				sumW += pw[i]
			}
		}
		gaps := make([]int, n-1)
		if n > 1 {
			extra := avail - sumW
			if extra < 0 {
				extra = 0
			}
			g := extra / (n - 1)
			rem := extra % (n - 1)
			if g > maxGap {
				g, rem = maxGap, 0
			}
			for i := range gaps {
				gaps[i] = g
				if i < rem {
					gaps[i]++
				}
			}
		}
		total := sumW
		for _, gp := range gaps {
			total += gp
		}
		pieces := make([]reflowPiece, n)
		for i, s := range cur {
			pieces[i] = s.p
		}
		ind := 0
		if first {
			ind = indentPx
		}
		out = append(out, reflowLine{pieces: pieces, pw: pw, gaps: gaps, w: total, h: lineH, indent: ind})
		first = false
		cur = cur[:0]
	}

	for _, sp := range spans {
		if len(cur) > 0 {
			avail := colW
			if first {
				avail -= indentPx
			}
			if avail < 1 {
				avail = 1
			}
			sumW := 0
			for _, s := range cur {
				sumW += s.w
			}
			// baseGap 是断行时的最小字距；实际输出字距由两端对齐重新计算。
			if sumW+sp.w+baseGap*len(cur) > avail {
				emit()
			}
		}
		cur = append(cur, sp)
	}
	emit()
	return out
}

// detectReflowColumns：0=自动时，在页面中部找一条低墨量竖带作为双栏订口。
// 与 k2pdfopt -col 2 的语义相近：左栏读完后才读右栏。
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
	avg := float64(total) / float64(w) // 每列平均墨量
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
	// 订口墨量需明显低于全页平均，才判定为双栏；否则按单栏处理更稳。
	// 0.25 比旧值更保守：单栏页中间的单词空格即使对齐成竖带，也不会被误判成订口。
	if best < 0.25 {
		return 2
	}
	return 1
}

// detectReflowBands 用行投影定位文字行；相邻 ≤2px 的断口合并，
// 避免汉字上下结构被拆成两行。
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
	// 合并被 1~2px 空白打断的同一行。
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
// 整条水平墨带的高度会因页面倾斜被拉大，直接拿它估算字宽会把汉字切断。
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

// reflowPieceYRange 返回片段自身的墨迹垂直范围；倾斜页面上不同片段的
// 垂直位置不同，按整行范围裁切会把字拉高、造成笔画错位。
func reflowPieceYRange(g *image.Gray, th byte, b reflowBand, x0, x1 int) (int, int) {
	_, _, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	lo, hi := -1, -1
	for x := x0; x < x1; x++ {
		for y := b.y0; y < b.y1; y++ {
			if g.Pix[y*stride+x] < th {
				if lo < 0 || y < lo {
					lo = y
				}
				if y+1 > hi {
					hi = y + 1
				}
			}
		}
	}
	if lo < 0 {
		return b.y0, b.y1
	}
	return lo, hi
}

// estimateReflowPitch 估算字符步进：优先取相邻空白间距的中位数（有空格文本很准），
// 否则退化为字高的 1.05 倍（中文字身近似方形）。直接写字高 0.95 倍会系统性
// 偏小、逐渐漂移，最终把汉字从中间切断。
func estimateReflowPitch(gapEnds []int, lineH int) int {
	dists := make([]int, 0, len(gapEnds))
	for i := 1; i < len(gapEnds); i++ {
		d := gapEnds[i] - gapEnds[i-1]
		if d >= 4 && d <= lineH*5/2 {
			dists = append(dists, d)
		}
	}
	if len(dists) >= 3 {
		return medianInt(dists)
	}
	return max(4, int(math.Round(float64(lineH)*1.05)))
}

// splitReflowLine 把一行切成片段。
// auto：有足够空白间隙则按词断，否则按估算字宽断（中文走这条）。
func splitReflowLine(g *image.Gray, th byte, band reflowBand, x0, x1, lineH, colW int, cfg *Config) []reflowPiece {
	_, _, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	counts := make([]int, x1-x0)
	gapLimit := max(0, lineH/18)
	for x := x0; x < x1; x++ {
		n := 0
		for y := band.y0; y < band.y1; y++ {
			if g.Pix[y*stride+x] < th {
				n++
			}
		}
		counts[x-x0] = n
	}

	// 收集足够宽的空白竖带，取右端作为切点；同时保留宽度供 auto 判定。
	var gapEnds []int
	wideGaps := 0
	inGap := false
	gapStart := 0
	closeGap := func(end int) {
		if end-gapStart >= cfg.ReflowWordGap {
			gapEnds = append(gapEnds, x0+end)
			wideGaps++
		}
		inGap = false
	}
	for i, n := range counts {
		if n <= gapLimit {
			if !inGap {
				inGap, gapStart = true, i
			}
		} else if inGap {
			closeGap(i)
		}
	}
	if inGap {
		closeGap(len(counts))
	}

	pitch := estimateReflowPitch(gapEnds, lineH)
	mode := cfg.ReflowBreakMode
	// 倾斜扫描中一条墨带横跨多个 y 行，长词片段自身的墨迹高度也接近整条墨带；
	// 把它压到输出行高会让字变形。这类行强制按字切，片段窄、垂直跨度小。
	if float64(band.y1-band.y0) > float64(lineH)*1.6 {
		mode = "char"
	}
	if mode == "auto" {
		// 词间空白通常远大于字间空隙；只有足够多的大空白才走 word 模式，
		// 否则按估算字宽断（中文/无空格文本）。
		if wideGaps >= 2 && float64(len(gapEnds)) < float64(x1-x0)/float64(pitch)/2 {
			mode = "word"
		} else {
			mode = "char"
		}
	}

	cut := []int{x0}
	if mode == "word" {
		cut = append(cut, gapEnds...)
	} else {
		for pos := x0 + pitch; pos < x1; pos += pitch {
			best, dist := pos, pitch/2+1
			for _, e := range gapEnds {
				d := absInt(e - pos)
				if d < dist {
					best, dist = e, d
				}
			}
			if best > cut[len(cut)-1] && best < x1 {
				cut = append(cut, best)
			}
		}
	}
	cut = append(cut, x1)
	sort.Ints(cut)

	var pieces []reflowPiece
	for i := 0; i+1 < len(cut); i++ {
		a, c := cut[i], cut[i+1]
		if a < x0 {
			a = x0
		}
		if c > x1 {
			c = x1
		}
		for a < c && counts[a-x0] <= gapLimit {
			a++
		}
		for c > a && counts[c-1-x0] <= gapLimit {
			c--
		}
		if c > a {
			py0, py1 := reflowPieceYRange(g, th, band, a, c)
			pieces = append(pieces, reflowPiece{x0: a, y0: py0, x1: c, y1: py1})
		}
	}
	// 没找到任何切点（笔画粘连严重）时整行作为一片，布局阶段会按需缩小。
	if len(pieces) == 0 {
		pieces = append(pieces, reflowPiece{x0: x0, y0: band.y0, x1: x1, y1: band.y1})
	}
	return pieces
}

func fitReflowScale(lines []reflowLine, cfg *Config) float64 {
	lo, hi := 0.02, 1.0
	best := lo
	for i := 0; i < 24; i++ {
		mid := (lo + hi) / 2
		_, n := reflowSlots(lines, mid, cfg)
		if n <= 1 {
			best, lo = mid, mid
		} else {
			hi = mid
		}
	}
	return best
}

// reflowSlots 先算几何排布，不绘制像素；fit 模式的二分查找与最终绘制共用它。
func reflowSlots(lines []reflowLine, baseScale float64, cfg *Config) ([]reflowSlot, int) {
	colW := reflowContentWidth(cfg)
	bottom := cfg.TargetH - cfg.ReflowMarginY
	// fit 模式下行距随缩放同步缩小，否则短行很多时固定行距会让内容永远压不进一页。
	gap := cfg.ReflowLineGap
	if cfg.ReflowMode == "fit" {
		gap = max(0, int(math.Round(float64(gap)*baseScale)))
	}
	page, col := 0, 0
	y := cfg.ReflowMarginY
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
			y = cfg.ReflowMarginY
			if col >= cfg.ReflowTargetColumns {
				col, page = 0, page+1
			}
		}
		slots = append(slots, reflowSlot{line: ln, page: page, col: col, y: y, w: w, h: h, scale: s})
		y += h + gap
	}
	return slots, page + 1
}

func drawReflowPages(src *image.Gray, slots []reflowSlot, cfg *Config, count int) []*image.Gray {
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
	colW := reflowContentWidth(cfg)
	th := byte(cfg.ReflowThreshold)
	for _, s := range slots {
		if s.page >= count {
			break
		}
		dst := pages[s.page]
		x := cfg.ReflowMarginX + s.col*(colW+cfg.ReflowColumnGap)
		ln := s.line
		if ln.figure && len(ln.pieces) == 1 {
			p := ln.pieces[0]
			patch := cropRect(src, p.x0, p.y0, p.x1, p.y1, 255)
			patch = resizeReflowPatch(patch, s.w, s.h, th)
			pasteGray(dst, patch, x, s.y)
			continue
		}
		cx := x + int(math.Round(float64(ln.indent)*s.scale))
		for i, p := range ln.pieces {
			pw := max(1, int(math.Round(float64(ln.pw[i])*s.scale)))
			patch := cropRect(src, p.x0, p.y0, p.x1, p.y1, 255)
			patch = resizeReflowPatch(patch, pw, s.h, th)
			pasteGray(dst, patch, cx, s.y)
			cx += pw
			if i < len(ln.gaps) {
				cx += int(math.Round(float64(ln.gaps[i])*s.scale))
			}
		}
	}
	return pages
}

// resizeReflowPatch 缩放片段；二值输入缩放后重新二值化，避免插值灰边进入墨水屏输出。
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
