package srvroute

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func instanceUsage() {
	fmt.Fprintln(os.Stderr, `用法：
  tsb-server instance                          打开多实例管理菜单
  tsb-server instance list
  tsb-server instance create [id]
  tsb-server instance show <id>
  tsb-server instance connect <id> [公网IP或域名]
  tsb-server instance edit <id>
  tsb-server instance delete <id>
  tsb-server instance start|stop|restart|status <id>`)
}

func instanceMain(args []string) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		instanceUsage()
		return 0
	}
	if err := ensureMultiInstanceState(); err != nil {
		fail("实例状态不可用：%v", err)
		return 1
	}
	s, err := loadStores()
	if err != nil {
		fail("读取实例状态失败：%v", err)
		return 1
	}
	if len(args) == 0 {
		instanceMenu(s)
		return 0
	}
	if args[0] == "list" || args[0] == "ls" {
		printInstances(s)
		return 0
	}
	switch args[0] {
	case "create", "add":
		id := ""
		if len(args) > 1 {
			id = args[1]
		}
		if err := createInstance(s, id); err != nil {
			fail("创建实例失败：%v", err)
			return 1
		}
		return 0
	case "show", "status":
		if len(args) < 2 {
			instanceUsage()
			return 1
		}
		in := s.instance(args[1])
		if in == nil {
			fail("找不到实例 %s", args[1])
			return 1
		}
		if args[0] == "status" {
			printInstanceStatus(in)
		} else {
			printInstance(in, s.policy(in.RoutePolicyID))
		}
		return 0
	case "connect", "link":
		if len(args) < 2 {
			fail("用法：tsb-server instance connect <id> [公网IP或域名]")
			return 1
		}
		in := s.instance(args[1])
		if in == nil {
			fail("找不到实例 %s", args[1])
			return 1
		}
		host := instancePublicHost()
		if len(args) > 2 {
			host = args[2]
		}
		if host == "" {
			host = ask("客户端可访问的公网 IP 或域名", "")
		}
		if err := printInstanceConnection(in, host); err != nil {
			fail("读取连接信息失败：%v", err)
			return 1
		}
		return 0
	case "edit":
		if len(args) < 2 {
			instanceUsage()
			return 1
		}
		if err := editInstance(s, args[1]); err != nil {
			fail("修改实例失败：%v", err)
			return 1
		}
		return 0
	case "delete", "rm":
		if len(args) < 2 {
			instanceUsage()
			return 1
		}
		if err := deleteInstance(s, args[1]); err != nil {
			fail("删除实例失败：%v", err)
			return 1
		}
		return 0
	case "start", "stop", "restart":
		if len(args) < 2 {
			instanceUsage()
			return 1
		}
		if err := controlInstance(s, args[1], args[0]); err != nil {
			fail("实例操作失败：%v", err)
			return 1
		}
		return 0
	default:
		instanceUsage()
		return 1
	}
}

func instanceMenu(s *stores) {
	for {
		hr()
		fmt.Fprintln(os.Stderr, "Tsubasa 多实例管理")
		printInstances(s)
		choice := choose([]string{
			"添加实例", "查看实例详情", "启动实例", "停止实例", "重启实例", "修改实例设置", "删除实例", "显示客户端连接信息",
		}, 0)
		if choice < 0 {
			return
		}
		if choice == 0 {
			if err := createInstance(s, ""); err != nil {
				fail("创建实例失败：%v", err)
			}
			continue
		}
		in := selectInstance(s)
		if in == nil {
			continue
		}
		var err error
		switch choice {
		case 1:
			printInstance(in, s.policy(in.RoutePolicyID))
			printInstanceStatus(in)
		case 2, 3, 4:
			actions := []string{"start", "stop", "restart"}
			err = controlInstance(s, in.ID, actions[choice-2])
		case 5:
			err = editInstance(s, in.ID)
		case 6:
			err = deleteInstance(s, in.ID)
		case 7:
			host := instancePublicHost()
			if host == "" {
				host = ask("客户端可访问的公网 IP 或域名", "")
			}
			err = printInstanceConnection(in, host)
		}
		if err != nil {
			fail("实例操作失败：%v", err)
		}
		if updated, loadErr := loadStores(); loadErr == nil {
			s = updated
		}
	}
}

func selectInstance(s *stores) *Instance {
	if len(s.instances.Instances) == 0 {
		info("还没有实例")
		return nil
	}
	items := make([]string, 0, len(s.instances.Instances))
	for _, in := range s.instances.Instances {
		items = append(items, in.ID+" — "+in.Name)
	}
	idx := choose(items, 0)
	if idx < 0 {
		return nil
	}
	return s.instances.Instances[idx]
}

