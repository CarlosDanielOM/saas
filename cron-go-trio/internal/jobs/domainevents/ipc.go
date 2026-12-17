package domainevents

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"

	"dimacron/internal/domain"
)

type childIPC struct {
	conn    net.Conn
	enc     *json.Encoder
	closing atomic.Bool
	done    chan struct{}
}

func connectChild(wake signal) (*childIPC, error) {
	const fd = 3
	cred, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	if err != nil || int(cred.Pid) != os.Getppid() {
		return nil, errors.New("--consumer requires a supervised IPC child")
	}
	file := os.NewFile(fd, "domain-consumer")
	conn, err := net.FileConn(file)
	file.Close()
	if err != nil {
		return nil, err
	}
	ipc := &childIPC{conn: conn, enc: json.NewEncoder(conn), done: make(chan struct{})}
	go func() {
		defer close(ipc.done)
		var hints [256]byte
		for {
			n, err := conn.Read(hints[:])
			if n > 0 {
				wake.post()
			}
			if err != nil {
				if !ipc.closing.Load() {
					os.Exit(1)
				}
				return
			}
		}
	}()
	return ipc, nil
}
func (c *childIPC) close() {
	c.closing.Store(true)
	c.conn.Close()
	<-c.done
}
func (c *childIPC) Report(kind string, l *domain.Lease) {
	if err := c.enc.Encode(message{Type: kind, Lease: l}); err != nil {
		os.Exit(1)
	}
}
func (c *childIPC) Lost(error) { os.Exit(1) }

type process struct {
	cmd      *exec.Cmd
	conn     net.Conn
	messages <-chan message
	exit     <-chan error
}

func spawn(id string, once bool) (*process, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	sockets, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	parent := os.NewFile(uintptr(sockets[0]), "domain-parent")
	child := os.NewFile(uintptr(sockets[1]), "domain-child")
	defer child.Close()
	conn, err := net.FileConn(parent)
	parent.Close()
	if err != nil {
		return nil, err
	}
	args := []string{"--worker=domain-events", "--consumer=" + id}
	if once {
		args = append(args, "--once")
	}
	cmd := exec.Command(path, args...)
	cmd.ExtraFiles = []*os.File{child}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		conn.Close()
		return nil, err
	}

	messages := make(chan message, 16)
	exit := make(chan error, 1)
	go func() { exit <- cmd.Wait() }()
	go readMessages(conn, messages)
	return &process{cmd: cmd, conn: conn, messages: messages, exit: exit}, nil
}

// EOF is distinct from process exit. Wait may finish before the reader has
// decoded the final drained message already buffered in the Unix socket.
func readMessages(r io.Reader, messages chan<- message) {
	defer close(messages)
	dec := json.NewDecoder(r)
	for {
		var msg message
		if err := dec.Decode(&msg); err != nil {
			if !errors.Is(err, io.EOF) {
				messages <- message{Type: "invalid"}
			}
			return
		}
		messages <- msg
	}
}
func (p *process) wake() {
	// Drop backpressured hints without blocking the watchdog.
	if p.conn.SetWriteDeadline(time.Now().Add(2*time.Millisecond)) == nil {
		_, _ = p.conn.Write([]byte{1})
	}
}
