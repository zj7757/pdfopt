package main

import (
	"image"
	"math"
	"sort"
)

// 抗卷曲（dewarp）：修正扫描时书页没压平、装订处上翘造成的「文字行呈弧形、
// 上下不平、靠近订口的文字被纵向压缩」。
//
// 做法分四步，全部只依赖像素与 Config，不含随机数、不依赖时间，因此预览、
// 导出、CLI、一致性自检四条路径的结果必然一致：
//
//  1. 分竖带定位文字行：把内容区按 ~56px 切成若干竖带，每条带内做行投影，
//     得到「本带内的文字行中心」。之所以不整页一次投影，是因为行本身是弯的：
//     整页投影会把相邻两行的墨迹混在一起，弯曲稍大就直接糊成一条。
//  2. 跨带跟踪成行：以页面中间那条带为基准，向左右逐带用「上一带的中心」
//     预测并匹配（容差 0.4 倍行距），得到 K 行 × S 带的中心矩阵；缺口按
//     左右邻居线性插值补齐。
//  3. 建立纵向映射：每行取所有带上的中位数作为「拉平后的目标位置」，
//     可选按等间距重排（纠正纵向压缩）。逐列把「源中心 → 目标位置」建成
//     分段线性单调映射，位移受强度与最大位移两个参数约束。
//  4. 重采样：只做纵向线性插值，横向不重采样 —— 所以页面尺寸不变、
//     不会引入水平方向模糊，文字的水平笔画也不会被横向拉扯。
//
// 顺序上必须排在纠偏之前：倾斜角检测靠「文字行投影是否锐利」，行是弯的会
// 把投影峰抹平、让检测角偏小；先把行拉平再测角度才准。

// DewarpInfo 记录某页抗卷曲的实际执行情况，随 PageResult 一起返回，
// 供预览响应头、一致性自检与导出日志共用同一份数据。
type DewarpInfo struct {
	Applied   bool    `json:"applied"`   // 是否真的重采样了（位移过小则跳过，避免无谓插值）
	Lines     int     `json:"lines"`     // 成功跟踪到的文字行数
	Columns   int     `json:"columns"`   // 参与建模的竖带数
	BowPx     float64 `json:"bowPx"`     // 弯曲幅度：各行中心相对其拉平位置的最大偏移（px）
	MaxShift  int     `json:"maxShift"`  // 实际施加的最大纵向位移（px）
	SpacingCV float64 `json:"spacingCV"` // 纠正前的行距变异系数（0 = 行距完全均匀）
	Equalized bool    `json:"equalized"` // 是否同时做了行距归一
	Strength  int     `json:"strength"`  // 实际生效的强度百分比
}

const (
	dewarpInkThreshold = 170 // 判定墨迹的灰度阈值：二值图为 0/255，灰度件文字远低于此
	dewarpMinLines     = 3   // 少于这么多文字行不建模：两条线无法判断「弯曲」还是「倾斜」
	dewarpStripPx      = 56  // 竖带宽度：约等于一个汉字宽，既能定位行又保留横向分辨率
	dewarpMaxStrips    = 96  // 竖带数量上限，防止超大页面把耗时拉高
)

// dewarpBand 一条竖带内检测到的一行墨迹。
type dewarpBand struct {
	cy float64 // 墨迹质心 y
	h  int     // 墨迹带高度（用于剔除插图、噪点）
}

// dewarpStrip 一条竖带的检测结果。
type dewarpStrip struct {
	cx    int // 竖带中心 x
	bands []dewarpBand
}

