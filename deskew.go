package main

import (
	"image"
	"math"
	"sort"
)

// DeskewInfo 记录某页纠偏的实际执行情况。
// 它由 Render 随 PageResult 一起返回，预览响应头、一致性自检、导出日志都读同一份数据，
// 避免"界面显示的角度"与"真正旋转的角度"出现两套说法。
type DeskewInfo struct {
	Applied    bool    `json:"applied"`    // 是否真的旋转了（角度过小则跳过）
	Angle      float64 `json:"angle"`      // 最终施加的校正角（度，正 = 逆时针旋转图像）
	Detected   float64 `json:"detected"`   // 自动检测角（仅手动模式时为 0）
	Manual     float64 `json:"manual"`     // 该页的手动角度分量
	Confidence float64 `json:"confidence"` // 检测置信度 0..1，仅自动模式有意义
	Samples    int     `json:"samples"`    // 参与检测的墨迹采样点数量
}

// 角度约定（整个程序只此一套）：
//   angle > 0 = 把图像「逆时针」旋转 angle 度（把右边偏低的行抬平，最常见的扫描倾斜）；
//   angle < 0 = 顺时针旋转。
// 内部旋转矩阵用屏幕坐标系的顺时针量 phi = -angle：
//   x' = x*cos(phi) - y*sin(phi)
//   y' = x*sin(phi) + y*cos(phi)
// 检测时对候选角做同一变换后统计投影锐度，校正时用其逆变换反查源像素，
// 因此「检测到的角」取正号就是「需要施加的校正角」，两者严格互补。

type skewPoint struct{ x, y float64 } // 相对图像中心的坐标

// detectSkew 用「投影锐度最大化」估计页面倾斜角。
//
// 思路：把墨迹点按候选角旋转后分别做行投影与列投影。文字行/列水平垂直对齐时，
// 投影会出现密集而尖锐的峰谷；倾斜时峰被抹平。把两个方向的
// 「平滑后相邻差分平方和」相加作为得分，取最大者。行列都统计，因此横排与
// 竖排（如繁体竖排古籍）都能正确工作。
//
// 输入 g 必须是该页参与几何处理的那份灰度图（常规页为 prepareImage 的结果），
// 保证检测所见与实际旋转所用像素完全一致。结果只依赖 (g, cfg)，无全局状态。
func detectSkew(g *image.Gray, cfg *Config) (float64, float64, int) {
	w, h, stride, pix := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride, g.Pix
	th := byte(cfg.DeskewThreshold)
	if cfg.Binarize {
		th = 128 // 二值图黑=0 白=255，固定中点最稳
	}

	// 只在内容区域内采样：扫描仪黑边/装订阴影会在投影里形成极窄尖峰，
	// 把得分强行拉向 0°。这里先取稳健内容框，再向内收缩 3% 边缘。
	bx0, by0, bx1, by1 := robustContentBounds(g, int(th), 0.002)
	padX := (bx1 - bx0) / 33
	padY := (by1 - by0) / 33
	bx0, by0, bx1, by1 = bx0+padX, by0+padY, bx1-padX, by1-padY
	if bx1 <= bx0 || by1 <= by0 {
		bx0, by0, bx1, by1 = 0, 0, w, h
	}

	cx, cy := float64(w)/2.0, float64(h)/2.0
	const sampleStep = 2 // 每 2 像素取一个点，兼顾精度与速度
	pts := make([]skewPoint, 0, 32768)
	for y := by0; y < by1; y += sampleStep {
		row := pix[y*stride : y*stride+bx1]
		for x := bx0; x < bx1; x += sampleStep {
			if row[x] < th {
				pts = append(pts, skewPoint{x: float64(x) - cx, y: float64(y) - cy})
			}
		}
	}
	// 大页面上墨迹可能非常多，确定性抽稀（等间隔取点，不用随机数）
	const maxPoints = 80000
	if len(pts) > maxPoints {
		out := make([]skewPoint, 0, maxPoints)
		strideK := float64(len(pts)) / float64(maxPoints)
		for i := 0.0; int(i) < len(pts); i += strideK {
			out = append(out, pts[int(i)])
		}
		pts = out
	}
	if len(pts) < 200 { // 空白页 / 极淡页面：不猜测角度
		return 0, 0, len(pts)
	}

	// 投影直方图以 2 像素为一格，范围按对角线展开，保证任意角度的点都落得进来
	const binW = 2.0
	bins := int((float64(w)+float64(h))/binW) + 8
	offset := bins / 2
	rowHist := make([]float64, bins)
	colHist := make([]float64, bins)
	norm := 1.0 / (float64(len(pts)) * float64(len(pts)))

	scoreAt := func(angle float64) float64 {
		for i := range rowHist {
			rowHist[i], colHist[i] = 0, 0
		}
		phi := -angle * math.Pi / 180.0
		c, s := math.Cos(phi), math.Sin(phi)
		for _, p := range pts {
			// 顺时针旋转 phi 后的新行/列坐标
			u := p.y*c + p.x*s
			v := p.x*c - p.y*s
			ri := int(u/binW) + offset
			ci := int(v/binW) + offset
			if ri < 0 {
				ri = 0
			} else if ri >= bins {
				ri = bins - 1
			}
			if ci < 0 {
				ci = 0
			} else if ci >= bins {
				ci = bins - 1
			}
			rowHist[ri]++
			colHist[ci]++
		}
		return (sharpness(rowHist) + sharpness(colHist)) * norm
	}

	// 三步由粗到细的确定性搜索：粗步长 -> 1/10 -> 1/50，最终分辨率约 0.01°
	coarseStep := cfg.DeskewStep
	maxA := cfg.DeskewMaxAngle
	best, bestScore := 0.0, -1.0
	coarseScores := make([]float64, 0, 128)
	for a := -maxA; a <= maxA+1e-9; a += coarseStep {
		s := scoreAt(a)
		coarseScores = append(coarseScores, s)
		if s > bestScore {
			bestScore, best = s, a
		}
	}
	fine := coarseStep / 10.0
	if fine < 0.005 {
		fine = 0.005
	}
	for a := best - coarseStep; a <= best+coarseStep+1e-9; a += fine {
		if s := scoreAt(a); s > bestScore {
			bestScore, best = s, a
		}
	}
	finest := fine / 5.0
	if finest < 0.002 {
		finest = 0.002
	}
	for a := best - fine; a <= best+fine+1e-9; a += finest {
		if s := scoreAt(a); s > bestScore {
			bestScore, best = s, a
		}
	}

	// 置信度：最佳得分相对粗搜中位数的提升幅度，供界面提示"是否可信"
	conf := 0.0
	if len(coarseScores) > 2 && bestScore > 0 {
		sorted := append([]float64(nil), coarseScores...)
		sort.Float64s(sorted)
		base := sorted[len(sorted)/2]
		if base > 0 {
			conf = (bestScore - base) / bestScore
			if conf < 0 {
				conf = 0
			}
			if conf > 1 {
				conf = 1
			}
		}
	}
	// 极小的角不值得旋转，避免给每页引入一次重采样
	if math.Abs(best) < 0.02 {
		best = 0
	}
	return best, conf, len(pts)
}

