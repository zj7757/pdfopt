package main

import (
	"image"
	"image/color"
	"math"
)

// PageResult 是一页的处理结果。
// Gray 非 nil = 常规灰度处理路径；Color 非 nil = 封面直通路径（保留原始彩色）。
// 预览（PNG）与导出（PDF）都对同一个 PageResult 编码，这是"所见即所得"的根本保证。
type PageResult struct {
	Gray  *image.Gray
	Color *image.RGBA

	// Deskew 是本页纠偏的真实执行结果，只用于响应头 / 一致性自检 / 日志展示，
	// 不参与编码。由 Render 与像素一起返回，避免界面显示的角度另算一套。
	Deskew DeskewInfo

	// Dewarp 是本页抗卷曲的真实执行结果（行数、弯曲幅度、最大位移）。
	// 与 Deskew 一样只用于展示，不参与编码。
	Dewarp DewarpInfo

	// Reflow 是本页文字重排的真实执行结果（页数 / 缩放 / 栏数）。
	// 一页源页可能对应多个输出页，RenderPages 返回全部页面，Render 返回第一页。
	Reflow ReflowInfo

	// TextLines 是重排后每一行在输出页上的像素框，供双层 PDF 放置隐藏文字。
	// OCR 是这些行的识别结果，由导出阶段按需填充。
	TextLines []TextLineBox
	OCR       []OcrTextLine
}

// TextLineBox 是重排后一行文字在输出页上的像素范围。
type TextLineBox struct {
	X, Y, W, H int
}

func (r PageResult) IsColor() bool { return r.Color != nil }
func (r PageResult) Width() int {
	if r.Color != nil {
		return r.Color.Bounds().Dx()
	}
	return r.Gray.Bounds().Dx()
}
func (r PageResult) Height() int {
	if r.Color != nil {
		return r.Color.Bounds().Dy()
	}
	return r.Gray.Bounds().Dy()
}
func (r PageResult) Image() image.Image {
	if r.Color != nil {
		return r.Color
	}
	return r.Gray
}

// nodeRun 是一次节点流转的累积结果。
// Gray 非 nil = 常规页；Color 非 nil = 封面直通页。Deskew 只由纠偏节点写入。
type nodeRun struct {
	Gray   *image.Gray
	Color  *image.RGBA
	Deskew DeskewInfo
	Dewarp DewarpInfo
	Reflow ReflowInfo
	// Extra 是文字重排产生的额外输出页；Gray 始终是第 1 页。
	Extra []*image.Gray
	// TextLines 与 allPages() 的顺序一一对应：每个输出页的行框。
	TextLines [][]TextLineBox
}

func (r nodeRun) pageResult() PageResult {
	return PageResult{Gray: r.Gray, Color: r.Color, Deskew: r.Deskew, Dewarp: r.Dewarp, Reflow: r.Reflow}
}

func (r nodeRun) pageResults() []PageResult {
	if r.Color != nil {
		return []PageResult{{Color: r.Color, Deskew: r.Deskew, Dewarp: r.Dewarp, Reflow: r.Reflow}}
	}
	all := r.allPages()
	out := make([]PageResult, 0, len(all))
	for i, g := range all {
		info := r.Reflow
		if i > 0 {
			info.Applied = true
		}
		var lines []TextLineBox
		if i < len(r.TextLines) {
			lines = r.TextLines[i]
		}
		out = append(out, PageResult{Gray: g, Deskew: r.Deskew, Dewarp: r.Dewarp, Reflow: info, TextLines: lines})
	}
	return out
}

// allPages 返回当前所有灰度页的新切片，避免 mapPages 改动原切片底层数组。
func (r nodeRun) allPages() []*image.Gray {
	if r.Gray == nil {
		return nil
	}
	out := make([]*image.Gray, 0, 1+len(r.Extra))
	out = append(out, r.Gray)
	out = append(out, r.Extra...)
	return out
}

func (r *nodeRun) setPages(pages []*image.Gray) {
	if len(pages) == 0 {
		return
	}
	r.Gray, r.Extra = pages[0], append([]*image.Gray(nil), pages[1:]...)
}

// mapPages 对当前所有输出页施加同一个像素节点，保证重排产生的多页与首页一致。
func (r *nodeRun) mapPages(fn func(*image.Gray) *image.Gray) {
	pages := r.allPages()
	for i, p := range pages {
		pages[i] = fn(p)
	}
	r.setPages(pages)
}

// Render 是全局唯一的页面处理入口。
// 预览、导出、CLI、一致性自检四条路径都必须调用它，并传入同一个 Config 与
// 同一个 0-based 页索引；否则封面直通/奇偶页切边会出现预览与导出走不同分支。
// 函数不读写任何全局状态，不依赖时间或随机数，结果完全确定。
func Render(cfg *Config, src image.Image, pageIndex int) PageResult {
	pages := RenderPages(cfg, src, pageIndex)
	if len(pages) == 0 {
		return PageResult{}
	}
	return pages[0]
}

