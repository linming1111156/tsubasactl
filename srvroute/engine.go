package srvroute

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func sbArch() string {
	switch runtime.GOARCH {
	case "arm":
		return "armv7"
	default:
		return runtime.GOARCH
	}
}

func ghLatest(repo string) string {
	c := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := c.Get("https://github.com/" + repo + "/releases/latest")
	if err != nil {
		return ""
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if i := strings.LastIndex(loc, "/tag/"); i >= 0 {
		return strings.TrimPrefix(loc[i+5:], "v")
	}
	return ""
}

func sbVersion() string {
	out, err := runOut(sbBin, "version")
	if err != nil {
		return ""
	}
	f := strings.Fields(strings.SplitN(out, "\n", 2)[0])
	if len(f) >= 3 {
		return f[2]
	}
	return ""
}

func ensureSingBox() error {
	if sbVersion() != "" {
		return nil
	}
	if runtime.GOOS != "linux" {
		return errors.New("服务端分流仅支持 Linux 服务器")
	}
	ver := ghLatest("SagerNet/sing-box")
	if ver == "" {
		return errors.New("拿不到 sing-box 最新版本号，请检查服务器能否访问 GitHub")
	}
	u := fmt.Sprintf("https://github.com/SagerNet/sing-box/releases/download/v%s/sing-box-%s-linux-%s-musl.tar.gz", ver, ver, sbArch())
	info("首次启用分流，正在下载独立 sing-box %s (%s)...", ver, sbArch())
	c := &http.Client{Timeout: 5 * time.Minute}
	resp, err := c.Get(u)
	if err != nil || resp.StatusCode != 200 {
		if resp != nil {
			resp.Body.Close()
		}
		return fmt.Errorf("sing-box 下载失败：%s", u)
	}
	defer resp.Body.Close()
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		return fmt.Errorf("sing-box 压缩包解不开：%v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	if err := os.MkdirAll(filepath.Dir(sbBin), 0755); err != nil {
		return err
	}
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("读取 sing-box 压缩包失败：%v", err)
		}
		if path.Base(h.Name) != "sing-box" || h.Typeflag != tar.TypeReg {
			continue
		}
		f, err := os.OpenFile(sbBin+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		f.Close()
		if err != nil {
			_ = os.Remove(sbBin + ".new")
			return fmt.Errorf("sing-box 下载不完整：%v", err)
		}
		found = true
		break
	}
	if !found {
		return errors.New("压缩包里没找到 sing-box")
	}
	if exists(sbBin) {
		_ = os.Rename(sbBin, sbBin+".old")
	}
	if err := os.Rename(sbBin+".new", sbBin); err != nil {
		return err
	}
	if sbVersion() == "" {
		return errors.New("下载的 sing-box 无法运行")
	}
	_ = os.Remove(sbBin + ".old")
	ok("独立 sing-box 已就绪：%s", sbVersion())
	return nil
}

