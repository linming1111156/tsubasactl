package srvroute

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testInstance(id, policy, tun, subnet string, port, routePort int) *Instance {
	return &Instance{
		ID: id, Name: id, Enabled: true, ListenAddress: "0.0.0.0", ListenPort: port,
		TunDev: tun, TunnelSubnet: subnet, ConfigPath: "/etc/tsubasa/instances/" + id + "/config.toml",
		ServiceName: "tsubasa-tun@" + id, RoutePolicyID: policy,
		RedirPort: routePort, TProxyPort: routePort + 1000,
		FwMark: routePort + 1000, RouteTable: routePort + 21000,
	}
}

func testPolicy(id string) *RoutingPolicy {
	return &RoutingPolicy{ID: id, Name: id, DefaultOutbound: "direct"}
}

func TestValidateInstancesIndependentAndSharedPolicies(t *testing.T) {
	a := testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)
	b := testInstance("beta", "policy-b", "tsub1", "10.80.2.1/24", 15302, 17902)
	s := &stores{instances: InstanceStore{Instances: []*Instance{a, b}}, policies: PolicyStore{Policies: []*RoutingPolicy{testPolicy("policy-a"), testPolicy("policy-b")}}}
	if err := validateStores(s); err != nil {
		t.Fatalf("valid independent instances rejected: %v", err)
	}
	b.RoutePolicyID = "policy-a"
	if err := validateStores(s); err != nil {
		t.Fatalf("valid shared policy rejected: %v", err)
	}
	if got := policyUsers(s, "policy-a"); got != 2 {
		t.Fatalf("shared policy users = %d, want 2", got)
	}
}

func TestValidateInstancesRejectsTUNPortSubnetAndPolicyConflicts(t *testing.T) {
	a := testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)
	b := testInstance("beta", "policy-b", "tsub1", "10.80.2.1/24", 15302, 17902)
	s := &stores{instances: InstanceStore{Instances: []*Instance{a, b}}, policies: PolicyStore{Policies: []*RoutingPolicy{testPolicy("policy-a"), testPolicy("policy-b")}}}
	for name, mutate := range map[string]func(){
		"tun name":           func() { b.TunDev = a.TunDev },
		"listen port":        func() { b.ListenPort = a.ListenPort },
		"route port":         func() { b.TProxyPort = a.TProxyPort },
		"overlapping subnet": func() { b.TunnelSubnet = "10.80.1.128/25" },
		"unknown policy":     func() { b.RoutePolicyID = "missing" },
	} {
		b.TunDev, b.ListenPort, b.TProxyPort, b.TunnelSubnet, b.RoutePolicyID = "tsub1", 15302, 18902, "10.80.2.1/24", "policy-b"
		mutate()
		if err := validateStores(s); err == nil {
			t.Errorf("accepted %s conflict", name)
		}
	}
}

func TestStoresReadWriteAndKeepRollbackCopies(t *testing.T) {
	dir := t.TempDir()
	instanceFile, policyFile := filepath.Join(dir, "instances.json"), filepath.Join(dir, "policies.json")
	s := &stores{instances: InstanceStore{Instances: []*Instance{testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)}}, policies: PolicyStore{Policies: []*RoutingPolicy{testPolicy("policy-a")}}}
	if err := s.savePaths(instanceFile, policyFile); err != nil {
		t.Fatal(err)
	}
	s.instances.Instances[0].Name = "updated"
	if err := s.savePaths(instanceFile, policyFile); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadStoresAt(instanceFile, policyFile)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.instances.Instances[0].Name != "updated" {
		t.Fatalf("loaded name = %q", loaded.instances.Instances[0].Name)
	}
	for _, path := range []string{instanceFile + ".bak", policyFile + ".bak"} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing rollback copy %s: %v", path, err)
		}
	}
}

