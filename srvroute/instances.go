package srvroute

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	instancesPath = baseDir + "/instances.json"
	policiesPath  = baseDir + "/policies.json"
)

var instanceIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,22}$`)
var policyIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,30}$`)

type Instance struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Enabled       bool      `json:"enabled"`
	ListenAddress string    `json:"listen_address"`
	ListenPort    int       `json:"listen_port"`
	TunDev        string    `json:"tun_dev"`
	TunnelSubnet  string    `json:"tunnel_subnet"`
	ConfigPath    string    `json:"config_path"`
	ServiceName   string    `json:"service_name"`
	RoutePolicyID string    `json:"route_policy_id"`
	RedirPort     int       `json:"redir_port"`
	TProxyPort    int       `json:"tproxy_port"`
	FwMark        int       `json:"fw_mark"`
	RouteTable    int       `json:"route_table"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type RoutingPolicy struct {
	ID              string      `json:"id"`
	Name            string      `json:"name"`
	Rules           []*Rule     `json:"rules,omitempty"`
	DefaultOutbound string      `json:"default_outbound"`
	Enabled         bool        `json:"enabled"`
	Outbounds       []*Outbound `json:"outbounds,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	UpdatedAt       time.Time   `json:"updated_at"`
}

type InstanceStore struct {
	Instances []*Instance `json:"instances"`
}

type PolicyStore struct {
	Policies []*RoutingPolicy `json:"policies"`
}

type stores struct {
	instances InstanceStore
	policies  PolicyStore
}

func loadStores() (*stores, error) {
	return loadStoresAt(instancesPath, policiesPath)
}

func loadStoresAt(instanceFile, policyFile string) (*stores, error) {
	var s stores
	if err := readJSON(instanceFile, &s.instances); err != nil {
		return nil, err
	}
	if err := readJSON(policyFile, &s.policies); err != nil {
		return nil, err
	}
	return &s, nil
}

func readJSON(path string, dst any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func (s *stores) save() error {
	return s.savePaths(instancesPath, policiesPath)
}

func (s *stores) savePaths(instanceFile, policyFile string) error {
	if err := validateStores(s); err != nil {
		return err
	}
	ib, err := json.MarshalIndent(s.instances, "", "  ")
	if err != nil {
		return err
	}
	pb, err := json.MarshalIndent(s.policies, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(instanceFile), 0700); err != nil {
		return err
	}
	// Stage both files before replacing either one, so encoding/write failures
	// cannot leave the catalog partially serialized.
	return writeJSONPair(instanceFile, ib, policyFile, pb)
}

func writeJSONPair(first string, firstData []byte, second string, secondData []byte) error {
	paths := []string{first, second}
	data := [][]byte{firstData, secondData}
	staged := make([]string, 2)
	backed := make([]bool, 2)
	for i, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		staged[i] = path + ".next"
		if err := os.WriteFile(staged[i], data[i], 0600); err != nil {
			for _, p := range staged {
				_ = os.Remove(p)
			}
			return err
		}
		if old, err := os.ReadFile(path); err == nil {
			if err := writeFileAtomic(path+".bak", old, 0600); err != nil {
				for _, p := range staged {
					_ = os.Remove(p)
				}
				return err
			}
			backed[i] = true
		} else if !os.IsNotExist(err) {
			for _, p := range staged {
				_ = os.Remove(p)
			}
			return err
		}
	}
	for i, path := range paths {
		if err := os.Rename(staged[i], path); err != nil {
			for j := 0; j < i; j++ {
				if backed[j] {
					if old, readErr := os.ReadFile(paths[j] + ".bak"); readErr == nil {
						_ = writeFileAtomic(paths[j], old, 0600)
					}
				} else {
					_ = os.Remove(paths[j])
				}
			}
			for _, p := range staged {
				_ = os.Remove(p)
			}
			return err
		}
	}
	return nil
}

