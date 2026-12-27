# 多实例改造：现状审计

审计范围：当前仓库 `byJoey/tsubasactl` 的管理端实现（提交 `590d47b`）。本阶段未修改程序行为，也未修改 Tsubasa 核心。

## 结论摘要

当前服务端分流是单例：一个全局 JSON 状态、一份 sing-box JSON、一个 sing-box systemd unit、一组 IPv4/IPv6 NAT 链。状态中的 `TunDev` 默认是 `tsub0`，仅供分流防火墙挂接使用。规则及出口由同一份状态编译进同一份 sing-box 路由配置。

Tsubasa 服务端安装脚本也只生成一个固定的 `tsubasa-tun.service` 和 `/etc/tsubasa/exit.toml`。安装器没有写 `tun` 键，所以当前实例使用引擎默认的 `tsub0`。上游发布源码已确认存在 `-tun` 参数及配置文件同名键；不同进程可以指定不同 TUN 名称。该结论来自上游源码，真实 Linux 并行运行仍需隔离环境验证。

## 全局单例及固定名称

| 对象 | 当前固定值/行为 | 位置 |
|---|---|---|
| 分流状态 | `/etc/tsubasa/route-state.json`，保存 `Enabled`、`TunDev`、`Outbounds`、`Rules`、`Final` 等 | `srvroute/state.go` |
| sing-box 配置 | `/etc/tsubasa/route-sb.json` | `srvroute/state.go`, `srvroute/engine.go` |
| sing-box 可执行文件 | `/usr/local/libexec/tsubasa-sb` | `srvroute/state.go`, `srvroute/engine.go` |
| 规则集目录 | `/etc/tsubasa/rules` | `srvroute/state.go`, `srvroute/route.go` |
| 路由辅助程序 | `/usr/local/libexec/tsubasa-route` | `srvroute/state.go`, `srvroute/engine.go` |
| 分流 systemd unit | `tsubasa-route.service` | `srvroute/state.go`, `srvroute/engine.go` |
| Tsubasa systemd unit | `tsubasa-tun.service` | `server.sh` 的 `SVC_NAME`，以及 `srvroute/engine.go` |
| 防火墙链 | IPv4、IPv6 均为 `TSUBASA_ROUTE`（nat 表） | `srvroute/state.go`, `srvroute/engine.go` |
| redirect inbound | IPv4 `127.0.0.1:<redir_port>`，IPv6 `[::1]:<redir_port+1>`；tag 固定 | `srvroute/engine.go` |
| redirect 端口默认值 | IPv4 17892，IPv6 17893；测试 mixed inbound 默认从 17894 起 | `srvroute/state.go`, `srvroute/engine.go` |

`fwDown()` 会扫描 OUTPUT、PREROUTING 中包含 `TSUBASA_ROUTE` 的跳转并删除，再 flush/delete 这个固定链。`applyRoute()` 停用、重启失败和 `uninstallAll()` 都可能调用它；这是不能原样复用于多实例的全局清理行为。

## TUN、服务和入口识别

分流侧 `State.TunDev` 默认 `tsub0`，可从 `route-state.json` 读入，但没有在当前 CLI 中暴露为每实例配置。`fwUp()` 在 IPv4 和可用时 IPv6 的 nat PREROUTING 中仅匹配 `-i <TunDev> -p tcp`，然后跳转至同一 `TSUBASA_ROUTE` 链。来自 TUN 的包进入 sing-box 后都被 REDIRECT 至同一个端口和 inbound tag，入口身份没有传递给 sing-box。

链还会对目标私网/保留地址 RETURN，并在 nat OUTPUT 上按 `--gid-owner tsubasa` 把 TCP 流量导入同一链。Tsubasa 服务由 `server.sh` 写入 `Group=tsubasa`；分流启用时 `ensureTsubasaServiceGroup()` 也会给旧 unit 补这一组。sing-box unit 没有设置该组。多实例设计不能通过保留这个全局 OUTPUT owner 规则来推断实例归属；入口流量应以各自 TUN 的 PREROUTING 入接口为准，出口连接还需明确排除/防回环。

当前只接管 TCP：IPv4 与 IPv6 均对 TCP 执行 REDIRECT，未发现 UDP 的 NAT/TProxy 规则。IPv6 规则是条件式尝试，系统缺少 IPv6 或 nat 支持时会静默跳过。不能把当前实现描述为 UDP 或稳定 IPv6 分流。

## 分流规则匹配

服务端 CLI 入口由 `server.sh` 安装为 `tsb-server`，再把 `route` 和 `instance` 子命令交给 `srvroute.Main()`；分流子命令由 `srvroute/menu.go` 提供。`loadState()` 每次从同一个状态文件读取唯一状态。规则以顺序列表保存，每项有 `Label`、`Items`、`Out`；目前没有 ID、priority、enabled 等字段。

`routeRules()` 将项目规则转换为 sing-box `domain`、`domain_suffix`、`domain_keyword`、`domain_regex`、`ip_cidr`、本地 `rule_set` 等字段及 outbound/reject 目标；配置开头启用 sniff，最终未匹配流量由 `route.final` 决定。匹配的 domain/IP 规则目前没有入口条件，因而对所有进入这一 sing-box 配置的流量共享。