// RenderPages 是支持文字重排多页输出后的完整入口。
// 未开启重排时永远只返回 1 页，与旧版 Render 完全一致；
// 开启后一个源页可返回多页，顺序与导出 PDF 中的页面顺序相同。
func RenderPages(cfg *Config, src image.Image, pageIndex int) []PageResult {
	if cfg.isCoverPage(pageIndex) {
		return []PageResult{runCoverNodes(cfg, src, pageIndex, "").pageResult()}
	}
	return runGrayNodes(cfg, src, pageIndex, "").pageResults()
}

// toRGBA 把任意 image.Image 转为紧凑的 *image.RGBA（Stride == 4*宽度），alpha 一律 255。
// 与 toGray 一样走 At().RGBA() 的 16bit 非预乘语义，避免预乘 alpha 造成的色差。
func toRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bb, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			p := y*out.Stride + x*4
			out.Pix[p], out.Pix[p+1], out.Pix[p+2], out.Pix[p+3] = byte(r>>8), byte(g>>8), byte(bb>>8), 255
		}
	}
	return out
}

// Process 是常规（非封面）页的便捷入口，返回最终灰度图。
// 保留它是为了兼容只关心像素的调用方；Render 走节点执行器以同时取回纠偏信息。
func Process(cfg *Config, src image.Image, pageIndex int) *image.Gray {
	return runGrayNodes(cfg, src, pageIndex, "").Gray
}

// geometrySteps 返回几何校正节点内部两段的执行顺序。
// 默认 dewarpFirst：倾斜角检测假设文字行是直线，行弯着会把投影峰抹平、让角度测偏。
func (c *Config) geometrySteps() [2]string {
	if c.GeometryOrder == "deskewFirst" {
		return [2]string{GeoStepDeskew, GeoStepDewarp}
	}
	return [2]string{GeoStepDewarp, GeoStepDeskew}
}

// runBeforeDeskew 返回「纠偏之前」的完整图像，供倾斜角检测接口使用。
// 它把几何校正节点拆开对待：抗卷曲段照常执行（必须先拉平行才能测准角度），
// 只跳过纠偏段本身；deskewFirst 时纠偏排在抗卷曲之前，检测输入就是节点之前的图。
func runBeforeDeskew(cfg *Config, src image.Image, pageIndex int) *image.Gray {
	run := runGrayNodes(cfg, src, pageIndex, NodeGeometry)
	if cfg.GeometryOrder != "deskewFirst" && cfg.DewarpEnabled {
		run.mapPages(func(g *image.Gray) *image.Gray {
			out, _ := dewarpGray(g, cfg)
			return out
		})
	}
	return run.Gray
}

// runGrayNodes 按 Config.Pipeline 的顺序执行常规页节点。
// stopBefore 非空时，执行到该节点之前停止：检测/建议接口据此拿到
// 「与真实管线完全同源」的中间图像，而不是自己复刻前序步骤。
// pageIndex 是 0-based 页索引，用于纠偏角度与手动切边区分奇偶页
// （PDF 第 1 页 = index 0 = 奇数页）。
func runGrayNodes(cfg *Config, src image.Image, pageIndex int, stopBefore string) nodeRun {
	run := nodeRun{Gray: toGray(src)}
	return runGrayNodesFrom(cfg, pageIndex, stopBefore, 0, run)
}

