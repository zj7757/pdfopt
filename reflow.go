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

// ReflowInfo 是本页重排的真实执行结果，只用于响应头 / 自检 / 界面提示，
// 不参与 PDF 编码。Pages 为实际输出页数，Scale 为最终缩放系数。
type ReflowInfo struct {
	Applied        bool
	Pages          int
	Scale          float64
	SourceColumns  int
	OutputColumns  int
	Truncated      bool
}

type reflowPiece struct {
	x0, y0, x1, y1 int
	kind           int // 0=文字片段，1=插图块
}

type reflowLine struct {
	pieces   []reflowPiece
	w, h     int
	figure   bool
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

	var lines []reflowLine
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
		heights := make([]int, 0, len(bands))
		for _, b := range bands {
			heights = append(heights, b.y1-b.y0)
		}
		medianH := medianInt(heights)
		for _, b := range bands {
			bh := b.y1 - b.y0
			ix0, ix1 := reflowInkXRange(g, th, b, x0, x1)
			if ix1 <= ix0 {
				continue
			}
			// 高块（插图、表格）整体保留，避免把公式/图片拆成碎行。
			if cfg.ReflowKeepFigures && bh > medianH*2+2 {
				lines = append(lines, reflowLine{
					pieces: []reflowPiece{{x0: ix0, y0: b.y0, x1: ix1, y1: b.y1, kind: 1}},
					w:      ix1 - ix0, h: bh, figure: true,
				})
				continue
			}
			pieces := splitReflowLine(g, th, b, ix0, ix1, bh, colW, cfg)
			lines = append(lines, wrapReflowPieces(pieces, bh, colW, cfg.ReflowWordGap)...)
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
	if best < 0.45 {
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

	mode := cfg.ReflowBreakMode
	if mode == "auto" {
		pitch := max(4, int(math.Round(float64(lineH)*0.95)))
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
		pitch := max(4, int(math.Round(float64(lineH)*0.95)))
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
			pieces = append(pieces, reflowPiece{x0: a, y0: band.y0, x1: c, y1: band.y1})
		}
	}
	// 没找到任何切点（笔画粘连严重）时整行作为一片，布局阶段会按需缩小。
	if len(pieces) == 0 {
		pieces = append(pieces, reflowPiece{x0: x0, y0: band.y0, x1: x1, y1: band.y1})
	}
	return pieces
}

func wrapReflowPieces(pieces []reflowPiece, lineH, colW, wordGap int) []reflowLine {
	var out []reflowLine
	var cur []reflowPiece
	curW := 0
	for _, p := range pieces {
		pw := p.x1 - p.x0
		add := pw
		if len(cur) > 0 {
			add += wordGap
		}
		if len(cur) > 0 && curW+add > colW {
			out = append(out, reflowLine{pieces: cur, w: curW, h: lineH})
			cur, curW, add = nil, 0, pw
		}
		cur = append(cur, p)
		curW += add
	}
	if len(cur) > 0 {
		out = append(out, reflowLine{pieces: cur, w: curW, h: lineH})
	}
	return out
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
		cx := x
		for _, p := range ln.pieces {
			pw := max(1, int(math.Round(float64(p.x1-p.x0)*s.scale)))
			patch := cropRect(src, p.x0, p.y0, p.x1, p.y1, 255)
			patch = resizeReflowPatch(patch, pw, s.h, th)
			pasteGray(dst, patch, cx, s.y)
			cx += pw + cfg.ReflowWordGap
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
