package guest

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const workloadID = 61000

func runCommand(ctx context.Context, command Command) (result Result, status execStatus, failure error) {
	result.ExitCode = -1
	group, err := createExecutionGroup()
	if err != nil {
		return result, "", errors.Join(errSupervisor, err)
	}
	defer func() {
		if err := errors.Join(group.Close(), removeExecutionGroup()); err != nil {
			failure = errors.Join(errSupervisor, failure, err)
		}
	}()

	cmd := guestProcess(command, int(group.Fd()))
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	return supervise(run, cancel, cmd)
}

func guestProcess(command Command, groupFD int) *exec.Cmd {
	dir := command.Dir
	if dir == "" {
		dir = "/"
	}
	// Passing explicit credentials prevents inheritance of the supervisor's
	// UID, GID and supplementary groups. Start attaches the child atomically
	// via clone3; it fails closed if the kernel refuses placement.
	return &exec.Cmd{
		Path: command.Path, Args: append([]string{command.Path}, command.Args...),
		Dir: dir, Env: workloadEnv(command.Env),
		SysProcAttr: &syscall.SysProcAttr{
			UseCgroupFD: true, CgroupFD: groupFD,
			Credential: &syscall.Credential{Uid: workloadID, Gid: workloadID},
		},
	}
}

func workloadEnv(overrides []EnvVar) []string {
	env := []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LANG=C"}
	for _, item := range overrides {
		if item.Name == "LANG" {
			env[2] = "LANG=" + item.Value
			continue
		}
		env = append(env, item.Name+"="+item.Value)
	}
	return env
}

func supervise(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd) (Result, execStatus, error) {
	result := Result{ExitCode: -1}
	if status := interruption(ctx); status != "" {
		return result, status, nil
	}
	if !isWorkingDirectory(cmd.Dir) {
		return result, execInvalid, nil
	}
	out, err := openOutput()
	if err != nil {
		return result, "", errors.Join(errSupervisor, err)
	}
	if status := interruption(ctx); status != "" {
		if err := errors.Join(out.closeWriters(), out.closeReaders()); err != nil {
			return result, "", errors.Join(errSupervisor, err)
		}
		return result, status, nil
	}
	cmd.Stdout, cmd.Stderr = out.stdout.writer, out.stderr.writer
	startErr := cmd.Start()
	writeErr := out.closeWriters()
	if startErr != nil {
		if err := errors.Join(writeErr, out.closeReaders()); err != nil {
			return result, "", errors.Join(errSupervisor, err)
		}
		if status := interruption(ctx); status != "" {
			return result, status, nil
		}
		if errors.Is(startErr, os.ErrNotExist) {
			return result, execNotFound, nil
		}
		return result, commandStartStatus(startErr), nil
	}

	stdout := out.stdout.capture(cancel)
	stderr := out.stderr.capture(cancel)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	waitErr, status, cleanupErr := finishCommand(ctx, waited)
	result, overflow, readErr := out.collect(stdout, stderr)
	if err := errors.Join(writeErr, cleanupErr, readErr); err != nil {
		return result, "", errors.Join(errSupervisor, err)
	}
	if status != "" {
		return result, status, nil
	}
	if overflow {
		return result, execOutput, nil
	}
	code, err := exitCode(waitErr)
	if err != nil {
		return result, "", errors.Join(errSupervisor, err)
	}
	result.ExitCode = code
	return result, execOK, nil
}

// A normal primary exit also kills the cgroup. Descendants may have
// inherited the pipes or moved to a new session before their parent exited.
func finishCommand(ctx context.Context, waited <-chan error) (waitErr error, status execStatus, cleanupErr error) {
	reaped := false
	select {
	case waitErr = <-waited:
		reaped = true
	case <-ctx.Done():
		status = interruption(ctx)
	}
	deadline := time.Now().Add(cleanupTimeout)
	cleanupErr = killExecutionGroup()
	if cleanupErr == nil {
		cleanupErr = waitExecutionGroup(deadline)
	}
	if !reaped {
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case waitErr = <-waited:
		case <-timer.C:
			cleanupErr = errors.Join(cleanupErr, errors.New("guest workload reap unconfirmed"))
		}
	}
	return waitErr, status, cleanupErr
}

func isWorkingDirectory(dir string) bool {
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func exitCode(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return code, nil
		}
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal()), nil
		}
	}
	return -1, errors.New("guest wait did not yield an exit status")
}

func interruption(ctx context.Context) execStatus {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, ErrOutputLimit):
		return execOutput
	case errors.Is(cause, context.DeadlineExceeded):
		return execTimeout
	case cause != nil:
		return execCanceled
	default:
		return ""
	}
}

type outputPipe struct {
	reader, writer *os.File
}

type commandOutput struct {
	stdout, stderr outputPipe
}

func openOutput() (commandOutput, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return commandOutput{}, err
	}
	er, ew, err := os.Pipe()
	if err != nil {
		return commandOutput{}, errors.Join(err, r.Close(), w.Close())
	}
	return commandOutput{outputPipe{r, w}, outputPipe{er, ew}}, nil
}

func (o commandOutput) closeWriters() error {
	return errors.Join(o.stdout.writer.Close(), o.stderr.writer.Close())
}

func (o commandOutput) closeReaders() error {
	return errors.Join(o.stdout.reader.Close(), o.stderr.reader.Close())
}

type capturedOutput struct {
	bytes    []byte
	overflow bool
	err      error
}

func (p outputPipe) capture(cancel context.CancelCauseFunc) <-chan capturedOutput {
	done := make(chan capturedOutput, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(p.reader, maxOutput+1))
		overflow := len(data) > maxOutput
		if overflow {
			cancel(ErrOutputLimit)
			data = data[:maxOutput]
		}
		done <- capturedOutput{bytes: data, overflow: overflow, err: err}
	}()
	return done
}

func (o commandOutput) collect(stdout, stderr <-chan capturedOutput) (Result, bool, error) {
	deadline := time.Now().Add(handshakeTimeout)
	deadlineErr := errors.Join(o.stdout.reader.SetReadDeadline(deadline), o.stderr.reader.SetReadDeadline(deadline))
	if deadlineErr != nil {
		deadlineErr = errors.Join(deadlineErr, o.closeReaders())
	}
	out, errOut := <-stdout, <-stderr
	if deadlineErr == nil {
		deadlineErr = o.closeReaders()
	}
	result := Result{Stdout: out.bytes, Stderr: errOut.bytes, ExitCode: -1}
	return result, out.overflow || errOut.overflow, errors.Join(deadlineErr, out.err, errOut.err)
}

func commandStartStatus(err error) execStatus {
	for status, errno := range startErrno {
		if errors.Is(err, errno) {
			return status
		}
	}
	return execStart
}
