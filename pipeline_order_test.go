package main

import (
	"bytes"
	"image"
	"testing"
)

// noisePage 生成带确定性中间调噪点的模拟扫描页：白底 255、文字黑块 0、
// 随机散布的 120 灰噪点。中值滤波会明显改变它的直方图，因此 Otsu 阈值在
// 「去噪前 / 去噪后」不同 —— 这正是观测第 3/4 步先后顺序的抓手。
func noisePage() *image.Gray {
	const w, h = 240, 240
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for y0 := 20; y0 < h-20; y0 += 24 {
		for x0 := 20; x0 < w-20; x0 += 18 {
			for yy := y0; yy < y0+7; yy++ {
				for xx := x0; xx < x0+11; xx++ {
					g.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	seed := uint32(20261113)
	next := func() uint32 {
		seed = seed*1664525 + 1013904223
		return seed
	}
	for i := 0; i < 2600; i++ {
		x, y := int(next()>>16)%w, int(next()>>16)%h
		if g.Pix[y*w+x] == 255 {
			g.Pix[y*w+x] = 120
		}
	}
	return g
}

// orderRef 按指定顺序手工复现第 3/4 步，用来逐字节核对 prepareImage 的真实顺序。
// 测试里把伽马、色阶、加黑、加粗全部关闭，因此 prepareImage 只剩这两步。
// binarizeFirst=true 对应现行顺序（3 二值化 → 4 去噪）；false 为对调前的顺序。
func orderRef(cfg *Config, src image.Image, binarizeFirst bool) *image.Gray {
	g := toGray(src)
	w, h, stride := g.Bounds().Dx(), g.Bounds().Dy(), g.Stride
	pix := g.Pix
	binarize := func() {
		switch cfg.BinarizeMethod {
		case "fixed":
			binarizeFixed(pix, w, h, stride, byte(cfg.BinarizeThresh))
		case "adaptive":
			binarizeAdaptive(pix, w, h, stride, cfg.AdaptiveWindow, cfg.AdaptiveBias)
		default:
			t := otsuThresholdWithGuard(pix, w, h, stride, cfg.InkGuard, cfg.MaxInkRatio)
			binarizeFixed(pix, w, h, stride, t)
		}
	}
	despeckle := func() {
		if cfg.Despeckle > 0 {
			pix = medianFilter(pix, w, h, stride, cfg.Despeckle)
			stride = w
		}
	}
	if binarizeFirst {
		if cfg.Binarize {
			binarize()
		}
		despeckle()
	} else {
		despeckle()
		if cfg.Binarize {
			binarize()
		}
	}
	return &image.Gray{Pix: pix, Stride: stride, Rect: image.Rect(0, 0, w, h)}
}

func orderConfig() *Config {
	c := DefaultConfig()
	c.Normalize()
	c.Gamma = 1
	c.LevelsEnabled = false
	c.Darken = 0
	c.BoldEnabled = false
	c.Binarize = true
	c.BinarizeMethod = "otsu"
	c.InkGuard = false
	c.Despeckle = 1
	return &c
}

func assertBinary(t *testing.T, g *image.Gray, label string) {
	t.Helper()
	n := g.Bounds().Dx() * g.Bounds().Dy()
	for i := 0; i < n; i++ {
		if v := g.Pix[i]; v != 0 && v != 255 {
			t.Fatalf("%s 出现非二值灰度 %d（位置 %d）", label, v, i)
		}
	}
}

func countBlack(g *image.Gray) int {
	n := 0
	for y := 0; y < g.Bounds().Dy(); y++ {
		for x := 0; x < g.Bounds().Dx(); x++ {
			if g.Pix[y*g.Stride+x] < 128 {
				n++
			}
		}
	}
	return n
}

// 第 3 步二值化 → 第 4 步去噪。
// 注意：中值滤波与「固定/全局阈值化」在数学上可交换
// (median(T(p)) == T(median(p)))，所以不能靠"输出像素与旧顺序不同"来判定顺序；
// 这里把 prepareImage 的输出与手工按新顺序计算的参考逐字节比对，
// 三种阈值方法都覆盖，并验证输出仍是纯黑白、去噪确实生效。
func TestDespeckleRunsAfterBinarize(t *testing.T) {
	src := toRGBAImage(noisePage())
	for _, method := range []string{"otsu", "fixed", "adaptive"} {
		cfg := orderConfig()
		cfg.BinarizeMethod = method
		cfg.BinarizeThresh = 128
		cfg.AdaptiveWindow = 15
		cfg.AdaptiveBias = 8
		cfg.Despeckle = 1

		got := prepareImage(cfg, src)
		assertBinary(t, got, method+" + 去噪")
		if !bytes.Equal(got.Pix, orderRef(cfg, src, true).Pix) {
			t.Fatalf("%s：管线输出与「先二值化、后去噪」的参考结果不一致", method)
		}
	}

	// 关闭去噪时，两种顺序的参考与真实管线三者完全一致（无回归）。
	cfg := orderConfig()
	cfg.Despeckle = 0
	plain := prepareImage(cfg, src)
	if !bytes.Equal(plain.Pix, orderRef(cfg, src, true).Pix) ||
		!bytes.Equal(plain.Pix, orderRef(cfg, src, false).Pix) {
		t.Fatal("关闭去噪后管线与参考不一致")
	}

	// 去噪确实生效：孤立噪点被抹掉，黑像素应少于不去噪。
	cfg.BinarizeMethod = "fixed"
	cfg.BinarizeThresh = 128
	cfg.Despeckle = 1
	cleaned := prepareImage(cfg, src)
	noDsp := *cfg
	noDsp.Despeckle = 0
	plainFixed := prepareImage(&noDsp, src)
	if countBlack(cleaned) >= countBlack(plainFixed) {
		t.Fatalf("去噪未生效：去噪后 %d，未去噪 %d", countBlack(cleaned), countBlack(plainFixed))
	}
	t.Logf("去噪后黑像素 %d < 未去噪 %d", countBlack(cleaned), countBlack(plainFixed))
}

// 未开启二值化时，去噪仍作用于 256 级灰度图（允许出现中间灰度）。
func TestDespeckleWithoutBinarizeKeepsGrayscale(t *testing.T) {
	src := toRGBAImage(noisePage())
	cfg := orderConfig()
	cfg.Binarize = false
	cfg.Despeckle = 1
	g := prepareImage(cfg, src)
	mid := 0
	for i, v := range g.Pix {
		if i >= g.Bounds().Dx()*g.Bounds().Dy() {
			break
		}
		if v != 0 && v != 255 {
			mid++
		}
	}
	if mid == 0 {
		t.Fatal("灰度模式下不应被强制二值化")
	}
	t.Logf("灰度模式中间调像素 %d 个", mid)
}
