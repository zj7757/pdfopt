# pdfopt · 扫描 PDF 墨水屏优化工具

把扫描版中文 PDF 转成适合 10 寸 / 10.3 寸墨水屏阅读的 PDF：去白边、提对比、二值化、纠偏、适配目标分辨率。
程序用 Go 编写，**编译后是一个单文件 exe**，界面已内嵌，运行时不需要 `web/` 目录、Go 环境或配置文件。

## 功能

- **单文件桌面/本地服务**：双击 `pdfopt.exe` 启动本地服务并自动打开浏览器，界面初始为空白，加载 PDF 后开始调参。
- **实时预览与导出一致**：预览、导出、命令行、一致性自检四条路径共用同一个 `Render` 入口；界面提供「校验所见即所得」，会真实写出一页 PDF、解析内嵌图像并与预览逐像素比对。
- **11 个独立处理节点**，可在界面顶部流程条中**横向拖动排序**，也可用 `‹ / ›` 微调；`encode` 固定末尾；顺序对预览和导出同时生效。

| 节点 | 作用 |
| --- | --- |
| 1 · 伽马校正 | LUT 幂律映射，提亮灰底或压暗，影响后续二值化的黑白归属 |
| 2 · 色阶 / 加黑 | 黑白场线性拉伸 + 中间调压暗；加黑强度独立生效 |
| 3 · 黑白二值化 | Otsu / 固定 / 自适应三种互斥阈值，输出纯 0/255 |
| 4 · 去噪 | 中值滤波去孤立噪点；默认在二值化之后执行 |
| 5 · 笔画加粗 | 对黑色笔画做形态学膨胀，会影响后续切边边界 |
| 6 · 页面纠偏 | 投影锐度检测倾斜角，三级搜索 + 双线性旋转；支持奇偶页分别设角 |
| 7 · 自动切边 | 行列投影定位正文边界，去扫描白边 |
| 8 · 手动切边 | 四边裁切/补白，支持像素或百分比、奇偶页分组 |
| 9 · 文字重排 | 参照 k2pdfopt 的位图级重排：投影分行、断词、按目标页宽换行，一个源页可排成多页 |
| 10 · 页面适配 | 等比缩放居中、白底填充到目标画布（如 1404×1872） |
| 11 · 输出编码 | JPEG 或无损 Flate 写出 PDF，不改变像素，固定最后执行 |

### 文字重排（第 9 节点）

不依赖 OCR：用水平投影找文字行、垂直投影在行内找空白/字距把行切成片段，再按目标页宽重新换行、分栏、分页排到输出画布。**一个源页可生成多个输出页**，预览工具条会出现「重排页 ‹ N/M ›」逐页查看，导出 PDF 的页数随之增加。可通过节点拖动把它放到页面适配之前或之后（放到适配之后，适配会对每个重排子页再次缩放）。

关键参数（均为 `example-config.json` / `-config` 字段；语义参照 k2pdfopt）：

| 参数 | 含义 |
| --- | --- |
| `reflowEnabled` | 总开关，默认关闭（关闭时行为与旧版逐像素一致） |
| `reflowMode` | `paginate` 自动分页 / `fit` 整页缩放压到 1 页 |
| `reflowSourceColumns` | 源栏数：`0` 自动检测 / `1` 单栏 / `2` 双栏（左栏读完读右栏，类似 `-col`） |
| `reflowTargetColumns` | 输出栏数：`1` 或 `2` |
| `reflowBreakMode` | `auto` 自动 / `word` 按空白断词 / `char` 按估算字宽（中文走这条） |
| `reflowMarginX` / `reflowMarginY` | 输出页左右 / 上下边距（px） |
| `reflowLineGap` / `reflowWordGap` / `reflowColumnGap` | 输出页的行距 / 词距 / 栏距（px，排版留白，类似 `-gy` / `-gx`） |
| `reflowMinLineHeight` | 源页上「一行字」的最小墨迹高度（px），低于它的水平墨带当作噪点丢弃；**识别阶段**的过滤门槛 |
| `reflowThreshold` | 墨迹判定灰度阈值 |
| `reflowScale` | 分页模式下的手动缩放系数；fit 模式自动计算、此值禁用 |
| `reflowMaxPages` | 单个源页最多输出页数，超出截断 |
| `reflowKeepFigures` | 高块（插图/公式）整块保留、不拆成碎行 |

**「行间距」与「最小行高」的区别**（名字相近但完全不同，数值互不相加）：

- `reflowLineGap`（行间距）作用于**输出页的排版阶段**：重排后相邻两行之间留多少垂直空白。越大排版越稀疏、页数越多；`fit` 模式下会随缩放同步缩小。对应 k2pdfopt 的 `-gy`。
- `reflowMinLineHeight`（最小行高）作用于**源页的识别阶段**：水平投影检测出的每个文字带，墨迹高度小于该值就被当作噪点丢弃，不参与重排。它决定「什么算一行字」——太小会把噪点/装订线杂点当文字，太大可能漏掉小字或细笔画行。单位是源图像素，与输出页尺寸无关。