func instancePublicHost() string {
	for _, key := range []string{"TS_IP4", "TS_IP6"} {
		if value, err := configString(filepath.Join(baseDir, "meta.env"), key); err == nil && value != "" {
			return strings.Trim(value, "[]")
		}
	}
	return ""
}

func printInstanceConnection(in *Instance, host string) error {
	if host == "" {
		return errors.New("未找到公网地址，请使用 instance connect <id> <公网IP或域名>")
	}
	password, err := configString(in.ConfigPath, "password")
	if err != nil {
		return err
	}
	link := instanceShareURI(in, password, host)
	clientAddrs, err := clientTunnelAddresses(in.TunnelSubnet)
	if err != nil {
		return err
	}
	fmt.Printf("【实例 %s 分享链接】\n%s\n\n", in.ID, link)
	fmt.Printf("客户端导入命令：tsb add '%s'\n", link)
	fmt.Printf("客户端 TUN 地址：%s\n", clientAddrs)
	fmt.Printf("请确保 VPS 防火墙和云安全组已放行 UDP %d。\n", in.ListenPort)
	fmt.Println("Yamabiko TUN 配置可用：")
	fmt.Printf("nodes = [%q]\ntun-addr = %q\ncontrol = %q\npaths = 1\nhop = %q\n\n[fec]\nenabled = true\n",
		link, clientAddrs, "unix:yamabiko-"+in.ID+".sock", "10m")
	return nil
}

func instanceShareURI(in *Instance, password, host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	u := &url.URL{
		Scheme:   "tsubasa",
		User:     url.User(password),
		Host:     net.JoinHostPort(host, strconv.Itoa(in.ListenPort)),
		Fragment: cleanName(in.Name),
	}
	meta := filepath.Join(baseDir, "meta.env")
	look, _ := configString(meta, "TS_LOOK")
	query := url.Values{}
	switch look {
	case "quic":
		if site, err := configString(meta, "TS_LOOK_SITE"); err == nil && site != "" {
			query.Set("look", "quic")
			query.Set("sni", site)
		}
	case "obfs":
		query.Set("obfs", "tls")
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func clientTunnelAddresses(serverAddrs string) (string, error) {
	parts := strings.Split(serverAddrs, ",")
	clients := make([]string, 0, len(parts))
	for _, raw := range parts {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return "", fmt.Errorf("无效隧道地址 %q：%w", raw, err)
		}
		addr := prefix.Addr().Next()
		if !addr.IsValid() {
			return "", fmt.Errorf("无法从 %s 生成客户端隧道地址", prefix)
		}
		clients = append(clients, netip.PrefixFrom(addr, prefix.Bits()).String())
	}
	return strings.Join(clients, ","), nil
}

func policyMain(args []string) int {
	if err := ensureMultiInstanceState(); err != nil {
		fail("策略状态不可用：%v", err)
		return 1
	}
	s, err := loadStores()
	if err != nil {
		fail("读取策略失败：%v", err)
		return 1
	}
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		for _, p := range s.policies.Policies {
			fmt.Printf("%-24s %-24s enabled=%v instances=%d rules=%d default=%s\n", p.ID, p.Name, p.Enabled, policyUsers(s, p.ID), len(p.Rules), outLabel(p.DefaultOutbound))
		}
		return 0
	}
	switch args[0] {
	case "create", "add":
		id := ""
		if len(args) > 1 {
			id = args[1]
		}
		id = uniqueInstanceID(&stores{policies: s.policies}, id)
		if id == "" {
			return 1
		}
		name := ask("策略名称", id)
		now := time.Now().UTC()
		s.policies.Policies = append(s.policies.Policies, &RoutingPolicy{ID: id, Name: name, DefaultOutbound: "direct", CreatedAt: now, UpdatedAt: now})
		if err := s.save(); err != nil {
			fail("保存策略失败：%v", err)
			return 1
		}
		ok("已创建策略 %s", id)
		return 0
	case "edit":
		if len(args) < 2 {
			fail("用法：tsb route policy edit <policy-id>")
			return 1
		}
		p := s.policy(args[1])
		if p == nil {
			fail("找不到策略 %s", args[1])
			return 1
		}
		var member *Instance
		for _, in := range s.instances.Instances {
			if in.RoutePolicyID == p.ID {
				member = in
				break
			}
		}
		if member == nil {
			fail("策略尚未绑定实例，暂时不能通过路由菜单编辑")
			return 1
		}
		interactiveMenu(policyState(p, member))
		return 0
	case "delete", "rm":
		if len(args) < 2 {
			fail("用法：tsb route policy delete <policy-id>")
			return 1
		}
		if policyUsers(s, args[1]) > 0 {
			fail("策略 %s 仍被实例引用，不能删除", args[1])
			return 1
		}
		if s.policy(args[1]) == nil {
			fail("找不到策略 %s", args[1])
			return 1
		}
		if !confirm("删除策略 "+args[1]+"？", false) {
			return 1
		}
		s.policies.Policies = removePolicy(s.policies.Policies, args[1])
		if err := s.save(); err != nil {
			fail("保存策略失败：%v", err)
			return 1
		}
		return 0
	default:
		fail("用法：tsb route policy list|create|edit|delete")
		return 1
	}
}