func hasIPv6() bool {
	if _, err := os.Stat("/proc/net/if_inet6"); err != nil {
		return false
	}
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

func sbConfig(st *State) map[string]any {
	rPort := st.RedirPort
	if rPort <= 0 {
		rPort = defRedirV4
	}
	inb := []any{
		map[string]any{
			"type":        "redirect",
			"tag":         "tsb-redir-v4",
			"listen":      "127.0.0.1",
			"listen_port": rPort,
		},
	}
	if hasIPv6() {
		inb = append(inb, map[string]any{
			"type":        "redirect",
			"tag":         "tsb-redir-v6",
			"listen":      "::1",
			"listen_port": rPort + 1,
		})
	}
	rules := []any{
		map[string]any{"action": "sniff"},
		map[string]any{"protocol": "bittorrent", "action": "reject"},
	}
	outs := []any{map[string]any{"type": "direct", "tag": "direct"}}
	var eps []any
	for _, o := range st.Outbounds {
		c := cloneMap(o.Config)
		c["tag"] = o.Name
		if o.Endpoint {
			eps = append(eps, c)
		} else {
			outs = append(outs, c)
		}
	}
	if len(st.Outbounds) > 0 && st.TestPort > 0 {
		var users []any
		for _, o := range st.Outbounds {
			u := testUser(o.Name)
			users = append(users, map[string]any{"username": u, "password": st.TestPass})
			rules = append(rules, map[string]any{"inbound": []string{testTag}, "auth_user": []string{u}, "outbound": o.Name})
		}
		inb = append(inb, map[string]any{
			"type":        "mixed",
			"tag":         testTag,
			"listen":      "127.0.0.1",
			"listen_port": st.TestPort,
			"users":       users,
		})
	}
	rules = append(rules, map[string]any{"ip_is_private": true, "action": "reject"})
	rr, sets := routeRules(st)
	route := map[string]any{
		"rules": append(rules, rr...),
		"final": finalOut(st),
	}
	if len(sets) > 0 {
		route["rule_set"] = sets
	}
	cfg := map[string]any{
		"log":       map[string]any{"level": "warn", "timestamp": true},
		"inbounds":  inb,
		"outbounds": outs,
		"route":     route,
	}
	if len(eps) > 0 {
		cfg["endpoints"] = eps
	}
	return cfg
}

func instanceSBConfig(st *State, in *Instance) map[string]any {
	cfg := sbConfig(st)
	inbounds := cfg["inbounds"].([]any)
	inbounds = append(inbounds,
		map[string]any{"type": "tproxy", "tag": "tsb-tproxy-v4", "listen": "0.0.0.0", "listen_port": in.TProxyPort},
	)
	if hasIPv6() {
		inbounds = append(inbounds, map[string]any{"type": "tproxy", "tag": "tsb-tproxy-v6", "listen": "::", "listen_port": in.TProxyPort + 1})
	}
	cfg["inbounds"] = inbounds
	return cfg
}

func routeConfigPath(st *State) string {
	if st != nil && st.instanceID != "" {
		return instanceSBPath(st.instanceID)
	}
	return sbConf
}

func writeBackedAtomic(path string, data []byte, mode os.FileMode) error {
	if old, err := os.ReadFile(path); err == nil {
		if err := writeFileAtomic(path+".bak", old, mode); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return writeFileAtomic(path, data, mode)
}

func restoreFile(path string, data []byte, existed bool, mode os.FileMode) {
	if existed {
		_ = writeFileAtomic(path, data, mode)
	} else {
		_ = os.Remove(path)
	}
}

func tryConfig(st *State) error {
	if err := ensureSingBox(); err != nil {
		return err
	}
	if err := ensureRuleSets(st); err != nil {
		return fmt.Errorf("规则集下载失败：%v", err)
	}
	cfg := sbConfig(st)
	if st.instanceID != "" {
		s, err := loadStores()
		if err != nil {
			return err
		}
		in := s.instance(st.instanceID)
		if in == nil {
			return fmt.Errorf("找不到实例 %s", st.instanceID)
		}
		cfg = instanceSBConfig(st, in)
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	_ = os.MkdirAll(filepath.Dir(routeConfigPath(st)), 0700)
	tmp := routeConfigPath(st) + ".try"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if out, err := runOut(sbBin, "check", "-c", tmp); err != nil {
		return fmt.Errorf("sing-box 配置检查不通过：%s", sbErr(out))
	}
	return nil
}

// ── 系统组、systemd 与透明转发防火墙 ────────────────────

func ensureGroup() error {
	if run("getent", "group", tsbGroup) == nil {
		return nil
	}
	if have("groupadd") {
		if out, err := runOut("groupadd", "-r", tsbGroup); err != nil {
			return fmt.Errorf("创建系统组 %s 失败：%s", tsbGroup, strings.TrimSpace(out))
		}
		return nil
	}
	if have("addgroup") {
		if out, err := runOut("addgroup", "-S", tsbGroup); err != nil {
			return fmt.Errorf("创建系统组 %s 失败：%s", tsbGroup, strings.TrimSpace(out))
		}
		return nil
	}
	return fmt.Errorf("找不到 groupadd / addgroup，无法创建系统组 %s", tsbGroup)
}

// 如果老版安装出来的 tsubasa-tun.service 还没加 Group=tsubasa，自动补上并重载
func ensureTsubasaServiceGroup() error {
	if err := ensureGroup(); err != nil {
		return err
	}
	unit := "/etc/systemd/system/" + svcTsubasa + ".service"
	b, err := os.ReadFile(unit)
	if err != nil {
		return nil // 尚未安装服务端或非 systemd
	}
	txt := string(b)
	if strings.Contains(txt, "\nGroup="+tsbGroup+"\n") || strings.Contains(txt, "\nGroup="+tsbGroup+"\r\n") {
		return nil
	}
	if idx := strings.Index(txt, "[Service]\n"); idx >= 0 {
		pos := idx + len("[Service]\n")
		txt = txt[:pos] + "Group=" + tsbGroup + "\n" + txt[pos:]
		if err := writeBackedAtomic(unit, []byte(txt), 0644); err != nil {
			return err
		}
		_ = run("systemctl", "daemon-reload")
		if svcActive(svcTsubasa) {
			info("已为 %s.service 补齐分流组标识，正在无缝重启服务端...", svcTsubasa)
			_ = run("systemctl", "reset-failed", svcTsubasa)
			_ = run("systemctl", "restart", svcTsubasa)
		}
	}
	return nil
}

func svcActive(name string) bool {
	return run("systemctl", "is-active", "--quiet", name) == nil
}

func portListening(port int) bool {
	hexPort := fmt.Sprintf(":%04X", port)
	for _, p := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			fs := strings.Fields(ln)
			if len(fs) >= 4 && fs[3] == "0A" && strings.HasSuffix(strings.ToUpper(fs[1]), hexPort) {
				return true
			}
		}
	}
	return false
}

func writeRouteService() error {
	if !have("systemctl") {
		return errors.New("当前系统未检测到 systemd，暂不支持托管 tsubasa-route 服务")
	}
	unit := fmt.Sprintf(`[Unit]
Description=Tsubasa outbound routing (sing-box)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s run -c %s
ExecStartPost=%s server-route fw-up
ExecStopPost=%s server-route fw-down
Restart=on-failure
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
`, sbBin, sbConf, helperBin, helperBin)
	if err := writeBackedAtomic("/etc/systemd/system/"+svcRoute+".service", []byte(unit), 0644); err != nil {
		return err
	}
	return run("systemctl", "daemon-reload")
}

func fwDown() {
	for _, bin := range []string{"iptables", "ip6tables"} {
		p, err := exec.LookPath(bin)
		if err != nil {
			continue
		}
		for _, parent := range []string{"OUTPUT", "PREROUTING"} {
			out, err := runOut(p, "-t", "nat", "-S", parent)
			if err != nil {
				continue
			}
			for _, ln := range strings.Split(out, "\n") {
				if strings.HasPrefix(ln, "-A ") && strings.Contains(ln, chainName) {
					args := append([]string{"-t", "nat", "-D"}, strings.Fields(ln)[1:]...)
					_ = run(p, args...)
				}
			}
		}
		_ = run(p, "-t", "nat", "-F", chainName)
		_ = run(p, "-t", "nat", "-X", chainName)
	}
}

func fwUp(st *State) error {
	fwDown()
	if err := ensureGroup(); err != nil {
		return err
	}
	rPort := st.RedirPort
	if rPort <= 0 {
		rPort = defRedirV4
	}
	tunDev := first(st.TunDev, "tsub0")

	ipt, err := exec.LookPath("iptables")
	if err != nil {
		return errors.New("未找到 iptables，无法挂接透明分流规则")
	}
	_ = run(ipt, "-t", "nat", "-N", chainName)
	_ = run(ipt, "-t", "nat", "-F", chainName)
	bypass4 := []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
	}
	for _, cidr := range bypass4 {
		if out, err := runOut(ipt, "-t", "nat", "-A", chainName, "-d", cidr, "-j", "RETURN"); err != nil {
			fwDown()
			return fmt.Errorf("写入 IPv4 绕过规则失败：%s", strings.TrimSpace(out))
		}
	}
	if out, err := runOut(ipt, "-t", "nat", "-A", chainName, "-p", "tcp", "-j", "REDIRECT", "--to-ports", strconv.Itoa(rPort)); err != nil {
		fwDown()
		return fmt.Errorf("写入 IPv4 REDIRECT 规则失败：%s", strings.TrimSpace(out))
	}
	if out, err := runOut(ipt, "-t", "nat", "-A", "OUTPUT", "-m", "owner", "--gid-owner", tsbGroup, "-p", "tcp", "-j", chainName); err != nil {
		fwDown()
		return fmt.Errorf("挂接 OUTPUT --gid-owner %s 失败：%s", tsbGroup, strings.TrimSpace(out))
	}
	// 非 streams 的 TUN 报文也走同一套分流链
	_ = run(ipt, "-t", "nat", "-A", "PREROUTING", "-i", tunDev, "-p", "tcp", "-j", chainName)

	// IPv6 透明转发（有 IPv6 且内核支持 ip6tables nat 时启用）
	if hasIPv6() {
		if ip6t, err := exec.LookPath("ip6tables"); err == nil {
			if run(ip6t, "-t", "nat", "-N", chainName) == nil || run(ip6t, "-t", "nat", "-F", chainName) == nil {
				ok6 := true
				for _, cidr := range []string{"::1/128", "fc00::/7", "fe80::/10", "ff00::/8"} {
					if run(ip6t, "-t", "nat", "-A", chainName, "-d", cidr, "-j", "RETURN") != nil {
						ok6 = false
						break
					}
				}
				if ok6 && run(ip6t, "-t", "nat", "-A", chainName, "-p", "tcp", "-j", "REDIRECT", "--to-ports", strconv.Itoa(rPort+1)) == nil &&
					run(ip6t, "-t", "nat", "-A", "OUTPUT", "-m", "owner", "--gid-owner", tsbGroup, "-p", "tcp", "-j", chainName) == nil {
					_ = run(ip6t, "-t", "nat", "-A", "PREROUTING", "-i", tunDev, "-p", "tcp", "-j", chainName)
				} else {
					_ = run(ip6t, "-t", "nat", "-F", chainName)
					_ = run(ip6t, "-t", "nat", "-X", chainName)
				}
			}
		}
	}
	return nil
}

