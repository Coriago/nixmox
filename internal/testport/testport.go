// Package testport hands out ports below the ephemeral range, so outgoing
// connections of concurrent tests cannot take them.
package testport

import (
	"fmt"
	"net"
	"os"
	"sync/atomic"
)

var next = atomic.Int32{}

func init() { next.Store(int32(12000 + os.Getpid()%1000*20)) }

func Get() int {
	for {
		p := int(next.Add(1))
		if p >= 32000 {
			next.Store(12000)
			continue
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			l.Close()
			return p
		}
	}
}
