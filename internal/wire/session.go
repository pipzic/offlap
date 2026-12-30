package wire

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
)

const (
	beat = 5 * time.Second
	// Dead is how long the other side may be silent. Both sides send a beat, so a slow upload that
	// fills one direction does not look like a broken connection.
	Dead = 20 * time.Second
)

// ErrLost means the connection is gone. The request can be sent again on a new one.
var ErrLost = errors.New("connection lost")

type Session struct {
	System string // of the server, as the client learned it

	mux  *yamux.Session
	conn io.ReadWriteCloser
	last atomic.Int64
}

type counted struct {
	io.ReadWriteCloser
	last *atomic.Int64
}

func (c counted) Read(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func NewSession(conn io.ReadWriteCloser, client bool) (*Session, error) {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false // replaced by the beat below
	cfg.ConnectionWriteTimeout = 5 * time.Minute
	cfg.StreamOpenTimeout = 0
	cfg.StreamCloseTimeout = time.Minute
	cfg.MaxStreamWindowSize = 1 << 20
	cfg.LogOutput = io.Discard

	s := &Session{conn: conn}
	s.last.Store(time.Now().UnixNano())
	start := yamux.Server
	if client {
		start = yamux.Client
	}
	mux, err := start(counted{conn, &s.last}, cfg)
	if err != nil {
		return nil, err
	}
	s.mux = mux
	go s.watch()
	return s, nil
}

func (s *Session) watch() {
	tick := time.NewTicker(beat)
	defer tick.Stop()
	for {
		select {
		case <-s.mux.CloseChan():
			return
		case <-tick.C:
			if time.Since(time.Unix(0, s.last.Load())) > Dead {
				s.Close()
				return
			}
			go s.mux.Ping()
		}
	}
}

func (s *Session) Close() error {
	s.conn.Close()
	return s.mux.Close()
}

func (s *Session) Done() <-chan struct{} { return s.mux.CloseChan() }

func (s *Session) Accept() (*Stream, error) {
	st, err := s.mux.AcceptStream()
	if err != nil {
		return nil, err
	}
	return newStream(s, st), nil
}

// Open starts a request. The caller closes the stream.
func (s *Session) Open(method string, params any) (*Stream, error) {
	st, err := s.mux.OpenStream()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLost, err)
	}
	stream := newStream(s, st)
	raw, err := json.Marshal(params)
	if err != nil {
		stream.Close()
		return nil, err
	}
	if err := stream.Send(Request{Method: method, Params: raw}); err != nil {
		stream.Close()
		return nil, err
	}
	return stream, nil
}

// Call sends a request and reads its only answer into result, which may be nil.
func (s *Session) Call(method string, params, result any) error {
	st, err := s.Open(method, params)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Result(result)
}

// Stream is one request with its answer.
type Stream struct {
	of *Session
	st *yamux.Stream
	r  *bufio.Reader
	w  *bufio.Writer
}

func newStream(s *Session, st *yamux.Stream) *Stream {
	return &Stream{s, st, bufio.NewReaderSize(st, 64<<10), bufio.NewWriterSize(st, 64<<10)}
}

func (s *Stream) Close() error { return s.st.Close() }

func lost(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrLost, err)
}

// Read reads plain bytes. The end of a stream is io.EOF only when the other side closed it.
func (s *Stream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	// yamux ends the streams of a broken connection with a plain io.EOF.
	if err != nil && (err != io.EOF || s.of.mux.IsClosed()) {
		err = lost(err)
	}
	return n, err
}

// Write buffers plain bytes until Flush.
func (s *Stream) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	return n, lost(err)
}

func (s *Stream) Flush() error { return lost(s.w.Flush()) }

// Put writes a value and leaves it in the buffer.
func (s *Stream) Put(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.Write(append(b, '\n'))
	return err
}

func (s *Stream) Send(v any) error {
	if err := s.Put(v); err != nil {
		return err
	}
	return s.Flush()
}

func (s *Stream) Recv(v any) error {
	line, err := s.r.ReadBytes('\n')
	if err != nil {
		return lost(err)
	}
	return json.Unmarshal(line, v)
}

// Result reads a Reply.
func (s *Stream) Result(v any) error {
	var r Reply
	if err := s.Recv(&r); err != nil {
		return err
	}
	if r.Error != nil {
		return r.Error
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal(r.Result, v)
}

// Answer sends a Reply: the error when there is one, else the result.
func (s *Stream) Answer(v any, err error) error {
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			e = &Error{Text: err.Error()}
		}
		return s.Send(Reply{Error: e})
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Send(Reply{Result: raw})
}

// Join copies both ways between the stream and a connection until both sides are done.
func (s *Stream) Join(c net.Conn) {
	done := make(chan struct{})
	go func() {
		io.Copy(c, s)
		if h, ok := c.(interface{ CloseWrite() error }); ok {
			h.CloseWrite()
		}
		close(done)
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			if _, e := s.Write(buf[:n]); e != nil || s.Flush() != nil {
				break
			}
		}
		if err != nil {
			break
		}
	}
	s.Close()
	<-done
	c.Close()
}