func instanceChain(id, family, kind string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(id))
	return fmt.Sprintf("TSB_%016X_%s%s", h.Sum64(), family, kind)
}

func fwDownInstance(in *Instance) {
	if in == nil {
		return
	}
	for _, family := range []string{"4", "6"} {
		ipt := "iptables"
		if family == "6" {
			ipt = "ip6tables"
		}
		if !have(ipt) {
			continue
		}
		preChain := instanceChain(in.ID, family, "P")
		outChain := instanceChain(in.ID, family, "O")
		_ = run(ipt, "-t", "mangle", "-D", "PREROUTING", "-i", in.TunDev, "-j", preChain)
		_ = run(ipt, "-t", "mangle", "-F", preChain)
		_ = run(ipt, "-t", "mangle", "-X", preChain)
		_ = run(ipt, "-t", "nat", "-D", "OUTPUT", "-m", "owner", "--gid-owner", instanceGroup(in.ID), "-p", "tcp", "-j", outChain)
		_ = run(ipt, "-t", "nat", "-F", outChain)
		_ = run(ipt, "-t", "nat", "-X", outChain)
	}
	if have("ip") {
		mark := fmt.Sprintf("0x%x", in.FwMark)
		_ = run("ip", "-4", "rule", "del", "fwmark", mark, "lookup", strconv.Itoa(in.RouteTable))
		_ = run("ip", "-6", "rule", "del", "fwmark", mark, "lookup", strconv.Itoa(in.RouteTable))
		_ = run("ip", "-4", "route", "del", "local", "0.0.0.0/0", "dev", "lo", "table", strconv.Itoa(in.RouteTable))
		_ = run("ip", "-6", "route", "del", "local", "::/0", "dev", "lo", "table", strconv.Itoa(in.RouteTable))
	}
}

