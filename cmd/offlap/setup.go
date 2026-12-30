package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

func cmdDoctor(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "json").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		return 0, usagef("doctor takes no names; the server goes after --on")
	}
	s, all, err := examine(ctx, o)
	if err != nil {
		return 0, err
	}
	if o.on("json") {
		return verdict(all), printJSON(all)
	}
	printChecks(s, all)
	for _, c := range all {
		if c.Fix != "" {
			say("to bring what is missing: offlap setup --on %s", s.Name)
			break
		}
	}
	return verdict(all), nil
}

func examine(ctx context.Context, o options) (client.Server, []wire.Check, error) {
	s, err := pick(o.last("on"))
	if err != nil {
		return s, nil, err
	}
	l := link(s)
	defer l.Close()
	var all []wire.Check
	if err = l.Call(ctx, wire.Doctor, wire.Empty{}, &all); err != nil || l.Server.System != "darwin" {
		return s, all, err
	}
	in := s
	in.Inside, in.Asleep = true, true
	m := link(in)
	defer m.Close()
	var more []wire.Check
	if m.Call(ctx, wire.Doctor, wire.Empty{}, &more) == nil {
		for _, c := range more {
			if !c.OK {
				c.Name, c.Fix = "in Podman", ""
				all = append(all, c)
			}
		}
	}
	return s, all, nil
}

func printChecks(s client.Server, all []wire.Check) {
	fmt.Printf("%-5s %-13s %s\n", "ok", "connection", s.Address)
	for _, c := range all {
		mark := "ok"
		if !c.OK {
			mark = "NO"
			if c.Optional {
				mark = "-"
			}
		}
		fmt.Printf("%-5s %-13s %s\n", mark, c.Name, c.Text)
	}
}

func verdict(all []wire.Check) int {
	for _, c := range all {
		if !c.OK && !c.Optional {
			return 1
		}
	}
	return 0
}

func cmdSetup(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "y,yes").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		return 0, usagef("setup takes no names; the server goes after --on")
	}
	s, all, err := examine(ctx, o)
	if err != nil {
		return 0, err
	}
	printChecks(s, all)
	scripts := map[bool][]string{}
	for _, c := range all {
		if c.Fix != "" {
			scripts[c.Root] = append(scripts[c.Root], c.Fix)
		}
	}
	if len(scripts) == 0 {
		say("nothing to do on %s", s.Name)
		return verdict(all), nil
	}
	say("these commands will run on %s:", s.Name)
	for _, root := range []bool{true, false} {
		for _, line := range scripts[root] {
			if root {
				line = "as root: " + line
			}
			fmt.Fprintln(os.Stderr, "  "+line)
		}
	}
	if !o.on("yes") {
		if !client.Interactive() {
			return 0, plain(errors.New("nothing is changed yet; to run them, repeat with --yes"))
		}
		if yes, err := confirm(ctx, "run them?"); err != nil || !yes {
			return 0, either(err, plain(errors.New("nothing is changed")))
		}
	}
	for _, root := range []bool{true, false} {
		if len(scripts[root]) == 0 {
			continue
		}
		if err := s.Shell(ctx, "{ "+strings.Join(scripts[root], "\n} || exit 1\n{ ")+"\n} || exit 1\n", root); err != nil {
			return 0, fmt.Errorf("a command failed (%v); see its words above", err)
		}
	}
	if _, all, err = examine(ctx, options{"on": {s.Name}}); err != nil {
		return 0, err
	}
	say("%s now:", s.Name)
	printChecks(s, all)
	return verdict(all), nil
}

// confirm asks a person; anything but yes means no.
func confirm(ctx context.Context, question string) (bool, error) {
	fmt.Fprintf(os.Stderr, "offlap: %s [y/N] ", question)
	answers := make(chan string, 1)
	go func() {
		answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		answers <- strings.ToLower(strings.TrimSpace(answer))
	}()
	select {
	case answer := <-answers:
		return answer == "y" || answer == "yes", nil
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr)
		return false, ctx.Err()
	}
}

func either(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