## sing-box 之外的 Tsubasa 服务端

`server.sh` 固定使用：

- 配置：`/etc/tsubasa/exit.toml`
- 服务：`tsubasa-tun.service`
- 二进制：`/usr/local/bin/tsubasa-tun`
- 日志（OpenRC）：`/var/log/tsubasa-tun.log`
- TUN 相关写入：只写 `tun-addr`，例如由脚本选出的接口地址 `/24`

此外 server.sh 的 INPUT 放行/持久化规则管理使用统一 comment `tsubasa-allow`，主要服务于隧道监听端口。它与 srvroute 的 nat 链不同，但实例化时也应审查端口放行规则及卸载边界。

## 必须重构的管理代码

1. `srvroute/state.go`：将硬编码路径和全局 `State` 拆成可寻址实例/策略数据，保留旧文件读取入口用于兼容迁移。
2. `srvroute/engine.go`：sing-box 配置生成、check、启动/停止/重启、端口探测、systemd unit、IPv4/IPv6 防火墙挂接与清理全部接受实例上下文；删除对全局链/服务的破坏性清理假设。
3. `srvroute/route.go`：把规则编译从单一 State 拆为策略输入，并支持按入口限定匹配；共享策略时避免重复出口与规则集路径覆盖。
4. `srvroute/menu.go` 与 `server.sh`：增加实例与策略子命令，同时将旧 `tsb-server route ...` 映射到默认实例；服务端命令名与客户端 `tsb` 分离。
5. `server.sh`：实例创建/服务生命周期需要与现有固定 Tsubasa 配置和 unit 协调；当前安装/更新/卸载路径都按单实例工作，不能直接让新实例复用其固定文件。
6. 迁移代码：备份旧 route state/config/unit 与防火墙现状，迁移失败可回滚，且旧服务不可在没有备份时移除。

## 上游引擎核查（2026-12-27）

检查了官方上游仓库 `AFK-in-RL/tsubasa` 的 `v1.312.25`（commit `e70cc8cae3f5331a33a66655921a1a15265d5053`，2026-12-25）。结论：管理程序无需改隧道协议或核心即可给每个独立进程传不同 TUN 名称，但创建并运行多个完整实例尚未在 Linux 环境实测。

- `cmd/tsubasa-tun/main.go` 定义 `-tun`，默认值为 `tsub0`。服务模式与客户端模式都走 `tun.Open(*ifname)`，再以返回的实际设备名调用 `netcfg.SetupTun()`。
- `conf.ApplyToFlags()` 只要配置键名与 CLI flag 一致，就会把配置文件值写入 flag。因此独立配置文件可写 `tun = "tsub1"`，无需新增核心配置格式。命令行 `-tun` 也可覆盖配置值。
- Linux `tun.Open(name)` 每次打开 `/dev/net/tun` 并通过 `TUNSETIFF` 请求指定名称，返回独立 fd；TUN 设备名不同就创建不同接口。`Device.Close()` 关闭 fd，设备随进程退出被内核移除。内核拒绝已存在的异类接口或不适配的同名设备，管理器仍应在启动前检查名称冲突。
- `-tun-addr` 是该实例 TUN 的地址参数，必须为各实例分配互不重叠的 IPv4/IPv6 网络；`netcfg.SetupTun()` 的地址、MTU、up 操作都针对指定接口。接口名遵循 Linux 限长和合法字符校验。
- `-multi` 是“多个客户端共享此进程的一个 TUN、按隧道内地址分流”，不能替代多个独立 TUN 实例。
- 服务端监听也必须唯一：`-listen` 默认 `:15300`，两个进程若占用相同 UDP/fake-TCP 端口会冲突。
- `-gateway` 的 Linux NAT 规则按 tunnel subnet 生成。iptables 规则带共同 comment，但 source/destination subnet 是具体实例值，退出时按精确规则删除；nft 使用以子网命名的独立表。IPv4/IPv6 forwarding 是共享内核开关，代码会检测其他仍存在的 Tsubasa 网关规则，避免某实例退出时关闭其他实例仍依赖的 forwarding。要求各实例隧道子网唯一。

## 未验证事项和实现边界

- 此环境是 macOS，没有 Linux TUN、systemd 或 iptables 运行面。上游源码证明参数/代码路径支持不同名称的接口，但没有实测两个 Linux 进程同时创建接口、分别收发包、独立重启及网关清理。
- `server.sh` 当前只写 `tun-addr`，没有写 `tun`；继续保持单实例时会沿用默认 `tsub0`。实例化时必须写入独立 `tun` 名称、独立监听地址/端口与不重叠 `tun-addr`。
- 上游 gateway iptables 规则共用 comment `tsubasa-gw`，但按子网做精确增删；新管理器清理时仍需核对子网并用隔离 Linux 测试覆盖 A/B 启停顺序。不能按 comment 全删。
- sing-box 入口身份能力单独在 `multi-instance-routing-design.md` 验证；它不能替代 Tsubasa 引擎的 TUN 多实例验证。