func fwUpInstance(st *State, in *Instance) error {
	if in == nil {
		return errors.New("实例不存在")
	}
	if err := ensureGroupName(instanceGroup(in.ID)); err != nil {
		return err
	}
	if !have("iptables") || !have("ip") {
		return errors.New("实例分流需要 iptables 和 ip 命令")
	}
	if err := requireEmptyRouteTable("4", in.RouteTable); err != nil {
		return err
	}
	ipv6 := hasIPv6()
	if ipv6 {
		if err := requireEmptyRouteTable("6", in.RouteTable); err != nil {
			return err
		}
	}
	if out, err := runOut("ip", "-4", "rule", "show"); err == nil && strings.Contains(out, fmt.Sprintf("fwmark 0x%x", in.FwMark)) {
		return fmt.Errorf("fwmark 0x%x 已被占用", in.FwMark)
	}
	if ipv6 {
		if out, err := runOut("ip", "-6", "rule", "show"); err == nil && strings.Contains(out, fmt.Sprintf("fwmark 0x%x", in.FwMark)) {
			return fmt.Errorf("IPv6 fwmark 0x%x 已被占用", in.FwMark)
		}
	}
	fwDownInstance(in)
	mark := fmt.Sprintf("0x%x/0xffffffff", in.FwMark)
	table := strconv.Itoa(in.RouteTable)
	if out, err := runOut("ip", "-4", "rule", "add", "fwmark", fmt.Sprintf("0x%x", in.FwMark), "lookup", table); err != nil {
		return fmt.Errorf("添加 IPv4 policy rule 失败：%s", strings.TrimSpace(out))
	}
	if out, err := runOut("ip", "-4", "route", "add", "local", "0.0.0.0/0", "dev", "lo", "table", table); err != nil {
		fwDownInstance(in)
		return fmt.Errorf("添加 IPv4 local route 失败：%s", strings.TrimSpace(out))
	}
	if err := fwUpFamily(in, "4", mark); err != nil {
		fwDownInstance(in)
		return err
	}
	if ipv6 {
		if !have("ip6tables") {
			fwDownInstance(in)
			return errors.New("系统启用了 IPv6，但未找到 ip6tables，拒绝启用不完整的实例分流")
		}
		if out, err := runOut("ip", "-6", "rule", "add", "fwmark", fmt.Sprintf("0x%x", in.FwMark), "lookup", table); err != nil {
			fwDownInstance(in)
			return fmt.Errorf("添加 IPv6 policy rule 失败：%s", strings.TrimSpace(out))
		}
		if out, err := runOut("ip", "-6", "route", "add", "local", "::/0", "dev", "lo", "table", table); err != nil {
			fwDownInstance(in)
			return fmt.Errorf("添加 IPv6 local route 失败：%s", strings.TrimSpace(out))
		}
		if err := fwUpFamily(in, "6", mark); err != nil {
			fwDownInstance(in)
			return err
		}
	}
	return nil
}

