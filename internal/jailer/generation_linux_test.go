package jailer

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSocketGenerationsExcludeStaleDials(t *testing.T) {
	c := fixture(t, "same-id")
	old := startGeneration(t, c)
	hold := listenGuestGeneration(t, old)
	if err := hold.Close(); err != nil {
		t.Fatal(err)
	}
	if exit, err := old.Stop(t.Context()); err != nil || !exit.ResourcesReleased {
		t.Fatalf("first generation cleanup: %+v, %v", exit, err)
	}
	current := startGeneration(t, c)
	active := listenGuestGeneration(t, current)
	t.Cleanup(func() {
		if err := active.Close(); err != nil {
			t.Error(err)
		}
	})
	assertGenerationSockets(t, old.SocketPath(), current.SocketPath())
	assertGenerationSockets(t, old.GuestSocketPath(), current.GuestSocketPath())
}

func startGeneration(t *testing.T, c Config) *Process {
	t.Helper()
	p, err := Start(t.Context(), c)
	if p != nil {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), c.ShutdownTimeout)
			defer cancel()
			if exit, err := p.Stop(ctx); err != nil || !exit.ResourcesReleased {
				t.Errorf("stop generation: %+v, %v", exit, err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func listenGuestGeneration(t *testing.T, p *Process) *net.UnixListener {
	t.Helper()
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: p.GuestSocketPath(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func assertGenerationSockets(t *testing.T, oldPath, newPath string) {
	t.Helper()
	if oldPath == newPath || filepath.Dir(oldPath) != filepath.Dir(newPath) || len(newPath) != len(oldPath) {
		t.Fatalf("invalid endpoint allocation: %q -> %q", oldPath, newPath)
	}
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", oldPath)
	if conn != nil {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old endpoint still connects: %v", err)
	}
	conn, err = d.DialContext(t.Context(), "unix", newPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSocketGenerationStateRejectsAliases(t *testing.T) {
	for _, kind := range []string{"hard", "symbolic", "torn"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			target := filepath.Join(base, "target")
			if err := os.WriteFile(target, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(base, socketGenerationFile)
			var err error
			switch kind {
			case "hard":
				err = os.Link(target, state)
			case "symbolic":
				err = os.Symlink(target, state)
			default:
				err = os.WriteFile(state, []byte("partial"), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := nextSocketGeneration(base); err == nil {
				t.Fatal("invalid generation state accepted")
			}
			if info, err := os.Stat(target); err != nil || info.Size() != 0 {
				t.Fatalf("alias target modified: %v", err)
			}
		})
	}
}

func TestSocketGenerationKeepsPathBudget(t *testing.T) {
	c := fixture(t, "budget")
	next, err := c.withSocketGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if len(next.SocketPath()) != len(c.SocketPath()) || len(next.guestSocketPath()) != len(c.SocketPath()) {
		t.Fatal("generated sockets exceed the legacy path budget")
	}
	args := next.args()
	if !strings.HasSuffix(next.SocketPath(), args[len(args)-1]) {
		t.Fatal("jailer and client use different socket names")
	}
}
