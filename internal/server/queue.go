package server

import (
	"fmt"
	"syscall"

	"github.com/pipzic/offlap/internal/wire"
)

// room is how much memory all runs together may have. The rest is for the system.
func room() int64 {
	total := totalMemory()
	return total - max(total/10, 512<<20)
}

// fit completes the limits of a run and refuses what the server can never give.
func fit(spec *wire.Spec) error {
	if spec.Memory == 0 {
		spec.Memory = room() / 2 // two such runs fit together
	}
	for i := range spec.Services {
		if spec.Services[i].Memory == 0 {
			spec.Services[i].Memory = 512 << 20
		}
	}
	if all := room(); spec.Need() > all {
		return wire.Errorf(wire.KindBad, "the run asks for %s of memory, this server can give %s", size(spec.Need()), size(all))
	}
	return nil
}

func size(n int64) string {
	if n < 10<<30 { // exact enough to see what does not fit
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

// turn tells which runs the given one has to wait for: all that came earlier and still wait, or
// the working ones when their memory leaves no place. Call it with the queue locked.
func turn(active []wire.Status, me *wire.Status) (ahead []string, why string) {
	used := int64(0)
	var working []string
	for _, st := range active {
		switch {
		case st.Spec.ID == me.Spec.ID:
		case st.State != wire.Queued:
			used += st.Spec.Need()
			working = append(working, st.Spec.ID)
		case st.Created.Before(me.Created) || st.Created.Equal(me.Created) && st.Spec.ID < me.Spec.ID:
			ahead = append(ahead, st.Spec.ID)
		}
	}
	if len(ahead) > 0 {
		why = "runs start in the order they came"
	}
	if need, left := me.Spec.Need(), room()-used; need > left {
		ahead = append(working, ahead...)
		what := "its limit is"
		if len(me.Spec.Services) > 0 {
			what = "its limit with those of its services is"
		}
		why = fmt.Sprintf("%s %s of memory, the limits of the others leave %s", what, size(need), size(max(left, 0)))
	}
	return ahead, why
}

func (h Home) locked(f func() error) error {
	l, err := lock(h.path("queue.lock"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer l.Close()
	return f()
}