func requireEmptyRouteTable(family string, table int) error {
	out, err := runOut("ip", "-"+family, "route", "show", "table", strconv.Itoa(table))
	if err == nil && strings.TrimSpace(out) == "" {
		return nil
	}
	if err != nil && strings.Contains(out, "FIB table does not exist") {
		// iproute2 reports an absent, unused table as an error on some distros.
		return nil
	}
	if err != nil {
		return fmt.Errorf("检查 IPv%d 路由表 %d 失败：%s", map[string]int{"4": 4, "6": 6}[family], table, strings.TrimSpace(out))
	}
	return fmt.Errorf("IPv%d 路由表 %d 已被占用", map[string]int{"4": 4, "6": 6}[family], table)
}

func fwUpFamily(in *Instance, family, mark string) error {
	ipt := "iptables"
	port := in.TProxyPort
	redirPort := in.RedirPort
	if family == "6" {
		ipt = "ip6tables"
		port++
		redirPort++
	}
	preChain := instanceChain(in.ID, family, "P")
	outChain := instanceChain(in.ID, family, "O")
	if out, err := runOut(ipt, "-t", "mangle", "-N", preChain); err != nil {
		return fmt.Errorf("创建 %s TProxy 链失败：%s", ipt, strings.TrimSpace(out))
	}
	if family == "4" {
		for _, cidr := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16", "224.0.0.0/4", "240.0.0.0/4"} {
			if out, err := runOut(ipt, "-t", "mangle", "-A", preChain, "-d", cidr, "-j", "RETURN"); err != nil {
				return fmt.Errorf("写入实例地址绕过规则失败：%s", strings.TrimSpace(out))
			}
		}
	} else {
		for _, cidr := range []string{"::/128", "::1/128", "fc00::/7", "fe80::/10", "ff00::/8"} {
			if out, err := runOut(ipt, "-t", "mangle", "-A", preChain, "-d", cidr, "-j", "RETURN"); err != nil {
				return fmt.Errorf("写入实例 IPv6 地址绕过规则失败：%s", strings.TrimSpace(out))
			}
		}
	}
	for _, proto := range []string{"tcp", "udp"} {
		if out, err := runOut(ipt, "-t", "mangle", "-A", preChain, "-p", proto, "-j", "TPROXY", "--on-port", strconv.Itoa(port), "--tproxy-mark", mark); err != nil {
			return fmt.Errorf("写入 %s %s TProxy 规则失败：%s", ipt, proto, strings.TrimSpace(out))
		}
	}
	if out, err := runOut(ipt, "-t", "mangle", "-A", "PREROUTING", "-i", in.TunDev, "-j", preChain); err != nil {
		return fmt.Errorf("挂接 %s TUN PREROUTING 失败：%s", ipt, strings.TrimSpace(out))
	}
	if out, err := runOut(ipt, "-t", "nat", "-N", outChain); err != nil {
		return fmt.Errorf("创建 %s OUTPUT 链失败：%s", ipt, strings.TrimSpace(out))
	}
	private := []string{"10.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16"}
	if family == "6" {
		private = []string{"::1/128", "fc00::/7", "fe80::/10"}
	}
	for _, cidr := range private {
		if out, err := runOut(ipt, "-t", "nat", "-A", outChain, "-d", cidr, "-j", "RETURN"); err != nil {
			return fmt.Errorf("写入 streams 绕过规则失败：%s", strings.TrimSpace(out))
		}
	}
	if out, err := runOut(ipt, "-t", "nat", "-A", outChain, "-p", "tcp", "-j", "REDIRECT", "--to-ports", strconv.Itoa(redirPort)); err != nil {
		return fmt.Errorf("写入 streams redirect 规则失败：%s", strings.TrimSpace(out))
	}
	if out, err := runOut(ipt, "-t", "nat", "-A", "OUTPUT", "-m", "owner", "--gid-owner", instanceGroup(in.ID), "-p", "tcp", "-j", outChain); err != nil {
		return fmt.Errorf("按实例组挂接 streams OUTPUT 失败：%s", strings.TrimSpace(out))
	}
	return nil
}

