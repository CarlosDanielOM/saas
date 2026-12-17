package domainevents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestIPCChildHelperWritesFinalFrames(t *testing.T) {
	if os.Getenv("DIMACRON_IPC_CHILD_HELPER") != "1" {
		return
	}
	file := os.NewFile(uintptr(3), "domain-events-ipc-test")
	if file == nil {
		os.Exit(2)
	}
	lockedUntil := int64(1700000000123)
	messages := []ChildMessage{
		{Type: "beforeClaim"},
		{
			Type: "claimed",
			Lease: &ExecutionLease{
				EventKey:    "evento:ñ😀漢字",
				LeaseToken:  "token-😀",
				LockedUntil: &lockedUntil,
			},
		},
		{Type: "finished"},
	}
	var payload bytes.Buffer
	for index, message := range messages {
		encoded, err := json.Marshal(message)
		if err != nil {
			os.Exit(2)
		}
		payload.Write(encoded)
		if index < len(messages)-1 {
			payload.WriteByte('\n')
		}
	}
	remaining := payload.Bytes()
	for len(remaining) > 0 {
		written, err := file.Write(remaining)
		if err != nil {
			os.Exit(2)
		}
		remaining = remaining[written:]
	}
	os.Exit(0)
}

func TestProcessChildDrainsFinalSocketFramesBeforeOnExit(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("Socketpair: %v", err)
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	parentFile := os.NewFile(uintptr(fds[0]), "domain-events-ipc-test-parent")
	childFile := os.NewFile(uintptr(fds[1]), "domain-events-ipc-test-child")
	if parentFile == nil || childFile == nil {
		t.Fatal("os.NewFile returned nil")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestIPCChildHelperWritesFinalFrames$")
	cmd.Env = append(os.Environ(), "DIMACRON_IPC_CHILD_HELPER=1")
	cmd.ExtraFiles = []*os.File{childFile}
	if err := cmd.Start(); err != nil {
		_ = parentFile.Close()
		_ = childFile.Close()
		t.Fatalf("start helper: %v", err)
	}
	_ = childFile.Close()

	child := newProcessChild(cmd, parentFile)
	var mu sync.Mutex
	var messages []ChildMessage
	errored := make(chan error, 1)
	exited := make(chan ChildExit, 1)
	closedBeforeExit := false
	child.OnMessage(func(message ChildMessage) {
		mu.Lock()
		messages = append(messages, message)
		mu.Unlock()
	})
	child.OnError(func(err error) {
		select {
		case errored <- err:
		default:
		}
	})
	child.OnExit(func(exit ChildExit) {
		_, readErr := parentFile.Read(make([]byte, 1))
		closedBeforeExit = errors.Is(readErr, os.ErrClosed)
		exited <- exit
	})

	select {
	case exit := <-exited:
		if exit.Code != 0 || exit.Signal != "" {
			t.Fatalf("child exit = %#v, want code 0", exit)
		}
	case err := <-errored:
		t.Fatalf("child read error: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for child exit")
	}
	if !closedBeforeExit {
		t.Fatal("read loop did not close the socket before OnExit")
	}
	mu.Lock()
	received := append([]ChildMessage(nil), messages...)
	mu.Unlock()
	if len(received) != 3 {
		t.Fatalf("received %d final frames, want 3: %#v", len(received), received)
	}
	if received[0].Type != "beforeClaim" || received[2].Type != "finished" {
		t.Fatalf("frame order = %#v", received)
	}
	if received[1].Type != "claimed" || received[1].Lease == nil {
		t.Fatalf("claimed frame = %#v", received[1])
	}
	lease := received[1].Lease
	if lease.EventKey != "evento:ñ😀漢字" || lease.LeaseToken != "token-😀" ||
		lease.LockedUntil == nil || *lease.LockedUntil != 1700000000123 {
		t.Fatalf("lease frame = %#v", lease)
	}
}

func TestChildIPCReadsWakeFramesAndReportsDisconnect(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	ipc := &childIPC{file: reader}
	signal := NewPollSignal()
	disconnected := make(chan struct{}, 1)
	ipc.StartReading(signal, func() { disconnected <- struct{}{} })
	if _, err := writer.Write([]byte("{\"type\":\"wake\"}\n{\"type\":\"wake\"}\n")); err != nil {
		t.Fatalf("write wake frames: %v", err)
	}
	clock := newFakeClock(time.UnixMilli(0))
	waited := make(chan struct{})
	go func() {
		signal.Wait(context.Background(), clock, time.Hour)
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("wake frame did not release PollSignal.Wait")
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("child IPC disconnect was not reported")
	}
	ipc.Close()
}
