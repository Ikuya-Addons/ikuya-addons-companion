//go:build windows

package main

import (
	"strings"
	"testing"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

func TestRuntimeMissingBoxNamesTheProgram(t *testing.T) {
	if messageBoxTitle != brand.Name {
		t.Errorf("title = %q, want %q", messageBoxTitle, brand.Name)
	}
	if !strings.HasPrefix(runtimeMissingText, brand.Name+" needs the Microsoft Edge WebView2 Runtime") {
		t.Errorf("text = %q", runtimeMissingText)
	}
}