func applyRoute(st *State) error {
	if st.instanceID != "" {
		if !previewInstancePolicy(st) {
			return errors.New("已取消实例分流变更")
		}
		return applyInstanceRoute(st)
	}
	if !st.Enabled {
		fwDown()
		if have("systemctl") {
			_ = run("systemctl", "disable", "--now", svcRoute)
		}
		if err := st.save(); err != nil {
			return err
		}
		return nil
	}
	if len(st.Outbounds) == 0 && len(st.Rules) == 0 {
		return errors.New("还没有添加任何出站或分流规则，先加 WARP 或落地出站再开启")
	}
	if st.TestPort == 0 {
		st.TestPort = 17894
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", st.TestPort), 150*time.Millisecond); err == nil {
			c.Close()
			st.TestPort = freeLocalPort()
		}
	}
	if err := ensureSingBox(); err != nil {
		return err
	}
	if err := ensureTsubasaServiceGroup(); err != nil {
		return err
	}
	if err := ensureRuleSets(st); err != nil {
		return fmt.Errorf("规则集下载失败：%v", err)
	}
	cfg := sbConfig(st)
	b, _ := json.MarshalIndent(cfg, "", "  ")
	tmp := sbConf + ".check"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if out, err := runOut(sbBin, "check", "-c", tmp); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("sing-box 配置检查不通过，旧配置未改动：%s", sbErr(out))
	}
	if err := os.Rename(tmp, sbConf); err != nil {
		return err
	}
	if err := writeRouteService(); err != nil {
		return err
	}
	if err := st.save(); err != nil {
		return err
	}
	_ = run("systemctl", "reset-failed", svcRoute)
	_ = run("systemctl", "enable", svcRoute)
	if out, err := runOut("systemctl", "restart", svcRoute); err != nil {
		fwDown()
		return fmt.Errorf("启动 %s 失败：%s", svcRoute, strings.TrimSpace(out))
	}
	// 等待 redirect 端口真正监听起来（读内核监听表，不直接 dial redirect 端口避免自回环日志）
	rPort := st.RedirPort
	if rPort <= 0 {
		rPort = defRedirV4
	}
	ready := false
	for i := 0; i < 30; i++ {
		if portListening(rPort) && svcActive(svcRoute) {
			ready = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		fwDown()
		_ = run("systemctl", "stop", svcRoute)
		out, _ := runOut("journalctl", "-u", svcRoute, "-n", "20", "--no-pager")
		return fmt.Errorf("分流引擎端口 %d 未起来，已自动关闭转发规则：\n%s", rPort, strings.TrimSpace(out))
	}
	cleanRuleSets(st)
	return nil
}