func TestLegacyMigrationBacksUpAndPreservesDefaultInstance(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "route-state.json")
	sbFile := filepath.Join(dir, "route-sb.json")
	configFile := filepath.Join(dir, "exit.toml")
	tunUnit := filepath.Join(dir, "tsubasa-tun.service")
	routeUnit := filepath.Join(dir, "tsubasa-route.service")
	legacy := &State{Enabled: true, RedirPort: 18000, TunDev: "tsub9", Final: "direct", Rules: []*Rule{{Label: "AI", Items: []string{"openai.com"}, Out: "direct"}}}
	b, _ := json.Marshal(legacy)
	for path, data := range map[string]string{
		stateFile: string(b), sbFile: `{"legacy":true}`,
		configFile: "mode = \"server\"\nlisten = \":25000-25007\"\ntun-addr = \"10.50.0.1/24\"\n",
		tunUnit:    "[Service]\nExecStart=/usr/local/bin/tsubasa-tun\n", routeUnit: "[Service]\nExecStart=sing-box\n",
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ensureMultiInstanceStateAt(dir, stateFile, sbFile, configFile, tunUnit, routeUnit, false); err != nil {
		t.Fatal(err)
	}
	s, err := loadStoresAt(filepath.Join(dir, "instances.json"), filepath.Join(dir, "policies.json"))
	if err != nil {
		t.Fatal(err)
	}
	in := s.instance("default")
	if in == nil || in.TunDev != "tsub9" || in.ListenPort != 25000 || in.TunnelSubnet != "10.50.0.1/24" || in.RedirPort != 18000 {
		t.Fatalf("legacy instance values not preserved: %#v", in)
	}
	if len(s.policy("default-policy").Rules) != 1 || !s.policy("default-policy").Rules[0].Enabled {
		t.Fatal("legacy rule did not migrate as enabled")
	}
	backups, err := filepath.Glob(filepath.Join(dir, "backups", "multi-instance-*", "route-state.json"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("legacy backup missing: %v (%v)", backups, err)
	}
	old, err := os.ReadFile(backups[0])
	if err != nil || !strings.Contains(string(old), `"tun_dev":"tsub9"`) {
		t.Fatalf("backup did not preserve original state: %s (%v)", old, err)
	}
	if err := ensureMultiInstanceStateAt(dir, stateFile, sbFile, configFile, tunUnit, routeUnit, false); err != nil {
		t.Fatalf("second migration pass failed: %v", err)
	}
}

func TestLegacyMigrationFailureLeavesOriginalAndCanRetry(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "route-state.json")
	configFile := filepath.Join(dir, "exit.toml")
	original := []byte(`{"enabled":true,"tun_dev":`)
	if err := os.WriteFile(stateFile, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configFile, []byte("listen = \":15300\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := ensureMultiInstanceStateAt(dir, stateFile, filepath.Join(dir, "route-sb.json"), configFile, filepath.Join(dir, "tun.service"), filepath.Join(dir, "route.service"), false)
	if err == nil {
		t.Fatal("malformed legacy state unexpectedly migrated")
	}
	got, readErr := os.ReadFile(stateFile)
	if readErr != nil || string(got) != string(original) {
		t.Fatalf("migration changed original state: %q, %v", got, readErr)
	}
	if exists(filepath.Join(dir, "instances.json")) || exists(filepath.Join(dir, "policies.json")) {
		t.Fatal("partial stores left behind after migration failure")
	}
	backups, globErr := filepath.Glob(filepath.Join(dir, "backups", "multi-instance-*", "route-state.json"))
	if globErr != nil || len(backups) != 1 {
		t.Fatalf("failed migration did not preserve backup: %v (%v)", backups, globErr)
	}
}

func TestInstanceSingBoxConfigHasScopedTCPUDPAndStreamsInbounds(t *testing.T) {
	in := testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)
	st := &State{RedirPort: in.RedirPort, TunDev: in.TunDev, Final: "direct", instanceID: in.ID}
	cfg := instanceSBConfig(st, in)
	inbounds := cfg["inbounds"].([]any)
	foundTProxy, foundRedirect := false, false
	for _, raw := range inbounds {
		ib := raw.(map[string]any)
		if ib["type"] == "tproxy" && ib["listen_port"] == in.TProxyPort {
			foundTProxy = true
		}
		if ib["type"] == "redirect" && ib["listen_port"] == in.RedirPort {
			foundRedirect = true
		}
	}
	if !foundTProxy || !foundRedirect {
		t.Fatalf("instance config missing TProxy or streams redirect inbound: %#v", inbounds)
	}
}

func TestSameDomainCanRouteDifferentlyByPolicy(t *testing.T) {
	makeState := func(id, name string) *State {
		return &State{Final: "direct", instanceID: id,
			Outbounds: []*Outbound{{Name: name, Kind: "socks", Config: map[string]any{"type": "socks", "server": "127.0.0.1", "server_port": 1080}}},
			Rules:     []*Rule{{ID: "openai", Items: []string{"openai.com"}, Out: name, Enabled: true}}}
	}
	for id, outbound := range map[string]string{"alpha": "exit-a", "beta": "exit-b"} {
		cfg := sbConfig(makeState(id, outbound))
		route := cfg["route"].(map[string]any)
		rules := route["rules"].([]any)
		matched := false
		for _, raw := range rules {
			rule := raw.(map[string]any)
			if domains, ok := rule["domain_suffix"].([]string); ok && len(domains) == 1 && domains[0] == "openai.com" {
				matched = rule["outbound"] == outbound
			}
		}
		if !matched {
			t.Errorf("%s policy does not route openai.com to %s", id, outbound)
		}
	}
}

func TestInstanceSingBoxConfigPassesInstalledCheckerWhenRequested(t *testing.T) {
	bin := os.Getenv("TSB_SING_BOX_BIN")
	if bin == "" {
		t.Skip("set TSB_SING_BOX_BIN to run sing-box config validation")
	}
	in := testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)
	st := &State{RedirPort: in.RedirPort, TunDev: in.TunDev, Final: "direct", instanceID: in.ID}
	b, err := json.MarshalIndent(instanceSBConfig(st, in), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "check", "-c", path).CombinedOutput(); err != nil {
		t.Fatalf("sing-box check: %v: %s", err, out)
	}
}

