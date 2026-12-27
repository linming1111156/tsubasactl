# 多实例使用

## 创建第二个实例

在 Linux Tsubasa 服务端执行：

```sh
tsb-server instance
```

在菜单中选“添加实例”，按提示输入实例 ID、名称、监听地址/端口、TUN 名称和隧道网段。程序会检查端口占用、TUN 名称、主机已有路由及隧道子网重叠，并生成独立配置和 systemd template。创建时显示一次新实例密码，请保存供客户端配置。主菜单中的“多实例管理”也会打开这个菜单。

检查并启动：

```sh
tsb-server instance list
tsb-server instance show beta
tsb-server instance start beta
tsb-server instance status beta
```

## 获取客户端连接配置

默认实例仍可从 `tsb-server info` 查看分享链接。新实例在多实例菜单中选“显示客户端连接信息”，或执行：

```sh
tsb-server instance connect beta
```

它会输出分享链接、客户端 TUN 地址和 Yamabiko 配置片段。把链接复制到客户端执行 `tsb add '<分享链接>'` 即可添加为一个独立节点；要添加多个实例，分别导入各自链接，再用 `tsb use <节点名>` 切换。实例监听端口需要在 VPS 防火墙和云安全组放行 UDP。

停止、重启和删除只作用于指定实例：

```sh
tsb-server instance stop beta
tsb-server instance restart beta
tsb-server instance delete beta
```

删除前必须先停止 Tsubasa 与该实例的 route unit。若其他实例仍引用该策略，删除实例会保留共享策略。

## 给实例配置不同出口

每个新实例会有自己的策略。进入目标实例的交互菜单：

```sh
tsb-server route add beta
```

先添加代理出口（WARP 或导入代理链接），再添加规则，例如 `openai.com` 指向刚添加的出口；未匹配规则的出口由策略默认去向设置。最后在菜单里开启分流。开启/更新前会显示实例、TUN、端口和将改动的服务/规则，并要求确认。

旧命令仍指向默认实例。例如 `tsb-server route rule preset ai warp` 修改默认策略。

## 策略共享

查看策略：

```sh
tsb-server route policy list
```

创建策略：

```sh
tsb-server route policy create office
```

运行 `tsb-server instance edit beta`，将其绑定到所需策略。共享策略编辑时，应用预览会列出所有引用实例，并分别更新它们。删除仍被实例引用的策略会被拒绝。

## 文件位置

- `/etc/tsubasa/instances.json`：实例元数据。
- `/etc/tsubasa/policies.json`：路由策略及出口。
- `/etc/tsubasa/instances/<id>/config.toml`：Tsubasa 实例配置。
- `/etc/tsubasa/instances/<id>/route-sb.json`：sing-box 运行配置。
- `/etc/tsubasa/instances/<id>/rules/`：本实例规则集。
- `/etc/tsubasa/backups/`：迁移与文件更新备份。

真实 TCP/UDP、IPv4/IPv6 端到端测试应在隔离 Linux 环境完成。当前仓库测试覆盖数据迁移、实例服务操作隔离、策略独立匹配和生成的 sing-box 配置检查，但不在生产服务器上改动网络。