简言之：一个管「识别」（行高滤噪，输入端），一个管「排版」（行间留白，输出端）。这也是为什么调大行间距不会改变识别出的行数，而调大最小行高可能让某些行整行消失。

内置预设「文字重排（墨水屏）」会打开该节点并套用单栏自动分页参数。一致性自检对重排多页同样逐页有效（校验当前查看的子页）。

- **首页封面直通**：前 N 页保留原始彩色、跳过增强与切边；可选封面也纠偏、保持原始尺寸。
- **功能联动**：开关关闭或前置条件不满足时，组内参数被置为 `disabled` 并标注「不生效」，悬停可见原因；数值保留，重新打开即恢复。
- **内置预设**：温和增强（灰度）、黑白二值（Otsu）、加黑加粗（墨水屏）、自适应二值（去阴影）等。
- **前后对比 / 处理结果 / 原始扫描**三种视图，分割线可拖动；左原始、右处理后。
- **默认导出名**：原文件名 + `eink` + `.pdf`。

## 编译

环境要求：

- Go >= 1.24（依赖 `github.com/gen2brain/go-fitz v1.28.2`）
- cgo 与 C 编译器（Windows 用 MinGW-w64 / gcc）

Windows 下直接运行：

```bat
build.bat
```

脚本会设置 `GOTOOLCHAIN=go1.24.0`、`CGO_ENABLED=1` 并离线优先构建，产出 `pdfopt.exe`。
等价的手动命令：

```bash
set GOTOOLCHAIN=go1.24.0
set CGO_ENABLED=1
go build -o pdfopt.exe .
```

如果依赖尚未下载，先联网执行 `go mod tidy`。验证：

```bash
go test ./...
pdfopt.exe -version
```

`web/index.html` 通过 `//go:embed all:web` 编译进 exe；**修改界面后必须重新编译**，否则 exe 里的界面还是旧的。测试 `TestEmbeddedUIMatchesSource` 会检查二者是否一致。

## 使用

### 图形界面

```bat
pdfopt.exe                          :: 启动并自动打开浏览器
pdfopt.exe -no-browser              :: 不自动开浏览器
pdfopt.exe -addr 127.0.0.1:8787     :: 改监听地址
pdfopt.exe -open "D:\books\scan.pdf" :: 只预填路径，不自动加载
```

加载 PDF 后调整参数，预览实时刷新；确认后点「导出优化后的 PDF」。右栏可复制当前参数 JSON 供批处理复用。

### 命令行批处理

```bat
pdfopt.exe -in input.pdf -out output.pdf -preset "黑白二值（Otsu）"
pdfopt.exe -in input.pdf -out output.pdf -config example-config.json -pages 20
```

| 参数 | 说明 |
| --- | --- |
| `-in` | 输入 PDF 路径 |
| `-out` | 输出 PDF 路径 |
| `-config` | JSON 配置文件，留空用默认参数 |
| `-preset` | 预设名，如 `黑白二值（Otsu）` |
| `-dpi` | 渲染 DPI，0 = 原生分辨率 |
| `-pages` | 只处理前 N 页，0 = 全部 |

完整配置字段见 `example-config.json`。

## 项目结构

```
.
├── main.go          # 启动、CLI、go:embed 校验
├── server.go        # HTTP API 与本地服务
├── config.go        # 配置、预设、Normalize
├── nodes.go         # 节点定义与元数据（唯一来源）
├── pipeline.go      # 节点执行器、Render / RenderPages、Process
├── deskew.go        # 纠偏检测与旋转
├── reflow.go        # 文字重排：分行、断词、换行、分栏、分页
├── pdfout.go        # 最小 PDF 写出器（支持动态页数）
├── verify.go        # 预览/导出一致性自检（支持重排子页）
├── web/index.html   # 内嵌界面（单文件，CSS/JS/SVG 全内联）
├── build.bat        # Windows 构建脚本
└── *_test.go        # 顺序、可用性、内嵌界面等回归测试
```

## 由 WorkBuddy 生成与继续开发

本项目的代码、界面与后续迭代均由 **WorkBuddy** 辅助生成：从最初的扫描 PDF 优化脚本，逐步演化为 Go 单程序、可拖动流程节点、封面直通、纠偏、预览校验与单文件 exe。

在 WorkBuddy 中继续开发的建议流程：

1. 在工作区打开 `pdfopt/` 目录，直接说明要改的功能（例如「给某节点加一个参数」「调整流程条布局」）。
2. 改动后让 WorkBuddy 运行 `go test ./...` 和界面检查；涉及界面时必须重新 `build.bat`。
3. 需要发布时，让 WorkBuddy 提交并推送到 GitHub；仓库地址为 `https://github.com/zj7757/pdfopt`。

设计约束：**所有功能都作为 `nodes.go` 里的独立节点接入 `pipeline.go`，预览和导出必须共用 `Render`**；新增节点时同步补 `nodeInfos` 和界面的 `NODE_STYLE`，并保证 `encode` 仍在末尾。
