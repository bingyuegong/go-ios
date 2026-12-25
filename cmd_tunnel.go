package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"github.com/bingyuegong/go-ios/ios/tunnel"
	"github.com/docopt/docopt-go"
)

type tunnelCommandContext struct {
	Args           docopt.Opts
	TunnelInfoHost string
	TunnelInfoPort int
}

func isTunnelCommand(args docopt.Opts) bool {
	return boolArg(args, "tunnel")
}

// tunnelTargetUDID returns the device udid for a per-device tunnel command,
// falling back to the GO_IOS_UDID environment variable.
func tunnelTargetUDID(args docopt.Opts) string {
	udid, _ := args.String("-u")
	if udid == "" {
		udid = os.Getenv("GO_IOS_UDID")
	}
	return udid
}

// tunnelPortForUDID 返回指定 udid 应使用的 tunnel-info-port。
// 若用户显式传了 --tunnel-info-port（即 ctx.TunnelInfoPort != 默认值），直接使用；
// 否则从本地注册表查询，查不到则降级到默认 60105。
// 返回 ok=false 表示既未显式指定端口，注册表中也没有该设备的有效记录。
// 单设备 agent 的端口由自动分配器分配并写入注册表，因此这里不再降级到默认端口，
// 避免误连到默认端口上的其他服务。
func tunnelPortForUDID(ctx tunnelCommandContext, udid string) (int, bool) {
	_, explicitErr := ctx.Args.Int("--tunnel-info-port")
	if explicitErr == nil {
		// 用户显式指定了端口，直接使用
		return ctx.TunnelInfoPort, true
	}
	if udid != "" {
		if port, ok := globalTunnelPortRegistry.Lookup(udid); ok {
			return port, true
		}
	}
	return 0, false
}

