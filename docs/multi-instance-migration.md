# 多实例配置迁移

## 触发时机

第一次运行 `tsb-server instance ...` 或 `tsb-server route ...` 时，管理程序检查 `/etc/tsubasa/instances.json` 和 `policies.json`。如果两者尚不存在，便把现有单实例状态迁移成 `default` 实例和 `default-policy` 策略。

## 迁移内容

- 从 `route-state.json` 保留原有 TUN 名称、redirect 端口、规则、出口、默认出口和开关状态。
- 从 `exit.toml` 读取 Tsubasa 监听端口和隧道地址。默认服务继续使用 `/etc/tsubasa/exit.toml` 与 `tsubasa-tun.service`。
- 旧规则补 ID 并标记为启用。策略使用 `default-policy`，默认实例 ID 为 `default`。
- 旧 sing-box 配置和 route state 不会因迁移被删除；在首次应用新默认策略时才切换默认 route 服务。

## 备份与失败恢复

迁移前创建 `/etc/tsubasa/backups/multi-instance-<时间>-<随机值>/`，复制存在的 `route-state.json`、`route-sb.json`、`exit.toml` 和旧 systemd unit；可用时也保存 `iptables-save`、`ip6tables-save`、`nft list ruleset` 输出。备份目录权限为 0700，文件为 0600。

迁移先备份再解析和校验，失败时旧文件不会被改动，也不生成半套实例数据。`instances.json` 和 `policies.json` 更新使用 staged write；更新既有文件时保存 `.bak`，写入失败会恢复已替换文件。

首次迁移只写数据文件，不停服务、不改 firewall。首次应用默认路由时会显示关联实例、TUN、端口和将执行的路由操作并要求确认。旧 route unit 在备份完成后才停用；新配置检查或服务启动失败时会保留/恢复旧策略状态，并恢复原 sing-box 文件。

手动回滚可从备份目录恢复旧状态/config/unit，并按现场需要恢复 firewall 快照；运行中的 firewall 快照是检查材料，不会自动 `iptables-restore`，避免覆盖迁移后或其他服务的规则。

## 命令兼容

旧 `tsb-server route on/off/status/warp/out/rule/final` 操作迁移后的默认实例及其策略。新增实例不会改变默认实例的数据。共享策略只在用户明确把多个实例绑定到相同 policy ID 后生效。
