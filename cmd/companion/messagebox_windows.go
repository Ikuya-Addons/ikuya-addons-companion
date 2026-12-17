//go:build windows

package main

import (
	"golang.org/x/sys/windows"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// Account safety: a message box owned by nothing, of this program's own making.
// The only other action is opening a web page in the default browser.

const (
	messageBoxTitle     = brand.Name
	runtimeMissingText  = brand.Name + " needs the Microsoft Edge WebView2 Runtime to show its window. The link to the game works without it."
	runtimeDownloadPage = "https://developer.microsoft.com/microsoft-edge/webview2/"

	mbOKCancel        = 0x00000001
	mbIconInformation = 0x00000040
	mbSetForeground   = 0x00010000
	idOK              = 1
)

// showRuntimeMissingBox tells the user the window needs the WebView2 runtime
// and, on OK, opens Microsoft's download page in the browser. It blocks until
// the box is answered.
func showRuntimeMissingBox() {
	text, err := windows.UTF16PtrFromString(runtimeMissingText)
	if err != nil {
		return
	}
	title, _ := windows.UTF16PtrFromString(messageBoxTitle)
	ret, _ := windows.MessageBox(0, text, title, mbOKCancel|mbIconInformation|mbSetForeground)
	if ret != idOK {
		return
	}
	_ = windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(runtimeDownloadPage), nil, nil, windows.SW_SHOWNORMAL)
}
