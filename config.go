package main

// CropMargins 手动切边的四边裁切量。
// 正值 = 从该边裁掉；负值 = 在该边补白（白底外扩）。
// 单位由 Config.ManualCropUnit 决定："px" 像素 / "percent" 占该页宽(高)的百分比。
type CropMargins struct {
	Left   float64 `json:"left"`
	Top    float64 `json:"top"`
	Right  float64 `json:"right"`
	Bottom float64 `json:"bottom"`
}

// Config 是全部可配置处理参数的唯一来源。
// 预览与导出共用同一个 Config 实例，因此能保证结果一致。
// 处理顺序由 Pipeline 决定（节点定义见 nodes.go，执行见 pipeline.go）。
// 默认顺序与界面 1~10 编号一致：
//
//	[封面直通：保留彩色原图，仅允许纠偏与页面适配两个节点]
//	1 伽马 -> 2 色阶/加黑 -> 3 二值化 -> 4 去噪 -> 5 加粗
//	-> 6 页面纠偏 -> 7 自动切边 -> 8 手动切边（可区分奇偶页）
//	-> 9 文字重排（默认关闭） -> 10 页面适配 -> 11 输出编码（固定末尾）
//
// 默认把纠偏放在所有裁切之前：旋转会引入白角，先转正再由切边节点统一去掉。
// 界面可拖动节点调整顺序，预览/导出/CLI/自检都读取同一份 Pipeline。
type Config struct {
	// 处理节点执行顺序（节点 ID 列表，encode 固定末尾）。
	// 旧配置没有此字段时 Normalize 补成默认顺序，行为与旧版逐像素一致。
	Pipeline []string `json:"pipeline"`

	// 源渲染 DPI。0 表示使用扫描页原生分辨率（推荐，避免二次重采样）
	DPI float64 `json:"dpi"`

	// 0) 首页封面不处理（直通）：扫描书的封面/扉页往往是彩色或深底，
	// 二值化会把它压成整块黑。开启后前 CoverPageCount 页跳过 1~8 步，
	// 保留原始彩色像素，只可选做第 10 步页面适配。
	// 例外：DeskewCover 打开时，封面会额外做一次彩色旋转纠偏。
	// 直通判定用 0-based 页索引：pageIndex < CoverPageCount。
	CoverPassthrough      bool `json:"coverPassthrough"`
	CoverPageCount        int  `json:"coverPageCount"`        // 前 N 页直通，1..50
	CoverKeepOriginalSize bool `json:"coverKeepOriginalSize"` // true = 连页面适配也跳过，PDF 该页尺寸随原图

	// 1) 伽马校正：公式 v = 255*(i/255)^(1/gamma)，1.0 = 不变；
	// >1 提亮（灰底扫描件常用 1.1~1.6 把背景提白），<1 压暗。
	Gamma float64 `json:"gamma"`

	// 2) 色阶 / 加黑：把 [BlackPoint, WhitePoint] 线性拉伸到 [0,255]
	LevelsEnabled bool `json:"levelsEnabled"`
	BlackPoint    int  `json:"blackPoint"`
	WhitePoint    int  `json:"whitePoint"`
	// Darken 为附加压暗系数（0=不启用，1=最强），用于把灰字压成更实的黑
	Darken float64 `json:"darken"`

	// 3) 黑白二值化
	Binarize       bool   `json:"binarize"`
	BinarizeMethod string `json:"binarizeMethod"` // "otsu" | "fixed" | "adaptive"
	BinarizeThresh int    `json:"binarizeThresh"` // fixed 阈值 0..255
	AdaptiveWindow int    `json:"adaptiveWindow"` // adaptive 局部窗口边长（奇数）
	AdaptiveBias   int    `json:"adaptiveBias"`   // adaptive 偏置，越大越保守（少黑）
	// InkGuard 墨迹比例保护：深色封面/彩页没有明显双峰，Otsu 会把整页判黑。
	// 开启后限制黑色像素占比上限，自动收敛阈值（确定性，不影响正常白底文字页）。
	InkGuard    bool    `json:"inkGuard"`
	MaxInkRatio float64 `json:"maxInkRatio"` // 0.05 .. 0.80

	// 4) 去噪：中值滤波核半径（0=关闭），在二值化之后执行。
	// 在纯黑白图上只去孤立黑白噪点，输出仍为 0/255；未开启二值化时则作用于灰度图。
	Despeckle int `json:"despeckle"`

	// 5) 文字加粗：对黑色笔画做形态学膨胀
	BoldEnabled bool `json:"boldEnabled"`
	BoldRadius  int  `json:"boldRadius"` // 1..3，膨胀半径（像素）

	// 6) 页面纠偏（deskew）：检测扫描倾斜角并旋转校正。
	// 角度单位为度，正值 = 逆时针旋转图像（把右侧偏低的行抬平），负值 = 顺时针。
	// 模式：auto 逐页自动检测；manual 只用固定角度；autoManual = 检测角 + 手动微调。
	// 检测基于第 1~5 步之后的灰度图，只依赖 Config 与像素，保证预览/导出/CLI/自检一致。
	DeskewEnabled   bool    `json:"deskewEnabled"`
	DeskewMode      string  `json:"deskewMode"`      // "auto" | "manual" | "autoManual"
	DeskewMaxAngle  float64 `json:"deskewMaxAngle"`  // 自动搜索范围 ±度
	DeskewStep      float64 `json:"deskewStep"`      // 粗搜步长（度），再按 1/10、1/50 两级精修
	DeskewThreshold int     `json:"deskewThreshold"` // 墨迹判定灰度；启用二值化时内部固定 128
	DeskewPageMode  string  `json:"deskewPageMode"`  // "all" | "oddEven"
	DeskewAngle     float64 `json:"deskewAngle"`     // 手动角度（所有页统一）
	DeskewAngleOdd  float64 `json:"deskewAngleOdd"`  // 奇数页：PDF 第 1、3、5… 页
	DeskewAngleEven float64 `json:"deskewAngleEven"` // 偶数页：PDF 第 2、4、6… 页
	DeskewKeepSize  bool    `json:"deskewKeepSize"`  // true = 保持原尺寸（四角可能被裁）；false = 扩展画布，不丢内容
	DeskewCover     bool    `json:"deskewCover"`     // 封面直通页也做彩色纠偏（默认关闭，保持「完全不处理」语义）

	// 7) 自动切边（去白边）
	CropEnabled   bool `json:"cropEnabled"`
	CropThreshold int  `json:"cropThreshold"` // 低于该灰度视为"内容" 0..255
	CropPadding   int  `json:"cropPadding"`   // 保留边距（像素）
	CropMinPixels int  `json:"cropMinPixels"` // 行/列被判为内容所需的最少暗像素数（抗孤立噪点）

	// 8) 手动切边：直接指定四边裁切量，可选择奇/偶页分别设置。
	// 与自动切边可叠加（先自动后手动），也可单独使用。
	ManualCropEnabled  bool        `json:"manualCropEnabled"`
	ManualCropUnit     string      `json:"manualCropUnit"`     // "px" | "percent"
	ManualCropPageMode string      `json:"manualCropPageMode"` // "all" | "oddEven"
	ManualCropAll      CropMargins `json:"manualCropAll"`      // 所有页统一
	ManualCropOdd      CropMargins `json:"manualCropOdd"`      // 奇数页：PDF 第 1、3、5… 页
	ManualCropEven     CropMargins `json:"manualCropEven"`     // 偶数页：PDF 第 2、4、6… 页

	// 9) 文字重排（字级位图提取 + 流式排版）：
	// 逐字从扫描图切出字形位图，按给定字号归一化，按原段落串成字流重新排版。
	// 不依赖 OCR；一页源页可能排成多页输出页。
	ReflowEnabled       bool    `json:"reflowEnabled"`
	ReflowSourceColumns int     `json:"reflowSourceColumns"` // 0=自动检测，1/2=强制源栏数
	ReflowTargetColumns int     `json:"reflowTargetColumns"` // 输出栏数：1 或 2
	ReflowMode          string  `json:"reflowMode"`          // "paginate" 自动分页 | "fit" 缩放到一页
	ReflowBreakMode     string  `json:"reflowBreakMode"`     // 已停用：字级提取不再按词/字断行，保留仅为兼容旧配置
	ReflowThreshold     int     `json:"reflowThreshold"`     // 墨迹判定灰度
	ReflowMarginX       int     `json:"reflowMarginX"`       // 兼容：左/右边距默认值 px
	ReflowMarginY       int     `json:"reflowMarginY"`       // 兼容：上/下边距默认值 px
	ReflowMarginLeft    int     `json:"reflowMarginLeft"`    // 输出页左边距 px（<=0 时跟随 reflowMarginX）
	ReflowMarginRight   int     `json:"reflowMarginRight"`   // 输出页右边距 px（<=0 时跟随 reflowMarginX）
	ReflowMarginTop     int     `json:"reflowMarginTop"`     // 输出页上边距 px（<=0 时跟随 reflowMarginY）
	ReflowMarginBottom  int     `json:"reflowMarginBottom"`  // 输出页下边距 px（<=0 时跟随 reflowMarginY）
	ReflowLineGap       int     `json:"reflowLineGap"`       // 兼容：行高为 0 时，行高 = 字号 + 该值
	ReflowLineHeight    int     `json:"reflowLineHeight"`    // 输出行高（每行占位高度）px；0=自动（字号 + 行间距）
	ReflowWordGap       int     `json:"reflowWordGap"`       // 字格内字距 px（字格宽 = 字号 + 该值）
	ReflowColumnGap     int     `json:"reflowColumnGap"`     // 输出两栏之间的间距 px
	ReflowMinLineHeight int     `json:"reflowMinLineHeight"` // 识别阶段：源页墨带高度小于它的行当作噪点丢弃
	ReflowFontSize      int     `json:"reflowFontSize"`      // 输出字号：每个字的目标高度 px；0=自动（沿用源页字高）
	ReflowIndent        int     `json:"reflowIndent"`        // 已停用：旧版段首缩进 px，保留仅为兼容旧配置
	ReflowIndentChars   int     `json:"reflowIndentChars"`   // 段首空几个字（按输出字格计），默认 2
	ReflowScale         float64 `json:"reflowScale"`         // 整体缩放系数（同时作用于字号/行高/字格）
	ReflowMaxPages      int     `json:"reflowMaxPages"`      // 单个源页最多输出页数
	ReflowKeepFigures   bool    `json:"reflowKeepFigures"`   // 高块作为插图整体缩放，不拆字

	// 10) 页面适配：等比缩放并居中到目标画布，白底填充
	FitEnabled bool `json:"fitEnabled"`
	TargetW    int  `json:"targetW"`
	TargetH    int  `json:"targetH"`
	// 输出 PDF 的页面物理尺寸换算 DPI（决定 MediaBox 大小，不改变像素）
	OutputDPI float64 `json:"outputDPI"`

	// 10) 输出 JPEG 质量（1..100）。100 为无损 PNG(Flate) 路径，保证像素级一致
	JPEGQuality int `json:"jpegQuality"`
}