func printInstances(s *stores) {
	if len(s.instances.Instances) == 0 {
		info("还没有实例")
		return
	}
	for _, in := range s.instances.Instances {
		state := "停用"
		if in.Enabled {
			state = systemdState(in.ServiceName)
		}
		fmt.Printf("%-16s %-20s %-12s %s:%d  %s  策略=%s\n", in.ID, in.Name, state, in.ListenAddress, in.ListenPort, in.TunDev, in.RoutePolicyID)
	}
}

func printInstance(in *Instance, p *RoutingPolicy) {
	fmt.Printf("ID:             %s\n名称:           %s\n启用:           %v\n监听:           %s:%d\nTUN:            %s\n隧道网段:       %s\n配置:           %s\n服务:           %s\n路由策略:       %s\n", in.ID, in.Name, in.Enabled, in.ListenAddress, in.ListenPort, in.TunDev, in.TunnelSubnet, in.ConfigPath, in.ServiceName, in.RoutePolicyID)
	if p != nil {
		fmt.Printf("策略状态:       %v\n策略规则:       %d\n默认出口:       %s\n", p.Enabled, len(p.Rules), outLabel(p.DefaultOutbound))
	}
}

func printInstanceStatus(in *Instance) {
	fmt.Printf("%s.service: %s\n", in.ServiceName, systemdState(in.ServiceName))
	if in.ID == "default" {
		fmt.Printf("%s.service: %s\n", svcRoute, systemdState(svcRoute))
	} else {
		routeService := instanceRouteService(in.ID)
		fmt.Printf("%s.service: %s\n", routeService, systemdState(routeService))
	}
}

func systemdState(unit string) string {
	if unit == "" || !have("systemctl") {
		return "未知"
	}
	if svcActive(unit) {
		return "运行中"
	}
	return "已停止"
}