// runGrayNodesFrom 按 Pipeline 顺序执行像素/几何节点。
// 每个节点都通过 mapPages 作用于当前所有页面，因此文字重排产生的多页
// 与首页走完全相同的后续节点；stopBefore 仍可用于取真实中间图像。
func runGrayNodesFrom(cfg *Config, pageIndex int, stopBefore string, startIdx int, run nodeRun) nodeRun {
	order := cfg.pipelineOrder()
	for idx := startIdx; idx < len(order); idx++ {
		id := order[idx]
		if id == NodeEncode { // 编码不是像素节点，永远最后
			break
		}
		if stopBefore != "" && id == stopBefore {
			break
		}
		switch id {
		case NodeGamma:
			run.mapPages(func(g *image.Gray) *image.Gray { return applyGamma(g, cfg.Gamma) })
		case NodeLevels:
			run.mapPages(func(g *image.Gray) *image.Gray { return applyLevels(g, cfg) })
		case NodeBinarize:
			if cfg.Binarize {
				run.mapPages(func(g *image.Gray) *image.Gray { return applyBinarize(g, cfg) })
			}
		case NodeDespeckle:
			if cfg.Despeckle > 0 {
				run.mapPages(func(g *image.Gray) *image.Gray { return applyDespeckle(g, cfg.Despeckle) })
			}
		case NodeBold:
			if cfg.BoldEnabled && cfg.BoldRadius > 0 {
				run.mapPages(func(g *image.Gray) *image.Gray { return applyBold(g, cfg.BoldRadius) })
			}
		case NodeGeometry:
			// 几何校正 = 抗卷曲 + 页面纠偏，两段在同一节点内按 geometrySteps 执行。
			// 合并前它们是两个可拖动节点，靠默认顺序保证「先拉平行再测角度」；
			// 现在这个约束内建，用户不会再把它拖反。
			for _, step := range cfg.geometrySteps() {
				switch step {
				case GeoStepDewarp:
					if cfg.DewarpEnabled {
						var info DewarpInfo
						first := true
						run.mapPages(func(g *image.Gray) *image.Gray {
							out, inf := dewarpGray(g, cfg)
							if first {
								info, first = inf, false
							}
							return out
						})
						run.Dewarp = info
					}
				case GeoStepDeskew:
					angle, info := cfg.resolveDeskew(run.Gray, pageIndex)
					run.Deskew = info
					if info.Applied {
						// 二值化模式下对插值灰边重二值化，保证墨水屏上仍是纯黑白
						run.mapPages(func(g *image.Gray) *image.Gray {
							return rotateGray(g, angle, cfg.DeskewKeepSize, cfg.Binarize)
						})
					}
				}
			}
		case NodeAutoCrop:
			if cfg.CropEnabled {
				run.mapPages(func(g *image.Gray) *image.Gray {
					return autoCrop(g, cfg.CropThreshold, cfg.CropPadding, cfg.CropMinPixels)
				})
			}
		case NodeManualCrop:
			if cfg.ManualCropEnabled {
				run.mapPages(func(g *image.Gray) *image.Gray {
					return manualCrop(g, cfg.marginsForPage(pageIndex), cfg.ManualCropUnit)
				})
			}
		case NodeReflow:
			if cfg.ReflowEnabled {
				var out []*image.Gray
				var lines [][]TextLineBox
				var info ReflowInfo
				for _, p := range run.allPages() {
					pages, inf, pageLines := reflowGray(p, cfg)
					if len(pages) == 0 {
						continue
					}
					if info.Pages == 0 {
						info = inf
					}
					out = append(out, pages...)
					lines = append(lines, pageLines...)
				}
				if len(out) > 0 {
					run.setPages(out)
					run.TextLines = lines
					info.Applied = true
					info.Pages = len(out)
					run.Reflow = info
				}
			}
		case NodeFit:
			if cfg.FitEnabled && cfg.TargetW > 0 && cfg.TargetH > 0 {
				run.mapPages(func(g *image.Gray) *image.Gray { return fitCanvas(g, cfg.TargetW, cfg.TargetH) })
			}
		}
	}
	return run
}

// runCoverNodes 处理封面直通页：保留原始彩色，只有纠偏（需 DeskewCover）
// 与页面适配两个节点对它生效，其余节点一律跳过。两者的先后仍按 Pipeline。
func runCoverNodes(cfg *Config, src image.Image, pageIndex int, stopBefore string) nodeRun {
	rgba := toRGBA(src)
	run := nodeRun{Color: rgba}
	for _, id := range cfg.pipelineOrder() {
		if id == NodeEncode {
			break
		}
		if stopBefore != "" && id == stopBefore {
			break
		}
		switch id {
		case NodeGeometry:
			// 封面直通页只做纠偏（需 DeskewCover），抗卷曲对彩色封面无意义，跳过。
			if cfg.DeskewEnabled && cfg.DeskewCover {
				// 封面不参与灰度增强，检测基于原始灰度图；角度求解与常规页共用同一入口。
				angle, info := cfg.resolveDeskew(toGray(src), pageIndex)
				run.Deskew = info
				if info.Applied {
					rgba = rotateColor(rgba, angle, cfg.DeskewKeepSize)
				}
			}
		case NodeFit:
			if !cfg.CoverKeepOriginalSize && cfg.FitEnabled && cfg.TargetW > 0 && cfg.TargetH > 0 {
				rgba = fitCanvasColor(rgba, cfg.TargetW, cfg.TargetH)
			}
		}
		run.Color = rgba
	}
	return run
}

// prepareImage 执行第一个几何节点之前的全部增强节点。
// 保留给切边建议与旧调用方；它读的也是同一个 Config.Pipeline，
// 因此拖动顺序后「建议值」仍与实际裁切所见的图像同源。
func prepareImage(cfg *Config, src image.Image) *image.Gray {
	stop := ""
	for _, id := range cfg.pipelineOrder() {
		if isGeometryNode(id) {
			stop = id
			break
		}
	}
	return runGrayNodes(cfg, src, 0, stop).Gray
}

// cloneGray 复制成紧凑灰度图（Stride == 宽度）。
// 节点一律返回新图，不原地复用输入，避免同一次 Config 被重复渲染时相互污染。
func cloneGray(g *image.Gray) *image.Gray {
	w, h, st := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		copy(out.Pix[y*w:(y+1)*w], g.Pix[y*st:y*st+w])
	}
	return out
}

