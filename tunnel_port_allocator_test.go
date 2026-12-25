package main

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func newTestAllocator(t *testing.T) *tunnelAutoAllocator {
	t.Helper()
	return &tunnelAutoAllocator{dir: t.TempDir()}
}

func TestTunnelAutoAllocateSequential(t *testing.T) {
	a := newTestAllocator(t)
	port, ln, err := a.Allocate("127.0.0.1", false)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	defer ln.Close()
	if port != tunnelAutoBasePort {
		t.Fatalf("first port = %d, want %d", port, tunnelAutoBasePort)
	}
	second, ln2, err := a.Allocate("127.0.0.1", false)
	if err != nil {
		t.Fatalf("second Allocate: %v", err)
	}
	defer ln2.Close()
	if second != tunnelAutoBasePort+tunnelAutoPortStep {
		t.Fatalf("second port = %d, want %d", second, tunnelAutoBasePort+tunnelAutoPortStep)
	}
}

func TestTunnelAutoAllocateWrapsAtMax(t *testing.T) {
	a := newTestAllocator(t)
	if err := os.WriteFile(a.cursorPath(), []byte(strconv.Itoa(tunnelAutoMaxPort)), 0666); err != nil {
		t.Fatal(err)
	}
	port, ln, err := a.Allocate("127.0.0.1", false)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	ln.Close()
	if port != tunnelAutoMaxPort {
		t.Fatalf("port = %d, want %d", port, tunnelAutoMaxPort)
	}
	next, ln2, err := a.Allocate("127.0.0.1", false)
	if err != nil {
		t.Fatalf("second Allocate: %v", err)
	}
	ln2.Close()
	if next != tunnelAutoBasePort {
		t.Fatalf("wrapped port = %d, want %d", next, tunnelAutoBasePort)
	}
}

func TestTunnelAutoAllocateSkipsOccupiedAtWrap(t *testing.T) {
	a := newTestAllocator(t)
	// 占住 48100 与 28100，游标指向 48100，应回绕后跳过 28100 拿到 28110。
	busy1, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(tunnelAutoMaxPort))
	if err != nil {
		t.Skipf("cannot bind %d: %v", tunnelAutoMaxPort, err)
	}
	defer busy1.Close()
	busy2, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(tunnelAutoBasePort))
	if err != nil {
		t.Skipf("cannot bind %d: %v", tunnelAutoBasePort, err)
	}
	defer busy2.Close()
	if err := os.WriteFile(a.cursorPath(), []byte(strconv.Itoa(tunnelAutoMaxPort)), 0666); err != nil {
		t.Fatal(err)
	}
	port, ln, err := a.Allocate("127.0.0.1", false)
	if err != nil {
		t.Fatalf("Allocate: %v", err)
	}
	ln.Close()
	if port != tunnelAutoBasePort+tunnelAutoPortStep {
		t.Fatalf("port = %d, want %d", port, tunnelAutoBasePort+tunnelAutoPortStep)
	}
}

func TestTunnelAutoAllocatorUsesSharedDir(t *testing.T) {
	a := newTestAllocator(t)
	if filepath.Dir(a.lockPath()) != a.dir || filepath.Dir(a.cursorPath()) != a.dir {
		t.Fatalf("lock/cursor must live in allocator dir %s", a.dir)
	}
}