func createInstance(s *stores, requestedID string) error {
	if !have("systemctl") {
		return errors.New("创建独立实例需要 systemd")
	}
	if !have("ip") {
		return errors.New("创建独立实例需要 ip 命令")
	}
	if _, err := os.Stat("/usr/local/bin/tsubasa-tun"); err != nil {
		return errors.New("未找到 /usr/local/bin/tsubasa-tun，请先安装 Tsubasa 服务端")
	}
	if out, err := runOut("/usr/local/bin/tsubasa-tun", "-h"); err != nil || !strings.Contains(out, "-tun ") {
		return errors.New("当前 Tsubasa 引擎没有可验证的 -tun 设备名参数；请先更新到支持命名 TUN 的版本")
	}
	if requestedID == "" {
		requestedID = ask("实例 ID（英文/数字，可直接回车自动生成）", uniqueInstanceID(s, "instance"))
	}
	id := uniqueInstanceID(s, requestedID)
	if requestedID != "" && id != requestedID {
		return fmt.Errorf("实例 ID 已存在，建议使用 %s", id)
	}
	name := ask("实例名称", id)
	listen := ask("监听地址", "0.0.0.0")
	listenPort := askPort("监听端口", nextFreePort(s, 15300, 100))
	tunDev := ask("TUN 设备名", nextTunName(s))
	subnet := ask("隧道网段（IPv4，逗号后可加 IPv6）", nextTunnelSubnet(s))
	redir := nextFreePortPair(s, 17892, 1000)
	tproxy := nextFreePortPair(s, 19000, 1000)
	now := time.Now().UTC()
	policyID := "policy-" + id
	if len(policyID) > 32 {
		policyID = policyID[:32]
	}
	in := &Instance{ID: id, Name: name, Enabled: true, ListenAddress: listen, ListenPort: listenPort,
		TunDev: tunDev, TunnelSubnet: subnet, ConfigPath: instanceConfigPath(id),
		ServiceName: "tsubasa-tun@" + id, RoutePolicyID: policyID,
		RedirPort: redir, TProxyPort: tproxy, FwMark: tproxy, RouteTable: 20000 + tproxy,
		CreatedAt: now, UpdatedAt: now}
	p := &RoutingPolicy{ID: policyID, Name: name + " 分流", DefaultOutbound: "direct", Enabled: false, CreatedAt: now, UpdatedAt: now}
	copyS := *s
	copyS.instances.Instances = append(append([]*Instance(nil), s.instances.Instances...), in)
	copyS.policies.Policies = append(append([]*RoutingPolicy(nil), s.policies.Policies...), p)
	if err := validateStores(&copyS); err != nil {
		return err
	}
	if err := checkHostTunnelRoutes(in.TunnelSubnet); err != nil {
		return err
	}
	if portListening(listenPort) || !canBindUDP(listen, listenPort) {
		return fmt.Errorf("监听端口 %d 已被占用", listenPort)
	}
	if tunNameExists(tunDev) {
		return fmt.Errorf("TUN 设备 %s 已存在", tunDev)
	}
	if err := ensureGroupName(instanceGroup(id)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(in.ConfigPath), 0700); err != nil {
		return err
	}
	password := randLabel(32)
	if err := writeInstanceConfig(in, password); err != nil {
		return err
	}
	if err := writeInstanceUnits(); err != nil {
		return err
	}
	if err := copyS.save(); err != nil {
		return err
	}
	*s = copyS
	ok("已创建实例 %s；配置 %s；服务 %s.service", id, in.ConfigPath, in.ServiceName)
	info("此实例密码（请立即保存）：%s", password)
	return nil
}

