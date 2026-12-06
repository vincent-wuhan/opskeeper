//go:build e2e

package testenv

import "net"

// freePort grabs a free TCP port by binding to :0 and immediately
// closing. There is a tiny race between Close and the manager's Listen,
// but the alternative (passing a *net.Listener to the manager) requires
// it to support fd inheritance, which it doesn't. The race is benign
// for e2e: if the port races, manager Listen errors and waitReady
// surfaces it within 20s.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// freePorts picks n distinct free ports. The naive loop — one freePort
// per call — can hand out the same port twice: each call binds :0, notes
// the port, closes, and the kernel's ephemeral reuse (especially under
// the arm64 runner's tighter ephemeral ranges and faster timewait
// recycling) hands the second call the port the first just released.
// The manager then binds http_addr and metrics_addr to the same port and
// the second Listen dies with "address already in use" — CI failure
// 47604363230 (PR #162), where http_addr == metrics_addr == 46611 in the
// manager's own startup log.
func freePorts(n int) ([]int, error) {
	ports := make([]int, 0, n)
	seen := make(map[int]bool, n)
	for len(ports) < n {
		p, err := freePort()
		if err != nil {
			return nil, err
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		ports = append(ports, p)
	}
	return ports, nil
}