// applyGamma：LUT 查表，v = 255*(i/255)^(1/gamma)。
func applyGamma(g *image.Gray, gamma float64) *image.Gray {
	if math.Abs(gamma-1.0) <= 1e-6 {
		return g
	}
	out := cloneGray(g)
	var lut [256]byte
	inv := 1.0 / gamma
	for i := 0; i < 256; i++ {
		v := 255.0 * math.Pow(float64(i)/255.0, inv)
		if v < 0 {
			v = 0
		}
		if v > 255 {
			v = 255
		}
		lut[i] = byte(v + 0.5)
	}
	for i, v := range out.Pix {
		out.Pix[i] = lut[v]
	}
	return out
}

// applyLevels：黑白场线性拉伸 + 压黑中间调。
func applyLevels(g *image.Gray, cfg *Config) *image.Gray {
	if !cfg.LevelsEnabled && cfg.Darken <= 0 {
		return g
	}
	out := cloneGray(g)
	var lut [256]byte
	lo, hi := 0.0, 255.0
	if cfg.LevelsEnabled {
		lo, hi = float64(cfg.BlackPoint), float64(cfg.WhitePoint)
	}
	span := hi - lo
	if span < 1 {
		span = 1
	}
	for i := 0; i < 256; i++ {
		var v float64
		if cfg.LevelsEnabled {
			v = (float64(i) - lo) * 255.0 / span
		} else {
			v = float64(i)
		}
		if cfg.Darken > 0 {
			n := v / 255.0
			if n < 0 {
				n = 0
			}
			if n > 1 {
				n = 1
			}
			v = 255.0 * math.Pow(n, 1.0+cfg.Darken*1.6)
		}
		if v < 0 {
			v = 0
		}
		if v > 255 {
			v = 255
		}
		lut[i] = byte(v + 0.5)
	}
	for i, v := range out.Pix {
		out.Pix[i] = lut[v]
	}
	return out
}

// applyBinarize：三种阈值方法共用同一输出格式（0/255）。
func applyBinarize(g *image.Gray, cfg *Config) *image.Gray {
	out := cloneGray(g)
	w, h := out.Bounds().Dx(), out.Bounds().Dy()
	switch cfg.BinarizeMethod {
	case "fixed":
		binarizeFixed(out.Pix, w, h, w, byte(cfg.BinarizeThresh))
	case "adaptive":
		binarizeAdaptive(out.Pix, w, h, w, cfg.AdaptiveWindow, cfg.AdaptiveBias)
	default:
		t := otsuThresholdWithGuard(out.Pix, w, h, w, cfg.InkGuard, cfg.MaxInkRatio)
		binarizeFixed(out.Pix, w, h, w, t)
	}
	return out
}

func applyDespeckle(g *image.Gray, radius int) *image.Gray {
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	return &image.Gray{Pix: medianFilter(g.Pix, w, h, w, radius), Stride: w, Rect: image.Rect(0, 0, w, h)}
}

func applyBold(g *image.Gray, radius int) *image.Gray {
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	return &image.Gray{Pix: minFilter(g.Pix, w, h, w, radius), Stride: w, Rect: image.Rect(0, 0, w, h)}
}

// toGray 把任意 image.Image 转为紧凑的 *image.Gray（Stride == 宽度）。
// 注意：必须走 At().RGBA() 的 16bit 非预乘语义。直接索引 *RGBA.Pix 得到的是
// 8bit 预乘值，两者存在约 0.4% 亮度差，会在二值化阈值附近被放大成黑白翻转。
// 保持此实现可确保预览与导出、以及不同版本之间的结果严格一致。
func toGray(src image.Image) *image.Gray {
	if g, ok := src.(*image.Gray); ok && g.Stride == g.Bounds().Dx() && g.Bounds().Min.X == 0 && g.Bounds().Min.Y == 0 {
		return g
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	out := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r, g, bb, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			// ITU-R BT.601 亮度，16bit -> 8bit
			out.Pix[y*w+x] = byte(((299*r + 587*g + 114*bb) / 1000) >> 8)
		}
	}
	return out
}

func binarizeFixed(pix []byte, w, h, stride int, t byte) {
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w]
		for x, v := range row {
			if v < t {
				row[x] = 0
			} else {
				row[x] = 255
			}
		}
	}
}

// otsuThreshold 用 256 级直方图求类间方差最大的阈值（大津法）
func otsuThreshold(pix []byte, w, h, stride int) byte {
	var hist [256]int
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w]
		for _, v := range row {
			hist[v]++
		}
	}
	total := w * h
	sumAll := 0
	for i := 0; i < 256; i++ {
		sumAll += i * hist[i]
	}
	sumB, wB := 0, 0
	best, bestVar := 127, -1.0
	for t := 0; t < 256; t++ {
		wB += hist[t]
		if wB == 0 {
			continue
		}
		wF := total - wB
		if wF == 0 {
			break
		}
		sumB += t * hist[t]
		mB := float64(sumB) / float64(wB)
		mF := float64(sumAll-sumB) / float64(wF)
		variance := float64(wB) * float64(wF) * (mB - mF) * (mB - mF)
		if variance > bestVar {
			bestVar, best = variance, t
		}
	}
	return byte(best)
}