// sharpness 先做 3-tap 平滑（压掉单像素黑线造成的尖峰），再算相邻差分平方和。
func sharpness(hist []float64) float64 {
	n := len(hist)
	if n < 4 {
		return 0
	}
	sm := make([]float64, n)
	for i := 0; i < n; i++ {
		a, b, c := 0.0, hist[i], 0.0
		if i > 0 {
			a = hist[i-1]
		}
		if i+1 < n {
			c = hist[i+1]
		}
		sm[i] = (a + 2*b + c) / 4
	}
	var sum float64
	for i := 2; i < n-2; i++ {
		d := sm[i+1] - sm[i-1]
		sum += d * d
	}
	return sum
}

// resolveDeskew 计算某页最终应施加的校正角。
// 检测只依赖 (g, Config)；页码只用于手动角度的奇偶分组，与预览/导出传入的
// 0-based 页索引一一对应，因此四条路径（预览、导出、CLI、自检）结果必然一致。
func (c *Config) resolveDeskew(g *image.Gray, pageIndex int) (float64, DeskewInfo) {
	info := DeskewInfo{}
	if !c.DeskewEnabled {
		return 0, info
	}
	manual := c.angleForPage(pageIndex)
	var detected float64
	if c.DeskewMode != "manual" {
		detected, info.Confidence, info.Samples = detectSkew(g, c)
	}
	var angle float64
	switch c.DeskewMode {
	case "manual":
		angle = manual
	case "autoManual":
		angle = detected + manual
	default: // auto
		angle = detected
	}
	if angle > 45 {
		angle = 45
	}
	if angle < -45 {
		angle = -45
	}
	if math.Abs(angle) < 0.005 {
		angle = 0
	}
	info.Applied = angle != 0
	info.Angle, info.Detected, info.Manual = angle, detected, manual
	return angle, info
}