// isCoverPage 判断该页是否走「封面直通」分支。
// 预览、导出、CLI、自检都必须用这同一个判定，否则会出现预览彩色、导出黑白。
func (c *Config) isCoverPage(pageIndex int) bool {
	return c.CoverPassthrough && pageIndex >= 0 && pageIndex < c.CoverPageCount
}

// marginsForPage 按 0-based 页索引取该页应使用的手动边距。
// 注意：PDF 页码从 1 开始，所以 index 0 = 第 1 页 = 奇数页。
// 预览传当前预览页索引，导出传循环变量，二者必须是同一个编号体系。
func (c *Config) marginsForPage(pageIndex int) CropMargins {
	if c.ManualCropPageMode != "oddEven" {
		return c.ManualCropAll
	}
	if (pageIndex+1)%2 == 1 {
		return c.ManualCropOdd
	}
	return c.ManualCropEven
}

// angleForPage 按 0-based 页索引取该页应使用的手动纠偏角度。
// 与 marginsForPage 用同一套奇偶判定：index 0 = PDF 第 1 页 = 奇数页。
// 预览、导出、CLI、自检都通过 resolveDeskew 调用它，编号体系完全一致。
func (c *Config) angleForPage(pageIndex int) float64 {
	if c.DeskewPageMode != "oddEven" {
		return c.DeskewAngle
	}
	if (pageIndex+1)%2 == 1 {
		return c.DeskewAngleOdd
	}
	return c.DeskewAngleEven
}

