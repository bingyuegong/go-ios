package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// 自动分配 tunnel-info-port 的参数：全局共享游标，28100 起步，步长 10，
// 累加到 48100 后回绕到 28100 重新扫描。
// 步长 10 为 go-ios 内部的 userspace 监听端口（tunnel-info-port + 1）预留空间。
const (
	tunnelAutoBasePort = 28100
	tunnelAutoMaxPort  = 48100
	tunnelAutoPortStep = 10
)

// tunnelAutoAllocator 在 /tmp/go-ios-tunnels 下维护全局游标与进程间锁。
// 每台设备的 tunnel agent 是独立进程，因此游标必须持久化到文件，
// 并用 flock 串行化“读游标 -> 探测端口 -> 写游标”的临界区。
type tunnelAutoAllocator struct {
	dir string
}

var globalTunnelAutoAllocator = &tunnelAutoAllocator{
	dir: defaultTunnelPortRegistryDir(),
}

func (a *tunnelAutoAllocator) cursorPath() string {
	return filepath.Join(a.dir, "alloc.cursor")
}

func (a *tunnelAutoAllocator) lockPath() string {
	return filepath.Join(a.dir, "alloc.lock")
}

// Allocate 在全局锁内挑选下一个可用端口并返回已绑定的 listener。
// 返回已绑定的 listener 而不是仅返回端口号，是为了消除“探测后到监听前”
// 被其他进程抢占的竞态：调用方直接用该 listener 提供 HTTP 服务。
func (a *tunnelAutoAllocator) Allocate(host string, userspace bool) (int, net.Listener, error) {
	if err := os.MkdirAll(a.dir, 0777); err != nil {
		return 0, nil, fmt.Errorf("Allocate: mkdir: %w", err)
	}
	_ = os.Chmod(a.dir, 0777)

	release, err := lockFile(a.lockPath())
	if err != nil {
		return 0, nil, fmt.Errorf("Allocate: lock: %w", err)
	}
	defer release()

	reserved := a.reservedPorts()
	if host == "" {
		host = "127.0.0.1"
	}
	slots := (tunnelAutoMaxPort-tunnelAutoBasePort)/tunnelAutoPortStep + 1
	candidate := a.readCursor()
	for i := 0; i < slots; i++ {
		if candidate > tunnelAutoMaxPort {
			candidate = tunnelAutoBasePort
		}
		if reserved[candidate] {
			candidate += tunnelAutoPortStep
			continue
		}
		ln, listenErr := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(candidate)))
		if listenErr != nil {
			candidate += tunnelAutoPortStep
			continue
		}
		if userspace {
			// userspace 模式会额外监听 candidate+1，必须是空闲的。
			aux, auxErr := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(candidate+1)))
			if auxErr != nil {
				_ = ln.Close()
				candidate += tunnelAutoPortStep
				continue
			}
			_ = aux.Close()
		}
		a.writeCursor(a.nextCursor(candidate))
		return candidate, ln, nil
	}
	return 0, nil, fmt.Errorf("Allocate: no free tunnel-info-port in [%d, %d] step %d", tunnelAutoBasePort, tunnelAutoMaxPort, tunnelAutoPortStep)
}

func (a *tunnelAutoAllocator) nextCursor(port int) int {
	next := port + tunnelAutoPortStep
	if next > tunnelAutoMaxPort {
		return tunnelAutoBasePort
	}
	return next
}

func (a *tunnelAutoAllocator) readCursor() int {
	data, err := os.ReadFile(a.cursorPath())
	if err != nil {
		return tunnelAutoBasePort
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || port < tunnelAutoBasePort || port > tunnelAutoMaxPort {
		return tunnelAutoBasePort
	}
	return port
}

func (a *tunnelAutoAllocator) writeCursor(port int) {
	_ = os.WriteFile(a.cursorPath(), []byte(strconv.Itoa(port)), 0666)
}

// reservedPorts 返回仍被存活 go-ios agent 占用的端口（含各自的 +1 userspace 端口）。
// 注册表中已失效的记录不阻止分配。
func (a *tunnelAutoAllocator) reservedPorts() map[int]bool {
	reserved := map[int]bool{}
	entries, err := os.ReadDir(a.dir)
	if err != nil {
		return reserved
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".port") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(a.dir, name))
		if err != nil {
			continue
		}
		port, pid, ok := parsePortPid(strings.TrimSpace(string(data)))
		if !ok || !isPidAliveAndGoIos(pid) {
			continue
		}
		reserved[port] = true
		reserved[port+1] = true
	}
	return reserved
}