func previewInstancePolicy(st *State) bool {
	s, err := loadStores()
	if err != nil {
		fail("无法生成执行预览：%v", err)
		return false
	}
	selected := s.instance(st.instanceID)
	if selected == nil {
		fail("找不到实例 %s", st.instanceID)
		return false
	}
	p := s.policy(selected.RoutePolicyID)
	if p == nil {
		fail("找不到策略 %s", selected.RoutePolicyID)
		return false
	}
	info("执行预览：策略 %s 将影响以下实例：", p.ID)
	for _, in := range s.instances.Instances {
		if in.RoutePolicyID == p.ID {
			info("%s：TUN %s，TProxy %d，streams 组 %s", in.ID, in.TunDev, in.TProxyPort, instanceGroup(in.ID))
		}
	}
	if st.Enabled {
		info("将检查并写入每个实例 sing-box 配置，重启对应 route unit，并替换本实例拥有的 TProxy/OUTPUT 规则。")
	} else {
		info("将停止上述实例的 route unit，并移除仅属于这些实例的防火墙/策略路由规则。")
	}
	return confirm("继续执行？", false)
}

func applyInstanceRoute(st *State) error {
	s, err := loadStores()
	if err != nil {
		return err
	}
	in := s.instance(st.instanceID)
	if in == nil {
		return fmt.Errorf("找不到实例 %s", st.instanceID)
	}
	p := s.policy(in.RoutePolicyID)
	if p == nil {
		return fmt.Errorf("找不到策略 %s", in.RoutePolicyID)
	}
	old := *p
	p.Enabled, p.Outbounds, p.Rules, p.DefaultOutbound = st.Enabled, st.Outbounds, st.Rules, st.Final
	p.UpdatedAt = time.Now().UTC()
	if err := s.save(); err != nil {
		return err
	}
	for _, user := range s.instances.Instances {
		if user.RoutePolicyID != in.RoutePolicyID {
			continue
		}
		if err := applyInstanceRouteOne(policyState(p, user), user, s); err != nil {
			*p = old
			_ = s.save()
			for _, rollback := range s.instances.Instances {
				if rollback.RoutePolicyID == in.RoutePolicyID {
					_ = applyInstanceRouteOne(policyState(&old, rollback), rollback, s)
				}
			}
			return fmt.Errorf("应用到实例 %s 失败：%w", user.ID, err)
		}
	}
	return nil
}