func checkHostTunnelRoutes(subnet string) error {
	wanted, err := parseTunnelPrefixes(subnet)
	if err != nil {
		return err
	}
	for _, family := range []string{"-4", "-6"} {
		out, err := runOut("ip", "-j", family, "route", "show", "table", "all")
		if err != nil {
			return fmt.Errorf("读取现有 %s 路由失败：%s", family, strings.TrimSpace(out))
		}
		var rows []struct {
			Dst  string `json:"dst"`
			Dev  string `json:"dev"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(out), &rows); err != nil {
			return fmt.Errorf("解析现有路由失败：%w", err)
		}
		for _, row := range rows {
			if row.Dst == "" || row.Dst == "default" || row.Type == "unreachable" || row.Type == "blackhole" || row.Type == "throw" {
				continue
			}
			prefix, err := netip.ParsePrefix(row.Dst)
			if err != nil {
				if addr, addrErr := netip.ParseAddr(row.Dst); addrErr == nil {
					prefix = netip.PrefixFrom(addr, addr.BitLen())
				} else {
					continue
				}
			}
			for _, candidate := range wanted {
				if prefix.Addr().Is4() == candidate.Addr().Is4() && prefix.Overlaps(candidate) {
					return fmt.Errorf("隧道网段 %s 与主机已有路由 %s（%s）重叠", candidate, prefix, row.Dev)
				}
			}
		}
	}
	return nil
}

func editInstance(s *stores, id string) error {
	in := s.instance(id)
	if in == nil {
		return fmt.Errorf("找不到实例 %s", id)
	}
	if svcActive(in.ServiceName) || svcActive(instanceRouteService(in.ID)) || (in.ID == "default" && svcActive(svcRoute)) {
		return errors.New("请先停止此实例及其分流服务，再修改监听/TUN 配置")
	}
	in.Name = ask("实例名称", in.Name)
	if len(s.policies.Policies) > 1 {
		var ids []string
		for _, p := range s.policies.Policies {
			ids = append(ids, p.ID)
		}
		info("可用策略：%s", strings.Join(ids, ", "))
		selected := ask("绑定路由策略", in.RoutePolicyID)
		if s.policy(selected) == nil {
			return fmt.Errorf("找不到策略 %s", selected)
		}
		in.RoutePolicyID = selected
	}
	if in.ID != "default" {
		in.ListenAddress = ask("监听地址", in.ListenAddress)
		in.ListenPort = askPort("监听端口", in.ListenPort)
		in.TunDev = ask("TUN 设备名", in.TunDev)
		in.TunnelSubnet = ask("隧道网段", in.TunnelSubnet)
	}
	in.UpdatedAt = time.Now().UTC()
	if err := validateStores(s); err != nil {
		return err
	}
	var oldConfig []byte
	configExisted := false
	if in.ID != "default" {
		if portListening(in.ListenPort) || !canBindUDP(in.ListenAddress, in.ListenPort) {
			return fmt.Errorf("监听端口 %d 已被占用", in.ListenPort)
		}
		if tunNameExists(in.TunDev) {
			return fmt.Errorf("TUN 设备 %s 已存在", in.TunDev)
		}
		if err := checkHostTunnelRoutes(in.TunnelSubnet); err != nil {
			return err
		}
		password, err := configString(in.ConfigPath, "password")
		if err != nil {
			return err
		}
		oldConfig, err = os.ReadFile(in.ConfigPath)
		if err != nil {
			return err
		}
		configExisted = true
		if err := writeInstanceConfig(in, password); err != nil {
			return err
		}
	}
	if err := s.save(); err != nil {
		if configExisted {
			restoreFile(in.ConfigPath, oldConfig, true, 0600)
		}
		return err
	}
	return nil
}

func deleteInstance(s *stores, id string) error {
	in := s.instance(id)
	if in == nil {
		return fmt.Errorf("找不到实例 %s", id)
	}
	if id == "default" {
		return errors.New("default 实例保留给旧版 tsb route 命令；可停止或关闭它的分流")
	}
	if svcActive(in.ServiceName) || svcActive(instanceRouteService(id)) || (id == "default" && svcActive(svcRoute)) {
		return errors.New("实例或其分流服务仍在运行，请先停止")
	}
	if !confirm("删除实例 "+id+" 及其配置文件？", false) {
		return errors.New("已取消")
	}
	users := policyUsers(s, in.RoutePolicyID)
	s.instances.Instances = removeInstance(s.instances.Instances, id)
	if users == 1 {
		s.policies.Policies = removePolicy(s.policies.Policies, in.RoutePolicyID)
	}
	if err := s.save(); err != nil {
		return err
	}
	fwDownInstance(in)
	if id != "default" {
		if err := os.RemoveAll(filepath.Join(baseDir, "instances", id)); err != nil {
			return err
		}
	}
	ok("已删除实例 %s", id)
	return nil
}

func removeInstance(items []*Instance, id string) []*Instance {
	out := items[:0]
	for _, in := range items {
		if in.ID != id {
			out = append(out, in)
		}
	}
	return out
}

func removePolicy(items []*RoutingPolicy, id string) []*RoutingPolicy {
	out := items[:0]
	for _, p := range items {
		if p.ID != id {
			out = append(out, p)
		}
	}
	return out
}

func controlInstance(s *stores, id, action string) error {
	in := s.instance(id)
	if in == nil {
		return fmt.Errorf("找不到实例 %s", id)
	}
	if !have("systemctl") {
		return errors.New("当前系统未检测到 systemd")
	}
	routeUnit := svcRoute
	if id != "default" || exists(instanceSBPath(id)) {
		routeUnit = instanceRouteService(id)
	}
	if action == "stop" {
		if err := stopSystemdUnit(routeUnit); err != nil {
			return err
		}
		return stopSystemdUnit(in.ServiceName)
	}
	if action == "restart" {
		if err := run("systemctl", "restart", in.ServiceName); err != nil {
			return err
		}
		if p := s.policy(in.RoutePolicyID); p != nil && p.Enabled {
			return run("systemctl", "restart", routeUnit)
		}
		return nil
	}
	if err := run("systemctl", "enable", "--now", in.ServiceName); err != nil {
		return err
	}
	if p := s.policy(in.RoutePolicyID); p != nil && p.Enabled {
		return run("systemctl", "enable", "--now", routeUnit)
	}
	return nil
}

func stopSystemdUnit(unit string) error {
	if !svcActive(unit) {
		return nil
	}
	return run("systemctl", "stop", unit)
}

func instanceRouteService(id string) string { return "tsubasa-route@" + id }
func instanceGroup(id string) string {
	if id == "default" {
		return tsbGroup
	}
	return "tsubasa-" + id
}

func ensureGroupName(name string) error {
	if run("getent", "group", name) == nil {
		return nil
	}
	if have("groupadd") {
		out, err := runOut("groupadd", "-r", name)
		if err != nil {
			return fmt.Errorf("创建系统组 %s 失败：%s", name, strings.TrimSpace(out))
		}
		return nil
	}
	return errors.New("找不到 groupadd，无法创建实例专属组")
}

func writeInstanceConfig(in *Instance, password string) error {
	listen := net.JoinHostPort(in.ListenAddress, strconv.Itoa(in.ListenPort))
	cfg := fmt.Sprintf("mode = \"server\"\nlisten = %q\ntun = %q\ntun-addr = %q\ngateway = true\nstreams = true\nfec = true\nmulti = true\npassword = %q\n", listen, in.TunDev, in.TunnelSubnet, password)
	return writeBackedAtomic(in.ConfigPath, []byte(cfg), 0600)
}

func configString(path, key string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.Trim(strings.TrimSpace(v), `"'`), nil
		}
	}
	return "", fmt.Errorf("配置 %s 中缺少 %s", path, key)
}

