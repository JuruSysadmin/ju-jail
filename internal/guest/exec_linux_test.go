package guest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestExecutionExchange(t *testing.T) {
	command := Command{
		Path: "/bin/example", Args: []string{"two words", "$(literal)", ""}, Dir: "/tmp",
		Env: []EnvVar{{"LANG", "C.UTF-8"}}, Timeout: time.Second,
	}
	for _, tc := range []struct {
		status execStatus
		result Result
		want   error
	}{
		{execOK, Result{Stdout: []byte{0, 255}, Stderr: []byte("diagnostic"), ExitCode: 7}, nil},
		{execOK, Result{ExitCode: 0}, nil},
		{execNotFound, Result{ExitCode: -1}, ErrExecutableNotFound},
		{execStart, Result{ExitCode: -1}, ErrCommandStart},
		{execStartAccess, Result{ExitCode: -1}, syscall.EACCES},
		{execStartNoSys, Result{ExitCode: -1}, syscall.ENOSYS},
		{execTimeout, Result{Stdout: []byte("partial"), ExitCode: -1}, ErrCommandTimeout},
		{execOutput, Result{Stderr: bytes.Repeat([]byte{'x'}, maxOutput), ExitCode: -1}, ErrOutputLimit},
	} {
		t.Run(string(tc.status), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			conn, peer := net.Pipe()
			seen := make(chan Command, 1)
			done := startExecPeer(ctx, peer, func(_ context.Context, c Command) (Result, execStatus, error) {
				seen <- c
				return tc.result, tc.status, nil
			})
			got, err := executeConnection(ctx, conn, commandFrame(t, command))
			if diff := cmp.Diff(tc.result, got); diff != "" || !errors.Is(err, tc.want) {
				t.Fatalf("terminal result difference (-want +got): %s; %v", diff, err)
			}
			if diff := cmp.Diff(command, <-seen); diff != "" {
				t.Errorf("command changed in transit (-want +got): %s", diff)
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
}

func TestExecutionCancellationAndDisconnect(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			conn, peer := net.Pipe()
			entered, cleaned := make(chan struct{}), make(chan error, 1)
			done := startExecPeer(t.Context(), peer, func(run context.Context, _ Command) (Result, execStatus, error) {
				close(entered)
				<-run.Done()
				cleaned <- run.Err()
				return Result{ExitCode: -1}, execCanceled, nil
			})
			finished := make(chan error, 1)
			frame := commandFrame(t, Command{Path: "/bin/example"})
			go func() {
				_, err := executeConnection(ctx, conn, frame)
				finished <- err
			}()
			<-entered
			if disconnect {
				// The peer will observe a transport failure independently of
				// the caller's context.
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			if err := <-finished; !errors.Is(err, ErrTransport) || !errors.Is(err, ErrOutcomeUnknown) ||
				errors.Is(err, context.Canceled) == disconnect {
				t.Fatalf("lost terminal outcome: %v", err)
			}
			if err := <-cleaned; !errors.Is(err, context.Canceled) {
				t.Errorf("guest did not receive cancellation: %v", err)
			}
			if err := <-done; err == nil {
				t.Error("peer reported delivery after the connection closed")
			}
		})
	}
}

func TestGuestCommandDeadlinePrecedesTerminalReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		conn, peer := net.Pipe()
		done := startExecPeer(ctx, peer, func(run context.Context, _ Command) (Result, execStatus, error) {
			<-run.Done()
			return Result{ExitCode: -1}, interruption(run), nil
		})
		before := time.Now()
		result, err := executeConnection(ctx, conn, commandFrame(t, Command{Path: "/bin/sleep", Timeout: 10 * time.Millisecond}))
		if !errors.Is(err, ErrCommandTimeout) || errors.Is(err, ErrOutcomeUnknown) || result.ExitCode != -1 ||
			time.Since(before) != 10*time.Millisecond {
			t.Fatalf("guest timeout = %+v, %v, %s", result, err, time.Since(before))
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func TestExecutionRejectsUnboundedOrMalformedFields(t *testing.T) {
	for _, c := range []Command{
		{Path: "echo"},
		{Path: "/bin/echo", Dir: "/tmp/.."},
		{Path: "/bin/echo", Args: make([]string, maxArguments+1)},
		{Path: "/bin/echo", Args: []string{strings.Repeat("x", maxValue+1)}},
		{Path: "/bin/echo", Args: []string{"nul\x00", "\xff"}},
		{Path: "/bin/echo", Env: []EnvVar{{"LD_PRELOAD", "/tmp/file"}}},
		{Path: "/bin/echo", Env: []EnvVar{{"LANG", "C"}, {"LANG", "C"}}},
		{Path: "/bin/echo", Timeout: maxDuration + time.Nanosecond},
	} {
		if err := c.validate(); !errors.Is(err, ErrInvalidCommand) {
			t.Errorf("invalid command accepted: %v", err)
		}
	}
	for _, body := range []string{
		`{"version":1,"type":"exec_result","status":"exited","result":{}}`,
		`{"version":1,"type":"exec_result","status":"exited","result":{"exit_code":256}}`,
		`{"version":1,"type":"exec_result","status":"unrecognized","result":{"exit_code":-1}}`,
	} {
		payload := binary.BigEndian.AppendUint32(nil, uint32(len(body))) // #nosec G115 -- test uses short string literals.
		if _, _, err := readExecResult(bytes.NewReader(append(payload, body...))); !errors.Is(err, ErrProtocol) {
			t.Errorf("malformed reply accepted: %s: %v", body, err)
		}
	}
}

func startExecPeer(ctx context.Context, peer net.Conn, execute executor) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- exchange(ctx, peer, func() error {
			request, err := bufio.NewReader(peer).ReadString('\n')
			if err != nil {
				return err
			}
			if request != "CONNECT 4050\n" {
				return ErrProtocol
			}
			if err := writeAll(peer, []byte("OK 123\n")); err != nil {
				return err
			}
			return serveOperation(ctx, peer, execute, nil)
		})
	}()
	return done
}

