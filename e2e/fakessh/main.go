// A stand-in for ssh in the tests: runs the remote command here, with a home of its own for
// offlap, and spoils the connection when asked.
//
//	OFFLAP_TEST_SERVER  directory of offlap "on the server"
//	OFFLAP_TEST_CUT     the connection breaks after a random number of bytes up to this
//	OFFLAP_TEST_STALL   the connection freezes after this many bytes, once per directory
//	OFFLAP_TEST_DOWN    while this file exists there is no connection
//	OFFLAP_TEST_DELAY   milliseconds every piece of data is late
package main

import (
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
)

func number(name string) int64 {
	n, _ := strconv.ParseInt(os.Getenv(name), 10, 64)
	return n
}

func main() {
	// Beside that it is a program that leaves its parent at once, as daemons do.
	if len(os.Args) == 3 && os.Args[1] == "leave" {
		c := exec.Command(os.Args[0], "stay", os.Args[2])
		c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		c.Start()
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "stay" {
		time.Sleep(time.Minute)
		return
	}
	if down := os.Getenv("OFFLAP_TEST_DOWN"); down != "" {
		if _, err := os.Stat(down); err == nil {
			fmt.Fprintln(os.Stderr, "ssh: connect to host test port 22: Network is unreachable")
			os.Exit(255)
		}
	}
	server := os.Getenv("OFFLAP_TEST_SERVER")
	c := exec.Command("sh", "-c", os.Args[len(os.Args)-1])
	c.Env = append(os.Environ(), "OFFLAP_HOME="+server, "OFFLAP_NO_SUDO=1")
	c.Stderr = os.Stderr
	in, _ := c.StdinPipe()
	out, _ := c.StdoutPipe()
	if err := c.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(255)
	}

	var passed atomic.Int64
	cut, stall := number("OFFLAP_TEST_CUT"), number("OFFLAP_TEST_STALL")
	if cut > 0 {
		cut = 2000 + rand.Int64N(cut)
	}
	if stall > 0 {
		// Only the first connection that gets that far freezes.
		if _, err := os.Stat(filepath.Join(server, "stalled")); err == nil {
			stall = 0
		}
	}
	delay := time.Duration(number("OFFLAP_TEST_DELAY")) * time.Millisecond
	pass := func(to io.WriteCloser, from io.Reader) {
		buf := make([]byte, 16<<10)
		for {
			n, err := from.Read(buf)
			if n > 0 {
				time.Sleep(delay)
				sum := passed.Add(int64(n))
				if stall > 0 && sum > stall {
					os.WriteFile(filepath.Join(server, "stalled"), nil, 0o600)
					select {}
				}
				if cut > 0 && sum > cut {
					// What was read is lost, as in a broken connection.
					c.Process.Kill()
					os.Exit(255)
				}
				to.Write(buf[:n])
			}
			if err != nil {
				to.Close()
				return
			}
		}
	}
	go pass(in, os.Stdin)
	done := make(chan bool)
	go func() { pass(os.Stdout, out); close(done) }()
	<-done
	if err := c.Wait(); err != nil {
		os.Exit(max(c.ProcessState.ExitCode(), 1))
	}
}