// otsuThresholdWithGuard 在 Otsu 基础上增加墨迹比例保护。
// 深色封面/彩页灰度分布单一，Otsu 容易把整页判成黑；
// 若当前阈值会导致黑色像素占比超过上限，则从直方图上向下寻找满足上限的阈值。
// 正常白底文字页（黑占比通常 <15%）完全不受影响。
func otsuThresholdWithGuard(pix []byte, w, h, stride int, guard bool, maxRatio float64) byte {
	var hist [256]int
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w]
		for _, v := range row {
			hist[v]++
		}
	}
	total := w * h
	sumAll := 0
	for i := 0; i < 256; i++ {
		sumAll += i * hist[i]
	}
	sumB, wB := 0, 0
	best, bestVar := 127, -1.0
	for t := 0; t < 256; t++ {
		wB += hist[t]
		if wB == 0 {
			continue
		}
		wF := total - wB
		if wF == 0 {
			break
		}
		sumB += t * hist[t]
		mB := float64(sumB) / float64(wB)
		mF := float64(sumAll-sumB) / float64(wF)
		variance := float64(wB) * float64(wF) * (mB - mF) * (mB - mF)
		if variance > bestVar {
			bestVar, best = variance, t
		}
	}
	// Otsu 的 best 是「背景类的最大灰度」，而 binarizeFixed 用 v < t 判墨迹，
	// 所以实际阈值要 +1。否则灰度恰好等于 best 的像素会被判成白底：
	// 严格双峰的输入（已是 1bit 的 PDF、纯黑白扫描件）只有两级灰度，
	// best 正好落在墨迹那一级，不 +1 就等于「没有任何像素小于阈值」，
	// 整页被刷成全白——表现为重排提取不到字符、导出空白页。
	th := best + 1
	if th > 255 {
		th = 255
	}
	if !guard {
		return byte(th)
	}
	// 当前阈值下的黑像素占比（阈值 th 表示 v < th 判黑，即灰度 0..best 都是墨迹）
	ink := 0
	for i := 0; i <= best; i++ {
		ink += hist[i]
	}
	if float64(ink)/float64(total) <= maxRatio {
		return byte(th)
	}
	// 向下收敛：找到累计占比不超过上限的最大阈值。
	// cum 为「灰度 0..t-1 的像素数」，故 t 就是满足上限的最大阈值。
	limit := int(maxRatio * float64(total))
	cum := 0
	for t := 0; t < 256; t++ {
		if cum+hist[t] > limit {
			return byte(max(1, t))
		}
		cum += hist[t]
	}
	return byte(th)
}

// binarizeAdaptive 基于积分图的局部均值阈值（Wellner 自适应二值化思路），
// 对光照不均/带阴影的扫描页更稳健。
func binarizeAdaptive(pix []byte, w, h, stride, window, bias int) {
	// 紧凑积分图（uint32 可能因大图溢出，使用 uint64）
	iw, ih := w+1, h+1
	integral := make([]uint64, iw*ih)
	for y := 0; y < h; y++ {
		rowSum := uint64(0)
		src := pix[y*stride : y*stride+w]
		cur := integral[(y+1)*iw:]
		prev := integral[y*iw:]
		for x := 0; x < w; x++ {
			rowSum += uint64(src[x])
			cur[x+1] = prev[x+1] + rowSum
		}
	}
	r := window / 2
	for y := 0; y < h; y++ {
		y0, y1 := y-r, y+r+1
		if y0 < 0 {
			y0 = 0
		}
		if y1 > h {
			y1 = h
		}
		row := pix[y*stride : y*stride+w]
		for x := 0; x < w; x++ {
			x0, x1 := x-r, x+r+1
			if x0 < 0 {
				x0 = 0
			}
			if x1 > w {
				x1 = w
			}
			area := (x1 - x0) * (y1 - y0)
			sum := integral[y1*iw+x1] - integral[y0*iw+x1] - integral[y1*iw+x0] + integral[y0*iw+x0]
			mean := float64(sum) / float64(area)
			th := mean - float64(bias)
			if float64(row[x]) < th {
				row[x] = 0
			} else {
				row[x] = 255
			}
		}
	}
}