func fakeCommandPath(t *testing.T, dir, name, logPath string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("these service/firewall commands are Linux system tools")
	}
	logPath = strings.ReplaceAll(logPath, "'", `'\''`)
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s %%s\\n' \"$0\" \"$*\" >> '%s'\n", logPath)
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestInstanceLifecycleCommandsDoNotTouchOtherInstance(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "commands.log")
	fakeCommandPath(t, dir, "systemctl", logPath)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)
	other := testInstance("beta", "policy-b", "tsub1", "10.80.2.1/24", 15302, 17902)
	s := &stores{instances: InstanceStore{Instances: []*Instance{a, other}}, policies: PolicyStore{Policies: []*RoutingPolicy{{ID: "policy-a", Enabled: true}, {ID: "policy-b", Enabled: true}}}}
	for _, action := range []string{"start", "stop", "restart"} {
		if err := controlInstance(s, "alpha", action); err != nil {
			t.Fatalf("%s alpha: %v", action, err)
		}
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if strings.Contains(log, "beta") || strings.Contains(log, "tsub1") {
		t.Fatalf("alpha lifecycle touched beta: %s", log)
	}
	for _, want := range []string{"tsubasa-tun@alpha", "tsubasa-route@alpha"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %s in lifecycle calls: %s", want, log)
		}
	}
}