// dewarpGray 对一页做抗卷曲，返回新图与执行信息。
// 关闭、内容不足、或检测到的位移小于 1px 时原样返回输入图（不做无谓重采样）。
func dewarpGray(g *image.Gray, cfg *Config) (*image.Gray, DewarpInfo) {
	info := DewarpInfo{Strength: cfg.DewarpStrength, Equalized: cfg.DewarpEqualize}
	if g == nil || !cfg.DewarpEnabled || cfg.DewarpStrength <= 0 {
		return g, info
	}
	w, h, stride, pix := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride, g.Pix
	if w < 32 || h < 32 {
		return g, info
	}
	th := byte(dewarpInkThreshold)
	if cfg.Binarize {
		th = 128 // 二值图黑=0 白=255，固定中点最稳
	}

	// 只在内容区内建模：扫描仪黑边、装订阴影会在投影里造出假文字行。
	bx0, by0, bx1, by1 := robustContentBounds(g, int(th), 0.004)
	if bx1-bx0 < 32 || by1-by0 < 32 {
		return g, info
	}

	// 1) 分竖带、逐带定位文字行
	stripW := dewarpStripPx
	n := (bx1 - bx0) / stripW
	if n < 3 {
		stripW = max(8, (bx1-bx0)/3)
		n = (bx1 - bx0) / stripW
	}
	if n > dewarpMaxStrips {
		stripW = (bx1 - bx0) / dewarpMaxStrips
		n = dewarpMaxStrips
	}
	if n < 3 {
		return g, info
	}
	strips := make([]dewarpStrip, 0, n)
	for i := 0; i < n; i++ {
		x0 := bx0 + i*stripW
		x1 := x0 + stripW
		if i == n-1 {
			x1 = bx1
		}
		if x1-x0 < 4 {
			continue
		}
		strips = append(strips, dewarpStrip{
			cx:    (x0 + x1) / 2,
			bands: dewarpStripBands(g, th, x0, x1, by0, by1),
		})
	}
	if len(strips) < 3 {
		return g, info
	}

	// 剔除插图/表格（墨带过高）与噪点（墨带过矮）：它们的质心不代表文字行。
	var heights []int
	for _, s := range strips {
		for _, b := range s.bands {
			heights = append(heights, b.h)
		}
	}
	if len(heights) == 0 {
		return g, info
	}
	medH := medianInt(heights)
	if medH < 3 {
		return g, info
	}
	loH := max(2, medH*45/100)
	hiH := max(loH+1, medH*220/100)
	for i := range strips {
		kept := strips[i].bands[:0]
		for _, b := range strips[i].bands {
			if b.h >= loH && b.h <= hiH {
				kept = append(kept, b)
			}
		}
		strips[i].bands = kept
	}

	// 2) 跨带跟踪成行
	rows, xs, ok := dewarpTrackRows(strips)
	if !ok || len(rows) < dewarpMinLines {
		return g, info
	}
	// 只保留连续的正文行网格：书眉、章标题、脚注与正文的行距差很多，
	// 混进来会让「拉匀行距」把整段正文挤压变形。
	rows = dewarpBodyGrid(rows)
	if len(rows) < dewarpMinLines {
		return g, info
	}
	info.Lines = len(rows)
	info.Columns = len(xs)

	// 平滑参数以像素为单位（0 = 自动 = 内容宽/25）。
	smooth := cfg.DewarpSmooth
	if smooth <= 0 {
		smooth = max(8, (bx1-bx0)/25)
	}
	for k := range rows {
		rows[k] = dewarpSmoothSeries(rows[k], 1)
	}

	// 每行的拉平位置：该行在各竖带上的中位中心。
	flat := make([]float64, len(rows))
	for k, row := range rows {
		flat[k] = medianFloat(row)
	}
	// 目标位置必须严格递增，否则映射不单调。
	for k := 1; k < len(flat); k++ {
		if flat[k] <= flat[k-1]+1 {
			flat[k] = flat[k-1] + 1
		}
	}

	// 弯曲形状：整页共用一条曲线。
	// 书页弯曲对所有文字行的影响是同一个纵向位移，所以取各行「自身曲线减
	// 自身中位」的中位形状：既保留真实弯曲，又把每行独立的质心噪声压掉
	// （单行噪声在十几行里取中位后基本消失）。若逐行用各自的曲线，
	// 噪声会让每行被往不同方向推，原本笔直的行反而变波浪。
	shape := make([]float64, w)
	vals := make([]float64, len(rows))
	for x := 0; x < w; x++ {
		for k := range rows {
			vals[k] = dewarpAt(rows[k], xs, x) - flat[k]
		}
		shape[x] = medianFloat(vals)
	}
	shape = dewarpBoxSmooth(shape, smooth)

	// 3) 拉平目标：每行的中位中心；可选按等间距重排以纠正纵向压缩。
	target := append([]float64(nil), flat...)
	if cfg.DewarpEqualize && len(flat) >= 2 {
		pitch := (flat[len(flat)-1] - flat[0]) / float64(len(flat)-1)
		if pitch >= 2 {
			for k := range target {
				target[k] = flat[0] + float64(k)*pitch
			}
			info.Equalized = true
		}
	}

	// 弯曲幅度与行距变异：用于判断「是否值得重采样」与界面提示。
	bow := 0.0
	for _, v := range shape {
		if d := math.Abs(v); d > bow {
			bow = d
		}
	}
	info.BowPx = bow
	info.SpacingCV = dewarpSpacingCV(rows)

	maxShift := cfg.DewarpMaxShift
	if maxShift <= 0 {
		maxShift = max(4, h/12)
	}
	// 位移过小就不重采样：白拿一次插值反而让笔画变软。
	if bow < 1.0 && info.SpacingCV < 0.02 {
		return g, info
	}

	// 4) 逐列建立纵向映射并重采样
	strength := float64(cfg.DewarpStrength) / 100.0
	out := image.NewGray(image.Rect(0, 0, w, h))
	srcs := make([]float64, len(rows))
	appliedShift := 0.0
	k := len(rows)
	for X := 0; X < w; X++ {
		// 该列各行中心 = 本行拉平位置 + 全页共用的弯曲形状
		maxD := 0.0
		prev := math.Inf(-1)
		for i := 0; i < k; i++ {
			cy := flat[i] + shape[X]
			d := cy - target[i]
			if d > float64(maxShift) {
				d = float64(maxShift)
			} else if d < -float64(maxShift) {
				d = -float64(maxShift)
			}
			d *= strength
			if math.Abs(d) > maxD {
				maxD = math.Abs(d)
			}
			s := target[i] + d
			// 单调守卫：任何两行都不能换位，否则重采样会撕裂笔画。
			if s <= prev+1 {
				s = prev + 1
			}
			srcs[i], prev = s, s
		}
		if maxD > appliedShift {
			appliedShift = maxD
		}
		if maxD < 0.5 {
			// 该列几乎不需要移动：直接搬运，避免无谓插值。
			for Y := 0; Y < h; Y++ {
				out.Pix[Y*w+X] = pix[Y*stride+X]
			}
			continue
		}
		dewarpColumn(pix, stride, h, X, target, srcs, out.Pix, w)
	}
	if appliedShift < 0.5 {
		return g, info
	}
	info.Applied = true
	info.MaxShift = int(math.Round(appliedShift))

	// 二值模式下插值会产生灰边，重新压回纯黑白，保证墨水屏上仍然锐利。
	if cfg.Binarize {
		for i, v := range out.Pix {
			if v < 128 {
				out.Pix[i] = 0
			} else {
				out.Pix[i] = 255
			}
		}
	}
	return out, info
}

