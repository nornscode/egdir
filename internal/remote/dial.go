package remote

import (
	"net"
	"time"
)

func dialTimeout(path string, d time.Duration) (net.Conn, error) {
	return net.DialTimeout("unix", path, d)
}
