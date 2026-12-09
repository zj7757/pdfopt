package main

import (
	"image"
	"testing"
)

// reflowTestConfig 构造一个把规则文字页重排到小画布的配置。
// 目标页很小（200×260），源页 900×1200 有大量文字行，必然需要分页。
func reflowTestConfig() *Config {
	c := DefaultConfig()
	c.Normalize()
	c.ReflowEnabled = true
	c.ReflowSourceColumns = 1
	c.ReflowTargetColumns = 1
	c.ReflowMode = "paginate"
	c.ReflowBreakMode = "char"
	c.ReflowThreshold = 180
	c.ReflowMarginX = 12
	c.ReflowMarginY = 12
	c.ReflowLineGap = 4
	c.ReflowWordGap = 2
	c.ReflowColumnGap = 8
	c.ReflowMinLineHeight = 4
	c.ReflowScale = 1.0
	c.ReflowMaxPages = 20
	c.ReflowKeepFigures = true
	c.TargetW, c.TargetH = 200, 260
	c.FitEnabled = false
	// 重排本身输出纯黑白，关闭会引入灰度的节点，保证断言稳定
	c.Gamma = 1
	c.LevelsEnabled = false
	c.Darken = 0
	c.Binarize = true
	c.BinarizeMethod = "fixed"
	c.BinarizeThresh = 128
	c.Despeckle = 0
	c.BoldEnabled = false
	c.CropEnabled = false
	c.ManualCropEnabled = false
	c.DeskewEnabled = false
	return &c
}

// 默认关闭重排时，输出只有 1 页且尺寸就是源页（未做适配）。
func TestReflowDisabledKeepsSinglePage(t *testing.T) {
	c := reflowTestConfig()
	c.ReflowEnabled = false
	src := image.Image(textPage())
	pages := RenderPages(c, src, 0)
	if len(pages) != 1 {
		t.Fatalf("重排关闭时应只有 1 页，得到 %d", len(pages))
	}
	if pages[0].Reflow.Applied {
		t.Fatal("重排关闭但 Reflow.Applied 为真")
	}
	if pages[0].Width() != 900 || pages[0].Height() != 1200 {
		t.Fatalf("重排关闭时尺寸被改变: %dx%d", pages[0].Width(), pages[0].Height())
	}
}

// 开启重排后，一个源页拆成多页；每页尺寸等于目标画布，且输出为纯黑白。
func TestReflowPaginatesToMultiplePages(t *testing.T) {
	c := reflowTestConfig()
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) < 2 {
		t.Fatalf("分页重排应产生至少 2 页，得到 %d", len(pages))
	}
	if !pages[0].Reflow.Applied {
		t.Fatal("重排已开启但首页 Reflow.Applied 为假")
	}
	if pages[0].Reflow.Pages != len(pages) {
		t.Fatalf("ReflowInfo.Pages=%d 与实际 %d 不符", pages[0].Reflow.Pages, len(pages))
	}
	for i, p := range pages {
		if p.Width() != c.TargetW || p.Height() != c.TargetH {
			t.Fatalf("第 %d 页尺寸 %dx%d，期望 %dx%d", i+1, p.Width(), p.Height(), c.TargetW, c.TargetH)
		}
		assertBinary(t, p.Gray, "重排输出页")
		if countBlack(p.Gray) == 0 {
			t.Fatalf("第 %d 页全白，重排丢失了所有内容", i+1)
		}
	}
}

// ReflowMaxPages 限制单个源页的最大输出页数。
func TestReflowMaxPagesCap(t *testing.T) {
	c := reflowTestConfig()
	c.ReflowMaxPages = 3
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) != 3 {
		t.Fatalf("最多页数限制为 3，实际 %d", len(pages))
	}
	if !pages[0].Reflow.Truncated {
		t.Fatal("页数被截断但 Truncated 为假")
	}
}

// fit 模式把内容压到 1 页。
func TestReflowFitModeSinglePage(t *testing.T) {
	c := reflowTestConfig()
	c.ReflowMode = "fit"
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) != 1 {
		t.Fatalf("整页缩放模式应只输出 1 页，得到 %d", len(pages))
	}
	if pages[0].Reflow.Scale <= 0 || pages[0].Reflow.Scale > 1 {
		t.Fatalf("fit 模式缩放系数异常: %f", pages[0].Reflow.Scale)
	}
	assertBinary(t, pages[0].Gray, "fit 重排输出")
}

// 双栏输出目标时，片段排进两列，仍保持画布尺寸。
func TestReflowTwoOutputColumns(t *testing.T) {
	c := reflowTestConfig()
	c.ReflowTargetColumns = 2
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) == 0 {
		t.Fatal("双栏重排无输出")
	}
	if pages[0].Reflow.OutputColumns != 2 {
		t.Fatalf("OutputColumns 应为 2，得到 %d", pages[0].Reflow.OutputColumns)
	}
	if pages[0].Width() != c.TargetW {
		t.Fatalf("双栏输出宽度 %d，期望 %d", pages[0].Width(), c.TargetW)
	}
}

// 重排多页时，预览子页与导出 PDF 内嵌像素逐页一致（所见即所得）。
func TestReflowMultiPagePreviewExportConsistent(t *testing.T) {
	c := reflowTestConfig()
	c.JPEGQuality = 100
	src := image.Image(textPage())
	pages := RenderPages(c, src, 0)
	if len(pages) < 2 {
		t.Fatalf("需要至少 2 页来验证，得到 %d", len(pages))
	}
	for sub := range pages {
		same, detail, err := verifyConsistencyAt(src, c, 0, sub)
		if err != nil {
			t.Fatalf("子页 %d 自检出错: %v", sub, err)
		}
		if !same {
			t.Fatalf("子页 %d 预览与导出不一致: %s", sub, detail)
		}
	}
}

// 节点顺序：重排在页面适配之前 vs 之后，输出应不同（顺序真的生效）。
func TestReflowOrderRelativeToFit(t *testing.T) {
	c := reflowTestConfig()
	c.FitEnabled = true // 打开适配，让"重排→适配"与"适配→重排"产生差别
	before := RenderPages(c, image.Image(textPage()), 0)

	// 把 fit 移到 reflow 之前
	d := *c
	d.Pipeline = append([]string(nil), c.Pipeline...)
	fi, ri := -1, -1
	for i, id := range d.Pipeline {
		if id == NodeFit {
			fi = i
		}
		if id == NodeReflow {
			ri = i
		}
	}
	if fi < 0 || ri < 0 {
		t.Fatal("配置中缺少 fit 或 reflow 节点")
	}
	d.Pipeline[fi], d.Pipeline[ri] = d.Pipeline[ri], d.Pipeline[fi]
	d.normalizePipeline()
	after := RenderPages(&d, image.Image(textPage()), 0)

	if len(before) == 0 || len(after) == 0 {
		t.Fatal("调换顺序后输出为空")
	}
	// 尺寸或页数任一不同，即证明顺序生效
	same := len(before) == len(after) &&
		before[0].Width() == after[0].Width() && before[0].Height() == after[0].Height()
	if same {
		t.Fatal("把页面适配移到重排之前后输出没有变化，节点顺序未生效")
	}
}
