package main

import (
	"encoding/json"
	"fmt"
	"image"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gen2brain/go-fitz"
)

// ---------- 应用状态 ----------

type App struct {
	mu        sync.Mutex
	doc       *fitz.Document
	docPath   string
	pageCount int
	renderMu  sync.Mutex

	// 用户看到的原始文件名（上传时是浏览器给的名字，不是临时文件名），
	// 用于生成默认导出名「原文件名 + eink + .pdf」。
	originalName string

	// 仅用于界面预填路径，不会触发加载或预览；启动后不再修改。
	prefill string

	// 原始渲染页缓存：参数调试时无需重复解码 PDF
	cacheMu  sync.Mutex
	cache    map[int]*image.RGBA
	order    []int
	cacheMax int

	jobsMu sync.Mutex
	jobs   map[string]*ExportJob
}

type ExportJob struct {
	mu          sync.Mutex
	ID          string `json:"id"`
	Status      string `json:"status"` // running | done | error
	Total       int    `json:"total"`
	Done        int    `json:"done"`
	Message     string `json:"message"`
	Output      string `json:"output"`
	OutputPages int    `json:"outputPages"`
	Started     int64  `json:"started"`
	Finished    int64  `json:"finished"`
}

func NewApp() *App {
	return &App{cache: make(map[int]*image.RGBA), cacheMax: 4, jobs: make(map[string]*ExportJob)}
}

// sourceImage 取某页的原始渲染图（带小容量 LRU 缓存）
func (a *App) sourceImage(page int, dpi float64) (image.Image, error) {
	a.mu.Lock()
	doc, n := a.doc, a.pageCount
	a.mu.Unlock()
	if doc == nil {
		return nil, fmt.Errorf("尚未打开 PDF 文件")
	}
	if page < 0 || page >= n {
		return nil, fmt.Errorf("页码越界: %d (共 %d 页)", page+1, n)
	}
	// 只有原生分辨率（dpi<=0）才走缓存；自定义 DPI 直接渲染
	if dpi <= 0 {
		a.cacheMu.Lock()
		if v, ok := a.cache[page]; ok {
			a.cacheMu.Unlock()
			return v, nil
		}
		a.cacheMu.Unlock()
	}

	a.renderMu.Lock()
	var img *image.RGBA
	var err error
	if dpi > 0 {
		img, err = doc.ImageDPI(page, dpi)
	} else {
		img, err = doc.Image(page) // 扫描页原生分辨率
	}
	a.renderMu.Unlock()
	if err != nil {
		return nil, err
	}
	if dpi <= 0 {
		a.cacheMu.Lock()
		a.cache[page] = img
		a.order = append(a.order, page)
		for len(a.order) > a.cacheMax {
			old := a.order[0]
			a.order = a.order[1:]
			delete(a.cache, old)
		}
		a.cacheMu.Unlock()
	}
	return img, nil
}

func (a *App) open(path, originalName string) (int, error) {
	d, err := fitz.New(path)
	if err != nil {
		return 0, fmt.Errorf("打开 PDF 失败: %w", err)
	}
	a.mu.Lock()
	if a.doc != nil {
		_ = a.doc.Close()
	}
	a.doc, a.docPath, a.pageCount = d, path, d.NumPage()
	a.originalName = originalName
	n := a.pageCount
	a.mu.Unlock()
	a.cacheMu.Lock()
	a.cache = make(map[int]*image.RGBA)
	a.order = nil
	a.cacheMu.Unlock()
	return n, nil
}

// defaultOutputName 生成默认导出文件名：<原文件名去掉扩展名> + "eink" + ".pdf"。
// 例：近代中国史纲.pdf → 近代中国史纲eink.pdf
func defaultOutputName(originalName string) string {
	base := filepath.Base(originalName)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "optimized.pdf"
	}
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	// 去掉 Windows/Unix 文件名非法字符与控制字符，避免路径注入
	stem = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, stem)
	stem = strings.TrimRight(strings.TrimSpace(stem), ". ")
	if stem == "" {
		return "optimized.pdf"
	}
	return stem + "eink.pdf"
}