// rotateGray 把灰度图逆时针旋转 angle 度（负值为顺时针），白底填充。
// keepSize=false 时按旋转外接矩形扩展画布，保证四角内容不被裁掉；
// rebinarize=true 时把插值产生的灰边重新压回纯黑白（二值化模式下保持锐利）。
func rotateGray(g *image.Gray, angle float64, keepSize, rebinarize bool) *image.Gray {
	if math.Abs(angle) < 0.005 {
		return g
	}
	phi := -angle * math.Pi / 180.0
	c, s := math.Cos(phi), math.Sin(phi)
	sw, sh, stride, pix := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride, g.Pix
	ow, oh := sw, sh
	if !keepSize {
		ow = int(math.Ceil(math.Abs(float64(sw)*c) + math.Abs(float64(sh)*s)))
		oh = int(math.Ceil(math.Abs(float64(sw)*s) + math.Abs(float64(sh)*c)))
	}
	if ow < 1 {
		ow = 1
	}
	if oh < 1 {
		oh = 1
	}
	cx, cy := float64(sw)/2.0, float64(sh)/2.0
	dcx, dcy := float64(ow)/2.0, float64(oh)/2.0
	out := image.NewGray(image.Rect(0, 0, ow, oh))
	for Y := 0; Y < oh; Y++ {
		dy := float64(Y) - dcy
		row := out.Pix[Y*ow : (Y+1)*ow]
		for X := 0; X < ow; X++ {
			dx := float64(X) - dcx
			// R(-phi) 反查源坐标
			fx := dx*c + dy*s + cx
			fy := -dx*s + dy*c + cy
			v := bilinearGray(pix, stride, sw, sh, fx, fy)
			row[X] = byte(v + 0.5)
		}
	}
	if rebinarize {
		for i, v := range out.Pix {
			if v < 128 {
				out.Pix[i] = 0
			} else {
				out.Pix[i] = 255
			}
		}
	}
	return out
}

// bilinearGray 双线性取灰度值，越界一律返回白（255）。
func bilinearGray(pix []byte, stride, w, h int, fx, fy float64) float64 {
	if fx < 0 || fy < 0 || fx > float64(w-1) || fy > float64(h-1) {
		return 255
	}
	x0, y0 := int(fx), int(fy)
	x1, y1 := x0+1, y0+1
	if x1 >= w {
		x1 = w - 1
	}
	if y1 >= h {
		y1 = h - 1
	}
	wx, wy := fx-float64(x0), fy-float64(y0)
	a := float64(pix[y0*stride+x0])*(1-wx) + float64(pix[y0*stride+x1])*wx
	b := float64(pix[y1*stride+x0])*(1-wx) + float64(pix[y1*stride+x1])*wx
	return a*(1-wy) + b*wy
}

// rotateColor 与 rotateGray 完全同构的彩色旋转，仅供「封面直通页也纠偏」使用。
// 白底不透明，三通道分别双线性插值，不做重二值化（封面要保持原始彩色）。
func rotateColor(src *image.RGBA, angle float64, keepSize bool) *image.RGBA {
	if math.Abs(angle) < 0.005 {
		return src
	}
	phi := -angle * math.Pi / 180.0
	c, s := math.Cos(phi), math.Sin(phi)
	sw, sh, stride, pix := src.Bounds().Dx(), src.Bounds().Dy(), src.Stride, src.Pix
	ow, oh := sw, sh
	if !keepSize {
		ow = int(math.Ceil(math.Abs(float64(sw)*c) + math.Abs(float64(sh)*s)))
		oh = int(math.Ceil(math.Abs(float64(sw)*s) + math.Abs(float64(sh)*c)))
	}
	if ow < 1 {
		ow = 1
	}
	if oh < 1 {
		oh = 1
	}
	cx, cy := float64(sw)/2.0, float64(sh)/2.0
	dcx, dcy := float64(ow)/2.0, float64(oh)/2.0
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	for i := range out.Pix {
		out.Pix[i] = 255
	}
	for Y := 0; Y < oh; Y++ {
		dy := float64(Y) - dcy
		row := out.Pix[Y*out.Stride : Y*out.Stride+ow*4]
		for X := 0; X < ow; X++ {
			dx := float64(X) - dcx
			fx := dx*c + dy*s + cx
			fy := -dx*s + dy*c + cy
			p := X * 4
			if fx < 0 || fy < 0 || fx > float64(sw-1) || fy > float64(sh-1) {
				row[p], row[p+1], row[p+2], row[p+3] = 255, 255, 255, 255
				continue
			}
			x0, y0 := int(fx), int(fy)
			x1, y1 := x0+1, y0+1
			if x1 >= sw {
				x1 = sw - 1
			}
			if y1 >= sh {
				y1 = sh - 1
			}
			wx, wy := fx-float64(x0), fy-float64(y0)
			for ch := 0; ch < 3; ch++ {
				a := float64(pix[y0*stride+x0*4+ch])*(1-wx) + float64(pix[y0*stride+x1*4+ch])*wx
				b := float64(pix[y1*stride+x0*4+ch])*(1-wx) + float64(pix[y1*stride+x1*4+ch])*wx
				row[p+ch] = byte(a*(1-wy) + b*wy + 0.5)
			}
			row[p+3] = 255
		}
	}
	return out
}
