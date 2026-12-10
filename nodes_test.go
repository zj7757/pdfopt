package main

import (
	"bytes"
	"image"
	"reflect"
	"testing"
)

// 节点化的核心保证：
//  1. 默认顺序与旧版逐像素一致；
//  2. Normalize 能容忍残缺/重复/非法顺序；
//  3. 顺序真的会改变输出，且预览(Process/Render)与导出(verify)仍一致；
//  4. 封面直通只允许纠偏与适配两个节点，其余参数无论怎么排都不生效。

func TestDefaultPipeline(t *testing.T) {
	c := DefaultConfig()
	c.Normalize()
	if !reflect.DeepEqual(c.Pipeline, DefaultPipeline()) {
		t.Fatalf("默认配置顺序与节点定义不一致: %v vs %v", c.Pipeline, DefaultPipeline())
	}
	if len(c.Pipeline) != len(nodeInfos) {
		t.Fatalf("节点数量不一致: pipeline=%d, meta=%d", len(c.Pipeline), len(nodeInfos))
	}
	if c.Pipeline[len(c.Pipeline)-1] != NodeEncode {
		t.Fatal("encode 必须是最后一个节点")
	}
}

func TestNormalizePipeline(t *testing.T) {
	full := DefaultPipeline()
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"旧配置缺省", nil, full},
		{"未知与重复项剔除", []string{NodeBinarize, "typo", NodeBinarize, NodeGamma},
			[]string{NodeBinarize, NodeGamma, NodeLevels, NodeDespeckle, NodeBold,
				NodeGeometry, NodeAutoCrop, NodeManualCrop, NodeReflow, NodeFit, NodeEncode}},
		{"缺失节点按默认顺序补齐", []string{NodeFit, NodeGamma},
			[]string{NodeFit, NodeGamma, NodeLevels, NodeBinarize, NodeDespeckle,
				NodeBold, NodeGeometry, NodeAutoCrop, NodeManualCrop, NodeReflow, NodeEncode}},
		{"encode 强制末尾", []string{NodeEncode, NodeLevels, NodeGamma},
			[]string{NodeLevels, NodeGamma, NodeBinarize, NodeDespeckle, NodeBold,
				NodeGeometry, NodeAutoCrop, NodeManualCrop, NodeReflow, NodeFit, NodeEncode}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Pipeline: append([]string(nil), tc.in...)}
			c.Normalize()
			if !reflect.DeepEqual(c.Pipeline, tc.want) {
				t.Fatalf("顺序清洗结果错误\n得到 %v\n期望 %v", c.Pipeline, tc.want)
			}
		})
	}
}

// TestLegacyPipelineMigration 旧配置把抗卷曲与纠偏存成两个独立节点，
// 合并后必须折叠成一个 geometry 节点，且位置取先出现的那个（抗卷曲在前）。
// 否则 normalizePipeline 会把它们当未知 ID 丢弃，等于静默关掉两个功能。
func TestLegacyPipelineMigration(t *testing.T) {
	c := Config{Pipeline: []string{
		NodeGamma, NodeLevels, NodeBinarize, NodeDespeckle, NodeBold,
		"dewarp", "deskew", NodeAutoCrop, NodeManualCrop, NodeReflow, NodeFit, NodeEncode,
	}}
	c.Normalize()
	if !reflect.DeepEqual(c.Pipeline, DefaultPipeline()) {
		t.Fatalf("旧配置未正确迁移到 geometry 节点: %v", c.Pipeline)
	}
	// 只出现其中一个旧 ID 时也要落到 geometry 上
	c = Config{Pipeline: []string{NodeGamma, "deskew"}}
	c.Normalize()
	if c.Pipeline[1] != NodeGeometry {
		t.Fatalf("单独的 deskew 未迁移: %v", c.Pipeline)
	}
	if n := len(c.Pipeline); n != len(DefaultPipeline()) {
		t.Fatalf("迁移后节点数应为 %d，得到 %d", len(DefaultPipeline()), n)
	}
}

