package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"github.com/docopt/docopt-go"
)

// acquireScreenshotQueueForCommand 在设备解析之前为单帧 screenshot 命令取得设备级排队锁。
// 排队键取自 -u / GO_IOS_UDID（未指定时用默认键），因为此时还没有解析出真实 UDID。
// 非 screenshot 命令（screenshotDeadline 未设置）返回空操作的 release。
// 等不到锁（超过整体预算）时退出 124。
func acquireScreenshotQueueForCommand(arguments docopt.Opts) func() {
	if screenshotDeadline.IsZero() {
		return func() {}
	}
	key, _ := arguments.String("-u")
	if key == "" {
		key = os.Getenv("GO_IOS_UDID")
	}
	if key == "" {
		key = executionLogDefaultKey
	}
	release, ok := acquireScreenshotQueue(executionLogDir, key, screenshotDeadline)
	if !ok {
		exitCLI(executionTimeoutExitCode)
	}
	return release
}

// 同一台设备一次只允许一个 screenshot 访问 instruments 服务。并发建立多条连接时，
// 设备会拒绝其中大部分（实测 3 路并发 24 次仅 1 次成功），串行后 9 次全部成功。
//
// 锁由执行截图的进程在设备解析、tunnel 查询、RSD 握手之前获取（见 acquireScreenshotQueueForCommand），
// 这样并发启动的多个 screenshot 进程只会排队，不会同时冲击设备的 RSD / instruments 服务；
// 存续时间约等于它访问设备的时间；进程以任何方式结束（正常退出、超时 124、被杀）都由操作系统释放，
// 不需要清理死锁文件。
// 等待只受整体截止时间限制，等不到锁时返回 false（调用方退出 124）。
//
// 内核唤醒等待者的顺序不保证严格先来先到；预算兜住了最坏等待时间。
func acquireScreenshotQueue(dir, key string, deadline time.Time) (release func(), ok bool) {
	noop := func() {}
	if dir == "" || key == "" {
		diagnosticWarn("screenshot queue disabled", "reason", "missing lock directory or device key")
		return noop, true
	}
	sum := sha256.Sum256([]byte(key))
	path := filepath.Join(dir, "go-ios-screenshot-"+hex.EncodeToString(sum[:8])+".lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		// 锁文件不可用时不能让截图整体失败，退回到无队列的旧行为并留下诊断。
		diagnosticWarn("screenshot queue unavailable", "error", err)
		return noop, true
	}
	started := time.Now()
	diagnosticInfo("screenshot queue wait started", "udid", key)
	result := make(chan error, 1)
	// 阻塞式加锁无法被取消；超时后进程会立即退出，由操作系统回收该协程与文件句柄。
	go func() { result <- lockFileExclusive(file) }()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case err := <-result:
		if err != nil {
			_ = file.Close()
			diagnosticWarn("screenshot queue unavailable", "error", err)
			return noop, true
		}
		diagnosticInfo("screenshot queue wait completed", "udid", key, "duration_ms", time.Since(started).Milliseconds())
		return func() {
			_ = unlockFile(file)
			_ = file.Close()
		}, true
	case <-timer.C:
		diagnosticError("screenshot queue wait timed out", "udid", key, "duration_ms", time.Since(started).Milliseconds())
		return noop, false
	}
}
