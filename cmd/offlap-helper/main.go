// The part of offlap that works on the server. offlap sends it there and calls it over SSH; people
// do not run it.
package main

import (
	"fmt"
	"os"

	"github.com/pipzic/offlap/internal/server"
)

func main() {
	server.Prepare()
	args := append(os.Args[1:], "", "", "")
	var err error
	switch h := server.DefaultHome(); args[0] {
	case "serve":
		err = server.Serve(h)
	case "supervise":
		err = server.Supervise(h, args[1])
	case "exec":
		server.Exec(args[1])
	case "awake":
		server.Awake(h)
	case "hold":
		err = server.Hold(args[1])
	case "become":
		server.Become(os.Args[2:])
	case "unwrap":
		server.Unwrap(os.Args[2:])
	case "enter":
		err = server.Enter(args[1])
	case "attach":
		err = server.Attach(h, args[1])
	case "inside":
		err = server.Inside(h, args[1], args[2])
	case "env":
		server.PrintEnv()
	default:
		err = fmt.Errorf("this program is called by offlap, see https://github.com/pipzic/offlap")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "offlap-helper:", err)
		os.Exit(1)
	}
}