// minFilter 分离式滑动最小值滤波（可分离的形态学膨胀）。
// 黑色为 0，取邻域最小值即让黑色笔画向外扩张 = 加粗。
func minFilter(pix []byte, w, h, stride, radius int) []byte {
	tmp := make([]byte, w*h)
	// 水平
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w]
		out := tmp[y*w : y*w+w]
		for x := 0; x < w; x++ {
			a, b := x-radius, x+radius
			if a < 0 {
				a = 0
			}
			if b >= w {
				b = w - 1
			}
			m := byte(255)
			for k := a; k <= b; k++ {
				if row[k] < m {
					m = row[k]
				}
			}
			out[x] = m
		}
	}
	// 垂直
	out := make([]byte, w*h)
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			a, b := y-radius, y+radius
			if a < 0 {
				a = 0
			}
			if b >= h {
				b = h - 1
			}
			m := byte(255)
			for k := a; k <= b; k++ {
				if v := tmp[k*w+x]; v < m {
					m = v
				}
			}
			out[y*w+x] = m
		}
	}
	return out
}

// medianFilter 分离式中值近似（对孤点噪点有效），radius 1..3
func medianFilter(pix []byte, w, h, stride, radius int) []byte {
	out := make([]byte, w*h)
	buf := make([]byte, 0, 2*radius+1)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			buf = buf[:0]
			for dy := -radius; dy <= radius; dy++ {
				yy := y + dy
				if yy < 0 || yy >= h {
					continue
				}
				for dx := -radius; dx <= radius; dx++ {
					xx := x + dx
					if xx < 0 || xx >= w {
						continue
					}
					buf = append(buf, pix[yy*stride+xx])
				}
			}
			// 插入排序取中值
			for i := 1; i < len(buf); i++ {
				v := buf[i]
				j := i - 1
				for j >= 0 && buf[j] > v {
					buf[j+1] = buf[j]
					j--
				}
				buf[j+1] = v
			}
			out[y*w+x] = buf[len(buf)/2]
		}
	}
	return out
}

// autoCropBounds 依据行/列投影找内容包围盒，并保留指定边距。
// 返回 (x0,y0,x1,y1) 左闭右开矩形（已 clamp 到页内）；ok=false 表示空白页/无效范围。
// minPixels 用来忽略孤立噪点造成的假边界。
// 同时供 autoCrop 与 /api/crop/suggest 使用，保证"建议值"与实际裁切完全一致。
func autoCropBounds(g *image.Gray, threshold, padding, minPixels int) (int, int, int, int, bool) {
	w, h, stride, pix := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride, g.Pix
	th := byte(threshold)
	rowCount := make([]int, h)
	colCount := make([]int, w)
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w]
		for x, v := range row {
			if v < th {
				rowCount[y]++
				colCount[x]++
			}
		}
	}
	findRange := func(counts []int) (int, int) {
		a, b := -1, -1
		for i, c := range counts {
			if c >= minPixels {
				if a < 0 {
					a = i
				}
				b = i
			}
		}
		return a, b
	}
	x0, x1 := findRange(colCount)
	y0, y1 := findRange(rowCount)
	if x0 < 0 || y0 < 0 { // 空白页：不裁剪
		return 0, 0, 0, 0, false
	}
	x0 -= padding
	y0 -= padding
	x1 += padding + 1
	y1 += padding + 1
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > w {
		x1 = w
	}
	if y1 > h {
		y1 = h
	}
	if x1 <= x0 || y1 <= y0 {
		return 0, 0, 0, 0, false
	}
	return x0, y0, x1, y1, true
}

// robustContentBounds 为"一键填入"提供更稳健的内容边界：
// 按行/列墨量的累计分布裁掉占比不足 trim 的边缘（扫描仪黑线、孤立噪点），
// 而不是像 autoCrop 那样用固定 minPixels 阈值 —— 细长黑边会让它退化成"不裁切"。
// 只影响建议值，不改变 autoCrop 的既有行为与既有成品。
func robustContentBounds(g *image.Gray, threshold int, trim float64) (int, int, int, int) {
	w, h, stride, pix := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride, g.Pix
	th := byte(threshold)
	colDark := make([]int, w)
	rowDark := make([]int, h)
	total := 0
	for y := 0; y < h; y++ {
		row := pix[y*stride : y*stride+w]
		for x, v := range row {
			if v < th {
				colDark[x]++
				rowDark[y]++
				total++
			}
		}
	}
	find := func(counts []int) (int, int) {
		n := len(counts)
		limit := int(float64(total) * trim)
		cum, a := 0, 0
		for i, c := range counts {
			cum += c
			if cum > limit {
				a = i
				break
			}
		}
		cum, b := 0, n-1
		for i := n - 1; i >= 0; i-- {
			cum += counts[i]
			if cum > limit {
				b = i
				break
			}
		}
		// 异常分布（如整页深色封面）时放弃裁剪，避免误伤正文
		if a > n/5 {
			a = 0
		}
		if b < n*4/5 {
			b = n - 1
		}
		return a, b + 1
	}
	x0, x1 := find(colDark)
	y0, y1 := find(rowDark)
	return x0, y0, x1, y1
}

// autoCrop 是自动切边的像素执行部分，与 autoCropBounds 共用同一套边界判定。
func autoCrop(g *image.Gray, threshold, padding, minPixels int) *image.Gray {
	x0, y0, x1, y1, ok := autoCropBounds(g, threshold, padding, minPixels)
	if !ok {
		return g
	}
	return cropRect(g, x0, y0, x1, y1, 255)
}

