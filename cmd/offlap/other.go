package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

func cmdList(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("a,all", "on=", "json").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		return 0, usagef("list takes no names")
	}
	cfg, err := client.LoadConfig()
	if err != nil {
		return 0, plain(err)
	}
	key, root := "", ""
	if !o.on("all") {
		p, err := here()
		if err != nil {
			return 0, err
		}
		key, root = p.Key(), p.Root
	}
	// Only the servers that can have something to show are asked.
	ask := map[string]client.Server{}
	if name := o.last("on"); name != "" {
		s, err := cfg.Pick(name)
		if err != nil {
			return 0, plain(err)
		}
		ask[s.Name] = s
	} else if o.on("all") {
		maps.Copy(ask, cfg.Servers)
	} else {
		for _, r := range client.Records() {
			if r.Root == root {
				s := serverOf(&r)
				s.Inside = false
				ask[r.Server] = s
			}
		}
	}
	for name, s := range maps.Clone(ask) {
		if s.System == "darwin" || s.System == "" && insideOnce(s.Name) {
			s.Inside, s.Asleep = true, true
			ask[name+" inside"] = s
		}
	}
	all, answers := []*Result{}, 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failed error
	for _, s := range ask {
		wg.Go(func() {
			l := link(s)
			defer l.Close()
			var runs []wire.Status
			err := l.Call(ctx, wire.List, wire.Empty{}, &runs)
			mu.Lock()
			defer mu.Unlock()
			if s.Inside && wire.IsKind(err, wire.KindBad) {
				return // Podman is not there or off, so nothing goes on in it
			}
			if err != nil {
				say("%v", err)
				failed = err
				known := client.Records()
				for i := len(known) - 1; i >= max(0, len(known)-50); i-- { // what the laptop itself remembers
					if r := known[i]; r.Server == s.Name && r.Inside == s.Inside && (root == "" || r.Root == root) {
						all = append(all, &Result{ID: r.ID, Server: r.Server, Project: filepath.Base(r.Root), Name: r.Name, State: "unknown", Created: r.Created})
					}
				}
			}
			for _, st := range runs {
				if key == "" || st.Spec.Project == key {
					all = append(all, newResult(s.Name, &st))
					answers++
				}
			}
		})
	}
	wg.Wait()
	sort.Slice(all, func(i, j int) bool { return all[i].Created.After(all[j].Created) })
	if o.on("json") {
		err = printJSON(all)
	} else if len(all) == 0 {
		if failed == nil {
			say("no runs")
		}
	} else {
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "RUN\tSERVER\tPROJECT\tSTATE\tTOOK\tSTARTED\tWHAT")
		for _, r := range all {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Server, r.Project, stateText(r),
				short(time.Duration(r.Seconds*float64(time.Second))), ago(r.Created), r.Name)
		}
		err = w.Flush()
	}
	if err == nil && failed != nil && answers == 0 {
		return exitConnect, nil
	}
	return 0, err
}

func stateText(r *Result) string {
	switch {
	case r.State != wire.Done:
		return r.State
	case r.Outcome == wire.Failed:
		return fmt.Sprintf("failed (%d)", *r.ExitCode)
	}
	return r.Outcome
}

func ago(t time.Time) string {
	switch d := time.Since(t); {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours())/24)
	}
}

func cmdShow(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "json").parse(args)
	if err != nil {
		return 0, err
	}
	l, id, err := find(rest, o)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	var st wire.Status
	if err := l.Call(ctx, wire.Show, wire.RunRequest{ID: id}, &st); err != nil {
		return 0, err
	}
	if o.on("json") {
		return 0, printJSON(newResult(l.Server.Name, &st))
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	row := func(name, text string) {
		if text != "" {
			fmt.Fprintf(w, "%s\t%s\n", name, text)
		}
	}
	s := st.Spec
	row("run", s.ID+" on "+l.Server.Name)
	row("what", s.Name)
	how := "on the machine itself"
	if s.InPodman() {
		how = "in Podman, " + s.Image + s.Containerfile
	}
	row("how", how)
	row("state", strings.TrimPrefix(summary(&st), s.ID+" "))
	row("waits for", strings.Join(st.Ahead, ", "))
	code := s.Commit
	if len(code) > 12 {
		code = code[:12]
	}
	if s.Branch != "" {
		code += " (" + s.Branch + ")"
	}
	if s.Changed {
		code += " with changes that were not committed"
	}
	row("code", code)
	row("started", st.Created.Local().Format("2006-01-02 15:04:05"))
	row("limits", limits(&s))
	if !st.LastOutput.IsZero() {
		row("output", size(st.LogSize)+", last line "+ago(st.LastOutput))
	}
	for _, f := range st.Results {
		row("result", fmt.Sprintf("%s (%s)", f.Path, size(f.Size)))
	}
	for _, n := range st.Notes {
		row("note", n)
	}
	return 0, w.Flush()
}

