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
	s, err := pick(o.last("on"))
	if err != nil {
		return 0, err
	}
	all, err := examine(ctx, s, wire.DoctorRequest{})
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

func examine(ctx context.Context, s client.Server, q wire.DoctorRequest) ([]wire.Check, error) {
	l := link(s)
	defer l.Close()
	var all []wire.Check
	if err := l.Call(ctx, wire.Doctor, q, &all); err != nil || l.Server.System != "darwin" {
		return all, err
	}
	in := s
	in.Inside, in.Asleep = true, true
	m := link(in)
	defer m.Close()
	var more []wire.Check
	if m.Call(ctx, wire.Doctor, wire.DoctorRequest{}, &more) == nil {
		for _, c := range more {
			if !c.OK && c.Name != wire.OwnUser {
				c.Name, c.Fix = "in Podman", ""
				all = append(all, c)
			}
		}
	}
	return all, nil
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
	rest, o, err := parseFlags("on=", "undo", "y,yes").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		return 0, usagef("setup takes no names; the server goes after --on")
	}
	s, err := pick(o.last("on"))
	if err != nil {
		return 0, err
	}
	// Commands of an administrator come only from the helper of the administrator: the runs could have
	// changed the one of their own user.
	admin, own := s.Administrator(), s.Own()
	if o.on("undo") {
		return undo(ctx, s, admin, own, o)
	}
	if admin.Address == own.Address {
		all, err := examine(ctx, s, wire.DoctorRequest{})
		if err != nil {
			return 0, err
		}
		printChecks(s, all)
		for _, c := range all {
			if c.Fix != "" {
				return 0, plain(fmt.Errorf("the user %s of %s is no administrator; to bring what is missing, call first: offlap server add %s USER@HOST with one who is", wire.User, s.Name, s.Name))
			}
		}
		say("nothing to do on %s", s.Name)
		return verdict(all), nil
	}

	entered := reachable(ctx, own)
	all, err := examine(ctx, admin, wire.DoctorRequest{Entered: entered})
	if err != nil {
		return 0, err
	}
	printChecks(admin, all)
	for round := 0; ; round++ { // a new user may need more than could be seen before it was there
		done, err := mend(ctx, admin, all, o)
		if err != nil {
			return 0, err
		}
		if !done {
			break
		}
		entered = entered || reachable(ctx, own)
		if all, err = examine(ctx, admin, wire.DoctorRequest{Entered: entered}); err != nil {
			return 0, err
		}
		say("%s now:", s.Name)
		printChecks(admin, all)
		if round == 1 {
			break
		}
	}
	if !entered {
		for _, c := range all {
			if c.Name == wire.OwnUser && c.Fix != "" {
				return 0, plain(fmt.Errorf("the user %s is there, but ssh does not let you in; look for the reason with: ssh %s", wire.User, own.Address))
			}
		}
		return verdict(all), nil
	}
	if s.Address == own.Address {
		return verdict(all), nil
	}
	if s.Name == s.Address {
		say("runs with a user of their own: --on %s", own.Address)
		return verdict(all), nil
	}
	if err := change(func(servers map[string]client.Server) {
		own.System = "linux"
		servers[s.Name] = own
	}); err != nil {
		return 0, err
	}
	say("from now on runs on %s work as the user %s", s.Name, wire.User)
	say("earlier ones stay with %s; to remove them: offlap clean --all --on %[1]s", s.Address)
	return verdict(all), nil
}

// reachable tells whether ssh lets us in, without a question to anybody.
func reachable(ctx context.Context, s client.Server) bool {
	if s.System == "darwin" {
		return false
	}
	s.Quiet = true
	l := link(s)
	defer l.Close()
	l.Patience = 0
	return l.Do(ctx, func(*wire.Session) error { return nil }) == nil
}

// mend shows the commands that bring what is missing, asks and runs them.
func mend(ctx context.Context, s client.Server, all []wire.Check, o options) (done bool, err error) {
	scripts := map[bool][]string{}
	for _, c := range all {
		if c.Fix != "" {
			scripts[c.Root] = append(scripts[c.Root], strings.Split(c.Fix, "\n")...)
		}
	}
	if len(scripts) == 0 {
		say("nothing to do on %s", s.Name)
		return false, nil
	}
	return true, carryOut(ctx, s, scripts, o)
}

// carryOut runs commands on the server, the ones under true as root, after they were shown and agreed to.
func carryOut(ctx context.Context, s client.Server, scripts map[bool][]string, o options) error {
	say("these commands will run on %s:", s.Name)
	for _, root := range []bool{true, false} {
		for _, line := range scripts[root] {
			if root {
				line = "as root: " + line
			}
			fmt.Fprintln(os.Stderr, "  "+strings.Map(harmless, line))
		}
	}
	if !o.on("yes") {
		if !client.Interactive() {
			return plain(errors.New("nothing is changed yet; to run them, repeat with --yes"))
		}
		if yes, err := confirm(ctx, "run them?"); err != nil || !yes {
			return either(err, plain(errors.New("nothing is changed")))
		}
	}
	for _, root := range []bool{true, false} {
		if len(scripts[root]) == 0 {
			continue
		}
		if err := s.Shell(ctx, "{ "+strings.Join(scripts[root], "\n} || exit 1\n{ ")+"\n} || exit 1\n", root); err != nil {
			return fmt.Errorf("a command failed (%v); see its words above", err)
		}
	}
	return nil
}

// undo takes the own user of the runs away, with all that offlap keeps for it.
func undo(ctx context.Context, s, admin, own client.Server, o options) (int, error) {
	if admin.Address == own.Address {
		return 0, plain(fmt.Errorf("the user %s of %s is no administrator; call first: offlap server add %s USER@HOST with one who is", wire.User, s.Name, s.Name))
	}
	say("this removes the user %s from %s with its runs, files and containers", wire.User, s.Name)
	if err := carryOut(ctx, admin, map[bool][]string{true: {
		"loginctl terminate-user " + wire.User + " 2>/dev/null; pkill -KILL -u " + wire.User + "; sleep 1; true",
		"if id -u " + wire.User + " >/dev/null 2>&1; then userdel --remove " + wire.User + "; fi",
		"rm -f /etc/tmpfiles.d/offlap.conf",
	}}, o); err != nil {
		return 0, err
	}
	if s.Name != s.Address && s.Admin != "" {
		if err := change(func(servers map[string]client.Server) { servers[s.Name] = admin }); err != nil {
			return 0, err
		}
	}
	say("runs on %s work as %s again", s.Name, admin.Address)
	return 0, nil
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
