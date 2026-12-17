//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"icpgo/internal/webui"
)

// launchUI starts the local HTTP server and opens the default browser.
// (The native WebView2 window is Windows-only; on Linux/VPS access the UI via
// SSH port forwarding or directly.)
func launchUI(addr string, noOpen bool) error {
	_, url, err := webui.Start(addr)
	if err != nil && addr == "127.0.0.1:8899" {
		_, url, err = webui.Start("127.0.0.1:0")
	}
	if err != nil {
		return err
	}
	fmt.Println("ICP 工具 Web UI:", url)
	if !noOpen {
		webui.OpenBrowser(url)
	}
	fmt.Println("按 Ctrl+C 退出")
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
	return nil
}