func writeInstanceUnits() error {
	tunUnit := `[Unit]
Description=Tsubasa tunnel instance %i
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Group=tsubasa-%i
ExecStart=/usr/local/bin/tsubasa-tun -config /etc/tsubasa/instances/%i/config.toml
Restart=on-failure
RestartSec=3
TimeoutStopSec=10
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
`
	routeUnit := `[Unit]
Description=Tsubasa route instance %i (sing-box)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/libexec/tsubasa-sb run -c /etc/tsubasa/instances/%i/route-sb.json
ExecStartPost=/usr/local/libexec/tsubasa-route server-route fw-up %i
ExecStopPost=/usr/local/libexec/tsubasa-route server-route fw-down %i
Restart=on-failure
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
`
	if err := writeBackedAtomic("/etc/systemd/system/tsubasa-tun@.service", []byte(tunUnit), 0644); err != nil {
		return err
	}
	if err := writeBackedAtomic("/etc/systemd/system/tsubasa-route@.service", []byte(routeUnit), 0644); err != nil {
		return err
	}
	return run("systemctl", "daemon-reload")
}

func tunNameExists(name string) bool {
	if !have("ip") {
		return false
	}
	return run("ip", "link", "show", "dev", name) == nil
}

func nextTunName(s *stores) string {
	used := map[string]bool{}
	for _, in := range s.instances.Instances {
		used[in.TunDev] = true
	}
	for i := 0; ; i++ {
		name := fmt.Sprintf("tsub%d", i)
		if !used[name] && !tunNameExists(name) {
			return name
		}
	}
}

func nextTunnelSubnet(s *stores) string {
	var used []netip.Prefix
	for _, in := range s.instances.Instances {
		prefixes, err := parseTunnelPrefixes(in.TunnelSubnet)
		if err == nil {
			used = append(used, prefixes...)
		}
	}
	for third := 10; third < 255; third++ {
		candidate := fmt.Sprintf("10.90.%d.1/24", third)
		prefixes, _ := parseTunnelPrefixes(candidate)
		free := true
		for _, old := range used {
			if old.Overlaps(prefixes[0]) {
				free = false
				break
			}
		}
		if free {
			return candidate
		}
	}
	return "10.91.0.1/24"
}

func nextFreePort(s *stores, start, maxTry int) int {
	used := map[int]bool{}
	for _, in := range s.instances.Instances {
		used[in.ListenPort], used[in.RedirPort], used[in.RedirPort+1] = true, true, true
		used[in.TProxyPort], used[in.TProxyPort+1] = true, true
	}
	for port := start; port < start+maxTry && port < 65535; port++ {
		if !used[port] && !portListening(port) && canBindUDP("0.0.0.0", port) {
			return port
		}
	}
	return start
}

func nextFreePortPair(s *stores, start, maxTry int) int {
	used := map[int]bool{}
	for _, in := range s.instances.Instances {
		used[in.ListenPort] = true
		used[in.RedirPort], used[in.RedirPort+1] = true, true
		used[in.TProxyPort], used[in.TProxyPort+1] = true, true
	}
	for port := start; port < start+maxTry && port < 65534; port++ {
		if used[port] || used[port+1] || portListening(port) || portListening(port+1) || !canBindUDP("0.0.0.0", port) || !canBindUDP("0.0.0.0", port+1) {
			continue
		}
		return port
	}
	return start
}

func canBindUDP(host string, port int) bool {
	conn, err := net.ListenPacket("udp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func askPort(prompt string, def int) int {
	for {
		value := ask(prompt, strconv.Itoa(def))
		port, err := strconv.Atoi(value)
		if err == nil && port > 0 && port <= 65535 {
			return port
		}
		warn("端口需在 1 到 65535 之间")
	}
}
