package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/gen2brain/go-fitz"
)

// all:web 把整个界面目录编译进 exe（含以 . 开头的隐藏文件）。
// 生成的 pdfopt.exe 是完整单文件：可单独复制到任意目录运行，
// 运行时不需要 web/、go.mod、配置文件，也不读取磁盘上的界面文件。
//
//go:embed all:web
var webFS embed.FS

// uiEntry 是内嵌界面的入口；uiAssetNames 是同目录下的其它资源（供 /assets/ 路由分发）。
const uiEntry = "web/index.html"

var (
	indexHTML    []byte
	uiAssetNames []string
)

// loadUI 从编译期嵌入的文件系统取出界面并校验完整性。
// 宁可启动时明确报错，也不要在界面文件漏嵌时给用户一个空白页。
func loadUI() ([]byte, error) {
	b, err := webFS.ReadFile(uiEntry)
	if err != nil {
		return nil, fmt.Errorf("读取内嵌界面 %s 失败: %w", uiEntry, err)
	}
	if len(b) < 1024 {
		return nil, fmt.Errorf("内嵌界面异常：仅 %d 字节", len(b))
	}
	s := string(b)
	for _, marker := range []string{"<!DOCTYPE html", "<style>", "<script>", "</html>", "computeAvailability"} {
		if !strings.Contains(s, marker) {
			return nil, fmt.Errorf("内嵌界面缺少关键内容 %q（编译时 web/ 目录可能不完整）", marker)
		}
	}
	entries, err := fs.ReadDir(webFS, "web")
	if err != nil {
		return nil, fmt.Errorf("读取内嵌界面目录失败: %w", err)
	}
	uiAssetNames = []string{} // 每次都重建，避免重复调用时累积
	for _, e := range entries {
		if !e.IsDir() && e.Name() != "index.html" {
			uiAssetNames = append(uiAssetNames, e.Name())
		}
	}
	sort.Strings(uiAssetNames)
	return b, nil
}