// groupNameForPage 返回该页所用的边距分组名（仅用于界面提示/日志）
func (c *Config) groupNameForPage(pageIndex int) string {
	if !c.ManualCropEnabled {
		return "未启用手动切边"
	}
	if c.ManualCropPageMode != "oddEven" {
		return "所有页统一"
	}
	if (pageIndex+1)%2 == 1 {
		return "奇数页（第 1、3、5… 页）"
	}
	return "偶数页（第 2、4、6… 页）"
}

// DefaultConfig 返回温和的默认参数：只做去白边与轻度色阶增强。
func DefaultConfig() Config {
	return Config{
		Pipeline:              DefaultPipeline(),
		DPI:                   0,
		CoverPassthrough:      false,
		CoverPageCount:        1,
		CoverKeepOriginalSize: false,
		Gamma:                 1.0,
		LevelsEnabled:         true,
		BlackPoint:            12,
		WhitePoint:            238,
		Darken:                0,
		Binarize:              false,
		BinarizeMethod:        "otsu",
		BinarizeThresh:        170,
		AdaptiveWindow:        31,
		AdaptiveBias:          8,
		InkGuard:              true,
		MaxInkRatio:           0.35,
		BoldEnabled:           false,
		BoldRadius:            1,
		Despeckle:             0,
		DeskewEnabled:         false,
		DeskewMode:            "auto",
		DeskewMaxAngle:        6,
		DeskewStep:            0.5,
		DeskewThreshold:       180,
		DeskewPageMode:        "all",
		DeskewAngle:           0,
		DeskewAngleOdd:        0,
		DeskewAngleEven:       0,
		DeskewKeepSize:        false,
		DeskewCover:           false,
		CropEnabled:           true,
		CropThreshold:         210,
		CropPadding:           24,
		CropMinPixels:         12,
		ManualCropEnabled:     false,
		ManualCropUnit:        "px",
		ManualCropPageMode:    "all",
		ReflowEnabled:         false,
		ReflowSourceColumns:   0,
		ReflowTargetColumns:   1,
		ReflowMode:            "paginate",
		ReflowBreakMode:       "auto",
		ReflowThreshold:       180,
		ReflowMarginX:         72,
		ReflowMarginY:         84,
		ReflowMarginLeft:      0, // 0=跟随 reflowMarginX
		ReflowMarginRight:     0,
		ReflowMarginTop:       0, // 0=跟随 reflowMarginY
		ReflowMarginBottom:    0,
		ReflowLineGap:         10,
		ReflowLineHeight:      0, // 0=自动（字号 + 行间距）
		ReflowWordGap:         8,
		ReflowColumnGap:       36,
		ReflowMinLineHeight:   8,
		ReflowFontSize:        0,
		ReflowIndent:          0,
		ReflowIndentChars:     2, // 段首空两个字
		ReflowScale:           1.0,
		ReflowMaxPages:        20,
		ReflowKeepFigures:     true,
		FitEnabled:            false,
		TargetW:               1404,
		TargetH:               1872,
		OutputDPI:             227,
		JPEGQuality:           100,
	}
}

