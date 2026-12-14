//go:build windows

package main

import "golang.org/x/sys/windows"

func openOCRLibrary(path string) (uintptr, error) {
	h, err := windows.LoadLibrary(path)
	return uintptr(h), err
}

func ocrSymbol(lib uintptr, name string) (uintptr, error) {
	a, err := windows.GetProcAddress(windows.Handle(lib), name)
	return uintptr(a), err
}
