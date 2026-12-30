package main

import (
	"fmt"
	"strings"
)

// flags describes the flags of a command: a name with "=" takes a value, "s,short" are two names.
type flags map[string]string

func parseFlags(spec ...string) flags {
	f := flags{}
	for _, s := range spec {
		value := strings.HasSuffix(s, "=")
		names := strings.Split(strings.TrimSuffix(s, "="), ",")
		main := names[len(names)-1]
		if value {
			main += "="
		}
		for _, n := range names {
			f[n] = main
		}
	}
	return f
}

// options are the values the caller gave, in order.
type options map[string][]string

func (o options) on(name string) bool { return len(o[name]) > 0 }

func (o options) last(name string) string {
	if v := o[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

// take reads one flag from the start of args and returns the rest.
func (f flags) take(args []string, o options) ([]string, error) {
	arg := args[0]
	name, value, joined := strings.Cut(strings.TrimLeft(arg, "-"), "=")
	main, ok := f[name]
	if !ok {
		return nil, usagef("unknown flag %s", arg)
	}
	key, takes := strings.CutSuffix(main, "=")
	switch {
	case !takes && joined:
		return nil, usagef("flag --%s takes no value", key)
	case !takes:
		asJSON = asJSON || key == "json"
		o[key] = append(o[key], "yes")
		return args[1:], nil
	case joined:
		o[key] = append(o[key], value)
		return args[1:], nil
	case len(args) < 2:
		return nil, usagef("flag --%s needs a value", key)
	}
	o[key] = append(o[key], args[1])
	return args[2:], nil
}

func isFlag(s string) bool { return len(s) > 1 && s[0] == '-' }

// parse reads flags and plain arguments in any order.
func (f flags) parse(args []string) (rest []string, o options, err error) {
	o = options{}
	for len(args) > 0 {
		if !isFlag(args[0]) {
			rest = append(rest, args[0])
			args = args[1:]
			continue
		}
		if args, err = f.take(args, o); err != nil {
			return nil, nil, err
		}
	}
	return rest, o, nil
}

// usageError is a call that offlap does not understand.
type usageError struct{ text string }

func (e *usageError) Error() string { return e.text }

func usagef(format string, a ...any) error { return &usageError{fmt.Sprintf(format, a...)} }
