package localapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const maxConnections = 32

// ServeFrontend runs the unprivileged HTTP service on a literal loopback address.
func ServeFrontend(ctx context.Context, address, socket string, logger *slog.Logger) error {
	listener, err := listenFrontend(ctx, address, socket)
	if err != nil {
		return err
	}
	handler := frontendHandler(listener.Addr().String(), socket)
	return serveHTTP(ctx, listener, handler, func() {}, logger)
}

func listenFrontend(ctx context.Context, address, socket string) (net.Listener, error) {
	ip, err := loopbackAddress(address)
	if err != nil {
		return nil, err
	}
	if err := checkUnprivileged(); err != nil {
		return nil, err
	}
	if err := checkSocketPath(socket); err != nil {
		return nil, err
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", ip.String())
	if err != nil {
		return nil, fmt.Errorf("listen on loopback: %w", err)
	}
	return listener, nil
}

func loopbackAddress(value string) (netip.AddrPort, error) {
	addr, err := netip.ParseAddrPort(value)
	if err != nil || !addr.Addr().IsLoopback() || addr.Addr().Is4In6() || addr.Addr().Zone() != "" {
		return netip.AddrPort{}, errors.New("HTTP listener requires a literal loopback IP and port")
	}
	return addr, nil
}

func checkUnprivileged() error {
	const capabilityVersion = unix.LINUX_CAPABILITY_VERSION_3
	header := unix.CapUserHeader{Version: capabilityVersion}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&header, &caps[0]); err != nil {
		return fmt.Errorf("inspect frontend capabilities: %w", err)
	}
	_, _, saved := unix.Getresuid()
	if os.Getuid() == 0 || os.Geteuid() == 0 || saved == 0 || caps[0].Permitted != 0 || caps[1].Permitted != 0 {
		return errors.New("HTTP frontend requires a non-root UID and no Linux capabilities")
	}
	return nil
}

func frontendHandler(host, socket string) http.HandlerFunc {
	return frontendProxy(host, newPeerTransport(socket, 0))
}

func newPeerTransport(socket string, uid uint32) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, err := dialUnixPeer(ctx, socket, uid)
			if err != nil {
				return nil, err
			}
			return conn, nil
		},
		DisableKeepAlives:  true,
		DisableCompression: true,
	}
}

func frontendProxy(host string, transport *http.Transport) http.HandlerFunc {
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.Out.URL.Scheme = "http"
			req.Out.URL.Host = "supervisor"
			req.Out.Host = "supervisor"
			req.Out.URL.RawQuery = req.In.URL.RawQuery
			req.Out.Header.Del("Authorization")
			req.Out.Header.Del("Cookie")
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("X-Request-ID", strings.ToLower(rand.Text()))
			if r.Method == http.MethodGet {
				writeError(w, errors.Join(errUnavailable, r.Context().Err()))
				return
			}
			writeError(w, errors.Join(errUncertain, r.Context().Err()))
		},
	}
	return ingress(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || r.URL.IsAbs() || r.Method == http.MethodConnect ||
			r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" ||
			r.Header.Get("Upgrade") != "" {
			writeError(w, errInput)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/readyz" && !strings.HasPrefix(r.URL.Path, "/v1/") {
			writeError(w, errMissing)
			return
		}
		w.Header().Del("X-Request-ID")
		proxy.ServeHTTP(w, r)
	}))
}

func dialUnixPeer(ctx context.Context, path string, uid uint32) (*net.UnixConn, error) {
	var dialer net.Dialer
	c, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	unixConn, ok := c.(*net.UnixConn)
	if !ok {
		return nil, errors.Join(errUnavailable, c.Close())
	}
	if err := verifyPeer(unixConn, uid); err != nil {
		return nil, errors.Join(err, c.Close())
	}
	return unixConn, nil
}

func verifyPeer(c *net.UnixConn, want uint32) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var controlErr error
	err = raw.Control(func(fd uintptr) {
		// #nosec G115 -- SyscallConn returns the descriptor of this Unix socket.
		cred, controlErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	})
	if err := errors.Join(err, controlErr); err != nil {
		return err
	}
	if cred == nil || cred.Uid != want {
		return errors.New("unexpected Unix peer UID")
	}
	return nil
}

func checkSocketPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) >= len(unix.RawSockaddrUnix{}.Path) {
		return errors.New("invalid private socket path")
	}
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		var st unix.Stat_t
		if err := unix.Lstat(parent, &st); err != nil {
			return fmt.Errorf("inspect socket directory: %w", err)
		}
		if st.Uid != 0 || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o022 != 0 {
			return errors.New("private socket requires root-owned directories without group or other write access")
		}
		if parent == "/" {
			return nil
		}
	}
}

type peerListener struct {
	*net.UnixListener
	uid uint32
}

func (l peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if verifyPeer(c, l.uid) == nil {
			return c, nil
		}
		if err := c.Close(); err != nil {
			return nil, err
		}
	}
}

func listenPrivate(ctx context.Context, address string, uid, gid uint32) (*peerListener, error) {
	if err := checkSocketPath(address); err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	c, err := lc.Listen(ctx, "unix", address)
	if err != nil {
		return nil, fmt.Errorf("listen on private socket: %w", err)
	}
	listener, ok := c.(*net.UnixListener)
	if !ok {
		return nil, errors.Join(errUnavailable, c.Close())
	}
	if err := errors.Join(os.Chown(address, 0, int(gid)), os.Chmod(address, 0o660)); err != nil { // #nosec G302 -- dedicated frontend group needs connect permission.
		return nil, errors.Join(err, listener.Close())
	}
	return &peerListener{UnixListener: listener, uid: uid}, nil
}

type limitedListener struct {
	net.Listener
	slots  chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.closed:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.slots }}, nil
}

func (l *limitedListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	release func()
	once    sync.Once
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

type requestDrain struct {
	mu       sync.Mutex
	active   sync.WaitGroup
	draining bool
}

func (d *requestDrain) wrap(next http.Handler) http.HandlerFunc {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		if d.draining {
			d.mu.Unlock()
			w.Header().Set("X-Request-ID", "shutdown")
			writeError(w, errUnavailable)
			return
		}
		d.active.Add(1)
		d.mu.Unlock()
		defer d.active.Done()
		next.ServeHTTP(w, r)
	})
}

func (d *requestDrain) stop() {
	d.mu.Lock()
	d.draining = true
	d.mu.Unlock()
}

func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler, stop func(), logger *slog.Logger) error {
	l := &limitedListener{Listener: listener, slots: make(chan struct{}, maxConnections), closed: make(chan struct{})}
	base, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	drain := new(requestDrain)
	srv := &http.Server{
		Handler: drain.wrap(handler), BaseContext: func(net.Listener) context.Context { return base },
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 130 * time.Second, WriteTimeout: 135 * time.Second,
		IdleTimeout: 15 * time.Second, MaxHeaderBytes: 8 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	stop()
	drain.stop()
	shutdown, end := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer end()
	shutdownErr := srv.Shutdown(shutdown)
	cancel()
	if shutdownErr != nil {
		shutdownErr = errors.Join(shutdownErr, srv.Close())
	}
	if err == nil {
		err = <-done
	}
	drain.active.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, shutdownErr)
}
