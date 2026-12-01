package config

import "testing"

func TestAgentPrivateAddresses(t *testing.T) {
	c := Load(func(k string) string {
		switch k {
		case EnvControlPrivateIPs:
			return "172.29.1.10,fd7c:3b9e:5a21:1::10"
		case EnvControlGateIPs:
			return "172.29.1.20,fd7c:3b9e:5a21:1::20"
		}
		return ""
	})
	bind, peers, err := c.AgentAddresses()
	if err != nil || len(bind) != 2 || len(peers) != 2 || bind[0].String() != "172.29.1.10" || peers[1].String() != "fd7c:3b9e:5a21:1::20" {
		t.Fatalf("address/env mapping: %v %v %v", bind, peers, err)
	}
	for _, bad := range []string{"", "0.0.0.0", "::", "127.0.0.1", "203.0.113.1", "control-gate", "172.29.1.20/32", "fd7c:3b9e:5a21:1::20/128", "172.29.1.20,172.29.1.21", "::ffff:172.29.1.20", "fd7c:3b9e:5a21:1::20%eth0", "172.29.1.20, fd7c:3b9e:5a21:1::20", "FD7C:3b9e:5a21:1::20", "172.29.1.10"} {
		invalid := c
		invalid.ControlGateIPs = bad
		if _, _, err := invalid.AgentAddresses(); err == nil {
			t.Errorf("invalid exact peer %q accepted", bad)
		}
	}
	if bind, peers, err := (Config{}).AgentAddresses(); err != nil || len(bind) != 0 || len(peers) != 0 {
		t.Fatal("standalone health config")
	}
}
