# Tsubasa 多实例架构

## 结构

服务端状态拆成实例目录和策略目录：

```text
/etc/tsubasa/
  instances.json
  policies.json
  instances/<id>/
    config.toml
    route-sb.json
    rules/*.srs
  backups/
```

`Instance` 保存 ID、名称、启用状态、监听地址/端口、TUN 名称、隧道地址、配置路径、Tsubasa unit、route policy ID，以及本实例使用的 redirect/TProxy 端口、fwmark 和路由表号。`RoutingPolicy` 保存规则、出口、默认出口和启用状态；一个策略可以被多个实例引用。策略删除前检查引用，实例删除只清理自身文件/规则，并在无人引用时删除独占策略。

每条规则保留旧版 label/items/out，并加 ID、priority、enabled。priority 越大越先匹配；同优先级保持配置顺序。旧规则迁移时补 ID 并启用。

## 生命周期

- 旧默认实例继续使用既有 `tsubasa-tun.service`。执行其路由更新后，sing-box 与分流服务切换为 `tsubasa-route@default.service`，独立配置落在 `instances/default/`。
- 新实例使用 `tsubasa-tun@<id>.service` 和 `tsubasa-route@<id>.service`，配置、服务日志、TUN 和 route 配置独立。
- 每个 Tsubasa unit 使用自己的系统组（默认实例沿用 `tsubasa`）。该组用来识别 `streams` 生成的本机 TCP 连接。
- 实例使用不同 TUN 名称、监听端口及不重叠隧道网段。每个 sing-box 使用独立本地端口、策略配置和规则集目录。

## 流量识别和分流

TUN 原始 TCP/UDP 从各自接口进入 PREROUTING，通过独立 mangle 链送往本实例 TProxy inbound。实例使用专属 fwmark 和 policy-routing table 将被 TProxy 接管的报文送到本机。

启用 `streams` 时，Tsubasa 进程会对隧道 TCP 在本机重新建连。这些 TCP 走 OUTPUT，因此按本实例 Tsubasa group 命中对应 nat 链，redirect 到本实例 sing-box redirect inbound。sing-box 不属于 Tsubasa 实例组，其出口连接不会再次被 OUTPUT 规则接管。

每实例配置由 sing-box 独立进程加载。相同域名在 A/B 的策略中可以分别指向不同出口。共享策略变更会预览并依次应用到所有引用实例；独立策略更新只重启对应实例。

IPv4/IPv6 都有按实例创建和删除的 TProxy 链、redirect 链和 local policy route。当前实现要求 Linux `iptables`、`ip`，系统启用 IPv6 时也要求 `ip6tables`。系统缺少相关组件时，实例路由拒绝以单栈假成功方式启动。

## 配置安全与边界

JSON 状态按临时文件写入并保留 `.bak` 回滚副本。实例 Tsubasa 配置、sing-box 配置和 systemd template 更新前保留旧文件副本；sing-box 配置先经 `sing-box check` 再启动。迁移先备份旧状态、配置、unit 和可读取的 firewall 规则快照，不会自动停止旧服务。

Tsubasa 多 TUN 名称能力基于上游 `v1.312.25` 源码核实。创建新实例时会检查本地引擎是否暴露 `-tun` 参数。当前工作环境没有 Linux TUN/systemd/iptables，真实并行收发及 TCP/UDP/IPv4/IPv6 端到端覆盖仍需隔离 Linux 环境运行。

参见[分流方案验证](multi-instance-routing-design.md)、[迁移说明](multi-instance-migration.md)和[使用说明](multi-instance-usage.md)。
