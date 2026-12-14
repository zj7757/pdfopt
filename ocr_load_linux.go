//go:build linux

package main

import "github.com/ebitengine/purego"

func openOCRLibrary(path string) (uintptr, error) {
	return purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_GLOBAL)
}

func ocrSymbol(lib uintptr, name string) (uintptr, error) {
	return purego.Dlsym(lib, name)
}
