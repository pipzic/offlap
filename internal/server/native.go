package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pipzic/offlap/internal/files"
)

// native runs the command on the machine itself, with the tools the user has there.
type native struct {
	*supervisor
	beside   *podman // holds the services
	inMemory bool    // the temporary files
}

func (n *native) tmp() string {
	if n.inMemory {
		return memoryDir(n.id)
	}
	return n.home.run(n.id, "tmp")
}

// memoryDir is a place for the temporary files of a run in memory. It is outside of the home, so
// bury removes it when the supervisor of the run could not.
func memoryDir(id string) string { return "/dev/shm/offlap-" + id }

// tmpfs does for a run outside a container what an ordinary user can: only the temporary files are
// in memory.
func (n *native) tmpfs() {
	for _, dir := range n.st.Spec.Tmpfs {
		switch {
		case filepath.Clean(dir) != "/tmp":
			n.note("tmpfs: %s needs a container; on the machine itself only /tmp can be in memory, as $TMPDIR", dir)
		case !n.inMemory:
			err := os.Mkdir(memoryDir(n.id), 0o700)
			if n.inMemory = err == nil; err != nil {
				n.note("tmpfs: $TMPDIR stays on the disk of the server: %v", err)
			}
		}
	}
}

func (n *native) job(argv []string) job {
	os.MkdirAll(n.tmp(), 0o700)
	env := append([]string{}, n.login...)
	env = append(env, "TMPDIR="+n.tmp())
	for k, v := range n.variables() {
		env = append(env, k+"="+v)
	}
	return job{argv: argv, env: env, dir: filepath.Join(n.slot.files(), n.st.Spec.Dir), memory: n.st.Spec.Memory}
}

func (n *native) prepare(ctx context.Context) (int, error) {
	spec := &n.st.Spec
	n.tmpfs()
	for i, name := range spec.Tunnels {
		n.places[name] = fmt.Sprintf("127.0.0.1:%d", n.tunnels.ports[i])
	}
	if len(spec.Services) > 0 {
		n.beside = &podman{supervisor: n.supervisor}
		if err := n.beside.start(ctx, false); err != nil {
			return 0, err
		}
	}
	if spec.Prepare == "" {
		return 0, nil
	}
	mark, err := n.mark(n.inputs(), "native", spec.Prepare)
	if err != nil {
		return 0, err
	}
	if n.slot.state.Prepared == mark {
		return 0, nil
	}
	if err := n.remake(); err != nil {
		return 0, err
	}
	n.making()
	j := n.job([]string{"sh", "-c", spec.Prepare})
	j.dir = n.slot.files()
	j.log, j.unit, j.cpus = n.home.run(n.id, "prepare.log"), "offlap-"+n.id+"-prepare.scope", spec.CPUs
	code, err := n.do(ctx, j)
	if err == nil && code == 0 {
		err = n.made(mark)
	}
	return code, err
}

func (n *native) command(argv []string) job {
	if n.st.Spec.Shell {
		self, _ := os.Executable()
		return n.job([]string{self, "hold", n.home.run(n.id, "shell")})
	}
	argv, err := n.script(argv, "")
	if err != nil {
		argv = []string{"false"}
		n.note("%v", err)
	}
	return n.job(argv)
}

func (n *native) files() (string, error) { return n.slot.files(), nil }
func (n *native) close() {
	if n.beside != nil {
		n.beside.stop()
	}
	files.Remove(n.tmp())
}