// downloadDisposition 同时给出 ASCII 兜底与 RFC 5987 的 UTF-8 文件名，
// 保证含中文/空格的默认名在浏览器下载时不乱码、不被截断。
func downloadDisposition(name string) string {
	fallback := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if fallback == "" {
		fallback = "eink.pdf"
	}
	encoded := strings.ReplaceAll(url.PathEscape(name), "'", "%27")
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, encoded)
}

// ---------- HTTP 辅助 ----------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
func writeErr(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	writeJSON(w, map[string]string{"error": msg})
}

type openReq struct {
	Path string `json:"path"`
}
type previewReq struct {
	Page   int    `json:"page"`
	Sub    int    `json:"sub"`  // 文字重排产生的第几张输出页（0-based）
	Mode   string `json:"mode"` // processed | original
	Config Config `json:"config"`
}
type exportReq struct {
	Config Config `json:"config"`
	Output string `json:"output"`
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})

	// 内嵌的其它界面资源（CSS/JS/图片等）同样从 exe 内分发。
	// 当前界面把样式与脚本全部内联在 index.html，此路由为以后拆分资源预留，
	// 也让「整个 web/ 目录已嵌入 exe」可以被实际请求验证。
	mux.HandleFunc("/assets/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/assets/")
		// 只允许单层文件名，阻断 ../ 与子目录穿越（embed.FS 自身也不接受 ..）
		if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		b, err := webFS.ReadFile("web/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		ct := mime.TypeByExtension(filepath.Ext(name))
		if ct == "" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	})

	// 应用状态 / 默认参数 / 预设
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		path, n, orig := a.docPath, a.pageCount, a.originalName
		a.mu.Unlock()
		def := ""
		if path != "" {
			def = defaultOutputName(orig)
		}
		writeJSON(w, map[string]any{
			"opened": path != "", "path": path, "pageCount": n,
			"prefill": a.prefill, "originalName": orig, "defaultOutput": def,
			"config": DefaultConfig(), "presets": Presets(),
			// 流程节点元数据与默认顺序：界面据此渲染可拖动排序组件，
			// 不再自己维护一份可能过时的节点清单。
			"nodes": PipelineNodes(), "defaultPipeline": DefaultPipeline(),
			// 便于确认运行的是内嵌界面的单文件版本，而不是从磁盘读取 web/
			"embedded": true, "uiEntry": uiEntry, "uiBytes": len(indexHTML),
			"uiAssets": uiAssetNames,
		})
	})

	// 加载本地 PDF（绝对路径）
	mux.HandleFunc("/api/open", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		var q openReq
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			writeErr(w, 400, "请求解析失败: "+err.Error())
			return
		}
		if q.Path == "" {
			writeErr(w, 400, "请提供 PDF 路径")
			return
		}
		p := q.Path
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if _, err := os.Stat(p); err != nil {
			writeErr(w, 400, "文件不存在: "+p)
			return
		}
		orig := filepath.Base(p)
		n, err := a.open(p, orig)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pageCount": n, "path": p,
			"originalName": orig, "defaultOutput": defaultOutputName(orig)})
	})

	// 上传 PDF（浏览器文件选择）
	mux.HandleFunc("/api/upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			writeErr(w, 400, "multipart 解析失败: "+err.Error())
			return
		}
		var tmp, uploadName string
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				writeErr(w, 400, err.Error())
				return
			}
			if part.FormName() != "file" {
				part.Close()
				continue
			}
			// 浏览器上传的真实文件名；本地保存用的是临时名，不能拿它当默认导出名
			uploadName = part.FileName()
			f, err := os.CreateTemp("", "pdfopt-*.pdf")
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			tmp = f.Name()
			_, err = io.Copy(f, part)
			f.Close()
			part.Close()
			if err != nil {
				writeErr(w, 500, err.Error())
				return
			}
			break
		}
		if tmp == "" {
			writeErr(w, 400, "未收到文件")
			return
		}
		if uploadName == "" {
			uploadName = filepath.Base(tmp)
		}
		n, err := a.open(tmp, uploadName)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		writeJSON(w, map[string]any{"ok": true, "pageCount": n, "path": tmp,
			"originalName": uploadName, "defaultOutput": defaultOutputName(uploadName)})
	})

	// 实时预览：返回 Process 的编码结果（与导出完全同源）
	mux.HandleFunc("/api/preview", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		var q previewReq
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cfg := q.Config
		cfg.Normalize()
		src, err := a.sourceImage(q.Page, cfg.DPI)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		var res PageResult
		if q.Mode == "original" {
			// 原始扫描：保留彩色，不做增强、裁切或缩放，供前后对比
			res = PageResult{Color: toRGBA(src)}
		} else {
			pages := RenderPages(&cfg, src, q.Page)
			if len(pages) == 0 {
				writeErr(w, 500, "渲染结果为空")
				return
			}
			sub := q.Sub
			if sub < 0 || sub >= len(pages) {
				sub = 0
			}
			res = pages[sub]
			w.Header().Set("X-Reflow-Pages", strconv.Itoa(len(pages)))
			w.Header().Set("X-Reflow-Applied", strconv.FormatBool(res.Reflow.Applied))
			w.Header().Set("X-Reflow-Scale", strconv.FormatFloat(res.Reflow.Scale, 'f', 3, 64))
			w.Header().Set("X-Reflow-Source-Columns", strconv.Itoa(res.Reflow.SourceColumns))
			w.Header().Set("X-Reflow-Glyphs", strconv.Itoa(res.Reflow.Glyphs))
			w.Header().Set("X-Reflow-Puncts", strconv.Itoa(res.Reflow.Puncts))
			w.Header().Set("X-Reflow-Attached", strconv.Itoa(res.Reflow.Attached))
			w.Header().Set("X-Reflow-Paragraphs", strconv.Itoa(res.Reflow.Paragraphs))
			// 四边空白同样回传实际值：界面填的值可能被 Normalize 收缩过，
			// 提示里必须显示管线真正采用的边距
			w.Header().Set("X-Reflow-Margin-Top", strconv.Itoa(res.Reflow.MarginTop))
			w.Header().Set("X-Reflow-Margin-Bottom", strconv.Itoa(res.Reflow.MarginBottom))
			w.Header().Set("X-Reflow-Margin-Left", strconv.Itoa(res.Reflow.MarginLeft))
			w.Header().Set("X-Reflow-Margin-Right", strconv.Itoa(res.Reflow.MarginRight))
		}
		enc, err := EncodePage(res, cfg.JPEGQuality)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		w.Header().Set("Content-Type", enc.ContentType)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Page-W", strconv.Itoa(res.Width()))
		w.Header().Set("X-Page-H", strconv.Itoa(res.Height()))
		// 纠偏的真实执行结果随预览一起回传，界面显示的角就是管线里真正旋转的角
		d := res.Deskew
		applied := "0"
		if d.Applied {
			applied = "1"
		}
		w.Header().Set("X-Deskew-Applied", applied)
		w.Header().Set("X-Deskew-Angle", strconv.FormatFloat(d.Angle, 'f', 3, 64))
		w.Header().Set("X-Deskew-Detected", strconv.FormatFloat(d.Detected, 'f', 3, 64))
		w.Header().Set("X-Deskew-Confidence", strconv.FormatFloat(d.Confidence, 'f', 3, 64))
		w.Header().Set("X-Deskew-Samples", strconv.Itoa(d.Samples))
		// 抗卷曲的真实执行结果同样随预览回传，界面提示的数字来自管线而非另算
		dw := res.Dewarp
		dwApplied := "0"
		if dw.Applied {
			dwApplied = "1"
		}
		w.Header().Set("X-Dewarp-Applied", dwApplied)
		w.Header().Set("X-Dewarp-Lines", strconv.Itoa(dw.Lines))
		w.Header().Set("X-Dewarp-Bow", strconv.FormatFloat(dw.BowPx, 'f', 1, 64))
		w.Header().Set("X-Dewarp-MaxShift", strconv.Itoa(dw.MaxShift))
		w.Header().Set("X-Dewarp-SpacingCV", strconv.FormatFloat(dw.SpacingCV, 'f', 3, 64))
		_, _ = w.Write(enc.Bytes)
	})

	// 启动导出任务（后台执行，前端轮询进度）
	mux.HandleFunc("/api/export", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		a.mu.Lock()
		path, n, orig := a.docPath, a.pageCount, a.originalName
		a.mu.Unlock()
		if path == "" || n == 0 {
			writeErr(w, 400, "请先加载 PDF 文件")
			return
		}
		var q exportReq
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cfg := q.Config
		cfg.Normalize()
		out := q.Output
		if out == "" {
			// 默认：原文件名(去扩展名) + eink + .pdf，落到 outputs/ 目录。
			// 用户在界面填了路径则完全尊重手填值。
			if orig == "" {
				orig = filepath.Base(path)
			}
			out = filepath.Join("outputs", defaultOutputName(orig))
		}
		if abs, err := filepath.Abs(out); err == nil {
			out = abs
		}
		if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
			writeErr(w, 400, "输出目录不可用: "+err.Error())
			return
		}
		job := &ExportJob{ID: fmt.Sprintf("job-%d", time.Now().UnixNano()),
			Status: "running", Total: n, Started: time.Now().Unix()}
		a.jobsMu.Lock()
		a.jobs[job.ID] = job
		a.jobsMu.Unlock()
		go a.runExport(job, path, out, &cfg)
		writeJSON(w, map[string]any{"ok": true, "id": job.ID, "total": n,
			"output": out, "filename": filepath.Base(out)})
	})

	mux.HandleFunc("/api/export/status", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		a.jobsMu.Lock()
		job := a.jobs[id]
		a.jobsMu.Unlock()
		if job == nil {
			writeErr(w, 404, "任务不存在")
			return
		}
		job.mu.Lock()
		defer job.mu.Unlock()
		writeJSON(w, *job)
	})

	mux.HandleFunc("/api/export/download", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		a.jobsMu.Lock()
		job := a.jobs[id]
		a.jobsMu.Unlock()
		if job == nil {
			writeErr(w, 404, "任务不存在")
			return
		}
		job.mu.Lock()
		out, status := job.Output, job.Status
		job.mu.Unlock()
		if status != "done" {
			writeErr(w, 400, "导出尚未完成")
			return
		}
		w.Header().Set("Content-Disposition", downloadDisposition(filepath.Base(out)))
		http.ServeFile(w, r, out)
	})

	// 一致性自检：导出单页 -> 重新解析 PDF 内嵌图像 -> 与 Process 输出逐像素比对
	mux.HandleFunc("/api/verify", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		var q previewReq
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cfg := q.Config
		cfg.Normalize()
		src, err := a.sourceImage(q.Page, cfg.DPI)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		same, detail, err := verifyConsistencyAt(src, &cfg, q.Page, q.Sub)
		if err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, map[string]any{"identical": same, "detail": detail})
	})

	// 纠偏辅助：检测指定页的倾斜角，供界面显示与「一键填入手动角度」。
	// 检测输入与 Render 中纠偏节点执行前的图像完全同源，
	// 因此这里看到的检测角就是预览/导出会真正用上的角。
	mux.HandleFunc("/api/deskew/detect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		var q previewReq
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cfg := q.Config
		cfg.Normalize()
		src, err := a.sourceImage(q.Page, cfg.DPI)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		passthrough := cfg.isCoverPage(q.Page)
		var g *image.Gray
		if passthrough {
			g = toGray(src) // 封面直通：不做灰度增强
		} else {
			// 与真实管线同源：执行到纠偏之前的全部节点即停止。
			// 几何校正节点被拆开对待——抗卷曲段照常执行，只跳过纠偏本身，
			// 否则行还弯着会把投影峰抹平、检测角偏小。
			g = runBeforeDeskew(&cfg, src, q.Page)
		}
		angle, info := cfg.resolveDeskew(g, q.Page)
		detected, conf, samples := info.Detected, info.Confidence, info.Samples
		if cfg.DeskewMode == "manual" { // 手动模式本身不检测，这里单独测一次供参考
			detected, conf, samples = detectSkew(g, &cfg)
		}
		parity := "even"
		if (q.Page+1)%2 == 1 {
			parity = "odd"
		}
		writeJSON(w, map[string]any{
			"ok": true, "page": q.Page + 1, "parity": parity,
			"passthrough": passthrough, "width": g.Bounds().Dx(), "height": g.Bounds().Dy(),
			"mode": cfg.DeskewMode, "detected": detected,
			"confidence": conf, "samples": samples,
			"manual": info.Manual, "angle": angle, "applied": info.Applied,
		})
	})

	// 手动切边辅助：自动检测指定页的四边裁切量，供前端一键填入。
	// 与 Render 共用同一节点执行器与 autoCropBounds，
	// 保证"建议值"与实际自动切边的边界一致。
	// 注意：这里返回的是相对【纠偏后的页面】的裁切量；若同时开启自动切边，
	// 手动值会叠加在自动结果之后，因此前端「一键填入」会自动关闭自动切边。
	mux.HandleFunc("/api/crop/suggest", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeErr(w, 405, "需要 POST")
			return
		}
		var q previewReq
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		cfg := q.Config
		cfg.Normalize()
		src, err := a.sourceImage(q.Page, cfg.DPI)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		// 建议值相对「第一个切边节点之前」的页面：若纠偏排在切边之前，
		// 这里得到的就是纠偏后的图（画布可能已扩展）；若被拖到切边之后，
		// 则不会提前施加。始终与 Render 的节点顺序保持同一语义。
		stop := ""
		for _, id := range cfg.pipelineOrder() {
			if id == NodeAutoCrop || id == NodeManualCrop {
				stop = id
				break
			}
		}
		g := runGrayNodes(&cfg, src, q.Page, stop).Gray
		pw, ph := g.Bounds().Dx(), g.Bounds().Dy()
		x0, y0, x1, y1, ok := autoCropBounds(g, cfg.CropThreshold, cfg.CropPadding, cfg.CropMinPixels)
		if !ok { // 空白页：建议不裁
			x0, y0, x1, y1 = 0, 0, pw, ph
		}
		parity := "even"
		if (q.Page+1)%2 == 1 {
			parity = "odd"
		}
		pxMap := map[string]int{"left": x0, "top": y0, "right": pw - x1, "bottom": ph - y1}
		pctMap := map[string]float64{
			"left":   float64(x0) * 100 / float64(pw),
			"top":    float64(y0) * 100 / float64(ph),
			"right":  float64(pw-x1) * 100 / float64(pw),
			"bottom": float64(ph-y1) * 100 / float64(ph),
		}

		// 稳健建议：按墨量累计分布找内容边界（忽略边缘黑线），再保留 CropPadding 白边。
		// 仅作为"一键填入"的参考值；"px/percent" 字段仍严格对应 autoCrop 的实际结果。
		rx0, ry0, rx1, ry1 := robustContentBounds(g, cfg.CropThreshold, 0.005)
		rx0, ry0 = rx0-cfg.CropPadding, ry0-cfg.CropPadding
		rx1, ry1 = rx1+cfg.CropPadding, ry1+cfg.CropPadding
		rx0, ry0 = max(0, min(pw, rx0)), max(0, min(ph, ry0))
		rx1, ry1 = max(0, min(pw, rx1)), max(0, min(ph, ry1))
		if rx1 <= rx0 {
			rx0, rx1 = 0, pw
		}
		if ry1 <= ry0 {
			ry0, ry1 = 0, ph
		}
		recPx := map[string]int{"left": rx0, "top": ry0, "right": pw - rx1, "bottom": ph - ry1}
		recPct := map[string]float64{
			"left":   float64(rx0) * 100 / float64(pw),
			"top":    float64(ry0) * 100 / float64(ph),
			"right":  float64(pw-rx1) * 100 / float64(pw),
			"bottom": float64(ph-ry1) * 100 / float64(ph),
		}

		writeJSON(w, map[string]any{
			"ok": ok, "page": q.Page + 1, "parity": parity,
			"passthrough": cfg.isCoverPage(q.Page), // 封面直通页的建议值无意义，前端提示
			"width":       pw, "height": ph,
			"bounds": [4]int{x0, y0, x1, y1},
			"px":     pxMap, "percent": pctMap,
			"recommend": map[string]any{"px": recPx, "percent": recPct},
		})
	})

	return mux
}

