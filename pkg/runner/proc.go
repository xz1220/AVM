package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxStdoutBytes caps captured stdout at 16 MiB unless overridden (<0 disables).
	DefaultMaxStdoutBytes = 16 * 1024 * 1024
	// DefaultMaxStderrBytes caps captured stderr at 4 MiB unless overridden (<0 disables).
	DefaultMaxStderrBytes = 4 * 1024 * 1024

	defaultTermGrace = 300 * time.Millisecond
)

type processSpec struct {
	Bin            string
	Args           []string
	WorkDir        string
	StdinText      string
	Env            []string
	MaxStdoutBytes int
	MaxStderrBytes int
	IdleTimeout    time.Duration
	IsActivityLine func(line string) bool
	OnStdoutLine   func(line string, receivedAt time.Time)
}

type processOutcome struct {
	Stdout   string
	Stderr   string
	ExitCode int
	TimedOut bool
	Err      error
}

type boundedBuffer struct {
	limit     int
	truncated bool
	buf       bytes.Buffer
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return n, nil
	}
	if len(p) > rem {
		if _, err := b.buf.Write(p[:rem]); err != nil {
			return n, err
		}
		b.truncated = true
		return n, nil
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) String() string {
	return b.buf.String()
}

func safeBinaryLabel(bin string) string {
	b := filepath.Base(strings.TrimSpace(bin))
	if b == "" || b == "." || b == "/" || b == string(filepath.Separator) {
		return "cli"
	}
	return b
}

func sanitizeStartError(err error, binLabel string) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return &os.PathError{Op: pe.Op, Path: binLabel, Err: pe.Err}
	}
	var ee *exec.Error
	if errors.As(err, &ee) {
		return &exec.Error{Name: binLabel, Err: ee.Err}
	}
	return err
}

func runProcess(ctx context.Context, spec processSpec) processOutcome {
	binLabel := safeBinaryLabel(spec.Bin)
	if err := ctx.Err(); err != nil {
		return processOutcome{
			ExitCode: -1,
			TimedOut: errors.Is(err, context.DeadlineExceeded),
			Err:      fmt.Errorf("runner %s aborted before start: %w", binLabel, err),
		}
	}

	if spec.MaxStdoutBytes == 0 {
		spec.MaxStdoutBytes = DefaultMaxStdoutBytes
	}
	if spec.MaxStderrBytes == 0 {
		spec.MaxStderrBytes = DefaultMaxStderrBytes
	}

	cmd := exec.Command(spec.Bin, spec.Args...)
	if strings.TrimSpace(spec.WorkDir) != "" {
		cmd.Dir = spec.WorkDir
	}
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	configureProcessGroup(cmd)
	if spec.StdinText != "" {
		cmd.Stdin = strings.NewReader(spec.StdinText)
	}

	outBuf := &boundedBuffer{limit: spec.MaxStdoutBytes}
	errBuf := &boundedBuffer{limit: spec.MaxStderrBytes}
	cmd.Stderr = errBuf

	trackLines := spec.OnStdoutLine != nil || spec.IdleTimeout > 0
	needPipe := trackLines || spec.MaxStdoutBytes > 0

	var outPipe io.ReadCloser
	if needPipe {
		var err error
		outPipe, err = cmd.StdoutPipe()
		if err != nil {
			return processOutcome{
				ExitCode: -1,
				Err:      fmt.Errorf("runner stdout pipe %s: %w", binLabel, err),
			}
		}
	} else {
		cmd.Stdout = outBuf
	}

	if err := cmd.Start(); err != nil {
		return processOutcome{
			ExitCode: -1,
			Err:      fmt.Errorf("runner start %s: %w", binLabel, sanitizeStartError(err, binLabel)),
		}
	}

	var activityCh chan struct{}
	if spec.IdleTimeout > 0 {
		activityCh = make(chan struct{}, 1)
	}

	var readWG sync.WaitGroup
	if outPipe != nil {
		handleLine := buildLineHandler(spec, activityCh)
		readWG.Add(1)
		go func() {
			defer readWG.Done()
			streamProcessStdout(outPipe, outBuf, spec.MaxStdoutBytes, cmd, trackLines, handleLine)
		}()
	}

	waitCh := make(chan error, 1)
	go func() {
		readWG.Wait()
		waitCh <- cmd.Wait()
	}()

	return waitForProcess(ctx, spec, binLabel, cmd, outBuf, errBuf, activityCh, waitCh)
}

