// offlap runs tests and builds of a project on another machine over SSH.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"unicode"

	"github.com/pipzic/offlap/internal/client"
	"github.com/pipzic/offlap/internal/wire"
)

// Exit codes of offlap itself. The code of the command is passed on as it is; the field `outcome`
// of the JSON answer tells the two apart.
const (
	exitUsage   = 119 // wrong call or project file, nothing was started
	exitConnect = 120 // no connection; a run that was started goes on
	exitWaiting = 121 // the time to wait is over, the run goes on
	exitPrepare = 122 // the environment was not made, the command did not start
	exitEnded   = 123 // the run was ended: memory, time, silence, disk, by request, restart
	exitBusy    = 124 // the server is busy and --no-wait was given
	exitBroken  = 125 // offlap itself failed
	exitBreak   = 130 // Ctrl-C before there was a run
)

// version is set by scripts/build.sh.
var version = ""

func versionText() string {
	if version != "" {
		return version
	}
	if b, ok := debug.ReadBuildInfo(); ok && b.Main.Version != "" {
		return b.Main.Version
	}
	return "dev"
}

func say(format string, a ...any) {
	fmt.Fprintln(os.Stderr, "offlap: "+strings.Map(harmless, fmt.Sprintf(format, a...)))
}

// harmless takes away what could redraw the screen: names and messages come from other places.
func harmless(r rune) rune {
	if unicode.IsPrint(r) || r == '\n' || r == '\t' {
		return r
	}
	return '?'
}

func main() {
	stops := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // as under nohup
		stops = append(stops, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), stops...)
	defer stop()
	args := os.Args[1:]
	if len(args) == 0 {
		fmt.Print(helpText(""))
		return
	}
	name := args[0]
	if name == "--version" || name == "-V" {
		name = "version"
	}
	if name == "-h" || name == "--help" || name == "help" {
		about := ""
		if len(args) > 1 {
			about = args[1]
		}
		if about == "offlap.toml" {
			about = "file"
		}
		if _, ok := help[about]; !ok {
			say("there is no help about %q; see: offlap help", about)
			os.Exit(exitUsage)
		}
		fmt.Print(helpText(about))
		return
	}
	cmd, ok := commands[name]
	if !ok {
		say("there is no command %q; see: offlap help", name)
		os.Exit(exitUsage)
	}
	for _, a := range args[1:] {
		if a == "--" || name == "run" && !isFlag(a) {
			break
		}
		if a == "-h" || a == "--help" {
			fmt.Print(helpText(name))
			return
		}
	}
	code, err := cmd(ctx, args[1:])
	if err != nil {
		code = report(name, err)
	}
	os.Exit(code)
}

// What the answer of --json needs when there is no result to show.
var (
	asJSON   bool   // --json was given
	answered bool   // the answer is printed
	current  string // the run it is about
)

// report prints an error and finds its exit code.
func report(name string, err error) int {
	code, outcome, text := judge(name, err)
	say("%s", text)
	if asJSON && !answered {
		printJSON(struct {
			ID      string `json:"id,omitempty"`
			Outcome string `json:"outcome"`
			Message string `json:"message"`
		}{current, outcome, text})
	}
	return code
}

func judge(name string, err error) (code int, outcome, text string) {
	var usage *usageError
	switch {
	case errors.As(err, &usage):
		return exitUsage, "wrong-call", fmt.Sprintf("%v; see: offlap help %s", err, name)
	case errors.Is(err, context.Canceled):
		return exitBreak, "interrupted", "interrupted"
	case errors.Is(err, client.ErrConnect), errors.Is(err, wire.ErrLost):
		text = err.Error()
		if (name == "run" || name == "shell") && current == "" { // else `offlap wait` would show an older run
			text += "; nothing was started"
		}
		return exitConnect, "no-connection", text
	case wire.IsKind(err, wire.KindBusy):
		return exitBusy, "busy", err.Error()
	case wire.IsKind(err, wire.KindBad), wire.IsKind(err, wire.KindNotFound), errors.Is(err, errPlain):
		return exitUsage, "wrong-call", err.Error()
	}
	return exitBroken, wire.Broken, err.Error()
}

// errPlain marks errors of the caller that need no hint about the help.
var errPlain = errors.New("")

type plainError struct{ error }

func (plainError) Is(target error) bool { return target == errPlain }
func (e plainError) Unwrap() error      { return e.error }

func plain(err error) error {
	if err == nil {
		return nil
	}
	return plainError{err}
}

var commands map[string]func(context.Context, []string) (int, error)

func init() {
	commands = map[string]func(context.Context, []string) (int, error){
		"run": cmdRun, "wait": cmdWait, "list": cmdList, "show": cmdShow, "logs": cmdLogs, "get": cmdGet, "stop": cmdStop,
		"files": cmdFiles, "server": cmdServer, "clean": cmdClean, "doctor": cmdDoctor, "allow": cmdAllow, "shell": cmdShell, "exec": cmdExec, "init": cmdInit, "setup": cmdSetup,
		"version": func(context.Context, []string) (int, error) { fmt.Println("offlap", versionText()); return 0, nil },
	}
	for alias, name := range map[string]string{"ls": "list", "log": "logs", "servers": "server", "status": "show"} {
		commands[alias] = commands[name]
	}
}

func helpText(name string) string {
	if text, ok := help[name]; ok {
		return strings.TrimLeft(text, "\n")
	}
	return strings.TrimLeft(help[""], "\n")
}