// Preset 预设方案
type Preset struct {
	Name   string `json:"name"`
	Desc   string `json:"desc"`
	Config Config `json:"config"`
}

func Presets() []Preset {
	base := DefaultConfig()
	presets := []Preset{
		{Name: "温和增强（灰度）", Desc: "去白边 + 轻度色阶增强，保留灰度层次", Config: base},
	}

	p := base
	p.Binarize = true
	p.BinarizeMethod = "otsu"
	p.Gamma = 1.1
	p.LevelsEnabled = false
	presets = append(presets, Preset{
		Name: "黑白二值（Otsu）", Desc: "自动阈值二值化，适合文字类扫描页", Config: p,
	})

	p = base
	p.Binarize = true
	p.BinarizeMethod = "fixed"
	p.BinarizeThresh = 168
	p.BoldEnabled = true
	p.BoldRadius = 1
	p.Darken = 0.35
	presets = append(presets, Preset{
		Name: "加黑加粗（墨水屏）", Desc: "固定阈值二值化 + 压黑 + 笔画加粗", Config: p,
	})

	p = base
	p.Binarize = true
	p.BinarizeMethod = "adaptive"
	p.AdaptiveWindow = 31
	p.AdaptiveBias = 8
	p.Gamma = 1.0
	p.LevelsEnabled = false
	presets = append(presets, Preset{
		Name: "自适应二值（去阴影）", Desc: "局部阈值，适合有阴影/光照不均的扫描页", Config: p,
	})

	p = base
	p.Binarize = true
	p.BinarizeMethod = "otsu"
	p.FitEnabled = true
	p.TargetW, p.TargetH = 1404, 1872
	p.OutputDPI = 227
	p.CoverPassthrough = true // 成品默认保留彩色封面，避免二值化把封面压黑
	presets = append(presets, Preset{
		Name: "10.3寸墨水屏成品", Desc: "二值化 + 去白边 + 适配 1404×1872 @227PPI，首页封面原样保留", Config: p,
	})

	// 在成品参数基础上逐页自动纠偏；封面默认不纠偏，可用 DeskewCover 单独打开
	p.DeskewEnabled = true
	p.DeskewMode = "auto"
	p.DeskewMaxAngle = 6
	presets = append(presets, Preset{
		Name: "自动纠偏 + 墨水屏", Desc: "逐页检测倾斜角并旋转校正，再二值化 + 适配 1404×1872", Config: p,
	})

	// 文字重排：字级位图提取 + 固定字格流式排版，段首空两个字。
	r := p
	r.ReflowEnabled = true
	r.ReflowSourceColumns = 0 // 自动判断单/双栏
	r.ReflowTargetColumns = 1
	r.ReflowMode = "paginate"
	r.ReflowFontSize = 0     // 自动：沿用源页字高
	r.ReflowLineHeight = 0   // 自动：字号 + 行间距
	r.ReflowIndentChars = 2  // 段首空两个字
	presets = append(presets, Preset{
		Name: "文字重排（墨水屏）", Desc: "字级位图提取：逐字切出字形，按原段落流式重排、段首空两字；单栏输出，一源页可拆多页", Config: r,
	})

	return presets
}