// dewarpStripBands 在一条竖带内用行投影找文字行，并算每行的墨迹质心。
// 质心比「墨带中点」稳：中点会被上伸部/下伸部单侧拉偏，质心按墨量加权。
func dewarpStripBands(g *image.Gray, th byte, x0, x1, y0, y1 int) []dewarpBand {
	stride, pix := g.Stride, g.Pix
	counts := make([]int, y1-y0)
	for y := y0; y < y1; y++ {
		row := pix[y*stride : y*stride+x1]
		n := 0
		for x := x0; x < x1; x++ {
			if row[x] < th {
				n++
			}
		}
		counts[y-y0] = n
	}
	minInk := max(1, (x1-x0)/14)
	var res []dewarpBand
	y := y0
	for y < y1 {
		for y < y1 && counts[y-y0] < minInk { // 跳过行间空白
			y++
		}
		if y >= y1 {
			break
		}
		s := y
		e := y
		for e < y1 {
			if counts[e-y0] >= minInk {
				e++
				continue
			}
			// 允许 ≤2px 的细缝：标点、字间空隙会在投影上留下细缝，
			// 不合并的话一行字会被切成好几段，质心也就失去意义。
			j := e
			for j < y1 && counts[j-y0] < minInk {
				j++
			}
			if j-e <= 2 && j < y1 {
				e = j
				continue
			}
			break
		}
		if e-s >= 3 {
			sumW, sumY := 0.0, 0.0
			for yy := s; yy < e; yy++ {
				row := pix[yy*stride : yy*stride+x1]
				for x := x0; x < x1; x++ {
					if row[x] < th {
						wgt := float64(th) - float64(row[x])
						sumW += wgt
						sumY += wgt * float64(yy)
					}
				}
			}
			if sumW >= 1 {
				res = append(res, dewarpBand{cy: sumY/sumW + 0.5, h: e - s})
			}
		}
		y = e
		if y == s { // 防御：保证循环一定前进
			y++
		}
	}
	return res
}