func buildLineHandler(spec processSpec, activityCh chan struct{}) func(string) {
	return func(line string) {
		if spec.OnStdoutLine != nil {
			spec.OnStdoutLine(line, time.Now().UTC())
		}
		if activityCh == nil {
			return
		}
		active := strings.TrimSpace(line) != ""
		if spec.IsActivityLine != nil {
			active = spec.IsActivityLine(line)
		}
		if !active {
			return
		}
		select {
		case activityCh <- struct{}{}:
		default:
		}
	}
}

func streamProcessStdout(outPipe io.ReadCloser, outBuf *boundedBuffer, maxStdoutBytes int, cmd *exec.Cmd, trackLines bool, handleLine func(string)) {
	chunk := make([]byte, 32*1024)
	var lineBuf bytes.Buffer
	for {
		n, rerr := outPipe.Read(chunk)
		if n > 0 {
			if !consumeStdoutChunk(chunk[:n], outBuf, maxStdoutBytes, cmd, trackLines, &lineBuf, handleLine) {
				break
			}
		}
		if rerr != nil {
			if trackLines && lineBuf.Len() > 0 {
				handleLine(strings.TrimRight(lineBuf.String(), "\r"))
				lineBuf.Reset()
			}
			break
		}
	}
}

func consumeStdoutChunk(data []byte, outBuf *boundedBuffer, maxStdoutBytes int, cmd *exec.Cmd, trackLines bool, lineBuf *bytes.Buffer, handleLine func(string)) bool {
	_, _ = outBuf.Write(data)
	if maxStdoutBytes > 0 && outBuf.truncated {
		killProcessGroupImmediate(cmd)
		return false
	}
	if !trackLines {
		return true
	}
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			lineBuf.Write(data)
			break
		}
		lineBuf.Write(data[:idx])
		line := strings.TrimRight(lineBuf.String(), "\r")
		lineBuf.Reset()
		handleLine(line)
		data = data[idx+1:]
	}
	return true
}

func resetIdleTimer(idleTimer *time.Timer, timeout time.Duration) {
	if idleTimer == nil {
		return
	}
	if !idleTimer.Stop() {
		select {
		case <-idleTimer.C:
		default:
		}
	}
	idleTimer.Reset(timeout)
}

func waitForProcess(
	ctx context.Context,
	spec processSpec,
	binLabel string,
	cmd *exec.Cmd,
	outBuf *boundedBuffer,
	errBuf *boundedBuffer,
	activityCh <-chan struct{},
	waitCh <-chan error,
) processOutcome {
	var idleTimer *time.Timer
	var idleC <-chan time.Time
	if spec.IdleTimeout > 0 {
		idleTimer = time.NewTimer(spec.IdleTimeout)
		defer idleTimer.Stop()
		idleC = idleTimer.C
	}

	for {
		select {
		case <-activityCh:
			resetIdleTimer(idleTimer, spec.IdleTimeout)

		case werr := <-waitCh:
			cleanupProcessGroup(cmd)
			code := exitCodeFromError(werr)
			if spec.MaxStdoutBytes > 0 && outBuf.truncated {
				return processOutcome{
					Stdout:   outBuf.String(),
					Stderr:   errBuf.String(),
					ExitCode: code,
					Err:      fmt.Errorf("%s: %w", binLabel, ErrStdoutLimitExceeded),
				}
			}
			if werr != nil {
				return processOutcome{
					Stdout:   outBuf.String(),
					Stderr:   errBuf.String(),
					ExitCode: code,
					Err:      fmt.Errorf("exec %s failed: %w", binLabel, werr),
				}
			}
			return processOutcome{
				Stdout:   outBuf.String(),
				Stderr:   errBuf.String(),
				ExitCode: 0,
			}

		case <-idleC:
			werr := terminateProcessGroup(cmd, waitCh, defaultTermGrace)
			return processOutcome{
				Stdout:   outBuf.String(),
				Stderr:   errBuf.String(),
				ExitCode: exitCodeFromError(werr),
				TimedOut: true,
				Err:      fmt.Errorf("runner %s idle timed out (%s): %w", binLabel, spec.IdleTimeout, context.DeadlineExceeded),
			}

		case <-ctx.Done():
			werr := terminateProcessGroup(cmd, waitCh, defaultTermGrace)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return processOutcome{
					Stdout:   outBuf.String(),
					Stderr:   errBuf.String(),
					ExitCode: exitCodeFromError(werr),
					TimedOut: true,
					Err:      fmt.Errorf("runner %s timed out: %w", binLabel, ctx.Err()),
				}
			}
			return processOutcome{
				Stdout:   outBuf.String(),
				Stderr:   errBuf.String(),
				ExitCode: exitCodeFromError(werr),
				TimedOut: false,
				Err:      fmt.Errorf("runner %s canceled: %w", binLabel, ctx.Err()),
			}
		}
	}
}
