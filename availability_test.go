package main

import (
	"bytes"
	"fmt"
	"image"
	"testing"
)

// 前端「功能开关关闭时，组内参数不可用」的判定必须与后端真实行为一致：
// 这里逐项证明被界面置灰的参数在对应条件下确实不参与运算（改了也不改变一个像素）。
// 若哪天管线改了联动关系，这个测试会先失败，提示同步更新界面规则。

// framedPage 是四周留 60px 白边、中间规则文字块的模拟扫描页，
// 用于验证自动切边参数确实会改变裁切边界（noisePage 内容几乎铺满，不适合做对照）。
func framedPage() *image.Gray {
	const w, h = 240, 240
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for y := 70; y < 170; y += 16 {
		for x := 70; x < 170; x++ {
			for k := 0; k < 5; k++ {
				g.Pix[(y+k)*w+x] = 0
			}
		}
	}
	return g
}

func pageBytes(p PageResult) []byte {
	head := fmt.Sprintf("%dx%d/color=%t|", p.Width(), p.Height(), p.IsColor())
	if p.Color != nil {
		return append([]byte(head), p.Color.Pix...)
	}
	return append([]byte(head), p.Gray.Pix...)
}

func renderEqual(t *testing.T, base *Config, mutate func(*Config), page int, label string) {
	t.Helper()
	a := *base
	b := *base
	mutate(&b)
	a.Normalize()
	b.Normalize()
	// prepareImage 会原地复用紧凑灰度图，两次渲染必须各给一份独立输入，
	// 否则第二次拿到的是第一次处理过的像素，测出来的差异是假象。
	got := pageBytes(Render(&a, image.Image(noisePage()), page))
	want := pageBytes(Render(&b, image.Image(noisePage()), page))
	if !bytes.Equal(got, want) {
		t.Fatalf("%s：被判定为「不生效」的参数改变了输出像素", label)
	}
}

func inactiveConfig() Config {
	c := DefaultConfig()
	c.Normalize()
	// 关闭页面适配，避免尺寸变化掩盖/放大差异
	c.FitEnabled = false
	return c
}

