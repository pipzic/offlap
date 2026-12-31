// Package wire is what offlap and its helper on the server say to each other: requests in JSON,
// files and output as plain bytes, each in its own stream of one SSH connection.
package wire

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// What the first line from the server can be. Anything before it (a greeting of a shell) is skipped.
const (
	Magic = "OFFLAP1"       // and the system: the helper is here
	Need  = "OFFLAP-NEED"   // and what the system is: send the helper
	No    = "OFFLAP-CANNOT" // and the reason in words
)

// Requests of offlap.
const (
	Info    = "info"    // -> ServerInfo
	Have    = "have"    // HaveRequest -> HaveReply
	Missing = "missing" // files.Manifest -> []Want
	Put     = "put"     // BlobHead + bytes, repeated -> Empty
	Start   = "start"   // StartRequest -> Status
	List    = "list"    // Empty -> []Status
	Show    = "show"    // RunRequest -> Status
	Watch   = "watch"   // RunRequest -> Status, repeated until the run is done
	Logs    = "logs"    // LogsRequest -> bytes
	Stop    = "stop"    // RunRequest -> Status
	Get     = "get"     // GetRequest -> bytes
	Clean   = "clean"   // CleanRequest -> CleanReply
	Doctor  = "doctor"  // DoctorRequest -> []Check
	Tunnel  = "tunnel"  // RunRequest -> bool, then a byte with the number of the tunnel, then plain bytes
)

type Empty struct{}

type Request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// Kinds of errors that offlap treats differently.
const (
	KindBusy     = "busy"      // the server has no room and the caller does not want to wait
	KindNotFound = "not-found" // no such run
	KindBad      = "bad"       // the request cannot work: wrong limits, no Podman
	KindChanged  = "changed"   // a file is not what the list said, it changed on the way
)

type Error struct {
	Kind string `json:"kind,omitempty"`
	Text string `json:"text"`
}

func (e *Error) Error() string { return e.Text }

func Errorf(kind, format string, a ...any) *Error {
	return &Error{Kind: kind, Text: fmt.Sprintf(format, a...)}
}

// IsKind tells whether err came from the other side with this kind.
func IsKind(err error, kind string) bool {
	var e *Error
	return errors.As(err, &e) && e.Kind == kind
}

type Reply struct {
	Error  *Error          `json:"error,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

type HaveRequest struct {
	Manifest string `json:"manifest"`       // hash of the list of files
	Data     bool   `json:"data,omitempty"` // from outside the project
}

type HaveReply struct {
	Have bool `json:"have"` // the list and every file of it are on the server
}

// Want is a file the server lacks. Offset is how much of it arrived before a break.
type Want struct {
	Hash   string `json:"h"`
	Offset int64  `json:"o,omitempty"`
}

// BlobHead goes before the bytes of a file. An empty Hash ends the list.
type BlobHead struct {
	Hash   string `json:"h,omitempty"`
	Offset int64  `json:"o,omitempty"`
	Size   int64  `json:"n,omitempty"` // bytes that follow
}

type StartRequest struct {
	Spec Spec `json:"spec"`
	// Values of secret variables. They are never written to disk on the server.
	Secrets map[string]string `json:"secrets,omitempty"`
	NoWait  bool              `json:"no_wait,omitempty"`
}

type RunRequest struct {
	ID string `json:"id"`
}

type LogsRequest struct {
	ID      string `json:"id"`
	Prepare bool   `json:"prepare,omitempty"` // the output of the preparation, not of the command
	Offset  int64  `json:"offset,omitempty"`
	Follow  bool   `json:"follow,omitempty"`
	Tail    int    `json:"tail,omitempty"`    // only the last lines
	Grep    string `json:"grep,omitempty"`    // only lines that match
	Context int    `json:"context,omitempty"` // lines around a match
}

// LogsReply goes before the output.
type LogsReply struct {
	At int64 `json:"at"` // where in the file it begins
}

type GetRequest struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitempty"`
}