func main() {
	var err error
	indexHTML, err = loadUI()
	if err != nil {
		log.Fatal("嵌入前端失败: ", err)
	}

	addr := flag.String("addr", "127.0.0.1:8787", "本地服务监听地址")
	// 启动一律为空白界面：-open 只把路径预填到输入框，不加载、不预览，
	// 由用户在界面上主动点「加载」或「选择文件」后才开始预览。
	prefillPath := flag.String("open", "", "预填到界面的 PDF 路径（不会自动加载或预览）")
	noBrowser := flag.Bool("no-browser", false, "启动时不自动打开默认浏览器")
	// CLI 批处理模式
	cliIn := flag.String("in", "", "[CLI] 输入 PDF 路径")
	cliOut := flag.String("out", "", "[CLI] 输出 PDF 路径")
	cliCfg := flag.String("config", "", "[CLI] JSON 配置文件路径（留空用默认参数）")
	cliPreset := flag.String("preset", "", "[CLI] 预设名，如 黑白二值（Otsu）")
	cliDPI := flag.Float64("dpi", 0, "[CLI] 渲染 DPI（0=原生分辨率）")
	cliPages := flag.Int("pages", 0, "[CLI] 只处理前 N 页（0=全部）")
	cliDual := flag.Bool("dual-layer", false, "[CLI] 重排后做 OCR，输出可搜索的双层 PDF")
	showVersion := flag.Bool("version", false, "显示版本与内嵌界面信息后退出")
	flag.Parse()

	if *showVersion {
		fmt.Printf("pdfopt 单文件版\n")
		fmt.Printf("  界面资源: 已内嵌 %s（%d 字节，附加资源 %d 个）\n",
			uiEntry, len(indexHTML), len(uiAssetNames))
		fmt.Printf("  运行依赖: 无（不需要 web/ 目录、配置文件或额外界面文件）\n")
		fmt.Printf("  构建平台: %s/%s  %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
		return
	}

	if *cliIn != "" {
		if err := runCLI(*cliIn, *cliOut, *cliCfg, *cliPreset, *cliDPI, *cliPages, *cliDual); err != nil {
			fmt.Fprintln(os.Stderr, "错误:", err)
			os.Exit(1)
		}
		return
	}

	app := NewApp()
	app.prefill = *prefillPath

	srv := &http.Server{
		Addr:              *addr,
		Handler:           app.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// 先监听再开浏览器，保证浏览器连上时端口已就绪
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("端口监听失败 %s: %v", *addr, err)
	}
	url := "http://" + *addr

	fmt.Println()
	fmt.Println("  ╔══════════════════════════════════════════════════════════╗")
	fmt.Println("  ║   PDF 扫描页优化工具  ·  pdfopt                            ║")
	fmt.Println("  ║   实时预览 / 参数可调 / 所见即所得                         ║")
	fmt.Println("  ╚══════════════════════════════════════════════════════════╝")
	fmt.Println()
	fmt.Printf("  访问地址: %s\n", url)
	fmt.Printf("  界面已内嵌于 exe（%.1f KB），可独立运行，无需 web/ 目录\n",
		float64(len(indexHTML))/1024)
	fmt.Println("  界面初始为空白，请在界面上选择 PDF 文件后再预览")
	if *noBrowser {
		fmt.Println("  已禁用自动打开浏览器（-no-browser）")
	} else {
		fmt.Println("  正在自动打开默认浏览器…")
		go func() {
			time.Sleep(300 * time.Millisecond)
			if e := openBrowser(url); e != nil {
				log.Printf("自动打开浏览器失败，请手动访问 %s（%v）", url, e)
			}
		}()
	}
	fmt.Println("  按 Ctrl+C 退出")
	fmt.Println()
	log.Fatal(srv.Serve(ln))
}

// openBrowser 调用系统默认浏览器打开 url；用 Start 而非 Run，避免浏览器进程阻塞服务。
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func runCLI(in, out, cfgPath, presetName string, dpi float64, limit int, dualLayer bool) error {
	cfg := DefaultConfig()
	if presetName != "" {
		found := false
		for _, p := range Presets() {
			if p.Name == presetName {
				cfg, found = p.Config, true
				break
			}
		}
		if !found {
			return fmt.Errorf("未知预设 %q；可用: %v", presetName, presetNames())
		}
	}
	if cfgPath != "" {
		b, err := os.ReadFile(cfgPath)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return fmt.Errorf("配置解析失败: %w", err)
		}
	}
	if dpi > 0 {
		cfg.DPI = dpi
	}
	cfg.Normalize()
	if dualLayer {
		cfg.DualLayer = true
	}
	if out == "" {
		// 与 Web 下载保持一致：<原文件名>eink.pdf
		out = filepath.Join("outputs", defaultOutputName(in))
	}
	if abs, err := filepath.Abs(out); err == nil {
		out = abs
	}
	if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
		return err
	}

	doc, err := fitz.New(in)
	if err != nil {
		return fmt.Errorf("打开 PDF 失败: %w", err)
	}
	defer doc.Close()
	n := doc.NumPage()
	if limit > 0 && limit < n {
		n = limit
	}
	// 目录/书签指向源页；导出时记录源页到输出页的映射，收尾时按新页码重写。
	toc, _ := doc.ToC()
	mapping := NewPageMapping()
	w, err := NewPDFWriter(out, n, cfg.OutputDPI, cfg.JPEGQuality)
	if err != nil {
		return err
	}
	if cfg.DualLayer && cfg.ReflowEnabled {
		w.EnableTextLayer()
	}
	start := time.Now()
	rendered := 0
	for i := 0; i < n; i++ {
		// 与 Web 导出完全相同的渲染 + 处理路径
		var (
			src image.Image
			e   error
		)
		if cfg.DPI > 0 {
			src, e = doc.ImageDPI(i, cfg.DPI)
		} else {
			src, e = doc.Image(i)
		}
		if e != nil {
			return fmt.Errorf("第 %d 页渲染失败: %w", i+1, e)
		}
		for _, res := range RenderPages(&cfg, src, i) {
			if e := buildTextLayer(&res, &cfg); e != nil {
				return fmt.Errorf("第 %d 页 OCR 失败: %w", i+1, e)
			}
			if e := w.AddPage(res); e != nil {
				return fmt.Errorf("第 %d 页写入失败: %w", i+1, e)
			}
			mapping.Add(i)
			rendered++
		}
		if (i+1)%100 == 0 || i+1 == n {
			fmt.Printf("  已处理 %d/%d 源页（已写出 %d 页）\n", i+1, n, rendered)
		}
	}
	w.SetOutline(RemapOutline(toc, mapping))
	if err := w.Close("pdfopt optimized"); err != nil {
		return err
	}
	_, outputPages := w.Progress()
	fi, _ := os.Stat(out)
	fmt.Printf("\n完成: %s (%d 源页 → %d 输出页, %.1f MB, %.1fs, %s)\n",
		out, n, outputPages, float64(fi.Size())/1024/1024, time.Since(start).Seconds(),
		runtime.GOOS)
	return nil
}

func presetNames() []string {
	var out []string
	for _, p := range Presets() {
		out = append(out, p.Name)
	}
	return out
}