// Normalize 修正非法参数，避免用户/前端传入越界值导致处理异常。
func (c *Config) Normalize() {
	// 节点顺序：旧配置/旧预设没有 pipeline 字段时补成默认顺序；
	// 未知项/重复项剔除、缺失项补齐，encode 永远最后执行。
	c.normalizePipeline()

	// 封面直通：旧配置/旧预设没有这三个字段时为零值，
	// 此处补成「关闭 + 前 1 页 + 参与页面适配」，行为与旧版完全一致。
	if c.CoverPageCount < 1 {
		c.CoverPageCount = 1
	}
	if c.CoverPageCount > 50 {
		c.CoverPageCount = 50
	}
	if c.Gamma < 0.2 {
		c.Gamma = 0.2
	}
	if c.Gamma > 3.0 {
		c.Gamma = 3.0
	}
	if c.BlackPoint < 0 {
		c.BlackPoint = 0
	}
	if c.BlackPoint > 254 {
		c.BlackPoint = 254
	}
	if c.WhitePoint < c.BlackPoint+1 {
		c.WhitePoint = c.BlackPoint + 1
	}
	if c.WhitePoint > 255 {
		c.WhitePoint = 255
	}
	if c.Darken < 0 {
		c.Darken = 0
	}
	if c.Darken > 1 {
		c.Darken = 1
	}
	if c.BinarizeThresh < 0 {
		c.BinarizeThresh = 0
	}
	if c.BinarizeThresh > 255 {
		c.BinarizeThresh = 255
	}
	if c.AdaptiveWindow < 7 {
		c.AdaptiveWindow = 7
	}
	if c.AdaptiveWindow%2 == 0 {
		c.AdaptiveWindow++
	}
	if c.AdaptiveWindow > 201 {
		c.AdaptiveWindow = 201
	}
	if c.MaxInkRatio < 0.05 {
		c.MaxInkRatio = 0.05
	}
	if c.MaxInkRatio > 0.80 {
		c.MaxInkRatio = 0.80
	}
	if c.BoldRadius < 1 {
		c.BoldRadius = 1
	}
	if c.BoldRadius > 3 {
		c.BoldRadius = 3
	}
	if c.Despeckle < 0 {
		c.Despeckle = 0
	}
	if c.Despeckle > 3 {
		c.Despeckle = 3
	}
	if c.CropThreshold < 1 {
		c.CropThreshold = 1
	}
	if c.CropThreshold > 254 {
		c.CropThreshold = 254
	}
	if c.CropPadding < 0 {
		c.CropPadding = 0
	}
	if c.CropMinPixels < 1 {
		c.CropMinPixels = 1
	}

	// 手动切边：单位与应用方式收敛到合法枚举，边距限制在安全区间。
	// 旧配置里没有这些字段时为零值，此处会被填成 "px" / "all"，行为与旧版完全一致。
	if c.ManualCropUnit != "percent" {
		c.ManualCropUnit = "px"
	}
	if c.ManualCropPageMode != "oddEven" {
		c.ManualCropPageMode = "all"
	}
	lo, hi := -4000.0, 12000.0
	if c.ManualCropUnit == "percent" {
		lo, hi = -50.0, 90.0
	}
	clamp := func(v float64) float64 {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}
	for _, m := range []*CropMargins{&c.ManualCropAll, &c.ManualCropOdd, &c.ManualCropEven} {
		m.Left = clamp(m.Left)
		m.Top = clamp(m.Top)
		m.Right = clamp(m.Right)
		m.Bottom = clamp(m.Bottom)
	}

	// 页面纠偏：旧 JSON 没有这些字段时为零值，此处补成安全默认。
	// 由于 DeskewEnabled 仍为 false，旧配置的处理结果与旧版逐像素一致。
	switch c.DeskewMode {
	case "manual", "autoManual", "auto":
	default:
		c.DeskewMode = "auto"
	}
	if c.DeskewPageMode != "oddEven" {
		c.DeskewPageMode = "all"
	}
	if c.DeskewMaxAngle <= 0 {
		c.DeskewMaxAngle = 6
	}
	if c.DeskewMaxAngle < 0.2 {
		c.DeskewMaxAngle = 0.2
	}
	if c.DeskewMaxAngle > 20 {
		c.DeskewMaxAngle = 20
	}
	if c.DeskewStep <= 0 {
		c.DeskewStep = 0.5
	}
	if c.DeskewStep < 0.05 {
		c.DeskewStep = 0.05
	}
	if c.DeskewStep > 2 {
		c.DeskewStep = 2
	}
	if c.DeskewThreshold < 1 || c.DeskewThreshold > 254 {
		c.DeskewThreshold = 180
	}
	clampAngle := func(v float64) float64 {
		if v < -45 {
			return -45
		}
		if v > 45 {
			return 45
		}
		return v
	}
	c.DeskewAngle = clampAngle(c.DeskewAngle)
	c.DeskewAngleOdd = clampAngle(c.DeskewAngleOdd)
	c.DeskewAngleEven = clampAngle(c.DeskewAngleEven)

	// 文字重排：旧配置/旧预设的零值全部收敛为安全默认；ReflowEnabled 仍为 false，
	// 因此不会影响旧配置的逐像素结果。
	if c.ReflowSourceColumns < 0 || c.ReflowSourceColumns > 2 {
		c.ReflowSourceColumns = 0
	}
	if c.ReflowTargetColumns != 2 {
		c.ReflowTargetColumns = 1
	}
	if c.ReflowMode != "fit" {
		c.ReflowMode = "paginate"
	}
	switch c.ReflowBreakMode {
	case "word", "char":
	default:
		c.ReflowBreakMode = "auto"
	}
	if c.ReflowThreshold < 1 || c.ReflowThreshold > 254 {
		c.ReflowThreshold = 180
	}
	if c.ReflowMarginX < 0 {
		c.ReflowMarginX = 0
	}
	if c.ReflowMarginY < 0 {
		c.ReflowMarginY = 0
	}
	if c.ReflowLineGap < 0 {
		c.ReflowLineGap = 0
	}
	if c.ReflowLineGap > 80 {
		c.ReflowLineGap = 80
	}
	// 行高：0=自动（字号 + 行间距）；给定值不得小于字号（由重排实现再次夹紧）。
	if c.ReflowLineHeight < 0 {
		c.ReflowLineHeight = 0
	}
	if c.ReflowLineHeight > 400 {
		c.ReflowLineHeight = 400
	}
	// 段首缩进按「字」计，最多 8 字。
	if c.ReflowIndentChars < 0 {
		c.ReflowIndentChars = 0
	}
	if c.ReflowIndentChars > 8 {
		c.ReflowIndentChars = 8
	}
	// 四边独立边距：<=0 表示跟随旧的 marginX / marginY（兼容旧配置）。
	for _, m := range []*int{&c.ReflowMarginLeft, &c.ReflowMarginRight, &c.ReflowMarginTop, &c.ReflowMarginBottom} {
		if *m < 0 {
			*m = 0
		}
	}
	if c.ReflowWordGap < 0 {
		c.ReflowWordGap = 0
	}
	if c.ReflowWordGap > 80 {
		c.ReflowWordGap = 80
	}
	if c.ReflowColumnGap < 0 {
		c.ReflowColumnGap = 0
	}
	if c.ReflowColumnGap > 200 {
		c.ReflowColumnGap = 200
	}
	if c.ReflowMinLineHeight < 2 {
		c.ReflowMinLineHeight = 2
	}
	if c.ReflowMinLineHeight > 80 {
		c.ReflowMinLineHeight = 80
	}
	// 字号 0=自动（按源页中位行高 × ReflowScale），其余为输出文字目标高度 px。
	if c.ReflowFontSize < 0 {
		c.ReflowFontSize = 0
	}
	if c.ReflowFontSize > 200 {
		c.ReflowFontSize = 200
	}
	if c.ReflowIndent < 0 {
		c.ReflowIndent = 0
	}
	if c.ReflowIndent > 400 {
		c.ReflowIndent = 400
	}
	if c.ReflowScale < 0.4 {
		c.ReflowScale = 0.4
	}
	if c.ReflowScale > 2 {
		c.ReflowScale = 2
	}
	if c.ReflowMaxPages < 1 {
		c.ReflowMaxPages = 1
	}
	if c.ReflowMaxPages > 200 {
		c.ReflowMaxPages = 200
	}

	if c.TargetW < 64 {
		c.TargetW = 64
	}
	if c.TargetH < 64 {
		c.TargetH = 64
	}
	// 重排边距按目标画布自适应上限，避免用户填入超大值导致可用宽度为 0。
	maxMX, maxMY := c.TargetW/3, c.TargetH/3
	if c.ReflowMarginX > maxMX {
		c.ReflowMarginX = maxMX
	}
	if c.ReflowMarginY > maxMY {
		c.ReflowMarginY = maxMY
	}
	if c.ReflowMarginLeft > maxMX {
		c.ReflowMarginLeft = maxMX
	}
	if c.ReflowMarginRight > maxMX {
		c.ReflowMarginRight = maxMX
	}
	if c.ReflowMarginTop > maxMY {
		c.ReflowMarginTop = maxMY
	}
	if c.ReflowMarginBottom > maxMY {
		c.ReflowMarginBottom = maxMY
	}
	if c.ReflowIndent > c.TargetW/2 {
		c.ReflowIndent = c.TargetW / 2
	}
	if c.OutputDPI < 1 {
		c.OutputDPI = 200
	}
	if c.JPEGQuality < 1 {
		c.JPEGQuality = 1
	}
	if c.JPEGQuality > 100 {
		c.JPEGQuality = 100
	}
	switch c.BinarizeMethod {
	case "fixed", "adaptive", "otsu":
	default:
		c.BinarizeMethod = "otsu"
	}
}