func TestInactiveParametersDoNotAffectPixels(t *testing.T) {
	cases := []struct {
		name   string
		config func() Config
		page   int
		mutate func(*Config)
	}{
		{
			"2 色阶关闭 → 黑场/白场无效", func() Config { c := inactiveConfig(); c.LevelsEnabled = false; return c }, 3,
			func(c *Config) { c.BlackPoint, c.WhitePoint = 90, 170 },
		},
		{
			"3 二值化关闭 → 全部阈值参数无效", func() Config { c := inactiveConfig(); c.Binarize = false; return c }, 3,
			func(c *Config) {
				c.BinarizeMethod, c.BinarizeThresh = "fixed", 88
				c.AdaptiveWindow, c.AdaptiveBias, c.InkGuard, c.MaxInkRatio = 51, 30, true, 0.10
			},
		},
		{
			"3 Otsu → 固定阈值/局部窗口/偏置无效", func() Config {
				c := inactiveConfig()
				c.Binarize, c.BinarizeMethod = true, "otsu"
				return c
			}, 3,
			func(c *Config) { c.BinarizeThresh, c.AdaptiveWindow, c.AdaptiveBias = 200, 61, 25 },
		},
		{
			"3 Otsu + 封面保护关闭 → 最大墨迹比无效", func() Config {
				c := inactiveConfig()
				c.Binarize, c.BinarizeMethod, c.InkGuard = true, "otsu", false
				return c
			}, 3,
			func(c *Config) { c.MaxInkRatio = 0.08 },
		},
		{
			"3 固定阈值 → 自适应/封面保护参数无效", func() Config {
				c := inactiveConfig()
				c.Binarize, c.BinarizeMethod = true, "fixed"
				return c
			}, 3,
			func(c *Config) { c.AdaptiveWindow, c.AdaptiveBias, c.InkGuard, c.MaxInkRatio = 71, 22, true, 0.15 },
		},
		{
			"3 自适应 → 固定阈值/封面保护参数无效", func() Config {
				c := inactiveConfig()
				c.Binarize, c.BinarizeMethod = true, "adaptive"
				return c
			}, 3,
			func(c *Config) { c.BinarizeThresh, c.InkGuard, c.MaxInkRatio = 210, true, 0.15 },
		},
		{
			"5 加粗关闭 → 膨胀半径无效", func() Config { c := inactiveConfig(); c.BoldEnabled = false; return c }, 3,
			func(c *Config) { c.BoldRadius = 3 },
		},
		{
			"7 自动切边关闭 → 内容阈值/边距/最小像素无效", func() Config { c := inactiveConfig(); c.CropEnabled = false; return c }, 3,
			func(c *Config) { c.CropThreshold, c.CropPadding, c.CropMinPixels = 100, 40, 30 },
		},
		{
			"8 手动切边关闭 → 四边裁切量/单位/分组无效", func() Config { c := inactiveConfig(); c.ManualCropEnabled = false; return c }, 3,
			func(c *Config) {
				c.ManualCropAll = CropMargins{Left: 30, Top: 20, Right: 10, Bottom: 40}
				c.ManualCropUnit, c.ManualCropPageMode = "percent", "oddEven"
			},
		},
		{
			"9 页面适配关闭 → 宽/高无效", func() Config { return inactiveConfig() }, 3,
			func(c *Config) { c.TargetW, c.TargetH = 1404, 1872 },
		},
		{
			"6 纠偏关闭 → 全部纠偏参数无效", func() Config { c := inactiveConfig(); c.DeskewEnabled = false; return c }, 3,
			func(c *Config) {
				c.DeskewMode, c.DeskewMaxAngle, c.DeskewStep = "autoManual", 12, 1.5
				c.DeskewThreshold, c.DeskewPageMode = 100, "oddEven"
				c.DeskewAngle, c.DeskewAngleOdd, c.DeskewAngleEven = 3, -4, 5
				c.DeskewKeepSize, c.DeskewCover = true, true
			},
		},
		{
			"6 自动模式 → 手动角度与奇偶分组无效", func() Config {
				c := inactiveConfig()
				c.DeskewEnabled, c.DeskewMode = true, "auto"
				return c
			}, 3,
			func(c *Config) {
				c.DeskewAngle, c.DeskewAngleOdd, c.DeskewAngleEven = 4, -3, 2
				c.DeskewPageMode = "oddEven"
			},
		},
		{
			"6 手动模式 → 检测参数（范围/步长/墨迹阈值）无效", func() Config {
				c := inactiveConfig()
				c.DeskewEnabled, c.DeskewMode, c.DeskewAngle = true, "manual", 1.5
				return c
			}, 3,
			func(c *Config) { c.DeskewMaxAngle, c.DeskewStep, c.DeskewThreshold = 14, 1.8, 60 },
		},
		{
			"0 封面直通关闭 → 保持原尺寸/封面纠偏无效", func() Config { c := inactiveConfig(); c.CoverPassthrough = false; return c }, 0,
			func(c *Config) { c.CoverKeepOriginalSize, c.DeskewCover = true, true },
		},
		{
			"封面直通页 → 1~8 步全部参数对本页无效", func() Config {
				c := inactiveConfig()
				c.CoverPassthrough, c.CoverPageCount = true, 2
				return c
			}, 0,
			func(c *Config) {
				c.Gamma, c.LevelsEnabled, c.Darken = 2.2, true, 0.8
				c.Binarize, c.BoldEnabled, c.BoldRadius = true, true, 3
				c.CropEnabled, c.CropThreshold = true, 200
				c.ManualCropEnabled = true
				c.ManualCropAll = CropMargins{Left: 12, Top: 9, Right: 8, Bottom: 7}
				c.DeskewEnabled, c.DeskewMode, c.DeskewAngle = true, "manual", 3
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := tc.config()
			renderEqual(t, &base, tc.mutate, tc.page, tc.name)
		})
	}
}

// 对照组：证明上面的测试不是在"两边都没变"上空转 —— 打开开关后同一参数必须改变输出。
func TestActiveParametersDoAffectPixels(t *testing.T) {
	check := func(label string, a, b Config) {
		t.Helper()
		a.Normalize()
		b.Normalize()
		p1 := pageBytes(Render(&a, image.Image(noisePage()), 3))
		p2 := pageBytes(Render(&b, image.Image(noisePage()), 3))
		if bytes.Equal(p1, p2) {
			t.Fatalf("%s：打开开关后参数仍未改变输出，对照组失效", label)
		}
	}

	a, b := inactiveConfig(), inactiveConfig()
	b.Gamma = 2.0
	check("1 伽马", a, b)

	a, b = inactiveConfig(), inactiveConfig()
	a.BoldEnabled, b.BoldEnabled, b.BoldRadius = true, true, 3
	check("5 加粗半径", a, b)

	// 7 用带白边的页面单独验证：padding 24 → 0 一定改变裁切结果。
	a, b = inactiveConfig(), inactiveConfig()
	a.CropEnabled, b.CropEnabled, b.CropPadding = true, true, 0
	c1 := pageBytes(Render(&a, image.Image(framedPage()), 3))
	c2 := pageBytes(Render(&b, image.Image(framedPage()), 3))
	if bytes.Equal(c1, c2) {
		t.Fatal("7 自动切边保留边距：打开开关后参数仍未改变输出，对照组失效")
	}

	a, b = inactiveConfig(), inactiveConfig()
	a.FitEnabled, b.FitEnabled, b.TargetW, b.TargetH = true, true, 300, 300
	check("9 目标画布", a, b)

	a, b = inactiveConfig(), inactiveConfig()
	a.DeskewEnabled, a.DeskewMode, a.DeskewAngle = true, "manual", 0
	b.DeskewEnabled, b.DeskewMode, b.DeskewAngle = true, "manual", 2
	check("6 手动角度", a, b)
}
