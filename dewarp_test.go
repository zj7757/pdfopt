package main

import (
	"bytes"
	"image"
	"math"
	"testing"
)

// 抗卷曲测试的核心思路：先造一张「已知弯曲量」的模拟扫描页，
// 再用独立的度量（行投影锐度、行间空白行数、逐列质心偏移）判断是否被拉平。
// 度量不复用 dewarp.go 的内部函数，避免「自己验证自己」。

// curledPage 生成文字行呈弧形的模拟页。
//
//	bow    : 弧形幅度（px），中间上凸、两端下压
//	squish : 右侧纵向压缩比例（0 = 不压缩，0.25 = 右边缘压扁 25%），
//	         模拟书页靠近订口被压扁造成的行距不均
//
// 做法：先画 8 条水平文字行，再逐列把内容整体上下搬动并纵向缩放。
func curledPage(bow, squish float64) *image.Gray {
	const w, h = 600, 460
	src := image.NewGray(image.Rect(0, 0, w, h))
	for i := range src.Pix {
		src.Pix[i] = 255
	}
	const lines = 8
	for k := 0; k < lines; k++ {
		y0 := 44 + k*44
		for x := 40; x < w-40; x += 18 {
			for yy := y0; yy < y0+10; yy++ {
				for xx := x; xx < x+13; xx++ {
					src.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	if bow == 0 && squish == 0 {
		return src
	}
	out := image.NewGray(image.Rect(0, 0, w, h))
	for i := range out.Pix {
		out.Pix[i] = 255
	}
	cy := float64(h) / 2
	for x := 0; x < w; x++ {
		fx := float64(x) / float64(w-1)
		d := bow * math.Sin(math.Pi*fx) // 中间上凸
		scale := 1.0 - squish*fx        // 越靠右越压扁
		for y := 0; y < h; y++ {
			if src.Pix[y*w+x] >= 128 {
				continue
			}
			dy := (float64(y)-cy)*scale + cy - d
			ty := int(math.Round(dy))
			if ty < 0 || ty >= h {
				continue
			}
			out.Pix[ty*w+x] = 0
		}
	}
	return out
}

// taperedPage 生成行距逐行递减的模拟页（40 → 26px），模拟书页在上下方向
// 被不均匀压缩：越靠下的行越挤。用于验证「拉匀行距」这一步。
func taperedPage() *image.Gray {
	const w, h = 600, 460
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	y := 40.0
	for k := 0; k < 9; k++ {
		y0 := int(math.Round(y))
		for x := 40; x < w-40; x += 18 {
			for yy := y0; yy < y0+9; yy++ {
				for xx := x; xx < x+13; xx++ {
					if yy < h {
						g.Pix[yy*w+xx] = 0
					}
				}
			}
		}
		y += 40 - float64(k)*1.75
	}
	return g
}

// projStats 返回行投影的锐度与「完全空白的行数」。
// 行是直的且水平时，行间会出现大量零墨迹行、投影峰谷极锐利；
// 行是弯的时，每一行都会沾到一点墨，峰谷被抹平、空白行消失。
func projStats(g *image.Gray) (sharp float64, zeroRows int) {
	w, h, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	p := make([]int, h)
	for y := 0; y < h; y++ {
		row := g.Pix[y*stride : y*stride+w]
		for x := 0; x < w; x++ {
			if row[x] < 128 {
				p[y]++
			}
		}
		if p[y] == 0 {
			zeroRows++
		}
	}
	for y := 1; y < h; y++ {
		d := float64(p[y] - p[y-1])
		sharp += d * d
	}
	return sharp, zeroRows
}

// bandCenters 在指定列窗口内做行投影，返回各文字行的墨迹质心。
// 用于独立度量「某一区域的行距」与「某一行在该区域的垂直位置」。
func bandCenters(g *image.Gray, x0, x1 int) []float64 {
	w, h, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	if x1 > w {
		x1 = w
	}
	p := make([]int, h)
	for y := 0; y < h; y++ {
		row := g.Pix[y*stride : y*stride+w]
		n := 0
		for x := x0; x < x1; x++ {
			if row[x] < 128 {
				n++
			}
		}
		p[y] = n
	}
	minInk := max(1, (x1-x0)/12)
	var out []float64
	y := 0
	for y < h {
		for y < h && p[y] < minInk {
			y++
		}
		if y >= h {
			break
		}
		s := y
		e := y
		for e < h {
			if p[e] >= minInk {
				e++
				continue
			}
			j := e
			for j < h && p[j] < minInk {
				j++
			}
			if j-e <= 2 && j < h {
				e = j
				continue
			}
			break
		}
		if e-s >= 3 {
			sumW, sumY := 0.0, 0.0
			for yy := s; yy < e; yy++ {
				row := g.Pix[yy*stride : yy*stride+w]
				for x := x0; x < x1; x++ {
					if row[x] < 128 {
						v := 128.0 - float64(row[x])
						if v <= 0 {
							v = 1
						}
						sumW += v
						sumY += v * float64(yy)
					}
				}
			}
			if sumW > 0 {
				out = append(out, sumY/sumW)
			}
		}
		y = e
		if y == s {
			y++
		}
	}
	return out
}

// spacingCV 某一列窗口内的行距变异系数（独立于实现）。
func spacingCV(g *image.Gray, x0, x1 int) float64 {
	c := bandCenters(g, x0, x1)
	if len(c) < 3 {
		return 0
	}
	var diffs []float64
	for i := 1; i < len(c); i++ {
		diffs = append(diffs, c[i]-c[i-1])
	}
	mean := 0.0
	for _, d := range diffs {
		mean += d
	}
	mean /= float64(len(diffs))
	if mean < 1 {
		return 0
	}
	var s float64
	for _, d := range diffs {
		s += (d - mean) * (d - mean)
	}
	return math.Sqrt(s/float64(len(diffs))) / mean
}

// signedBowOf 用「中间窗口 vs 两端窗口」里同一行的垂直位置差估计弯曲。
// 负值 = 中间偏高（上凸），正值 = 中间偏低（下凸），绝对值就是弯曲幅度。
// 只比较两端是测不出对称弧的：正弦形弯曲在两端位移都是 0。
func signedBowOf(g *image.Gray) float64 {
	w := g.Bounds().Dx()
	win := w / 8
	left := bandCenters(g, 20, 20+win)
	mid := bandCenters(g, w/2-win/2, w/2+win/2)
	right := bandCenters(g, w-20-win, w-20)
	n := min(len(left), min(len(mid), len(right)))
	if n == 0 {
		return 0
	}
	sum := 0.0
	for i := 0; i < n; i++ {
		sum += mid[i] - (left[i]+right[i])/2
	}
	return sum / float64(n)
}

// bowOf 返回弯曲幅度（绝对值）。
func bowOf(g *image.Gray) float64 { return math.Abs(signedBowOf(g)) }

// pitchAt 返回某列窗口内的中位行距，用于比较页面不同区域的纵向压缩程度。
func pitchAt(g *image.Gray, x0, x1 int) float64 {
	c := bandCenters(g, x0, x1)
	if len(c) < 3 {
		return 0
	}
	d := make([]float64, 0, len(c)-1)
	for i := 1; i < len(c); i++ {
		d = append(d, c[i]-c[i-1])
	}
	return medianFloat(d)
}

func dewarpTestConfig() *Config {
	c := DefaultConfig()
	c.Normalize()
	c.DewarpEnabled = true
	c.DewarpStrength = 100
	c.DewarpSmooth = 0
	c.DewarpMaxShift = 0
	c.DewarpEqualize = true
	return &c
}

// 弯曲的文字行应被拉平：行投影变锐利、行间出现空白行、残余弯曲显著减小。
func TestDewarpStraightensCurvedLines(t *testing.T) {
	curved := curledPage(14, 0)
	before, zeroBefore := projStats(curved)
	bowBefore := bowOf(curved)

	cfg := dewarpTestConfig()
	out, info := dewarpGray(curved, cfg)
	if !info.Applied {
		t.Fatalf("弯曲页未触发抗卷曲：lines=%d bow=%.1f", info.Lines, info.BowPx)
	}
	if info.Lines < 6 {
		t.Fatalf("应识别到约 8 行文字，实际 %d 行", info.Lines)
	}
	if out.Bounds().Dx() != curved.Bounds().Dx() || out.Bounds().Dy() != curved.Bounds().Dy() {
		t.Fatalf("抗卷曲不应改变页面尺寸：%v → %v", curved.Bounds().Size(), out.Bounds().Size())
	}
	after, zeroAfter := projStats(out)
	bowAfter := bowOf(out)
	if bowAfter >= bowBefore*0.4 {
		t.Fatalf("残余弯曲未明显减小：%.1f → %.1f px", bowBefore, bowAfter)
	}
	if after <= before {
		t.Fatalf("行投影锐度未提升：%.0f → %.0f", before, after)
	}
	if zeroAfter <= zeroBefore {
		t.Fatalf("行间空白行数未增加：%d → %d", zeroBefore, zeroAfter)
	}
	t.Logf("弯曲 %.1f→%.1fpx，锐度 %.0f→%.0f，空白行 %d→%d，识别 %d 行 / 最大位移 %dpx",
		bowBefore, bowAfter, before, after, zeroBefore, zeroAfter, info.Lines, info.MaxShift)
}

// 关闭时必须是逐像素不变（不做无谓重采样）。
func TestDewarpDisabledIsIdentity(t *testing.T) {
	curved := curledPage(12, 0)
	c := dewarpTestConfig()
	c.DewarpEnabled = false
	out, info := dewarpGray(curved, c)
	if out != curved {
		t.Fatal("关闭抗卷曲时不应生成新图")
	}
	if info.Applied {
		t.Fatal("关闭时 Applied 应为 false")
	}
	if !bytes.Equal(out.Pix, curved.Pix) {
		t.Fatal("关闭时像素被改动")
	}
}

// 强度 0 = 不校正；100 与 200 输出必须不同，且 200 是过校正（残余弯曲反向或更小）。
func TestParamDewarpStrength(t *testing.T) {
	curved := curledPage(14, 0)
	zero := dewarpTestConfig()
	zero.DewarpStrength = 0
	if out, info := dewarpGray(curved, zero); info.Applied || out != curved {
		t.Fatal("强度 0 时不应重采样")
	}

	base := dewarpTestConfig()
	a, _ := dewarpGray(curved, base)
	over := dewarpTestConfig()
	over.DewarpStrength = 200
	b, infoB := dewarpGray(curved, over)
	if bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("强度 100→200 输出未变化")
	}
	signA, signB := signedBowOf(a), signedBowOf(b)
	if signA*signB >= 0 {
		t.Fatalf("200%% 应过校正到反向弯曲，实际 %.1f → %.1f", signA, signB)
	}
	if math.Abs(signB) < math.Abs(signA) {
		t.Fatalf("200%% 的反向弯曲应不小于 100%% 的残余量：%.1f vs %.1f", signB, signA)
	}
	if infoB.MaxShift <= 0 {
		t.Fatal("强度 200 时最大位移应大于 0")
	}
}

// 平滑半径改变曲线跟随程度，输出必须随之变化。
func TestParamDewarpSmooth(t *testing.T) {
	curved := curledPage(14, 0)
	narrow := dewarpTestConfig()
	narrow.DewarpSmooth = 2
	a, _ := dewarpGray(curved, narrow)
	wide := dewarpTestConfig()
	wide.DewarpSmooth = 160
	b, _ := dewarpGray(curved, wide)
	if bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("平滑半径 2→160 输出未变化")
	}
}

// 最大位移必须真的成为上限：设成 3px 时实际位移不得超过 3px。
func TestParamDewarpMaxShift(t *testing.T) {
	curved := curledPage(20, 0)
	c := dewarpTestConfig()
	c.DewarpMaxShift = 3
	out, info := dewarpGray(curved, c)
	if !info.Applied {
		t.Fatal("位移被限制后仍应有位移")
	}
	if info.MaxShift > 3 {
		t.Fatalf("最大位移限制为 3px，实际 %dpx", info.MaxShift)
	}
	// 限制后残余弯曲应比完全不限制时更大
	free := dewarpTestConfig()
	freeOut, _ := dewarpGray(curved, free)
	if bowOf(out) <= bowOf(freeOut)+0.5 {
		t.Fatalf("位移受限后残余弯曲应更大：受限 %.1f vs 自由 %.1f", bowOf(out), bowOf(freeOut))
	}
}

// 行距归一：行距逐行递减的页面，打开后上下两端的行距应趋于一致。
// 只做拉平（关闭归一）时，映射逐行跟着原位置走，行距差异会被保留下来。
func TestParamDewarpEqualize(t *testing.T) {
	tapered := taperedPage()
	w := tapered.Bounds().Dx()
	// 上下两个窗口里的行距比：>1 表示越往下越挤
	ratio := func(g *image.Gray) float64 {
		c := bandCenters(g, 20, w-20)
		if len(c) < 5 {
			return 0
		}
		top := c[1] - c[0]
		bot := c[len(c)-1] - c[len(c)-2]
		if top <= 0 {
			return 0
		}
		return bot / top
	}
	ratioBefore := ratio(tapered)
	if ratioBefore > 0.95 {
		t.Fatalf("样本页下方行距应更挤，实际比值 %.3f", ratioBefore)
	}

	on := dewarpTestConfig()
	on.DewarpEqualize = true
	a, infoA := dewarpGray(tapered, on)
	if !infoA.Equalized {
		t.Fatal("打开行距归一时 Equalized 应为 true")
	}
	off := dewarpTestConfig()
	off.DewarpEqualize = false
	b, infoB := dewarpGray(tapered, off)
	if infoB.Equalized {
		t.Fatal("关闭行距归一时 Equalized 应为 false")
	}
	if bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("行距归一开关未影响输出")
	}
	ratioOn, ratioOff := ratio(a), ratio(b)
	if math.Abs(ratioOn-1) >= math.Abs(ratioBefore-1) {
		t.Fatalf("行距归一后上下行距应更接近：归一 %.3f，归一前 %.3f", ratioOn, ratioBefore)
	}
	if math.Abs(ratioOn-1) >= math.Abs(ratioOff-1) {
		t.Fatalf("归一后的行距应比不归一时更均匀：归一 %.3f vs 不归一 %.3f", ratioOn, ratioOff)
	}
	t.Logf("上下行距比 %.3f → 归一 %.3f / 不归一 %.3f", ratioBefore, ratioOn, ratioOff)
}

// 文字行太少时无法判断「弯曲」还是「倾斜」，应拒绝建模。
func TestDewarpNeedsEnoughLines(t *testing.T) {
	const w, h = 400, 300
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for k := 0; k < 2; k++ {
		y0 := 100 + k*60
		for x := 60; x < w-60; x += 18 {
			for yy := y0; yy < y0+10; yy++ {
				for xx := x; xx < x+13; xx++ {
					g.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	out, info := dewarpGray(g, dewarpTestConfig())
	if info.Applied {
		t.Fatalf("只有 2 行文字时不应抗卷曲（lines=%d）", info.Lines)
	}
	if out != g {
		t.Fatal("拒绝建模时应原样返回")
	}
}

// 同输入必须得到同输出（无随机数、无时间依赖）。
func TestDewarpDeterministic(t *testing.T) {
	curved := curledPage(16, 0.15)
	c := dewarpTestConfig()
	a, ia := dewarpGray(curved, c)
	b, ib := dewarpGray(curved, c)
	if !bytes.Equal(a.Pix, b.Pix) {
		t.Fatal("两次抗卷曲结果不一致")
	}
	if ia != ib {
		t.Fatalf("两次执行信息不一致：%+v vs %+v", ia, ib)
	}
}

// 已拉平的页面不应被再次重采样（避免每页白丢一次插值）。
func TestDewarpSkipsStraightPage(t *testing.T) {
	straight := curledPage(0, 0)
	out, info := dewarpGray(straight, dewarpTestConfig())
	if info.Applied {
		t.Fatalf("直线页不应抗卷曲（bow=%.1f, cv=%.3f）", info.BowPx, info.SpacingCV)
	}
	if out != straight {
		t.Fatal("直线页应原样返回")
	}
}

// 二值模式下重采样产生的灰边必须被压回纯黑白。
func TestDewarpKeepsBinaryOutput(t *testing.T) {
	curved := curledPage(14, 0)
	c := dewarpTestConfig()
	c.Binarize = true
	c.BinarizeMethod = "fixed"
	c.BinarizeThresh = 128
	out, info := dewarpGray(curved, c)
	if !info.Applied {
		t.Fatal("弯曲页未触发抗卷曲")
	}
	assertBinary(t, out, "抗卷曲 + 二值化")
}

// 走完整管线：抗卷曲在纠偏之前，且信息能随 PageResult 返回。
func TestDewarpInPipeline(t *testing.T) {
	curved := curledPage(14, 0)
	c := dewarpTestConfig()
	c.CropEnabled = false
	c.FitEnabled = false
	res := Render(c, curved, 1)
	if !res.Dewarp.Applied {
		t.Fatal("管线中抗卷曲未生效")
	}
	if res.Dewarp.Lines < 6 {
		t.Fatalf("管线中识别行数异常：%d", res.Dewarp.Lines)
	}
	if res.Deskew.Applied {
		t.Fatal("纠偏默认关闭，不应旋转")
	}
	// 关闭抗卷曲后输出必须变化，证明节点确实在管线里起作用
	c2 := *c
	c2.DewarpEnabled = false
	if bytes.Equal(res.Gray.Pix, Render(&c2, curved, 1).Gray.Pix) {
		t.Fatal("开关抗卷曲后管线输出未变化")
	}
}

// TestGeometryStepsOrder 几何校正节点内部两段的先后：
// 默认必须先抗卷曲再纠偏（行弯着会把投影峰抹平、让检测角偏小），
// 非法值回落到默认，不认识的字符串不能被静默接受。
func TestGeometryStepsOrder(t *testing.T) {
	c := DefaultConfig()
	c.Normalize()
	if c.GeometryOrder != "dewarpFirst" {
		t.Fatalf("默认内部顺序应为 dewarpFirst，得到 %q", c.GeometryOrder)
	}
	if got := c.geometrySteps(); got != [2]string{GeoStepDewarp, GeoStepDeskew} {
		t.Fatalf("默认执行顺序错误: %v", got)
	}
	c.GeometryOrder = "deskewFirst"
	if got := c.geometrySteps(); got != [2]string{GeoStepDeskew, GeoStepDewarp} {
		t.Fatalf("反序执行顺序错误: %v", got)
	}
	c.GeometryOrder = "bogus"
	c.Normalize()
	if c.GeometryOrder != "dewarpFirst" {
		t.Fatalf("非法内部顺序未回落: %q", c.GeometryOrder)
	}
}

// TestGeometryOrderAffectsPixels 内部顺序必须真的改变像素结果。
// 用固定手动角度，避免自动检测把差异掩盖掉。
func TestGeometryOrderAffectsPixels(t *testing.T) {
	mk := func(order string) *Config {
		c := dewarpTestConfig()
		c.CropEnabled, c.FitEnabled = false, false
		c.DeskewEnabled = true
		c.DeskewMode = "manual"
		c.DeskewAngle = 2
		c.DeskewKeepSize = true
		c.GeometryOrder = order
		c.Normalize()
		return c
	}
	src := curledPage(14, 0)
	a := Render(mk("dewarpFirst"), src, 1)
	b := Render(mk("deskewFirst"), src, 1)
	if bytes.Equal(a.Gray.Pix, b.Gray.Pix) {
		t.Fatal("几何校正内部顺序未生效：两种顺序输出完全相同")
	}
}
