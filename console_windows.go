//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode = kernel32.NewProc("SetConsoleMode")
)

const (
	enableLineInput = 0x0002
	enableEchoInput = 0x0004
)

// stdinIsConsole 判断标准输入是否是控制台（被管道 / 重定向时为 false）。
func stdinIsConsole() bool {
	var mode uint32
	ret, _, _ := procGetConsoleMode.Call(uintptr(syscall.Handle(os.Stdin.Fd())), uintptr(unsafe.Pointer(&mode)))
	return ret != 0
}

// waitAnyKey 等待用户按下任意一个键（不需要回车）。
// 双击 exe 运行时窗口会在程序结束后立刻关闭，必须停在这里让用户看清结果。
// 若标准输入不是控制台（被重定向 / 管道 / 脚本调用），直接返回，避免卡住。
func waitAnyKey() {
	if !stdinIsConsole() {
		return
	}

	fmt.Print("\n按任意键退出 ...")

	// 关闭行输入与回显：按下任意键即可返回。
	handle := syscall.Handle(os.Stdin.Fd())
	var mode uint32
	procGetConsoleMode.Call(uintptr(handle), uintptr(unsafe.Pointer(&mode)))
	raw := mode &^ (enableLineInput | enableEchoInput)
	procSetConsoleMode.Call(uintptr(handle), uintptr(raw))
	defer procSetConsoleMode.Call(uintptr(handle), uintptr(mode))

	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
}
