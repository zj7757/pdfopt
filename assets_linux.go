//go:build linux

package main

import _ "embed"

//go:embed assets/ocr-linux.zip
var ocrAssetZip []byte

const ocrNativeName = "libRapidOcrOnnx.so"