func limits(s *wire.Spec) string {
	text := "memory " + size(s.Memory)
	if s.CPUs > 0 {
		text += fmt.Sprintf(", processors %g", s.CPUs)
	}
	if s.Time > 0 {
		text += ", time " + (time.Duration(s.Time) * time.Second).String()
	}
	if s.Silence > 0 {
		text += ", silence " + (time.Duration(s.Silence) * time.Second).String()
	}
	return text
}

// A run prints megabytes; an agent that asks for the output without details gets this many lines.
const agentLines = 200

func cmdLogs(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "n,tail=", "grep=", "C,context=", "from=", "f,follow", "prepare", "all").parse(args)
	if err != nil {
		return 0, err
	}
	q := wire.LogsRequest{Grep: o.last("grep"), Follow: o.on("follow"), Prepare: o.on("prepare")}
	for name, to := range map[string]*int{"tail": &q.Tail, "context": &q.Context} {
		if n := o.last(name); n != "" {
			if *to, err = strconv.Atoi(n); err != nil || *to < 0 {
				return 0, usagef("--%s: %q is not a number of lines", name, n)
			}
		}
	}
	if n := o.last("from"); n != "" {
		if q.Offset, err = strconv.ParseInt(n, 10, 64); err != nil || q.Offset < 0 {
			return 0, usagef("--from: %q is not a number of bytes", n)
		}
	}
	if _, err := regexp.Compile(q.Grep); err != nil {
		return 0, usagef("--grep: %v", err)
	}
	if q.Grep != "" && q.Follow {
		return 0, usagef("--grep looks through the output there is, --follow waits for more: choose one")
	}
	if q.Grep != "" && o.on("from") {
		return 0, usagef("--grep looks through the whole output, --from has no place there")
	}
	limited := agent() && q.Tail == 0 && !o.on("all") && !o.on("from") && !q.Follow
	if limited {
		q.Tail = agentLines
	}
	l, id, err := find(rest, o)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	q.ID = id
	lines := &lineCounter{w: os.Stdout}
	at, err := l.Follow(ctx, q, lines)
	switch {
	case err != nil:
		return 0, err
	case o.on("from"):
		say("the next part: --from %d", at)
	case limited && lines.n >= agentLines:
		say("only the last %d lines; more with --tail N, --grep REGEXP or --all", agentLines)
	case q.Grep != "" && lines.n == 0:
		say("nothing matches")
		return 1, nil
	}
	return 0, nil
}

type lineCounter struct {
	w io.Writer
	n int
}

func (c *lineCounter) Write(p []byte) (int, error) {
	c.n += strings.Count(string(p), "\n")
	return c.w.Write(p)
}

func cmdGet(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "to=", "overwrite", "json").parse(args)
	if err != nil {
		return 0, err
	}
	l, id, err := find(rest, o)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	var st wire.Status
	if err := l.Call(ctx, wire.Show, wire.RunRequest{ID: id}, &st); err != nil {
		return 0, err
	}
	if st.State != wire.Done {
		return 0, plain(fmt.Errorf("%s is still %s; wait for it: offlap wait %s", id, st.State, id))
	}
	if len(st.Results) == 0 {
		return 0, plain(fmt.Errorf("%s has no results; name them when you start a run: --get 'dist/*'", id))
	}
	v := &view{to: o.last("to"), overwrite: o.on("overwrite")}
	v.recall(id)
	got, err := v.fetch(ctx, l, &st)
	if o.on("json") {
		if e := printJSON(got); e != nil {
			return 0, e
		}
	} else {
		for _, f := range got {
			if f.Left != "" {
				say("not written: %s, %s", f.Path, f.Left)
			} else {
				fmt.Println(v.target() + "/" + f.Path)
			}
		}
	}
	return 0, err
}

func cmdStop(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "json").parse(args)
	if err != nil {
		return 0, err
	}
	l, id, err := find(rest, o)
	if err != nil {
		return 0, err
	}
	defer l.Close()
	var st wire.Status
	if err := l.Call(ctx, wire.Stop, wire.RunRequest{ID: id}, &st); err != nil {
		return 0, err
	}
	if o.on("json") {
		return 0, printJSON(newResult(l.Server.Name, &st))
	}
	say("%s", summary(&st))
	if st.State != wire.Done {
		return exitBroken, nil
	}
	return 0, nil
}

