package supervisor

import (
	"testing"
)

func TestParseSS(t *testing.T) {
	out := `LISTEN 0      0      127.0.0.1:37381 0.0.0.0:*    users:(("docker-proxy",pid=4471,fd=4))
LISTEN 0      0        0.0.0.0:4000  0.0.0.0:*    users:(("python3",pid=123,fd=3))
LISTEN 0      0              *:22    *:*
`
	s := parseSS(out + "LISTEN 0 0 [::]:4000 [::]:* users:((\"python3\",pid=123,fd=4))\n")
	if len(s) != 2 || s[0].Port != 37381 || s[0].Proc != "docker-proxy" || s[1].Proc != "python3" || s[1].PID != 123 {
		t.Fatalf("ssh dropped, v6 duplicate folded: %+v", s)
	}
}

func TestParseContainerListeners(t *testing.T) {
	out := "00000000:0FA0 170271\n0B00007F:99A5 158572\n---\n170271] 35 python3 app.py \n158572] 21 /usr/bin/tmux \n"
	s := parseContainerListeners(out)
	if len(s) != 2 || s[0].Port != 4000 || s[0].Proc != "python3" || s[0].PID != 35 || s[1].Port != 39333 || s[1].Proc != "tmux" {
		t.Fatalf("%+v", s)
	}
}

func TestParseDockerPorts(t *testing.T) {
	m := parseDockerPorts("4000/tcp -> 127.0.0.1:32778\n4000/tcp -> [::]:32778\n")
	if m[4000] != 32778 {
		t.Fatalf("%v", m)
	}
}

func TestParseTunnels(t *testing.T) {
	out := ` 101 ssh -N -L 4000:localhost:32778 amackera@10.0.0.143
 102 ssh amackera@10.0.0.143 ls
 103 ngrok http 3000
 104 ssh: /Users/x/.ssh/egdir-amackera@10.0.0.143:22 [mux]
 105 /opt/homebrew/bin/cloudflared tunnel run
`
	ts := parseTunnels(out)
	if len(ts) != 3 || ts[0].PID != 101 || len(ts[0].Ports) != 2 || ts[0].Ports[1] != 32778 || ts[1].PID != 103 || ts[2].PID != 105 {
		t.Fatalf("%+v", ts)
	}
}