// dewarpTrackRows 把各竖带的文字行中心串成 K 行 × S 带的矩阵。
// 以中间带为基准向两侧逐带匹配：用「上一带的中心」做预测，容差 0.4 倍行距，
// 因此弯曲再大也不会串行，缺口（插图、空白）留 NaN 由邻居插值补上。
func dewarpTrackRows(strips []dewarpStrip) ([][]float64, []int, bool) {
	n := len(strips)
	mid := n / 2
	// 基准带：用行数最多的带，行数相同取更靠近中间的（更少受页边影响）
	best := mid
	for i, s := range strips {
		if len(s.bands) > len(strips[best].bands) ||
			(len(s.bands) == len(strips[best].bands) && absInt(i-mid) < absInt(best-mid)) {
			best = i
		}
	}
	k := len(strips[best].bands)
	if k < dewarpMinLines {
		return nil, nil, false
	}
	rows := make([][]float64, k)
	for i := range rows {
		rows[i] = make([]float64, n)
		for j := range rows[i] {
			rows[i][j] = math.NaN()
		}
		rows[i][best] = strips[best].bands[i].cy
	}
	// 行距（基准带相邻中心的差值中位数），作为匹配容差与合理性上限
	pitch := 0.0
	if k >= 2 {
		diffs := make([]int, 0, k-1)
		for i := 1; i < k; i++ {
			diffs = append(diffs, int(math.Round(strips[best].bands[i].cy-strips[best].bands[i-1].cy)))
		}
		pitch = float64(medianInt(diffs))
	}
	if pitch < 3 {
		return nil, nil, false
	}
	tol := pitch * 0.4

	track := func(from, step int) {
		for s := from + step; s >= 0 && s < n; s += step {
			prevIdx := s - step
			used := make([]bool, len(strips[s].bands))
			for i := 0; i < k; i++ {
				pred := rows[i][prevIdx]
				if math.IsNaN(pred) {
					// 上一带缺失：用已跟踪到的最近一带预测
					if j := dewarpNearestKnown(rows[i], s, step); j >= 0 {
						pred = rows[i][j]
					} else {
						continue
					}
				}
				bestJ, bestD := -1, math.Inf(1)
				for j, b := range strips[s].bands {
					if used[j] {
						continue
					}
					if d := math.Abs(b.cy - pred); d < bestD {
						bestJ, bestD = j, d
					}
				}
				if bestJ >= 0 && bestD <= tol {
					rows[i][s] = strips[s].bands[bestJ].cy
					used[bestJ] = true
				}
			}
		}
	}
	track(best, 1)
	track(best, -1)

	// 缺口插值：只保留足够完整的行（至少一半的带有数据），其余丢弃
	xs := make([]int, n)
	for i, s := range strips {
		xs[i] = s.cx
	}
	kept := make([][]float64, 0, k)
	for _, row := range rows {
		known := 0
		for _, v := range row {
			if !math.IsNaN(v) {
				known++
			}
		}
		if known*2 < n {
			continue
		}
		kept = append(kept, dewarpFillGaps(row))
	}
	if len(kept) < dewarpMinLines {
		return nil, nil, false
	}
	return kept, xs, true
}

