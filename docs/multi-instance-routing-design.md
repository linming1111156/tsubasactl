# 多入口独立分流：技术验证与方案

## 验证结论

项目当前没有锁定 sing-box 版本：`ensureSingBox()` 在没有本地二进制时请求 GitHub 最新发行版，当前日期查询到 `v1.14.11`。本次用该官方发行版的 macOS arm64 二进制（与项目部署的 Linux 构建为同一版本、同一配置 schema）执行了 `sing-box check`。两份最小配置均通过：

1. 两个 `tproxy` inbound，tag 分别为 `inst-a`、`inst-b`，端口分别为 17892、17894；路由规则用 `inbound: [inst-a]` 和 `inbound: [inst-b]` 匹配同一个 `openai.com` 域名后缀，并分别 route 到 `proxy-a`、`proxy-b`。
2. 将上述两个 inbound 换成 `redirect`，其余入口 tag 和路由策略保持一致，也通过配置检查。

这验证了配置结构和路由编译可接受，不等于在 Linux 上验证了真实 TCP/UDP 转发、策略路由和接口流量。没有在生产网络上改动规则。

## 官方 schema 能力

查阅 sing-box 官方 v1.14 文档：

- [Route Rule](https://sing-box.sagernet.org/en/docs/configuration/route/rule/) 明确列出 `inbound`（Inbound tags）匹配字段；一条路由规则可同时带 inbound 条件、domain/IP 条件及 route/outbound 动作。
- [TProxy inbound](https://sing-box.sagernet.org/en/docs/configuration/inbound/tproxy/) 仅支持 Linux，`network` 可选 `tcp`、`udp`，不填时两者都监听。
- [Redirect inbound](https://sing-box.sagernet.org/en/docs/configuration/inbound/redirect/) 是单独的 Linux/macOS inbound 类型；项目现有配置把 TCP nat REDIRECT 接到该 inbound。它不是 UDP 方案。
- [TUN inbound](https://sing-box.sagernet.org/en/docs/configuration/inbound/tun/) 支持 `interface_name`，但这是 sing-box 自己创建的 TUN；项目的 `tsub0` 是 Tsubasa 服务端创建的入口设备，不应把两者混为一谈。

因此可以用两个独立 inbound tag 区分多入口。入口身份是 sing-box inbound tag，不是 Linux 入接口名本身：netfilter 按 `-i tsub0` / `-i tsub1` 将包分别送到不同监听端口，监听端口对应 inbound tag，随后 route rule 按 tag 路由。TCP 和 UDP 均可由 TProxy inbound 承载；当前 Redirect 实现只接管 TCP。

## 可行架构比较

| 方案 | 入口区分与策略 | TCP/UDP、IPv4/IPv6 | 隔离和运维 | 代价/风险 |
|---|---|---|---|---|
| 一个 sing-box，多个 TProxy inbound | 每个入口一个 tag；共享配置中按 `inbound` 先限定入口，再按域名/IP选出口。v1.14 schema 和配置检查已验证 | TProxy 支持 TCP/UDP；IPv4/IPv6 可在各入口监听地址及对应的 TProxy 路由规则中配置，需 Linux 实测 | 一份配置、一个 unit、一个重启域；应用 A 改动需要安全地合并 B 的策略并重启/重载共享服务 | 资源最低；配置合并错误可能影响所有实例，生命周期与“只应用一个实例”要求较难完全隔离 |
| 每实例一个 sing-box，各自一个 TProxy inbound | 每个实例配置只有自己的 inbound/tag/policy，入口仍按各自 TUN 的 PREROUTING 与监听端口识别 | 每个实例可分别处理 TCP/UDP；IPv4/IPv6 逐实例安装对应 TProxy 规则 | 配置、端口、systemd unit、日志及防火墙链均可按实例管理；A 的配置应用不需要重启 B | 多个 sing-box 进程带来额外常驻内存和文件描述符；需唯一端口/mark，且策略路由规则也必须按实例清理 |

## 推荐方案

推荐“每实例一个 sing-box + 每实例 TProxy inbound”。原因是本任务要求实例生命周期、配置、路由和防火墙相互独立，并要求应用 A 时不影响 B。单进程多 tag 在协议/配置层面可行，但每次共享配置更新都触及全局进程，隔离更依赖配置合并的正确性。按实例启动单独进程更直接地满足管理边界。

可复用一个 sing-box 二进制，不复用配置文件、服务名、入口端口或 firewall chain。每实例至少拥有独立 config、独立 systemd unit、唯一 TProxy 端口、唯一 fwmark/策略路由表索引和可精确撤销的 IPv4/IPv6 PREROUTING 跳转。

还须保留 Tsubasa `streams` 路径：该模式会把隧道里的 TCP 转成 Tsubasa 服务进程在本机发起的连接，因此不会经过 TUN 的 PREROUTING。每个 Tsubasa unit 应使用独立 `Group=tsubasa-<id>`，并按 `-m owner --gid-owner` 将该组的 OUTPUT TCP 重定向到对应 sing-box 的 redirect inbound。sing-box unit 不得加入该组；其出口 socket 因此不会被 OUTPUT 重定向。TUN 原始 TCP/UDP 走 PREROUTING TProxy。

策略数据可与实例分离并由多个实例引用；生成运行时 sing-box 配置时，将引用策略编译为该实例自己的 inbound tag 约束和 outbound 集合。共用策略的出站定义需有清晰的共享/命名空间规则，避免同名 tag 冲突。

## 入口及协议流向

```text
Tsubasa TUN tsub0 ── IPv4/IPv6 PREROUTING (TCP/UDP, instance mark) ── TProxy port A ──┐
                                                                                      ├─ sing-box A → policy A → outbound A
Tsubasa process group A ── OUTPUT (TCP, owner gid A) ── REDIRECT port A ─────────────┘

Tsubasa TUN tsub1 ── IPv4/IPv6 PREROUTING (TCP/UDP, instance mark) ── TProxy port B ──┐
                                                                                      ├─ sing-box B → policy B → outbound B
Tsubasa process group B ── OUTPUT (TCP, owner gid B) ── REDIRECT port B ─────────────┘
```

在 sing-box 侧每实例只有自己的配置和 inbound tag，所以策略不依赖写死实例 ID；域名相同也因进入不同配置/入口而使用各自规则。实际 TProxy 接管需要 Linux `IP_TRANSPARENT`/内核支持及策略路由把带 mark 的流量送本地；不能只写 iptables TPROXY target 而漏掉 ip rule/route local。OUTPUT REDIRECT 只处理对应 Tsubasa group 的 streams TCP；sing-box 出口连接不匹配这些组，不会回环。

## TCP、UDP 与 IP 版本边界

- TCP：当前项目已有 `redirect` + sing-box redirect inbound 的链路。迁移到 TProxy 后须在隔离 Linux 环境验证握手、回包源地址及出站连接防环。
- UDP：当前项目未接管 UDP。sing-box TProxy schema 明确支持 UDP，但还须验证 NAT 状态、回包、超时、DNS/QUIC 和路径 MTU。仅有配置检查不能证明端到端可用。
- IPv4：当前 IPv4 nat 链是必需路径；目标实现应改为按实例、按接口和协议跳转 TProxy。
- IPv6：当前 IPv6 REDIRECT 是可选且静默失败。目标实现要对 `ip6tables` 或等价 nftables、IPv6 policy routing、IPv6 TProxy 能力做显式检查，不能假报已启用。
- 域名规则：继续使用 sniff；规则必须先限定实例入口，再匹配 sniff 得到的域名。直连 IP 流量仍由 IP/CIDR 规则匹配。UDP 域名嗅探（尤其 QUIC）需端到端测试，未知或未嗅探流量落到该实例的 `DefaultOutbound`。
- 回环：TProxy 捕获只从指定 TUN 入接口触发；sing-box 出口连接不经过这些入口 TUN，也不属于 Tsubasa 实例组。仍须测试代理上游不可达时的失败行为。

## 继续开发前的阻塞验证

1. 上游 `v1.312.25` 源码已确认 `-tun` 参数可指定设备名，TUN 打开路径按该名调用 `TUNSETIFF`；配置文件也接受 `tun = "..."`。仍需在隔离 Linux VM/namespace 中跑两个服务进程，实测接口创建、收发包、独立退出/重启及网关规则清理。源码证据见 `multi-instance-audit.md` 的“上游引擎核查”。
2. 在同一隔离环境实测两个 sing-box TProxy 实例，覆盖 TCP/UDP、IPv4/IPv6、同域名不同策略、上游连接防环、停启/删除 A 不影响 B。
3. 将 sing-box 版本从“首次安装时动态 latest”改为可记录/兼容的版本策略后，再把 schema 检查作为自动化测试；当前仅验证了 v1.14.11，不代表未来 latest 不会改变字段语义。
