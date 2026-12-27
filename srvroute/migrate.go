package srvroute

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ensureMultiInstanceState performs the legacy upgrade once. It only snapshots
// and reads old runtime artifacts; existing units and firewall rules are left
// untouched until an explicit instance operation is requested.
func ensureMultiInstanceState() error {
	return ensureMultiInstanceStateAt(baseDir, statePath, sbConf, filepath.Join(baseDir, "exit.toml"), filepath.Join("/etc/systemd/system", svcTsubasa+".service"), filepath.Join("/etc/systemd/system", svcRoute+".service"), true)
}

func ensureMultiInstanceStateAt(base, oldState, oldSB, oldConfig, oldTunUnit, oldRouteUnit string, captureRuntime bool) error {
	instanceFile := filepath.Join(base, "instances.json")
	policyFile := filepath.Join(base, "policies.json")
	if exists(instanceFile) || exists(policyFile) {
		s, err := loadStoresAt(instanceFile, policyFile)
		if err != nil {
			return err
		}
		if !exists(instanceFile) {
			s.instances = InstanceStore{}
		}
		if !exists(policyFile) {
			s.policies = PolicyStore{}
		}
		return validateStores(s)
	}

	if err := backupLegacyFilesAt(base, oldState, oldSB, oldConfig, oldTunUnit, oldRouteUnit, captureRuntime); err != nil {
		return fmt.Errorf("旧配置备份失败，未开始迁移：%w", err)
	}
	legacy := &State{RedirPort: defRedirV4, TunDev: "tsub0", Final: "direct"}
	if b, err := os.ReadFile(oldState); err == nil {
		if err := json.Unmarshal(b, legacy); err != nil {
			return fmt.Errorf("旧分流状态解析失败（原文件已备份）：%w", err)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if legacy.RedirPort <= 0 {
		legacy.RedirPort = defRedirV4
	}
	if legacy.TunDev == "" {
		legacy.TunDev = "tsub0"
	}
	if legacy.Final == "" {
		legacy.Final = "direct"
	}
	for _, r := range legacy.Rules {
		if r != nil {
			r.Enabled = true
			if r.ID == "" {
				r.ID = randLabel(12)
			}
		}
	}
	listenHost, listenPort, tunSubnet := legacyServerSettings(oldConfig)
	now := time.Now().UTC()
	policyID := "default-policy"
	policy := &RoutingPolicy{
		ID: policyID, Name: "默认策略", Rules: legacy.Rules,
		DefaultOutbound: legacy.Final, Enabled: legacy.Enabled,
		Outbounds: legacy.Outbounds, CreatedAt: now, UpdatedAt: now,
	}
	tproxyPort := legacy.RedirPort + 1000
	if tproxyPort > 65535 {
		tproxyPort = 19000
	}
	in := &Instance{
		ID: "default", Name: "默认实例", Enabled: true,
		ListenAddress: listenHost, ListenPort: listenPort,
		TunDev: legacy.TunDev, TunnelSubnet: tunSubnet,
		ConfigPath: oldConfig, ServiceName: svcTsubasa,
		RoutePolicyID: policyID, RedirPort: legacy.RedirPort, TProxyPort: tproxyPort,
		FwMark: tproxyPort, RouteTable: 20000 + tproxyPort,
		CreatedAt: now, UpdatedAt: now,
	}
	s := &stores{instances: InstanceStore{Instances: []*Instance{in}}, policies: PolicyStore{Policies: []*RoutingPolicy{policy}}}
	if err := s.savePaths(instanceFile, policyFile); err != nil {
		return fmt.Errorf("保存迁移结果失败（旧文件备份仍在）：%w", err)
	}
	return nil
}

func backupLegacyFilesAt(base, oldState, oldSB, oldConfig, oldTunUnit, oldRouteUnit string, captureRuntime bool) error {
	now := time.Now().UTC().Format("20060102T150405Z") + "-" + randLabel(4)
	dir := filepath.Join(base, "backups", "multi-instance-"+now)
	files := map[string]string{
		oldState:     filepath.Join(dir, "route-state.json"),
		oldSB:        filepath.Join(dir, "route-sb.json"),
		oldConfig:    filepath.Join(dir, "exit.toml"),
		oldTunUnit:   filepath.Join(dir, svcTsubasa+".service"),
		oldRouteUnit: filepath.Join(dir, svcRoute+".service"),
	}
	for _, family := range []string{"iptables-save", "ip6tables-save"} {
		if !captureRuntime {
			break
		}
		if out, err := runOut(family); err == nil && strings.TrimSpace(out) != "" {
			files["runtime:"+family] = filepath.Join(dir, family+".txt")
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			if err := os.WriteFile(files["runtime:"+family], []byte(out), 0600); err != nil {
				return err
			}
		}
	}
	if captureRuntime {
		if out, err := runOut("nft", "list", "ruleset"); err == nil && strings.TrimSpace(out) != "" {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "nft-ruleset.txt"), []byte(out), 0600); err != nil {
				return err
			}
		}
	}
	for src, dst := range files {
		if strings.HasPrefix(src, "runtime:") || !exists(src) {
			continue
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0600); err != nil {
			return err
		}
	}
	return nil
}

func legacyServerSettings(configPath string) (host string, port int, tunSubnet string) {
	host, port, tunSubnet = "0.0.0.0", 15300, "10.9.0.1/24"
	b, err := os.ReadFile(configPath)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key, val = strings.TrimSpace(key), strings.Trim(strings.TrimSpace(val), `"'`)
		switch key {
		case "listen":
			if h, p, err := net.SplitHostPort(val); err == nil {
				if h == "" {
					h = "0.0.0.0"
				}
				first := strings.SplitN(p, "-", 2)[0]
				if n, err := strconv.Atoi(first); err == nil && n > 0 && n < 65536 {
					host, port = h, n
				}
			}
		case "tun-addr":
			if _, err := parseTunnelPrefixes(val); err == nil {
				tunSubnet = val
			}
		}
	}
	return
}
