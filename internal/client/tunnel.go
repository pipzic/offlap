package client

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pipzic/offlap/internal/wire"
)

// spare is how many connections wait on the server for the command to need one.
const spare = 4

// Tunnels serves the connections of a run to the addresses until the run is done. The server only
// says the number of an address; the addresses are those the laptop itself knows.
func (l *Link) Tunnels(ctx context.Context, id string, targets []string) {
	var once sync.Map
	var wait func()
	wait = func() {
		for ctx.Err() == nil {
			var st *wire.Stream
			var ready bool
			err := l.Do(ctx, func(s *wire.Session) error {
				var err error
				if st, err = s.Open(wire.Tunnel, wire.RunRequest{ID: id}); err != nil {
					return err
				}
				if err = st.Result(&ready); err != nil || !ready {
					st.Close()
				}
				return err
			})
			if err != nil {
				return // the run is over, or the connection is, which others report
			}
			if !ready {
				select {
				case <-ctx.Done():
				case <-time.After(500 * time.Millisecond):
				}
				continue
			}
			which := make([]byte, 1)
			if _, err := io.ReadFull(st, which); err != nil || int(which[0]) >= len(targets) {
				st.Close()
				continue
			}
			go wait() // another one takes this place
			target := targets[which[0]]
			c, err := net.DialTimeout("tcp", target, 15*time.Second)
			if err != nil {
				if _, said := once.LoadOrStore(target, true); !said {
					l.Say("the command asked for %s, but this laptop cannot reach it: %v", target, err)
				}
				st.Close()
				return
			}
			st.Join(c)
			return
		}
	}
	for range spare {
		go wait()
	}
}

// address completes "8080" and ":8080" to an address of this laptop.
func address(s string) string {
	if !strings.Contains(s, ":") {
		s = ":" + s
	}
	if strings.HasPrefix(s, ":") {
		s = "127.0.0.1" + s
	}
	return s
}