func dispatchTunnelCommand(ctx tunnelCommandContext) bool {
	if !isTunnelCommand(ctx.Args) {
		return false
	}
	started := time.Now()
	diagnosticInfo("tunnel command started", "udid", tunnelTargetUDID(ctx.Args))
	defer func() {
		diagnosticInfo("tunnel command completed", "udid", tunnelTargetUDID(ctx.Args), "duration_ms", time.Since(started).Milliseconds())
	}()

	startCommand, _ := ctx.Args.Bool("start")
	stopCommand, _ := ctx.Args.Bool("stop")
	refreshCommand, _ := ctx.Args.Bool("refresh")
	useUserspaceNetworking, _ := ctx.Args.Bool("--userspace")
	if startCommand && !useUserspaceNetworking {
		err := tunnel.CheckPermissions()
		exitIfError("If --userspace is not set, we need sudo, an admin shell on Windows, or CAP_NET_ADMIN on Linux", err)
	}
	if useUserspaceNetworking {
		slog.Info("Using userspace networking")
	}
	stopagent, _ := ctx.Args.Bool("stopagent")
	listCommand, _ := ctx.Args.Bool("ls")
	if startCommand {
		pairRecordsPath, _ := ctx.Args.String("--pair-record-path")
		if len(pairRecordsPath) == 0 {
			pairRecordsPath = "."
		}
		if strings.ToLower(pairRecordsPath) == "default" {
			pairRecordsPath = "/var/db/lockdown/RemotePairing/user_501"
			slog.Warn("'--pair-record-path=default' reads Apple's own RemotePairing identity, "+
				"which macOS 26 (Tahoe) and newer block for third-party binaries via TCC "+
				"('operation not permitted'). If the tunnel fails to read selfIdentity.plist, "+
				"drop '=default' and pass a stable writable directory instead "+
				"(e.g. --pair-record-path=/Users/Shared/go-ios); go-ios then manages its own "+
				"tunnel identity and pairs it on first use. See https://github.com/bingyuegong/go-ios/issues/710",
				"pairRecordsPath", pairRecordsPath)
		}
		// If --udid is given, restrict this agent to that one device so it can run
		// as an isolated per-device tunnel agent (see NewTunnelManagerForDevice).
		udid := tunnelTargetUDID(ctx.Args)
		port := ctx.TunnelInfoPort
		var tunnelListener net.Listener
		if _, explicitErr := ctx.Args.Int("--tunnel-info-port"); explicitErr != nil && udid != "" {
			// 未显式指定端口：优先复用注册表中仍在运行的记录；
			// 否则由全局分配器自动分配（28100 起，步长 10，累加到 48100 后回绕）。
			if registryPort, ok := globalTunnelPortRegistry.Lookup(udid); ok {
				port = registryPort
			} else {
				allocated, ln, allocErr := globalTunnelAutoAllocator.Allocate(ctx.TunnelInfoHost, useUserspaceNetworking)
				if allocErr != nil {
					exitIfError("failed to auto allocate tunnel-info-port", allocErr)
				}
				port = allocated
				tunnelListener = ln
				slog.Info("auto allocated tunnel-info-port", "udid", udid, "port", port)
			}
		}
		startTunnel(context.TODO(), pairRecordsPath, ctx.TunnelInfoHost, port, useUserspaceNetworking, udid, tunnelListener)
	} else if listCommand {
		udid := tunnelTargetUDID(ctx.Args)
		var (
			tunnels []tunnel.Tunnel
			err     error
		)
		if udid != "" {
			// 指定了 -u，只查该设备对应的 agent
			listPort, ok := tunnelPortForUDID(ctx, udid)
			if !ok {
				tunnels = []tunnel.Tunnel{}
			} else {
				tunnels, err = tunnel.ListRunningTunnels(ctx.TunnelInfoHost, listPort)
				exitIfError("failed to get tunnel infos", err)
			}
		} else {
			// 未指定 -u：遍历注册表中所有已知端口，聚合所有 agent 的 tunnel 列表
			portMap := globalTunnelPortRegistry.All()
			if len(portMap) == 0 {
				// 注册表为空，降级到默认端口（兼容全局 agent 模式）
				tunnels, err = tunnel.ListRunningTunnels(ctx.TunnelInfoHost, ctx.TunnelInfoPort)
				exitIfError("failed to get tunnel infos", err)
			} else {
				// 去重：同一端口可能对应多台设备（理论上不会，但防御一下）
				seenPorts := map[int]bool{}
				for _, port := range portMap {
					if seenPorts[port] {
						continue
					}
					seenPorts[port] = true
					ts, tsErr := tunnel.ListRunningTunnels(ctx.TunnelInfoHost, port)
					if tsErr != nil {
						slog.Warn("failed to get tunnel infos from agent", "port", port, "error", tsErr)
						continue
					}
					tunnels = append(tunnels, ts...)
				}
			}
		}
		if JSONdisabled {
			for index, t := range tunnels {
				if 0 != index {
					fmt.Println()
				}
				fmt.Printf("Udid: %s\n  Address: %s\n  RsdPort: %d\n  UserspaceTUN: %v\n  UserspaceTUNPort: %d\n",
					t.Udid, t.Address, t.RsdPort, t.UserspaceTUN, t.UserspaceTUNPort)
			}
		} else {
			fmt.Println(convertToJSONString(tunnels))
		}
	} else if stopCommand {
		udid := tunnelTargetUDID(ctx.Args)
		if udid == "" {
			exitIfError("failed to stop tunnel", fmt.Errorf("-u is required"))
		}
		port, ok := tunnelPortForUDID(ctx, udid)
		var err error
		if ok {
			err = tunnel.StopTunnelForDevice(udid, ctx.TunnelInfoHost, port)
		} else {
			slog.Warn("no tunnel port registered for device; skip agent request", "udid", udid)
		}
		// 无论 stop 是否成功（agent 可能已不在），都清除注册表记录
		if regErr := globalTunnelPortRegistry.Unregister(udid); regErr != nil {
			slog.Warn("failed to unregister tunnel port", "udid", udid, "error", regErr)
		}
		if err != nil {
			// agent 已不在时 connection refused 属于正常情况，降级为 WARN
			slog.Warn("failed to stop tunnel (agent may already be gone)", "udid", udid, "error", err)
		}
		if JSONdisabled {
			fmt.Printf("Stopped tunnel for %s\n", udid)
		} else {
			fmt.Println(convertToJSONString(map[string]string{"udid": udid, "status": "stopped"}))
		}
	} else if refreshCommand {
		udid := tunnelTargetUDID(ctx.Args)
		if udid == "" {
			exitIfError("failed to refresh tunnel", fmt.Errorf("-u is required"))
		}
		port, ok := tunnelPortForUDID(ctx, udid)
		if !ok {
			exitIfError("failed to refresh tunnel", fmt.Errorf("no tunnel port registered for %s", udid))
		}
		tun, err := tunnel.RefreshTunnelForDevice(udid, ctx.TunnelInfoHost, port, 30*time.Second)
		exitIfError("failed to refresh tunnel", err)
		if JSONdisabled {
			fmt.Printf("Refreshed tunnel for %s\n  Address: %s\n  RsdPort: %d\n  UserspaceTUN: %v\n  UserspaceTUNPort: %d\n",
				tun.Udid, tun.Address, tun.RsdPort, tun.UserspaceTUN, tun.UserspaceTUNPort)
		} else {
			fmt.Println(convertToJSONString(tun))
		}
	}
	if stopagent {
		err := tunnel.CloseAgent()
		if err != nil {
			exitIfError("failed to close agent", err)
		}
		// stopagent 停止所有 tunnel，清空本地端口注册表
		if regErr := globalTunnelPortRegistry.Clear(); regErr != nil {
			slog.Warn("failed to clear tunnel port registry", "error", regErr)
		}
	}
	return true
}
