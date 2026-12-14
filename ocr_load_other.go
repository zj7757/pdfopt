//go:build !windows && !linux

package main

import "fmt"

func openOCRLibrary(string) (uintptr, error) { return 0, fmt.Errorf("unsupported platform") }
func ocrSymbol(uintptr, string) (uintptr, error) {
	return 0, fmt.Errorf("unsupported platform")
}