// orderTestConfig 关闭所有几何变化，只保留伽马 + 固定阈值二值化，
// 这样「二值化在伽马之前/之后」必然产生不同的黑白归属。
func orderTestConfig() *Config {
	c := DefaultConfig()
	c.Normalize()
	c.Gamma = 1.6
	c.LevelsEnabled = false
	c.Darken = 0
	c.Binarize = true
	c.BinarizeMethod = "fixed"
	c.BinarizeThresh = 128
	c.Despeckle = 0
	c.BoldEnabled = false
	c.CropEnabled = false
	c.ManualCropEnabled = false
	c.FitEnabled = false
	c.DeskewEnabled = false
	return &c
}

func withFirstBinarize(c *Config) *Config {
	b := *c
	b.Pipeline = append([]string{NodeBinarize}, c.Pipeline...)
	b.normalizePipeline()
	return &b
}

func TestPipelineOrderAffectsPixels(t *testing.T) {
	a := orderTestConfig()
	b := withFirstBinarize(a)
	src := image.Image(noisePage())
	pa := pageBytes(Render(a, src, 3))
	pb := pageBytes(Render(b, src, 3))
	if bytes.Equal(pa, pb) {
		t.Fatal("把二值化拖到伽马之前后输出没有变化，节点顺序未生效")
	}
	// Process 与 Render 必须走同一条节点执行器
	if !bytes.Equal(pageBytes(PageResult{Gray: Process(a, src, 3)}), pa) {
		t.Fatal("Process 与 Render 的默认顺序结果不一致")
	}
	if !bytes.Equal(pageBytes(PageResult{Gray: Process(b, src, 3)}), pb) {
		t.Fatal("Process 与 Render 的自定义顺序结果不一致")
	}
	t.Logf("默认顺序黑像素 %d，二值化前置 %d", countBlack(Process(a, src, 3)), countBlack(Process(b, src, 3)))
}

func TestStopBeforeUsesRealIntermediateImage(t *testing.T) {
	c := orderTestConfig()
	src := image.Image(noisePage())
	mid := runGrayNodes(c, src, 3, NodeBinarize).Gray
	want := applyGamma(toGray(src), c.Gamma) // 色阶/加黑已关闭，只有伽马生效
	if !bytes.Equal(mid.Pix, want.Pix) {
		t.Fatal("stopBefore 得到的中间图像与节点顺序不一致")
	}
	// 二值化节点之后的图像必须是纯黑白
	after := runGrayNodes(c, src, 3, NodeDespeckle).Gray
	assertBinary(t, after, "二值化节点之后")
}

func TestReorderedPipelineStaysConsistent(t *testing.T) {
	for _, cfg := range []*Config{orderTestConfig(), withFirstBinarize(orderTestConfig())} {
		cfg.JPEGQuality = 100
		same, detail, err := verifyConsistency(image.Image(noisePage()), cfg, 3)
		if err != nil {
			t.Fatal(err)
		}
		if !same {
			t.Fatalf("自定义顺序下预览与导出不一致: %s", detail)
		}
	}
}

func TestCoverPipelineOnlyRunsDeskewAndFit(t *testing.T) {
	c := orderTestConfig()
	c.CoverPassthrough, c.CoverPageCount = true, 1
	c.FitEnabled, c.TargetW, c.TargetH = true, 300, 400
	src := image.Image(toRGBAImage(noisePage()))
	base := pageBytes(Render(c, src, 0))

	b := *c
	b.Gamma, b.LevelsEnabled, b.Darken = 2.4, true, 0.8
	b.Binarize, b.BoldEnabled, b.BoldRadius = true, true, 3
	b.CropEnabled, b.ManualCropEnabled = true, true
	b.ManualCropAll = CropMargins{Left: 20, Top: 20, Right: 20, Bottom: 20}
	if !bytes.Equal(pageBytes(Render(&b, src, 0)), base) {
		t.Fatal("封面直通页被增强/切边节点影响")
	}

	// 页面适配节点仍按 Pipeline 生效
	d := *c
	d.TargetW, d.TargetH = 240, 320
	if bytes.Equal(pageBytes(Render(&d, src, 0)), base) {
		t.Fatal("封面直通页忽略了页面适配节点")
	}
}
