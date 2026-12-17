package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	fs := flag.NewFlagSet("icp-tool", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:8899", "本地界面服务监听地址")
	noOpen := fs.Bool("no-open", false, "仅启动本地服务，不打开桌面窗口")
	if err := fs.Parse(os.Args[1:]); err != nil {
		os.Exit(2)
	}
	if err := launchUI(*addr, *noOpen); err != nil {
		fmt.Fprintln(os.Stderr, "启动失败:", err)
		os.Exit(1)
	}
}