type CleanRequest struct {
	Project string `json:"project,omitempty"` // only this project
	All     bool   `json:"all,omitempty"`     // everything offlap has on the server, the helper too
	DryRun  bool   `json:"dry_run,omitempty"`
}

type CleanReply struct {
	Bytes int64    `json:"bytes"`
	What  []string `json:"what"`
}

// File is one entry of a project or of the results of a run.
type File struct {
	Path string `json:"p"`
	Mode uint32 `json:"m,omitempty"` // permission bits
	Size int64  `json:"s,omitempty"`
	Time int64  `json:"t,omitempty"` // modification time, ns
	Hash string `json:"h,omitempty"` // SHA-256; empty for a link
	Link string `json:"l,omitempty"` // target of a symbolic link
}

// Spec is everything the server needs to know about a run.
type Spec struct {
	ID          string `json:"id"`
	Name        string `json:"name"` // the task or the start of the command
	Project     string `json:"project"`
	ProjectName string `json:"project_name"`

	// Which code it is: the commit and a mark of changes that are not committed.
	Commit   string `json:"commit,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Changed  bool   `json:"changed,omitempty"`
	Manifest string `json:"manifest"`

	Argv   []string          `json:"argv"`
	Script string            `json:"script,omitempty"` // text of a script; Argv are its arguments then
	Shell  bool              `json:"shell,omitempty"`  // no command: a person comes in with a terminal
	Dir    string            `json:"dir,omitempty"`    // directory inside the project
	Env    map[string]string `json:"env,omitempty"`
	// Names of secret variables, for the record.
	SecretNames []string `json:"secret_names,omitempty"`

	Image         string            `json:"image,omitempty"`         // run in this image with Podman
	Containerfile string            `json:"containerfile,omitempty"` // or build the image from this file
	BuildArgs     map[string]string `json:"build_args,omitempty"`
	Platform      string            `json:"platform,omitempty"`
	User          string            `json:"user,omitempty"`   // in the container, when not the one of the image
	Podman        []string          `json:"podman,omitempty"` // more options of `podman run`

	Prepare       string   `json:"prepare,omitempty"`        // shell command that makes the environment
	PrepareInputs []string `json:"prepare_inputs,omitempty"` // files it depends on
	Keep          []string `json:"keep,omitempty"`           // paths that stay for the next run
	Cache         []string `json:"cache,omitempty"`          // directories inside the container
	Tmpfs         []string `json:"tmpfs,omitempty"`          // directories inside the container that are in memory
	Get           []string `json:"get,omitempty"`            // results to bring back
	Fresh         bool     `json:"fresh,omitempty"`          // nothing from earlier runs

	Git      bool      `json:"git,omitempty"`     // the history is among the files
	Tunnels  []string  `json:"tunnels,omitempty"` // names of addresses that only the laptop knows
	Services []Service `json:"services,omitempty"`
	Data     []Data    `json:"data,omitempty"`

	Memory  int64   `json:"memory,omitempty"` // bytes
	CPUs    float64 `json:"cpus,omitempty"`
	Time    int64   `json:"time,omitempty"`    // seconds
	Silence int64   `json:"silence,omitempty"` // seconds without output
}

// Service is a program the tests talk to, like a database. It lives as long as the run. The command
// finds its address in the variable with its name.
type Service struct {
	Name    string            `json:"name"`
	Image   string            `json:"image"`
	Port    int               `json:"port"`
	Env     map[string]string `json:"env,omitempty"`
	Command []string          `json:"command,omitempty"`
	Ready   string            `json:"ready,omitempty"` // shell command inside it that passes when it is ready
	Tmpfs   []string          `json:"tmpfs,omitempty"` // directories in memory
	Memory  int64             `json:"memory"`
	Podman  []string          `json:"podman,omitempty"` // more options of `podman run`
}

// Data is a directory or a file from outside the project. The command finds its place in the
// variable with its name.
type Data struct {
	Name     string `json:"name"`
	Manifest string `json:"manifest"`
	File     string `json:"file,omitempty"` // when it is one file
}

// Need is the memory of the run with its services.
func (s *Spec) Need() int64 {
	sum := s.Memory
	for _, sv := range s.Services {
		sum += sv.Memory
	}
	return sum
}

// InPodman tells how the run is executed.
func (s *Spec) InPodman() bool { return s.Image != "" || s.Containerfile != "" }

// States of a run.
const (
	Queued    = "queued"
	Preparing = "preparing"
	Running   = "running"
	Done      = "done"
)

// Outcomes of a run that is done.
const (
	OK            = "ok"             // the command returned 0
	Failed        = "failed"         // the command returned another code
	PrepareFailed = "prepare-failed" // the environment was not made, the command did not start
	OutOfMemory   = "memory"         // over the memory limit
	OutOfTime     = "time"           // over the time limit
	Silent        = "silence"        // no output for too long
	OutOfDisk     = "disk"           // no space left on the server
	Stopped       = "stopped"        // by request
	Lost          = "lost"           // the server was restarted or the supervisor was killed
	Broken        = "error"          // offlap itself failed
)

type Status struct {
	Spec     Spec      `json:"spec"`
	State    string    `json:"state"`
	Outcome  string    `json:"outcome,omitempty"`
	Code     *int      `json:"code,omitempty"` // of the command
	Message  string    `json:"message,omitempty"`
	Notes    []string  `json:"notes,omitempty"` // what the caller should know though the run went on
	Created  time.Time `json:"created"`
	Making   bool      `json:"making,omitempty"`  // the preparation had something to do, it was not ready from earlier
	Prepared time.Time `json:"prepared,omitzero"` // the preparation started
	Started  time.Time `json:"started,omitzero"`  // the command started
	Finished time.Time `json:"finished,omitzero"`

	Ahead []string `json:"ahead,omitempty"` // runs it waits for
	Why   string   `json:"why,omitempty"`   // and why

	Memory     int64     `json:"memory,omitempty"`
	PeakMemory int64     `json:"peak_memory,omitempty"`
	PeakFiles  int64     `json:"peak_files,omitempty"` // the part of it that was files in memory
	LogSize    int64     `json:"log_size"`
	LastOutput time.Time `json:"last_output,omitzero"`
	Results    []File    `json:"results,omitempty"`
}

// ServerInfo is what a server can do.
type ServerInfo struct {
	OS        string   `json:"os"`   // linux, darwin
	Arch      string   `json:"arch"` // amd64, arm64
	System    string   `json:"system"`
	CPUs      int      `json:"cpus"`
	CPU       string   `json:"cpu,omitempty"`
	Memory    int64    `json:"memory"`
	Free      int64    `json:"memory_free"`
	Disk      int64    `json:"disk_free"`
	Podman    string   `json:"podman,omitempty"`   // version
	Emulates  []string `json:"emulates,omitempty"` // architectures of images it can run slowly
	Internet  bool     `json:"internet"`
	Tools     []string `json:"tools"`
	Sudo      bool     `json:"sudo"`   // without a password
	Limits    string   `json:"limits"` // how memory is limited: system or watch
	Active    []Status `json:"active,omitempty"`
	UsedBytes int64    `json:"used"` // what offlap keeps there
}

// Check is one thing a run may need. Fix is the command that brings it, empty when only a person
// can; Root tells that the command needs an administrator.
// User is the user of the server that offlap makes for the runs, with a group of the same name.
const User = "offlap"

// UserMark is the comment of that user, to tell it from one that somebody else made.
const UserMark = "runs of offlap"

// OwnUser is the name of the check that tells whether there is one.
const OwnUser = "own user"

// DoctorRequest: Entered means that the caller can already log in as User.
type DoctorRequest struct {
	Entered bool `json:"entered,omitempty"`
}

type Check struct {
	Name     string `json:"name"`
	OK       bool   `json:"ok"`
	Optional bool   `json:"optional,omitempty"` // runs work without it, with less comfort
	Text     string `json:"text"`
	Fix      string `json:"fix,omitempty"` // commands, one on a line
	Root     bool   `json:"root,omitempty"`
}