// cropRect 按矩形裁切；矩形允许超出原图边界，超出部分用 fill 灰度补白。
// 这是手动切边"负值补白"能力的基础。
func cropRect(g *image.Gray, x0, y0, x1, y1 int, fill byte) *image.Gray {
	if x1 <= x0 {
		x1 = x0 + 1
	}
	if y1 <= y0 {
		y1 = y0 + 1
	}
	sw, sh, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	ow, oh := x1-x0, y1-y0
	out := image.NewGray(image.Rect(0, 0, ow, oh))
	for i := range out.Pix {
		out.Pix[i] = fill
	}
	sx0, sy0 := max(0, x0), max(0, y0)
	sx1, sy1 := min(sw, x1), min(sh, y1)
	if sx1 > sx0 && sy1 > sy0 {
		n := sx1 - sx0
		for sy := sy0; sy < sy1; sy++ {
			dy, dx := sy-y0, sx0-x0
			copy(out.Pix[dy*ow+dx:dy*ow+dx+n], g.Pix[sy*stride+sx0:sy*stride+sx1])
		}
	}
	return out
}

// manualCrop 按用户指定的四边裁切量裁切。
// 正值 = 裁掉，负值 = 补白；unit="percent" 时左右按页宽、上下按页高换算。
// 换算只依赖当前页尺寸与 Config，预览与导出对同一页必然得到同一结果。
func manualCrop(g *image.Gray, m CropMargins, unit string) *image.Gray {
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	l, t, r, b := m.Left, m.Top, m.Right, m.Bottom
	if unit == "percent" {
		l = l * float64(w) / 100.0
		r = r * float64(w) / 100.0
		t = t * float64(h) / 100.0
		b = b * float64(h) / 100.0
	}
	round := func(v float64) int {
		if v >= 0 {
			return int(v + 0.5)
		}
		return -int(-v + 0.5)
	}
	L, T, R, B := round(l), round(t), round(r), round(b)
	if L == 0 && T == 0 && R == 0 && B == 0 {
		return g
	}
	x0, y0, x1, y1 := L, T, w-R, h-B
	// 裁切过量时保底保留中心 1 列/行，避免产生零尺寸页面
	if x1 <= x0 {
		mid := w / 2
		x0, x1 = mid, mid+1
	}
	if y1 <= y0 {
		mid := h / 2
		y0, y1 = mid, mid+1
	}
	return cropRect(g, x0, y0, x1, y1, 255)
}

// fitCanvas 等比缩放并居中，白底填充；使用面积平均下采样 + 双线性上采样。
func fitCanvas(g *image.Gray, tw, th int) *image.Gray {
	sw, sh := g.Bounds().Dx(), g.Bounds().Dy()
	scale := math.Min(float64(tw)/float64(sw), float64(th)/float64(sh))
	nw := int(math.Round(float64(sw) * scale))
	nh := int(math.Round(float64(sh) * scale))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	resized := resizeGray(g, nw, nh)
	out := image.NewGray(image.Rect(0, 0, tw, th))
	for i := range out.Pix {
		out.Pix[i] = 255
	}
	ox, oy := (tw-nw)/2, (th-nh)/2
	for y := 0; y < nh; y++ {
		copy(out.Pix[(y+oy)*tw+ox:(y+oy)*tw+ox+nw], resized.Pix[y*nw:y*nw+nw])
	}
	return out
}