func cmdFiles(_ context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("include=", "exclude=", "json").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		return 0, usagef("files takes no names")
	}
	p, err := here()
	if err != nil {
		return 0, err
	}
	list, err := client.List(p.Root, append(p.Include, o["include"]...), append(p.Exclude, o["exclude"]...), p.Git)
	if err != nil {
		return 0, plain(err)
	}
	if o.on("json") {
		return 0, printJSON(map[string]any{"root": p.Root, "files": list.Files, "secrets": list.Secrets})
	}
	total := int64(0)
	out := bufio.NewWriter(os.Stdout)
	for _, f := range list.Files {
		total += f.Size
		fmt.Fprintln(out, f.Path)
	}
	if err := out.Flush(); err != nil {
		return 0, err
	}
	if len(list.Secrets) > 0 {
		say("stay here, they look like secrets: %s", few(list.Secrets, 20))
	}
	say("%s, %s from %s", count(len(list.Files), "file"), size(total), p.Root)
	return 0, nil
}

func cmdServer(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("json").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) == 0 {
		rest = []string{"list"}
	}
	cfg, err := client.LoadConfig()
	if err != nil {
		return 0, plain(err)
	}
	switch what := rest[0]; {
	case what == "list" && len(rest) == 1:
		if len(cfg.Servers) == 0 {
			return 0, plain(errors.New("no server yet; add one with: offlap server add NAME user@host"))
		}
		if o.on("json") {
			return 0, printJSON(askServers(ctx, cfg))
		}
		return 0, showServers(ctx, cfg, os.Stdout)
	case what == "add" && len(rest) == 3:
		name, address := rest[1], rest[2]
		if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`).MatchString(name) || strings.HasPrefix(address, "-") {
			return 0, usagef("the name of a server has letters, digits, dots and dashes")
		}
		one := &client.Config{Servers: map[string]client.Server{name: {Name: name, Address: address}}}
		found := askServers(ctx, one)
		if found[0].Error != "" {
			say("%s", found[0].Error)
			return exitConnect, nil
		}
		found[0].System = found[0].Can.OS
		if err := change(func(all map[string]client.Server) { all[name] = found[0].Server }); err != nil {
			return 0, err
		}
		if o.on("json") {
			return 0, printJSON(found[0])
		}
		return 0, printServers(os.Stdout, found)
	case what == "remove" && len(rest) == 2:
		if _, ok := cfg.Servers[rest[1]]; !ok {
			return 0, plain(fmt.Errorf("there is no server %q", rest[1]))
		}
		if err := change(func(all map[string]client.Server) { delete(all, rest[1]) }); err != nil {
			return 0, err
		}
		say("%s is forgotten; what offlap keeps there stays, see: offlap help clean", rest[1])
		return 0, nil
	}
	return 0, usagef("unknown call")
}

// change writes the servers down anew: another offlap may have changed them since they were read.
func change(f func(map[string]client.Server)) error {
	return client.Alone(func() error {
		cfg, err := client.LoadConfig()
		if err != nil {
			return err
		}
		f(cfg.Servers)
		return cfg.Save()
	})
}

type serverAnswer struct {
	client.Server
	Error string           `json:"error,omitempty"`
	Can   *wire.ServerInfo `json:"can,omitempty"`
	// The virtual machine of Podman on a Mac, where its containers run.
	Machine *wire.ServerInfo `json:"machine,omitempty"`
}

func askServers(ctx context.Context, cfg *client.Config) []serverAnswer {
	names := cfg.Names()
	all := make([]serverAnswer, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			all[i].Server = cfg.Servers[n]
			l := link(cfg.Servers[n])
			defer l.Close()
			l.Patience = 30 * time.Second
			var info wire.ServerInfo
			if err := l.Call(ctx, wire.Info, wire.Empty{}, &info); err != nil {
				all[i].Error = err.Error()
				return
			}
			all[i].Can = &info
			if info.OS == "darwin" && info.Podman != "" {
				in := all[i].Server
				in.Inside, in.Asleep = true, true
				l := link(in)
				defer l.Close()
				var machine wire.ServerInfo
				if l.Call(ctx, wire.Info, wire.Empty{}, &machine) == nil {
					all[i].Machine = &machine
				}
			}
		})
	}
	wg.Wait()
	return all
}

func showServers(ctx context.Context, cfg *client.Config, w io.Writer) error {
	return printServers(w, askServers(ctx, cfg))
}

func printServers(out io.Writer, all []serverAnswer) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for i, s := range all {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s\t%s\n", s.Name, s.Address)
		if s.Error != "" {
			fmt.Fprintf(w, "\t%s\n", strings.ReplaceAll(s.Error, "\n", "; "))
			continue
		}
		c := s.Can
		arch := c.Arch
		if len(c.Emulates) > 0 {
			arch += " (images also slowly: " + strings.Join(c.Emulates, ", ") + ")"
		}
		fmt.Fprintf(w, "  system\t%s, %s\n", c.System, arch)
		fmt.Fprintf(w, "  processors\t%d, %s\n", c.CPUs, c.CPU)
		fmt.Fprintf(w, "  memory\t%s, free %s\n", size(c.Memory), size(c.Free))
		fmt.Fprintf(w, "  disk\tfree %s, offlap uses %s\n", size(c.Disk), size(c.UsedBytes))
		podman := or(c.Podman, "no")
		if m := s.Machine; m != nil {
			podman += fmt.Sprintf(", its virtual machine has %d processors, %s of memory and %s of disk", m.CPUs, size(m.Memory), size(m.Disk))
			c.Active = append(c.Active, m.Active...)
		}
		fmt.Fprintf(w, "  Podman\t%s\n", podman)
		fmt.Fprintf(w, "  internet\t%s\n", yes(c.Internet))
		fmt.Fprintf(w, "  tools\t%s\n", or(strings.Join(c.Tools, ", "), "none of the usual"))
		fmt.Fprintf(w, "  sudo\t%s\n", map[bool]string{true: "without a password", false: "no, or with a password"}[c.Sudo])
		var runs []string
		for _, st := range c.Active {
			runs = append(runs, fmt.Sprintf("%s %s: %s (%s, up to %s)", st.Spec.ID, st.Spec.ProjectName, st.Spec.Name, st.State, size(st.Spec.Memory)))
		}
		fmt.Fprintf(w, "  runs now\t%s\n", or(strings.Join(runs, "; "), "none"))
	}
	return w.Flush()
}

func or(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func cmdClean(ctx context.Context, args []string) (int, error) {
	rest, o, err := parseFlags("on=", "all", "dry-run", "y,yes", "json").parse(args)
	if err != nil {
		return 0, err
	}
	if len(rest) > 0 {
		return 0, usagef("clean takes no names")
	}
	q := wire.CleanRequest{All: o.on("all"), DryRun: true}
	if !q.All {
		p, err := here()
		if err != nil {
			return 0, err
		}
		q.Project = p.Key()
	}
	s, err := pick(o.last("on"))
	if err != nil {
		return 0, err
	}
	// First what is in the virtual machine of a Mac: it needs the Mac.
	links := []*client.Link{link(s)}
	if in := s; s.System == "darwin" || insideOnce(s.Name) {
		in.Inside, in.Asleep = true, true
		links = []*client.Link{link(in), links[0]}
	}
	ask := func(q wire.CleanRequest) (all wire.CleanReply, err error) {
		for _, l := range links {
			var reply wire.CleanReply
			err := l.Call(ctx, wire.Clean, q, &reply)
			if l.Server.Inside && wire.IsKind(err, wire.KindBad) {
				continue // Podman is not there or off
			}
			if err != nil {
				return all, err
			}
			all.Bytes += reply.Bytes
			all.What = append(all.What, reply.What...)
		}
		return all, nil
	}
	defer func() {
		for _, l := range links {
			l.Close()
		}
	}()
	reply, err := ask(q)
	if err != nil {
		return 0, err
	}
	show := func() error {
		if o.on("json") {
			return printJSON(reply)
		}
		for _, w := range reply.What {
			fmt.Println(w)
		}
		return nil
	}
	if o.on("dry-run") || len(reply.What) == 0 {
		if len(reply.What) == 0 {
			say("nothing to remove from %s", s.Name)
		}
		return 0, show()
	}
	if !o.on("yes") {
		show()
		if !client.Interactive() {
			return 0, plain(errors.New("nothing is removed yet; to remove it, repeat with --yes"))
		}
		if yes, err := confirm(ctx, "remove this from "+s.Name+"?"); err != nil || !yes {
			return 0, either(err, plain(errors.New("nothing is removed")))
		}
	}
	q.DryRun = false
	if reply, err = ask(q); err != nil {
		return 0, err
	}
	if o.on("json") {
		return 0, printJSON(reply)
	}
	say("removed from %s: %s, %s", s.Name, count(len(reply.What), "item"), size(reply.Bytes))
	return 0, nil
}

// insideOnce tells whether a run of this laptop was in the virtual machine of that server.
func insideOnce(server string) bool {
	return slices.ContainsFunc(client.Records(), func(r client.Record) bool { return r.Server == server && r.Inside })
}
