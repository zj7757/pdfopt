//go:build windows

package main

import _ "embed"

//go:embed assets/ocr-win.zip
var ocrAssetZip []byte

const ocrNativeName = "RapidOcrOnnx.dll"
