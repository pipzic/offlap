package main

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/pipzic/offlap/internal/client"
)

func TestParseRun(t *testing.T) {
	isTask := func(s string) bool { return s == "test" }
	for in, want := range map[string]string{
		"pytest -q":                     "|pytest,-q|",
		"-- pytest -q":                  "|pytest,-q|",
		"--on box pytest --on x":        "|pytest,--on,x|on=box",
		"test":                          "test||",
		"-- test":                       "|test|",
		"test --memory 1G -- -k x":      "test|-k,x|memory=1G",
		"--memory=1G test a b":          "test|a,b|memory=1G",
		"-d --env A=1 --env=B=2 -- x":   "|x|detach=yes env=A=1,B=2",
		"--script test.sh -- one --two": "|one,--two|script=test.sh",
		"--script test.sh test":         "|test|script=test.sh",
		"--nope x":                      "error",
		"test --nope":                   "error",
		"--short=1 x":                   "error",
		"--memory":                      "error",
	} {
		o, task, rest, err := parseRun(strings.Fields(in), isTask)
		var flags []string
		for _, name := range []string{"detach", "env", "memory", "on", "script"} {
			if o.on(name) {
				flags = append(flags, name+"="+strings.Join(o[name], ","))
			}
		}
		got := fmt.Sprintf("%s|%s|%s", task, strings.Join(rest, ","), strings.Join(flags, " "))
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestTidy(t *testing.T) {
	got := tidy("\x1b[31mred\x1b[0m\r\n 10%\r 50%\r100%\nlast")
	if strings.Join(got, "|") != "red|100%|last" {
		t.Errorf("%q", got)
	}
}

// Every setting of the project file is in its help.
func TestHelpFile(t *testing.T) {
	for _, of := range []any{client.Settings{}, client.Service{}} {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(of)) {
			name := f.Tag.Get("toml")
			if !regexp.MustCompile(`\b` + name + `( *=|\])`).MatchString(help["file"]) {
				t.Errorf("no word about %q", name)
			}
		}
	}
}