// dewarpNearestKnown 沿 step 方向找最近一个已知值所在的带索引。
func dewarpNearestKnown(row []float64, from, step int) int {
	for j := from - step; j >= 0 && j < len(row); j -= step {
		if !math.IsNaN(row[j]) {
			return j
		}
	}
	return -1
}

// dewarpFillGaps 用左右邻居线性插值补齐 NaN，两端按最近已知值常数外推。
func dewarpFillGaps(row []float64) []float64 {
	n := len(row)
	out := append([]float64(nil), row...)
	first, last := -1, -1
	for i, v := range out {
		if math.IsNaN(v) {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	if first < 0 {
		return out
	}
	for i := 0; i < first; i++ {
		out[i] = out[first]
	}
	for i := last + 1; i < n; i++ {
		out[i] = out[last]
	}
	i := first
	for i <= last {
		if !math.IsNaN(out[i]) {
			i++
			continue
		}
		j := i
		for j <= last && math.IsNaN(out[j]) {
			j++
		}
		if j > last {
			break
		}
		for k := i; k < j; k++ {
			t := float64(k-i+1) / float64(j-i+1)
			out[k] = out[i-1]*(1-t) + out[j]*t
		}
		i = j
	}
	return out
}

// dewarpSmoothSeries 在竖带采样上做中值滤波（半径 r），压掉单条带的质心跳变。
// 窗口越界时按边缘样本复制填充（不是缩小窗口）：页边只取到 2 个样本再取中位数，
// 会把边缘行的弯曲峰值系统性削掉，导致两端校正不足、拉平后仍残留一道弧。
func dewarpSmoothSeries(row []float64, r int) []float64 {
	n := len(row)
	if n < 3 {
		return row
	}
	if r < 1 {
		r = 1
	}
	med := make([]float64, n)
	buf := make([]float64, 0, 2*r+1)
	for i := 0; i < n; i++ {
		buf = buf[:0]
		for j := i - r; j <= i+r; j++ {
			k := j
			if k < 0 {
				k = 0
			} else if k > n-1 {
				k = n - 1
			}
			buf = append(buf, row[k])
		}
		sort.Float64s(buf)
		m := len(buf)
		if m%2 == 1 {
			med[i] = buf[m/2]
		} else {
			med[i] = (buf[m/2-1] + buf[m/2]) / 2
		}
	}
	return med
}

// dewarpBoxSmooth 对像素级曲线做两遍等权滑动平均（等价于三角核）。
// 用前缀和实现，O(n)；两遍是为了让曲线一阶连续，避免拉平后出现折角。
func dewarpBoxSmooth(v []float64, r int) []float64 {
	n := len(v)
	if n == 0 || r < 1 {
		return v
	}
	out := append([]float64(nil), v...)
	rr := max(1, r/2)
	pre := make([]float64, n+1)
	for pass := 0; pass < 2; pass++ {
		for i := 0; i < n; i++ {
			pre[i+1] = pre[i] + out[i]
		}
		next := make([]float64, n)
		for i := 0; i < n; i++ {
			lo, hi := i-rr, i+rr
			if lo < 0 {
				lo = 0
			}
			if hi > n-1 {
				hi = n - 1
			}
			next[i] = (pre[hi+1] - pre[lo]) / float64(hi-lo+1)
		}
		out = next
	}
	return out
}

// dewarpBodyGrid 只保留「连续且行距正常」的那一段行网格。
// 扫描页顶部常有书眉、章标题，底部有脚注/页码，它们的行距与正文差很多；
// 若混进网格，「拉匀行距」会按全页平均行距重排，把正文段落压扁或拉开。
// 做法：用全页中位行距做判据，取最长的一段连续合格行。
func dewarpBodyGrid(rows [][]float64) [][]float64 {
	k := len(rows)
	if k < 3 {
		return rows
	}
	med := make([]float64, k)
	for i := range rows {
		med[i] = medianFloat(rows[i])
	}
	gaps := make([]float64, 0, k-1)
	for i := 1; i < k; i++ {
		gaps = append(gaps, med[i]-med[i-1])
	}
	pitch := medianFloat(gaps)
	if pitch < 3 {
		return rows
	}
	lo, hi := pitch*0.55, pitch*1.6
	bestStart, bestLen := 0, 1
	start := 0
	for i := 1; i <= k; i++ {
		bad := i == k || gaps[i-1] < lo || gaps[i-1] > hi
		if bad {
			if i-start > bestLen {
				bestStart, bestLen = start, i-start
			}
			start = i
		}
	}
	if bestLen < 2 {
		return rows
	}
	return rows[bestStart : bestStart+bestLen]
}

// dewarpAt 在竖带采样点上线性插值出 x 处的行中心；页边按最近带常数外推。
func dewarpAt(row []float64, xs []int, x int) float64 {
	n := len(row)
	if n == 0 {
		return 0
	}
	if x <= xs[0] {
		return row[0]
	}
	if x >= xs[n-1] {
		return row[n-1]
	}
	lo, hi := 0, n-1
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if xs[mid] <= x {
			lo = mid
		} else {
			hi = mid
		}
	}
	span := float64(xs[hi] - xs[lo])
	if span <= 0 {
		return row[lo]
	}
	t := float64(x-xs[lo]) / span
	return row[lo]*(1-t) + row[hi]*t
}

// dewarpSpacingCV 行距变异系数：相邻行中心差值（同一列）的标准差 / 均值。
// 值越大说明纵向压缩越不均匀（常见于靠近订口的一侧被压扁）。
func dewarpSpacingCV(rows [][]float64) float64 {
	if len(rows) < 2 {
		return 0
	}
	n := len(rows[0])
	var diffs []float64
	for s := 0; s < n; s++ {
		for k := 1; k < len(rows); k++ {
			d := rows[k][s] - rows[k-1][s]
			if d > 1 {
				diffs = append(diffs, d)
			}
		}
	}
	if len(diffs) < 4 {
		return 0
	}
	mean := 0.0
	for _, d := range diffs {
		mean += d
	}
	mean /= float64(len(diffs))
	if mean < 1 {
		return 0
	}
	var sum float64
	for _, d := range diffs {
		sum += (d - mean) * (d - mean)
	}
	return math.Sqrt(sum/float64(len(diffs))) / mean
}

// dewarpColumn 把源图第 X 列按「目标位置 → 源位置」的分段线性映射重采样到 dst。
// 只做纵向线性插值；横向完全不动，因此不会引入水平模糊。
func dewarpColumn(pix []byte, stride, h, X int, target, srcs []float64, dst []byte, dstStride int) {
	k := len(target)
	slopeTop := 1.0
	if k >= 2 && target[1] > target[0] {
		slopeTop = (srcs[1] - srcs[0]) / (target[1] - target[0])
	}
	slopeBot := slopeTop
	if k >= 2 && target[k-1] > target[k-2] {
		slopeBot = (srcs[k-1] - srcs[k-2]) / (target[k-1] - target[k-2])
	}
	seg := 0
	for Y := 0; Y < h; Y++ {
		yf := float64(Y)
		var sy float64
		switch {
		case yf < target[0]:
			sy = srcs[0] + (yf-target[0])*slopeTop
		case yf >= target[k-1]:
			sy = srcs[k-1] + (yf-target[k-1])*slopeBot
		default:
			for seg < k-2 && yf >= target[seg+1] {
				seg++
			}
			span := target[seg+1] - target[seg]
			if span <= 0 {
				sy = srcs[seg]
			} else {
				sy = srcs[seg] + (yf-target[seg])*(srcs[seg+1]-srcs[seg])/span
			}
		}
		if sy < 0 || sy > float64(h-1) {
			dst[Y*dstStride+X] = 255
			continue
		}
		y0 := int(sy)
		frac := sy - float64(y0)
		y1 := y0 + 1
		if y1 > h-1 {
			y1 = h - 1
			frac = 0
		}
		v0 := float64(pix[y0*stride+X])
		v1 := float64(pix[y1*stride+X])
		dst[Y*dstStride+X] = byte(v0*(1-frac) + v1*frac + 0.5)
	}
}

// medianFloat 返回中位数（不修改入参）。
func medianFloat(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	c := append([]float64(nil), v...)
	sort.Float64s(c)
	return c[len(c)/2]
}
