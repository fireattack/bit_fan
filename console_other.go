//go:build !windows

package main

import (
	"fmt"
	"os"
)

// stdinIsConsole 判断标准输入是否是终端（被管道 / 重定向时为 false）。
func stdinIsConsole() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// waitAnyKey 等待用户按键后退出。
// 若标准输入不是终端（被重定向 / 管道 / 脚本调用），直接返回，避免卡住。
func waitAnyKey() {
	if !stdinIsConsole() {
		return
	}
	fmt.Print("\n按任意键退出 ...")
	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
}