func applyInstanceRouteOne(st *State, in *Instance, s *stores) error {
	if !st.Enabled {
		for _, user := range s.instances.Instances {
			if user.RoutePolicyID == in.RoutePolicyID {
				unit := instanceRouteService(user.ID)
				if user.ID == "default" && !exists(instanceSBPath(user.ID)) {
					unit = svcRoute
				}
				if have("systemctl") {
					_ = run("systemctl", "disable", "--now", unit)
				}
				fwDownInstance(user)
			}
		}
		return nil
	}
	if err := ensureSingBox(); err != nil {
		return err
	}
	if in.ID == "default" {
		if err := ensureTsubasaServiceGroup(); err != nil {
			return err
		}
	}
	if err := ensureRuleSets(st); err != nil {
		return fmt.Errorf("规则集下载失败：%v", err)
	}
	cfg := instanceSBConfig(st, in)
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(instanceSBPath(in.ID)), 0700); err != nil {
		return err
	}
	checkPath := instanceSBPath(in.ID) + ".check"
	if err := os.WriteFile(checkPath, b, 0600); err != nil {
		return err
	}
	if out, err := runOut(sbBin, "check", "-c", checkPath); err != nil {
		_ = os.Remove(checkPath)
		return fmt.Errorf("sing-box 配置检查不通过：%s", sbErr(out))
	}
	if err := writeInstanceUnits(); err != nil {
		_ = os.Remove(checkPath)
		return err
	}
	oldConfig, oldErr := os.ReadFile(instanceSBPath(in.ID))
	configExisted := oldErr == nil
	if oldErr != nil && !os.IsNotExist(oldErr) {
		_ = os.Remove(checkPath)
		return oldErr
	}
	if err := writeBackedAtomic(instanceSBPath(in.ID), b, 0600); err != nil {
		_ = os.Remove(checkPath)
		return err
	}
	_ = os.Remove(checkPath)
	if in.ID == "default" {
		// The old global service and chain belong to the one legacy instance.
		// A migration backup is created before this transition.
		_ = run("systemctl", "disable", "--now", svcRoute)
		fwDown()
	}
	unit := instanceRouteService(in.ID)
	_ = run("systemctl", "reset-failed", unit)
	if out, err := runOut("systemctl", "enable", unit); err != nil {
		restoreFile(instanceSBPath(in.ID), oldConfig, configExisted, 0600)
		return fmt.Errorf("启用 %s 失败：%s", unit, strings.TrimSpace(out))
	}
	if out, err := runOut("systemctl", "restart", unit); err != nil {
		fwDownInstance(in)
		restoreFile(instanceSBPath(in.ID), oldConfig, configExisted, 0600)
		return fmt.Errorf("启动 %s 失败：%s", unit, strings.TrimSpace(out))
	}
	if !portListening(in.TProxyPort) {
		_ = run("systemctl", "stop", unit)
		fwDownInstance(in)
		restoreFile(instanceSBPath(in.ID), oldConfig, configExisted, 0600)
		out, _ := runOut("journalctl", "-u", unit, "-n", "20", "--no-pager")
		return fmt.Errorf("实例 TProxy TCP 端口 %d 未监听：\n%s", in.TProxyPort, strings.TrimSpace(out))
	}
	cleanRuleSets(st)
	return nil
}

func uninstallAll() {
	if s, err := loadStores(); err == nil {
		seen := map[string]bool{}
		for _, p := range s.policies.Policies {
			for _, o := range p.Outbounds {
				if o.Warp != nil && !seen[o.Warp.ID] {
					warpUnregister(o)
					seen[o.Warp.ID] = true
				}
			}
		}
		for _, in := range s.instances.Instances {
			fwDownInstance(in)
			if have("systemctl") {
				_ = run("systemctl", "disable", "--now", instanceRouteService(in.ID))
				_ = run("systemctl", "disable", "--now", in.ServiceName)
			}
		}
	}
	fwDown()
	if have("systemctl") {
		_ = run("systemctl", "disable", "--now", svcRoute)
		_ = os.Remove("/etc/systemd/system/" + svcRoute + ".service")
		_ = os.Remove("/etc/systemd/system/tsubasa-tun@.service")
		_ = os.Remove("/etc/systemd/system/tsubasa-route@.service")
		_ = run("systemctl", "daemon-reload")
	}
	_ = os.Remove(sbConf)
	_ = os.Remove(statePath)
	_ = os.Remove(instancesPath)
	_ = os.Remove(policiesPath)
	_ = os.RemoveAll(filepath.Join(baseDir, "instances"))
	_ = os.RemoveAll(rulesDir)
	_ = os.Remove(sbBin)
	_ = os.Remove(sbBin + ".old")
}

func statusLineStr(st *State) string {
	if st.Enabled && svcActive(routeServiceForState(st)) {
		return fmt.Sprintf("开启（%d 出站 / %d 规则 / 其他→%s）", len(st.Outbounds), len(st.Rules), outLabel(finalOut(st)))
	}
	if st.Enabled && !svcActive(routeServiceForState(st)) {
		return "异常（策略配置为开启，但实例 sing-box 服务未运行）"
	}
	if len(st.Outbounds) > 0 || len(st.Rules) > 0 {
		return fmt.Sprintf("关闭（已保存 %d 出站 / %d 规则，可随时一键开启）", len(st.Outbounds), len(st.Rules))
	}
	return "关闭（未配置，零额外开销）"
}

func routeServiceForState(st *State) string {
	if st == nil || st.instanceID == "" {
		return svcRoute
	}
	if st.instanceID == "default" && !exists(instanceSBPath(st.instanceID)) {
		return svcRoute
	}
	return instanceRouteService(st.instanceID)
}