func commandFrame(t *testing.T, command Command) []byte {
	t.Helper()
	frame, err := encodeMessage(message{Type: execRequest, Version: Version, Command: &command}, maxRequest)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func TestOutputCaptureStopsAtLimit(t *testing.T) {
	for _, size := range []int{maxOutput, maxOutput + 1} {
		pipes, err := openOutput()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancelCause(t.Context())
		out, stderr := pipes.stdout.capture(cancel), pipes.stderr.capture(cancel)
		_, writeErr := io.Copy(pipes.stdout.writer, bytes.NewReader(bytes.Repeat([]byte("a"), size)))
		closeErr := pipes.closeWriters()
		result, overflow, readErr := pipes.collect(out, stderr)
		cause := context.Cause(ctx)
		cancel(nil)
		if err := errors.Join(writeErr, closeErr, readErr); err != nil {
			t.Fatal(err)
		}
		if len(result.Stdout) != maxOutput || len(result.Stderr) != 0 || overflow != (size > maxOutput) ||
			errors.Is(cause, ErrOutputLimit) != overflow {
			t.Fatalf("size=%d: stdout=%d, stderr=%d, overflow=%v, cause=%v", size, len(result.Stdout), len(result.Stderr), overflow, cause)
		}
	}
}

func TestWorkloadLaunchConfiguration(t *testing.T) {
	cmd := guestProcess(Command{
		Path: "/bin/echo", Args: []string{"$NO_EXPANSION"},
		Dir: "/tmp", Env: []EnvVar{{"LANG", "C.UTF-8"}, {"TERM", "dumb"}},
	}, 9)
	if cmd.Path != "/bin/echo" || cmd.Dir != "/tmp" || !cmd.SysProcAttr.UseCgroupFD || cmd.SysProcAttr.CgroupFD != 9 {
		t.Fatalf("incorrect launch configuration: %+v", cmd)
	}
	if cred := cmd.SysProcAttr.Credential; cred.Uid != 61000 || cred.Gid != 61000 || cred.NoSetGroups || len(cred.Groups) != 0 {
		t.Fatalf("incorrect workload credentials: %+v", cred)
	}
	if diff := cmp.Diff([]string{"/bin/echo", "$NO_EXPANSION"}, cmd.Args); diff != "" {
		t.Errorf("arguments changed (-want +got): %s", diff)
	}
	if diff := cmp.Diff([]string{"PATH=/usr/bin:/bin", "HOME=/nonexistent", "LANG=C.UTF-8", "TERM=dumb"}, cmd.Env); diff != "" {
		t.Errorf("environment changed (-want +got): %s", diff)
	}
}

func TestExecutionDisconnectBeforeSubmission(t *testing.T) {
	conn, peer := net.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(peer).ReadString('\n')
		done <- errors.Join(err, peer.Close())
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	result, err := executeConnection(ctx, conn, commandFrame(t, Command{Path: "/bin/true"}))
	if !errors.Is(err, ErrTransport) || errors.Is(err, ErrOutcomeUnknown) || result.ExitCode != -1 {
		t.Fatalf("undelivered request: %+v, %v", result, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestExecutionFrameBounds(t *testing.T) {
	for _, limit := range []uint32{maxRequest, maxReply} {
		oversizedHeader := binary.BigEndian.AppendUint32(nil, limit+1)
		if _, err := readMessage(bytes.NewReader(oversizedHeader), limit); !errors.Is(err, ErrProtocol) {
			t.Fatalf("frame above %d was not rejected from its header: %v", limit, err)
		}
	}
	// JSON escaping must count toward the encoded request limit.
	c := Command{Path: "/bin/example", Args: make([]string, 4)}
	for i := range c.Args {
		c.Args[i] = strings.Repeat("\x01", maxValue)
	}
	if _, err := Execute(t.Context(), "/unused.sock", c); !errors.Is(err, ErrInvalidCommand) || errors.Is(err, ErrTransport) {
		t.Fatalf("encoded request was not rejected before dialing: %v", err)
	}
}

func TestGuestStopsAcceptingAfterUnconfirmedCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		listener := agentTestListener{make(chan struct{}, 2), make(chan net.Conn), make(chan struct{})}
		served := make(chan error, 1)
		go func() {
			served <- serve(t.Context(), listener, slog.New(slog.DiscardHandler),
				func(context.Context, Command) (Result, execStatus, error) {
					return Result{ExitCode: -1}, "", errSupervisor
				}, nil)
		}()
		conn, peer := net.Pipe()
		<-listener.calls
		listener.incoming <- agentTestHost{Conn: conn}
		err := writeAll(peer, commandFrame(t, Command{Path: "/bin/example"}))
		if err != nil {
			t.Error(err)
		}
		if _, err := readMessage(peer, maxReply); !errors.Is(err, io.EOF) {
			t.Errorf("unconfirmed cleanup yielded a terminal reply: %v", err)
		}
		if err := errors.Join(<-served, peer.Close()); !errors.Is(err, errSupervisor) {
			t.Errorf("guest did not stop after cleanup failure: %v", err)
		}
		if len(listener.calls) != 0 {
			t.Error("guest accepted another connection after cleanup failure")
		}
	})
}

func TestCommandStartStatusKeepsSanitizedCause(t *testing.T) {
	for status, errno := range startErrno {
		private := &os.PathError{Op: "fork/exec", Path: "/private/command", Err: errno}
		got := commandStartStatus(private)
		if got != status || !errors.Is(got.err(), ErrCommandStart) || !errors.Is(got.err(), errno) {
			t.Errorf("startup errno %v lost its class: %v", errno, got.err())
		}
		var pathError *os.PathError
		if errors.As(got.err(), &pathError) {
			t.Errorf("startup error exposed command path: %v", got.err())
		}
	}
}