// runExport 用独立的 PDF 文档实例渲染，避免阻塞预览。
func (a *App) runExport(job *ExportJob, srcPath, out string, cfg *Config) {
	set := func(status, msg string, done int) {
		job.mu.Lock()
		job.Status, job.Message, job.Done = status, msg, done
		if status != "running" {
			job.Finished = time.Now().Unix()
		}
		job.mu.Unlock()
	}
	doc, err := fitz.New(srcPath)
	if err != nil {
		set("error", "打开源文件失败: "+err.Error(), 0)
		return
	}
	defer doc.Close()
	n := doc.NumPage()
	job.mu.Lock()
	job.Total = n
	job.mu.Unlock()
	// 源 PDF 的目录/书签要跟着重排后的页码走；先读出来，按输出映射改写。
	toc, _ := doc.ToC()
	mapping := NewPageMapping()

	w, err := NewPDFWriter(out, n, cfg.OutputDPI, cfg.JPEGQuality)
	if err != nil {
		set("error", "创建输出失败: "+err.Error(), 0)
		return
	}
	if cfg.DualLayer && cfg.ReflowEnabled {
		w.EnableTextLayer()
	}
	start := time.Now()
	rendered := 0
	for i := 0; i < n; i++ {
		var img *image.RGBA
		if cfg.DPI > 0 {
			img, err = doc.ImageDPI(i, cfg.DPI)
		} else {
			img, err = doc.Image(i)
		}
		if err != nil {
			w.f.Close()
			set("error", fmt.Sprintf("第 %d 页渲染失败: %v", i+1, err), i)
			return
		}
		pages := RenderPages(cfg, img, i)
		for _, res := range pages {
			if e := buildTextLayer(&res, cfg); e != nil {
				w.f.Close()
				set("error", fmt.Sprintf("第 %d 页 OCR 失败: %v", i+1, e), i)
				return
			}
			if err = w.AddPage(res); err != nil {
				w.f.Close()
				set("error", fmt.Sprintf("第 %d 页写入失败: %v", i+1, err), i)
				return
			}
			mapping.Add(i)
			rendered++
		}
		if i%5 == 0 || i == n-1 {
			elapsed := time.Since(start).Seconds()
			msg := fmt.Sprintf("已处理 %d/%d 源页，已写出 %d 页（%.0f 页/秒）",
				i+1, n, rendered, float64(i+1)/elapsed)
			set("running", msg, i+1)
		}
	}
	w.SetOutline(RemapOutline(toc, mapping))
	if err = w.Close("pdfopt optimized"); err != nil {
		set("error", "收尾写入失败: "+err.Error(), n)
		return
	}
	fi, _ := os.Stat(out)
	size := ""
	if fi != nil {
		size = fmt.Sprintf("%.1f MB", float64(fi.Size())/1024/1024)
	}
	_, outputPages := w.Progress()
	job.mu.Lock()
	job.Output = out
	job.OutputPages = outputPages
	job.mu.Unlock()
	set("done", fmt.Sprintf("完成：%d 源页 → %d 输出页，%s，耗时 %.1fs",
		n, outputPages, size, time.Since(start).Seconds()), n)
	log.Printf("导出完成: %s (%s)", out, size)
}