func TestInstanceFirewallUsesOnlyItsChainsAndTun(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "commands.log")
	for _, cmd := range []string{"ip", "iptables", "ip6tables", "getent"} {
		fakeCommandPath(t, dir, cmd, logPath)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := testInstance("alpha", "policy-a", "tsub0", "10.80.1.1/24", 15301, 17892)
	b := testInstance("beta", "policy-b", "tsub1", "10.80.2.1/24", 15302, 17902)
	if err := fwUpInstance(nil, a); err != nil {
		t.Fatalf("up alpha: %v", err)
	}
	if err := fwUpInstance(nil, b); err != nil {
		t.Fatalf("up beta: %v", err)
	}
	before, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(before)
	if !strings.Contains(log, "-i tsub0") || !strings.Contains(log, "-i tsub1") || !strings.Contains(log, "TPROXY") || !strings.Contains(log, "--gid-owner tsubasa-alpha") {
		t.Fatalf("instance-specific TProxy/streams rules missing: %s", log)
	}
	if strings.Contains(instanceChain(a.ID, "4", "P"), instanceChain(b.ID, "4", "P")) {
		t.Fatal("instance chains unexpectedly overlap")
	}
	if err := os.WriteFile(logPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	fwDownInstance(a)
	after, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cleanup := string(after)
	if !strings.Contains(cleanup, instanceChain(a.ID, "4", "P")) || !strings.Contains(cleanup, instanceChain(a.ID, "4", "O")) {
		t.Fatalf("alpha cleanup omitted its own chains: %s", cleanup)
	}
	if strings.Contains(cleanup, instanceChain(b.ID, "4", "P")) || strings.Contains(cleanup, instanceChain(b.ID, "4", "O")) || strings.Contains(cleanup, "TSUBASA_ROUTE") {
		t.Fatalf("alpha cleanup touched beta/global chains: %s", cleanup)
	}
}

func TestRequireEmptyRouteTableAcceptsMissingTableAndRejectsOccupied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("route table commands are Linux system tools")
	}
	dir := t.TempDir()
	ip := filepath.Join(dir, "ip")
	script := `#!/bin/sh
case "$TSB_IP_MODE" in
  missing) echo "Error: ipv4: FIB table does not exist"; exit 2 ;;
  occupied) echo "local 0.0.0.0/0 dev lo"; exit 0 ;;
  failure) echo "RTNETLINK answers: Operation not permitted"; exit 2 ;;
  empty) exit 0 ;;
esac
`
	if err := os.WriteFile(ip, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, mode := range []string{"missing", "empty"} {
		t.Setenv("TSB_IP_MODE", mode)
		if err := requireEmptyRouteTable("4", 38892); err != nil {
			t.Errorf("mode %s should be accepted as empty: %v", mode, err)
		}
	}
	t.Setenv("TSB_IP_MODE", "occupied")
	if err := requireEmptyRouteTable("4", 38892); err == nil || !strings.Contains(err.Error(), "已被占用") {
		t.Errorf("occupied table should be rejected, got %v", err)
	}
	t.Setenv("TSB_IP_MODE", "failure")
	if err := requireEmptyRouteTable("4", 38892); err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
		t.Errorf("other route errors should be reported, got %v", err)
	}
}

func TestInstanceClientConnectionInfoUsesPerInstanceAddressAndPassword(t *testing.T) {
	in := testInstance("beta", "policy-beta", "tsb1", "10.91.2.1/24,fd91:2::1/64", 15301, 17892)
	link := instanceShareURI(in, "secret@value", "2001:db8::10")
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "tsubasa" || u.Host != "[2001:db8::10]:15301" || u.User.Username() != "secret@value" || u.Fragment != "beta" {
		t.Fatalf("unexpected per-instance share URI: %#v", u)
	}
	got, err := clientTunnelAddresses(in.TunnelSubnet)
	if err != nil {
		t.Fatal(err)
	}
	if got != "10.91.2.2/24,fd91:2::2/64" {
		t.Fatalf("client tunnel addresses = %q", got)
	}
}