// resizeGray 缩放：缩小时按包围盒面积平均（抗锯齿、避免文字断笔），放大时双线性。
func resizeGray(src *image.Gray, nw, nh int) *image.Gray {
	sw, sh, stride := src.Bounds().Dx(), src.Bounds().Dy(), src.Stride
	out := image.NewGray(image.Rect(0, 0, nw, nh))
	if nw >= sw && nh >= sh {
		for y := 0; y < nh; y++ {
			fy := float64(y) * float64(sh) / float64(nh)
			y0 := int(fy)
			y1 := y0 + 1
			if y1 >= sh {
				y1 = sh - 1
			}
			wy := fy - float64(y0)
			for x := 0; x < nw; x++ {
				fx := float64(x) * float64(sw) / float64(nw)
				x0 := int(fx)
				x1 := x0 + 1
				if x1 >= sw {
					x1 = sw - 1
				}
				wx := fx - float64(x0)
				a := float64(src.Pix[y0*stride+x0])*(1-wx) + float64(src.Pix[y0*stride+x1])*wx
				b := float64(src.Pix[y1*stride+x0])*(1-wx) + float64(src.Pix[y1*stride+x1])*wx
				out.Pix[y*nw+x] = byte(a*(1-wy) + b*wy + 0.5)
			}
		}
		return out
	}
	// 面积平均（box filter）
	xScale := float64(sw) / float64(nw)
	yScale := float64(sh) / float64(nh)
	for y := 0; y < nh; y++ {
		y0 := int(float64(y) * yScale)
		y1 := int(math.Ceil(float64(y+1) * yScale))
		if y1 > sh {
			y1 = sh
		}
		if y1 <= y0 {
			y1 = y0 + 1
			if y1 > sh {
				y1 = sh
			}
		}
		for x := 0; x < nw; x++ {
			x0 := int(float64(x) * xScale)
			x1 := int(math.Ceil(float64(x+1) * xScale))
			if x1 > sw {
				x1 = sw
			}
			if x1 <= x0 {
				x1 = x0 + 1
				if x1 > sw {
					x1 = sw
				}
			}
			sum, n := 0, 0
			for yy := y0; yy < y1; yy++ {
				row := src.Pix[yy*stride+x0 : yy*stride+x1]
				for _, v := range row {
					sum += int(v)
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			out.Pix[y*nw+x] = byte(sum/n + 0)
		}
	}
	return out
}

// fitCanvasColor 与 fitCanvas 相同的等比缩放居中逻辑（白底），但保留 RGB 三通道。
// 仅供封面直通页使用；缩放比例算法与灰度版保持一致，避免封面与正文页视觉比例不同。
func fitCanvasColor(src *image.RGBA, tw, th int) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	scale := math.Min(float64(tw)/float64(sw), float64(th)/float64(sh))
	nw := int(math.Round(float64(sw) * scale))
	nh := int(math.Round(float64(sh) * scale))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	resized := resizeColor(src, nw, nh)
	out := image.NewRGBA(image.Rect(0, 0, tw, th))
	for i := range out.Pix {
		out.Pix[i] = 255
	}
	ox, oy := (tw-nw)/2, (th-nh)/2
	for y := 0; y < nh; y++ {
		d := (y+oy)*out.Stride + ox*4
		s := y * resized.Stride
		copy(out.Pix[d:d+nw*4], resized.Pix[s:s+nw*4])
	}
	return out
}

// resizeColor 彩色缩放：缩小用面积平均，放大用双线性；与 resizeGray 同构。
func resizeColor(src *image.RGBA, nw, nh int) *image.RGBA {
	sw, sh, stride := src.Bounds().Dx(), src.Bounds().Dy(), src.Stride
	out := image.NewRGBA(image.Rect(0, 0, nw, nh))
	if nw >= sw && nh >= sh {
		for y := 0; y < nh; y++ {
			fy := float64(y) * float64(sh) / float64(nh)
			y0 := int(fy)
			y1 := y0 + 1
			if y1 >= sh {
				y1 = sh - 1
			}
			wy := fy - float64(y0)
			for x := 0; x < nw; x++ {
				fx := float64(x) * float64(sw) / float64(nw)
				x0 := int(fx)
				x1 := x0 + 1
				if x1 >= sw {
					x1 = sw - 1
				}
				wx := fx - float64(x0)
				p := y*out.Stride + x*4
				for c := 0; c < 3; c++ {
					a := float64(src.Pix[y0*stride+x0*4+c])*(1-wx) + float64(src.Pix[y0*stride+x1*4+c])*wx
					b := float64(src.Pix[y1*stride+x0*4+c])*(1-wx) + float64(src.Pix[y1*stride+x1*4+c])*wx
					out.Pix[p+c] = byte(a*(1-wy) + b*wy + 0.5)
				}
				out.Pix[p+3] = 255
			}
		}
		return out
	}
	xScale := float64(sw) / float64(nw)
	yScale := float64(sh) / float64(nh)
	for y := 0; y < nh; y++ {
		y0 := int(float64(y) * yScale)
		y1 := int(math.Ceil(float64(y+1) * yScale))
		if y1 > sh {
			y1 = sh
		}
		if y1 <= y0 {
			y1 = y0 + 1
			if y1 > sh {
				y1 = sh
			}
		}
		for x := 0; x < nw; x++ {
			x0 := int(float64(x) * xScale)
			x1 := int(math.Ceil(float64(x+1) * xScale))
			if x1 > sw {
				x1 = sw
			}
			if x1 <= x0 {
				x1 = x0 + 1
				if x1 > sw {
					x1 = sw
				}
			}
			var sum [3]int
			n := 0
			for yy := y0; yy < y1; yy++ {
				row := src.Pix[yy*stride+x0*4 : yy*stride+x1*4]
				for k := 0; k < x1-x0; k++ {
					sum[0] += int(row[k*4])
					sum[1] += int(row[k*4+1])
					sum[2] += int(row[k*4+2])
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			p := y*out.Stride + x*4
			out.Pix[p], out.Pix[p+1], out.Pix[p+2], out.Pix[p+3] =
				byte(sum[0]/n), byte(sum[1]/n), byte(sum[2]/n), 255
		}
	}
	return out
}

// ensure 保证在编译期引用 color 包（灰度转换保留扩展点）
var _ = color.Gray{}
