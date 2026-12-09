@echo off
chcp 65001 >nul
REM pdfopt 构建脚本（Windows）
REM 需要 Go >= 1.24 与 gcc（MinGW-w64），依赖已在模块缓存中，可离线构建
setlocal
set GOTOOLCHAIN=go1.24.0
set GOFLAGS=-mod=mod
set GOPROXY=off
set CGO_ENABLED=1

echo [1/2] 正在编译 pdfopt.exe ...
go build -o pdfopt.exe .
if errorlevel 1 (
    echo 编译失败。若为首次构建且缺少 go-fitz 依赖，请改用在线构建：
    echo   set GOPROXY=https://goproxy.cn
    echo   go mod tidy ^&^& go build -o pdfopt.exe .
    exit /b 1
)
echo [2/2] 编译完成：%~dp0pdfopt.exe
echo.
echo 单文件分发：整个 web/ 界面目录已编译进 exe，
echo   可把 pdfopt.exe 单独复制到任意目录或其它电脑运行，
echo   不需要 web/ 目录、go.mod、配置文件或额外界面文件。
echo   运行 pdfopt.exe -version 可查看内嵌界面大小与构建信息。
echo.
echo 启动图形界面：
echo   直接运行 pdfopt.exe 即可（启动后自动打开默认浏览器）
echo   界面初始为空白，在界面里选择 PDF 文件后再预览
echo   可选：-open "D:\books\scan.pdf" 只预填路径，不自动加载
echo   可选：-no-browser 不自动打开浏览器；-addr 127.0.0.1:8787 改端口
echo.
endlocal
