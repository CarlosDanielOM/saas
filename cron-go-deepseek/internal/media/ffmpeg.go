package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxOutputBytes is the maximum accepted encoded output file size.
const MaxOutputBytes int64 = 500_000_000

const ffmpegStderrBytes = 64 * 1024

// FFmpegOptions configures RunFFmpeg. Timeout is the hard encode timeout;
// Output is the file whose size is monitored while encoding and checked after
// exit; ReadStdout streams stdout chunks into the callback (a callback error
// kills the encoder).
type FFmpegOptions struct {
	Timeout        time.Duration
	Output         string
	MaxOutputBytes int64
	ReadStdout     func([]byte) error
}

// RunFFmpeg runs nice -n 10 ffmpeg with the media child environment marker,
// local-input/thread bounding arguments from the caller, no shell no stdin
// and bounded stderr. Cancellation/timeout kills the process group and waits
// for it to exit. Output size is checked during the run and after exit.
func RunFFmpeg(ctx context.Context, args []string, options FFmpegOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if cause := contextCause(ctx); cause != nil {
		return cause
	}
	maxBytes := options.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = MaxOutputBytes
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var timer *time.Timer
	if options.Timeout > 0 {
		timeoutError := fmt.Errorf("ffmpeg timed out after %d ms", options.Timeout.Milliseconds())
		timer = time.AfterFunc(options.Timeout, func() { cancel(timeoutError) })
		defer timer.Stop()
	}
	stderr := newTailBuffer(ffmpegStderrBytes)
	var stdout io.Writer
	if options.ReadStdout != nil {
		stdout = &callbackWriter{fn: options.ReadStdout, cancel: cancel}
	}
	ffmpegArgs := []string{
		"-n", "10", "ffmpeg",
		"-nostdin", "-hide_banner", "-v", "error",
		"-filter_threads", "2", "-filter_complex_threads", "2",
	}
	ffmpegArgs = append(ffmpegArgs, args...)
	cmd := exec.Command("nice", ffmpegArgs...)
	cmd.Env = MediaChildEnvironment()

	var checkWG sync.WaitGroup
	checkDone := make(chan struct{})
	if options.Output != "" {
		checkWG.Add(1)
		go func() {
			defer checkWG.Done()
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-checkDone:
					return
				case <-runCtx.Done():
					return
				case <-ticker.C:
					info, err := os.Stat(options.Output)
					if err == nil {
						if info.Size() > maxBytes {
							select {
							case <-runCtx.Done():
							default:
								cancel(errors.New("ffmpeg output exceeded its byte limit"))
							}
							return
						}
					} else if !errors.Is(err, os.ErrNotExist) {
						select {
						case <-runCtx.Done():
						default:
							cancel(err)
						}
						return
					}
				}
			}
		}()
	}
	err := runProcessContext(runCtx, cmd, stdout, stderr)
	close(checkDone)
	checkWG.Wait()
	if timer != nil {
		timer.Stop()
	}
	if err != nil {
		if cause := context.Cause(runCtx); cause != nil && errors.Is(err, cause) {
			return cause
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return fmt.Errorf("ffmpeg exited (%s): %s", exitDescription(exitErr),
				strings.TrimSpace(TailUTF8(stderr.Bytes(), ffmpegStderrBytes)))
		}
		return err
	}
	if cause := context.Cause(runCtx); cause != nil {
		return cause
	}
	if options.Output != "" {
		info, statErr := os.Stat(options.Output)
		if statErr != nil {
			return statErr
		}
		if info.Size() > maxBytes {
			return errors.New("ffmpeg output exceeded its byte limit")
		}
	}
	return nil
}

func exitDescription(exitErr *exec.ExitError) string {
	if signal := processSignalName(exitErr); signal != "" {
		return signal
	}
	return strconv.Itoa(exitErr.ExitCode())
}
