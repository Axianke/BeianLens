//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"

	"icpgo/internal/webui"
)

// launchUI starts the local HTTP server and opens the tool in a native
// WebView2 desktop window.
func launchUI(addr string, noOpen bool) error {
	srv, url, err := webui.Start(addr)
	if err != nil && addr == "127.0.0.1:8899" {
		// default port busy: fall back to an ephemeral port
		srv, url, err = webui.Start("127.0.0.1:0")
	}
	if err != nil {
		return err
	}
	_ = srv
	if noOpen {
		fmt.Println("Web UI:", url)
		select {}
	}
	runtime.LockOSThread()
	// Scale the initial window by the real system DPI so it keeps the same
	// logical (1400x920 DIP) size on 125%/150% displays instead of looking small.
	scale := systemDPIScale()
	if scale < 1 {
		scale = 1
	}
	winW := uint(1400 * scale)
	winH := uint(920 * scale)
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		DataPath:  filepath.Join(os.TempDir(), "icp-tool-webview2"),
		WindowOptions: webview2.WindowOptions{
			Title:  "企业名称补全 + ICP 备案查询工具",
			Width:  winW,
			Height: winH,
			Center: true,
		},
	})
	if w == nil {
		// WebView2 runtime missing: fall back to default browser
		fmt.Println("WebView2 不可用，改用默认浏览器打开:", url)
		showMessageBox("企业名称补全 + ICP 备案查询工具",
			"WebView2 组件初始化失败，已改用默认浏览器打开界面。\n如浏览器未弹出，请手动访问:\n"+url)
		webui.OpenBrowser(url)
		select {}
	}
	defer w.Destroy()
	w.SetSize(int(winW), int(winH), webview2.HintNone)
	w.Navigate(url)
	w.Run()
	return nil
}

func showMessageBox(title, text string) {
	user32 := windows.NewLazyDLL("user32.dll")
	proc := user32.NewProc("MessageBoxW")
	t, _ := windows.UTF16PtrFromString(title)
	m, _ := windows.UTF16PtrFromString(text)
	proc.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), 0x40) // MB_ICONINFORMATION
}
