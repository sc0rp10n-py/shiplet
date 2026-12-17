package compose

import "testing"

func TestPrivateSubnet(t *testing.T) {
	for s, want := range map[string]bool{
		"10.5.0.0/16": true, "172.28.0.0/16": true, "192.168.4.0/24": true, "fd00:1::/64": true,
		"0.0.0.0/0": false, "10.0.0.0/7": false, "140.82.112.0/20": false, "169.254.169.0/24": false,
		"2606:50c0::/32": false, "::ffff:10.0.0.0/104": false, "x": false,
	} {
		if got := privateSubnet(s); got != want {
			t.Errorf("%s: %v", s, got)
		}
	}
}

func TestPublicSubnetIsBlocked(t *testing.T) {
	dir := repo(t, map[string]string{"compose.yml": "services:\n  svc:\n    image: x\n    networks: [n]\nnetworks:\n  n:\n    ipam:\n      config:\n        - subnet: 140.82.112.0/20\n"})
	vs := blocked(t, baseInput(t, dir, workerSvc("svc")))
	if !hasViolation(vs, "networks.n.ipam.config[0].subnet") {
		t.Fatalf("violations %+v", vs)
	}
}