func validateStores(s *stores) error {
	if s == nil {
		return errors.New("实例数据为空")
	}
	policies := make(map[string]*RoutingPolicy, len(s.policies.Policies))
	for _, p := range s.policies.Policies {
		if p == nil || !policyIDPattern.MatchString(p.ID) {
			return errors.New("策略 ID 为空或格式无效")
		}
		if _, ok := policies[p.ID]; ok {
			return fmt.Errorf("策略 ID 重复：%s", p.ID)
		}
		policies[p.ID] = p
	}
	ids, tunNames, usedPorts, tunnelNets, marks, tables := map[string]bool{}, map[string]bool{}, map[int]bool{}, map[netip.Prefix]bool{}, map[int]bool{}, map[int]bool{}
	for _, in := range s.instances.Instances {
		if in == nil || !instanceIDPattern.MatchString(in.ID) {
			return errors.New("实例 ID 为空或格式无效")
		}
		if ids[in.ID] {
			return fmt.Errorf("实例 ID 重复：%s", in.ID)
		}
		ids[in.ID] = true
		if in.TunDev == "" || len(in.TunDev) > 15 || strings.ContainsAny(in.TunDev, "/ \t\n") {
			return fmt.Errorf("实例 %s 的 TUN 名称无效", in.ID)
		}
		if tunNames[in.TunDev] {
			return fmt.Errorf("TUN 名称重复：%s", in.TunDev)
		}
		tunNames[in.TunDev] = true
		if in.ListenPort < 1 || in.ListenPort > 65535 || usedPorts[in.ListenPort] {
			return fmt.Errorf("实例 %s 的监听端口无效或重复：%d", in.ID, in.ListenPort)
		}
		usedPorts[in.ListenPort] = true
		prefixes, err := parseTunnelPrefixes(in.TunnelSubnet)
		if err != nil {
			return fmt.Errorf("实例 %s 的隧道网段无效：%w", in.ID, err)
		}
		for _, prefix := range prefixes {
			for old := range tunnelNets {
				if old.Addr().Is4() == prefix.Addr().Is4() && old.Overlaps(prefix) {
					return fmt.Errorf("实例 %s 的隧道网段 %s 与 %s 重叠", in.ID, prefix, old)
				}
			}
			tunnelNets[prefix] = true
		}
		if in.RedirPort < 1 || in.RedirPort > 65534 || usedPorts[in.RedirPort] || usedPorts[in.RedirPort+1] {
			return fmt.Errorf("实例 %s 的 redirect 端口无效或重复：%d", in.ID, in.RedirPort)
		}
		usedPorts[in.RedirPort], usedPorts[in.RedirPort+1] = true, true
		if in.TProxyPort < 1 || in.TProxyPort > 65534 || usedPorts[in.TProxyPort] || usedPorts[in.TProxyPort+1] {
			return fmt.Errorf("实例 %s 的 TProxy 端口无效或重复：%d", in.ID, in.TProxyPort)
		}
		usedPorts[in.TProxyPort], usedPorts[in.TProxyPort+1] = true, true
		if in.FwMark <= 0 || marks[in.FwMark] || in.RouteTable <= 0 || in.RouteTable > 2147483647 || tables[in.RouteTable] {
			return fmt.Errorf("实例 %s 的 fwmark 或路由表无效/重复", in.ID)
		}
		marks[in.FwMark], tables[in.RouteTable] = true, true
		if _, ok := policies[in.RoutePolicyID]; !ok {
			return fmt.Errorf("实例 %s 引用了不存在的策略 %s", in.ID, in.RoutePolicyID)
		}
		if _, _, err := net.SplitHostPort(net.JoinHostPort(in.ListenAddress, fmt.Sprint(in.ListenPort))); err != nil {
			return fmt.Errorf("实例 %s 的监听地址无效：%w", in.ID, err)
		}
		if net.ParseIP(in.ListenAddress) == nil {
			return fmt.Errorf("实例 %s 的监听地址必须是 IP 地址", in.ID)
		}
	}
	return nil
}

func parseTunnelPrefixes(raw string) ([]netip.Prefix, error) {
	parts := strings.Split(raw, ",")
	if len(parts) == 0 || len(parts) > 2 {
		return nil, errors.New("需提供一个 IPv4 前缀，可选一个 IPv6 前缀")
	}
	var out []netip.Prefix
	seen4, seen6 := false, false
	for _, part := range parts {
		p, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		p = p.Masked()
		if p.Addr().Is4() {
			if seen4 {
				return nil, errors.New("重复 IPv4 前缀")
			}
			seen4 = true
		} else {
			if seen6 {
				return nil, errors.New("重复 IPv6 前缀")
			}
			seen6 = true
		}
		out = append(out, p)
	}
	if !seen4 {
		return nil, errors.New("隧道网段必须包含 IPv4 前缀")
	}
	return out, nil
}

func (s *stores) instance(id string) *Instance {
	for _, in := range s.instances.Instances {
		if in.ID == id {
			return in
		}
	}
	return nil
}

func (s *stores) policy(id string) *RoutingPolicy {
	for _, p := range s.policies.Policies {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (s *stores) defaultInstance() *Instance {
	if in := s.instance("default"); in != nil {
		return in
	}
	return nil
}

func policyUsers(s *stores, id string) int {
	n := 0
	for _, in := range s.instances.Instances {
		if in.RoutePolicyID == id {
			n++
		}
	}
	return n
}

func uniqueInstanceID(s *stores, id string) string {
	base := cleanName(id)
	if base == "" {
		base = "instance"
	}
	if len(base) > 23 {
		base = base[:23]
	}
	if s.instance(base) == nil {
		return base
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%.19s-%d", base, n)
		if s.instance(candidate) == nil {
			return candidate
		}
	}
}

func policyState(p *RoutingPolicy, in *Instance) *State {
	if p == nil || in == nil {
		return nil
	}
	return &State{
		Enabled: p.Enabled, RedirPort: in.RedirPort, TunDev: in.TunDev,
		Outbounds: p.Outbounds, Rules: p.Rules, Final: p.DefaultOutbound,
		instanceID: in.ID,
	}
}

func savePolicyState(st *State) error {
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
	p.Enabled, p.Outbounds, p.Rules, p.DefaultOutbound = st.Enabled, st.Outbounds, st.Rules, st.Final
	p.UpdatedAt = time.Now().UTC()
	in.RedirPort, in.UpdatedAt = st.RedirPort, time.Now().UTC()
	return s.save()
}

func instanceConfigPath(id string) string {
	return filepath.Join(baseDir, "instances", id, "config.toml")
}
func instanceSBPath(id string) string {
	return filepath.Join(baseDir, "instances", id, "route-sb.json")
}
func instanceRouteRulesDir(id string) string { return filepath.Join(baseDir, "instances", id, "rules") }

func (st *State) saveLegacy(path string) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b, 0600)
}
