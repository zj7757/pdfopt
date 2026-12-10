package main

// 处理流程节点的唯一定义。
//
// 每个功能是一个独立节点：节点只读取 Config 与输入图像，输出一张新图；
// 节点之间没有隐式调用关系，真实执行顺序完全由 Config.Pipeline 决定。
// 预览、导出、CLI、一致性自检四条路径都调用同一个 Render，
// 因此拖动节点改变顺序后，四条路径仍然严格一致。
//
// encode 是固定的终止节点（不做像素运算），永远排在最后、不可拖动。
const (
	NodeGamma      = "gamma"
	NodeLevels     = "levels"
	NodeBinarize   = "binarize"
	NodeDespeckle  = "despeckle"
	NodeBold       = "bold"
	NodeDewarp     = "dewarp"
	NodeDeskew     = "deskew"
	NodeAutoCrop   = "autoCrop"
	NodeManualCrop = "manualCrop"
	NodeReflow     = "reflow"
	NodeFit        = "fit"
	NodeEncode     = "encode"
)

// 默认执行顺序，也是界面上 1~12 的编号来源。
// 旧配置没有 pipeline 字段时 Normalize 会补成这一顺序；由于新节点默认关闭，
// 行为与旧版逐像素一致。
//
// 抗卷曲排在纠偏之前是有依据的：倾斜角检测靠「文字行投影是否锐利」，
// 行本身是弯的会把投影峰抹平、让检测角偏小；先把行拉平再测角度才准。
var defaultPipeline = []string{
	NodeGamma, NodeLevels, NodeBinarize, NodeDespeckle, NodeBold,
	NodeDewarp, NodeDeskew, NodeAutoCrop, NodeManualCrop, NodeReflow, NodeFit, NodeEncode,
}

// NodeInfo 是流程节点的展示元数据，由 /api/state 直接下发给拖动排序组件，
// 避免界面再维护一份容易过时的节点清单。
type NodeInfo struct {
	ID    string `json:"id"`    // 配置里的标识
	Name  string `json:"name"`  // 界面显示名（含默认编号）
	Stage string `json:"stage"` // pixel | geometry | output
	Desc  string `json:"desc"`  // 节点作用与对后续节点的影响
	Fixed bool   `json:"fixed"` // encode 固定末尾，不可拖动
}

var nodeInfos = []NodeInfo{
	{NodeGamma, "1 · 伽马校正", "pixel", "LUT 提亮/压暗灰底，影响后续阈值的黑白归属。", false},
	{NodeLevels, "2 · 色阶 / 加黑", "pixel", "线性拉伸黑白场，再压暗中间调；同样影响阈值判断。", false},
	{NodeBinarize, "3 · 黑白二值化", "pixel", "Otsu / 固定 / 自适应阈值，输出 0/255；放在去噪之前可避免噪点被当成文字。", false},
	{NodeDespeckle, "4 · 去噪", "pixel", "中值滤波去孤立噪点；在二值图上运行仍输出纯黑白。", false},
	{NodeBold, "5 · 笔画加粗", "pixel", "对黑色笔画做膨胀，会扩大内容包围盒，影响之后所有切边节点。", false},
	{NodeDewarp, "6 · 抗卷曲", "geometry", "按文字行建立行网格，把弧形行拉平、行距拉匀；只做纵向重映射，不改变页面尺寸。", false},
	{NodeDeskew, "7 · 页面纠偏", "geometry", "转正页面后再切边可让旋转产生的白角被统一裁掉。", false},
	{NodeAutoCrop, "8 · 自动切边", "geometry", "按行/列投影找内容边界并裁掉白边。", false},
	{NodeManualCrop, "9 · 手动切边", "geometry", "按四边数值裁切/补白，可区分奇偶页；默认在自动切边之后。", false},
	{NodeReflow, "10 · 文字重排", "geometry", "参照 k2pdfopt：分行、断词、换行后重新排到目标画布；一个源页可生成多个输出页。", false},
	{NodeFit, "11 · 页面适配", "geometry", "等比缩放居中到目标画布；缩放插值会重新引入中间灰度。", false},
	{NodeEncode, "12 · 输出编码", "output", "JPEG 或无损 Flate 写出 PDF，不改变任何像素；固定最后执行。", true},
}

// PipelineNodes 返回节点元数据副本（按默认顺序），供界面渲染流程卡片。
func PipelineNodes() []NodeInfo {
	return append([]NodeInfo(nil), nodeInfos...)
}

// DefaultPipeline 返回默认节点顺序的副本。
func DefaultPipeline() []string {
	return append([]string(nil), defaultPipeline...)
}

// pipelineOrder 返回当前节点顺序；未 Normalize 的旧配置走默认顺序。
func (c *Config) pipelineOrder() []string {
	if len(c.Pipeline) == 0 {
		return defaultPipeline
	}
	return c.Pipeline
}

// isKnownNode 判断节点 ID 是否合法。
func isKnownNode(id string) bool {
	for _, n := range nodeInfos {
		if n.ID == id {
			return true
		}
	}
	return false
}

// isGeometryNode 用于 prepareImage 判断"增强阶段"的终点：
// 该函数供切边建议与旧调用方使用，仍然只返回第一个几何节点之前的图像。
func isGeometryNode(id string) bool {
	switch id {
	case NodeDewarp, NodeDeskew, NodeAutoCrop, NodeManualCrop, NodeReflow, NodeFit:
		return true
	}
	return false
}

// normalizePipeline 清洗用户/前端传入的节点顺序：
// 未知 ID 与重复项丢弃，缺失节点按默认顺序补齐，encode 永远固定末尾。
// 这样即使前端传了残缺列表，也不会意外跳过某个功能。
func (c *Config) normalizePipeline() {
	seen := make(map[string]bool, len(defaultPipeline))
	out := make([]string, 0, len(defaultPipeline))
	for _, id := range c.Pipeline {
		if id == NodeEncode || !isKnownNode(id) || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, id := range defaultPipeline {
		if id == NodeEncode || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	c.Pipeline = append(out, NodeEncode)
}
