package supervisor

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

type codeErr string

func (e codeErr) Error() string { return string(e) }
func (e codeErr) Code() string  { return string(e) }

func TestErrorCodesAreBounded(t *testing.T) {
	for err, want := range map[error]string{
		fmt.Errorf("start: %w", syscall.ENOENT):                "ENOENT",
		syscall.EACCES:                                         "EACCES",
		syscall.ECONNRESET:                                     "CRON_WORKER_PROCESS",
		codeErr("SPAWN_LIMIT_1"):                               "SPAWN_LIMIT_1",
		codeErr("lower case"):                                  "CRON_WORKER_PROCESS",
		codeErr("A_VERY_LONG_CODE_THAT_GOES_PAST_FORTY_CHARS"): "CRON_WORKER_PROCESS",
		errors.New("plain"):                                    "CRON_WORKER_PROCESS",
	} {
		if got := errorCode(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}

func TestMissingBinaryFailsAtLaunchWithItsErrno(t *testing.T) {
	p, err := startExec(Command{Path: "/nonexistent/dimacron-test-binary"})
	if p != nil || err == nil || errorCode(err) != "ENOENT" {
		t.Fatalf("process %v, err %v (%s)", p, err, errorCode(err))
	}
}

func TestWaitErrorsAndSignalNames(t *testing.T) {
	if s := exitStatus(errors.New("copy failed"), nil); s.Code != 1 || s.Err == nil {
		t.Fatalf("status = %+v", s)
	}
	if s := exitStatus(nil, nil); s.Code != 1 || s.Err == nil {
		t.Fatalf("status = %+v", s)
	}
	if signalName(syscall.SIGTERM) != "SIGTERM" || signalName(syscall.SIGKILL) != "SIGKILL" || signalName(syscall.Signal(40)) != "SIG40" {
		t.Fatal("signal names differ from Node's")
	}
}
