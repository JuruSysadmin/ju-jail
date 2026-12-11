//go:build first_boot_integration

package sandbox

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/nftables"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"
)

const (
	smokeUplink        = "jj-external"
	smokeDomain        = "fixture.ju-jail.invalid."
	smokeDNS           = "203.0.113.10"
	smokeAllowed       = "203.0.113.11"
	smokeDenied        = "203.0.113.12"
	smokeMetadata      = "169.254.169.254"
	smokeGuestHTTPPort = ":18080"
)

func TestRealGuestNetwork(t *testing.T) {
	if os.Geteuid() != 0 || os.Getenv("JU_JAIL_NETWORK_SMOKE_ISOLATED") != "1" {
		t.Skip("guest network smoke requires the privileged isolated-network harness")
	}
	ctx, stop := signal.NotifyContext(t.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	peerReady := prepareSmokeNetwork(t)
	delegated := smokeEnv(t, "JU_JAIL_BOOT_CGROUP_ROOT")
	base := smokeSpec(t)
	m := smokeManager(t, delegated, Capacity{
		MaxSandboxes: 2, CPUMillicores: 2000, HostMemoryBytes: 2 * sandboxHostMemory,
		Network: &NetworkConfig{Pool: netip.MustParsePrefix("10.211.0.0/28"), Uplink: smokeUplink},
	})
	a, b := base, base
	a.Profile = smokeAgentProfile(t)
	if !a.Profile.agentNetwork {
		t.Fatal("network smoke requires the network-capable guest image")
	}
	a.RootFS = smokeEnv(t, "JU_JAIL_AGENT_ROOTFS")
	b = a
	a.ID, b.ID = "guest-net-a", "guest-net-b"
	a.Egress = &EgressPolicy{DNS: netip.MustParseAddr(smokeDNS), Allow: smokeAllowlist()}
	checkRealOfflineGuest(t, ctx, m, delegated, b)
	b.Egress = a.Egress
	first, second := bootAgent(t, ctx, m, delegated, a), bootAgent(t, ctx, m, delegated, b)
	checkRealGuestEgress(t, ctx, first, second)
	checkSmokePeerIsolation(t, ctx, first, second, peerReady)
	assertStopped(t, ctx, first)
	assertStopped(t, ctx, second)
	assertSmokeResourcesRemoved(t, delegated, a.BaseDir, a.ID)
	assertSmokeResourcesRemoved(t, delegated, b.BaseDir, b.ID)
	assertNetworkSmokeClean(t)
	reused := bootAgent(t, ctx, m, delegated, a)
	checkSmokeHTTP(t, ctx, reused, smokeAllowed, true)
	assertStopped(t, ctx, reused)
	assertNetworkSmokeClean(t)
	if err := checkArtifact(ctx, base.RootFS, io.Discard, base.Profile.rootFS); err != nil {
		t.Fatalf("base rootfs changed: %v", err)
	}
	if err := checkArtifact(ctx, a.RootFS, io.Discard, a.Profile.rootFS); err != nil {
		t.Fatalf("derived rootfs changed: %v", err)
	}
	t.Log("IPv4 egress and DNS verified; no guest links or rules remain after reap and ID reuse")
}

func smokeAllowlist() []netip.Prefix {
	return []netip.Prefix{
		netip.MustParsePrefix(smokeAllowed + "/32"),
		netip.MustParsePrefix(smokeMetadata + "/32"),
		netip.MustParsePrefix("10.211.0.0/28"),
	}
}

func checkRealOfflineGuest(t *testing.T, ctx context.Context, m *Manager, delegated string, spec Spec) {
	t.Helper()
	offline := bootAgent(t, ctx, m, delegated, spec)
	r, err := offline.Exec(ctx, Command{Path: "/usr/bin/test", Args: []string{"!", "-e", "/sys/class/net/eth0"}})
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("guest without policy has a network interface: %d, %v", r.ExitCode, err)
	}
	checkSmokeHTTP(t, ctx, offline, smokeAllowed, false)
	assertStopped(t, ctx, offline)
	assertNetworkSmokeClean(t)
}

func checkRealGuestEgress(t *testing.T, ctx context.Context, first, second *Sandbox) {
	t.Helper()
	for _, s := range []*Sandbox{first, second} {
		checkSmokeHTTP(t, ctx, s, strings.TrimSuffix(smokeDomain, "."), true)
		checkSmokeHTTP(t, ctx, s, smokeDenied, false)
		checkSmokeHTTP(t, ctx, s, smokeMetadata, false)
		checkSmokeHTTP(t, ctx, s, "10.211.0.5", false)
	}
	checkSmokeHTTP(t, ctx, first, "10.211.0.10", false)
	checkSmokeHTTP(t, ctx, second, "10.211.0.2", false)
}

func checkSmokePeerIsolation(t *testing.T, ctx context.Context, first, second *Sandbox, ready <-chan struct{}) {
	t.Helper()
	run, cancel := context.WithTimeout(ctx, 10*time.Second)
	const server = `import http.server,sys,urllib.request
listener = http.server.HTTPServer(("0.0.0.0", 18080), http.server.SimpleHTTPRequestHandler)
urllib.request.urlopen(sys.argv[1], timeout=2).read()
listener.serve_forever()
`
	done := make(chan error, 1)
	joined := false
	defer func() {
		cancel()
		if !joined {
			<-done
		}
	}()
	go func() {
		r, err := second.Exec(run, Command{
			Path: "/usr/bin/python3",
			Args: []string{"-c", server, "http://" + smokeAllowed + smokeGuestHTTPPort + "/peer-ready"},
		})
		if err == nil {
			err = errors.New("guest peer listener exited with code " + strconv.Itoa(r.ExitCode))
		}
		done <- err
	}()
	select {
	case <-ready:
	case err := <-done:
		joined = true
		t.Fatal(err)
	case <-run.Done():
		t.Fatal(run.Err())
	}
	checkSmokeHTTP(t, ctx, first, "10.211.0.10", false)
	cancel()
	err := <-done
	joined = true
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stop peer listener: %v", err)
	}
}

func checkSmokeHTTP(t *testing.T, ctx context.Context, s *Sandbox, host string, allowed bool) {
	t.Helper()
	r, err := s.Exec(ctx, Command{Path: "/usr/bin/curl", Args: []string{
		"--noproxy", "*", "--max-time", "2", "-fsS", "http://" + host + smokeGuestHTTPPort,
	}})
	if err != nil || (r.ExitCode == 0) != allowed || (allowed && string(r.Stdout) != "guest egress\n") {
		t.Fatalf("HTTP fixture %s, allowed=%t: exit=%d, %v, stderr=%q", host, allowed, r.ExitCode, err, r.Stderr)
	}
}

func assertNetworkSmokeClean(t *testing.T) {
	t.Helper()
	links, err := netlink.LinkList()
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 2 {
		t.Fatalf("expected only loopback and the smoke uplink after guest cleanup, found %d interfaces", len(links))
	}
	for _, link := range links {
		if name := link.Attrs().Name; name != "lo" && name != smokeUplink {
			t.Errorf("residual guest interface %s", name)
		}
	}
	nft, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	tables, err := nft.ListTables()
	if err != nil || len(tables) != 0 {
		t.Fatalf("residual firewall tables: %v, %v", tables, err)
	}
}

func prepareSmokeNetwork(t *testing.T) <-chan struct{} {
	t.Helper()
	links, err := netlink.LinkList()
	if err != nil || len(links) != 1 || links[0].Attrs().Name != "lo" {
		t.Fatalf("network smoke needs an empty host netns: %v, %v", links, err)
	}
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	ns := newSmokeNetworkNamespace(t)
	host := &netlink.Veth{
		LinkAttrs: netlink.LinkAttrs{Name: smokeUplink},
		PeerName:  "fixture", PeerNamespace: netlink.NsFd(ns),
	}
	if err := netlink.LinkAdd(host); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := netlink.LinkDel(host); err != nil {
			t.Error(err)
		}
	})
	configureSmokeUplink(t, host, ns)
	var lc net.ListenConfig
	local, err := lc.Listen(t.Context(), "tcp4", "0.0.0.0"+smokeGuestHTTPPort)
	if err != nil {
		t.Fatal(err)
	}
	serveNetworkSmokeHTTP(t, local, nil)
	peerReady := make(chan struct{}, 1)
	startSmokeNetworkServers(t, ns, peerReady)
	return peerReady
}

func newSmokeNetworkNamespace(t *testing.T) netns.NsHandle {
	t.Helper()
	type result struct {
		ns  netns.NsHandle
		err error
	}
	ready := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		ns, err := netns.New()
		ready <- result{ns, err}
		// Exit the locked goroutine to retire its thread.
	}()
	r := <-ready
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() {
		if err := r.ns.Close(); err != nil {
			t.Error(err)
		}
	})
	return r.ns
}

func configureSmokeUplink(t *testing.T, host netlink.Link, ns netns.NsHandle) {
	t.Helper()
	if err := netlink.LinkSetUp(host); err != nil {
		t.Fatal(err)
	}
	if err := netlink.AddrAdd(host, smokeNetAddr(t, "172.31.90.1/30")); err != nil {
		t.Fatal(err)
	}
	peer, err := netlink.NewHandleAt(ns, unix.NETLINK_ROUTE)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	link, err := peer.LinkByName("fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, cidr := range []string{"172.31.90.2/30", smokeDNS + "/32", smokeAllowed + "/32", smokeDenied + "/32", smokeMetadata + "/32"} {
		if err := peer.AddrAdd(link, smokeNetAddr(t, cidr)); err != nil {
			t.Fatal(err)
		}
	}
	if err := peer.LinkSetUp(link); err != nil {
		t.Fatal(err)
	}
	if err := peer.RouteAdd(&netlink.Route{Gw: net.IPv4(172, 31, 90, 1)}); err != nil {
		t.Fatal(err)
	}
	for _, cidr := range []string{"203.0.113.0/24", smokeMetadata + "/32"} {
		if err := netlink.RouteAdd(&netlink.Route{
			LinkIndex: host.Attrs().Index, Dst: smokeNetAddr(t, cidr).IPNet, Gw: net.IPv4(172, 31, 90, 2),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func smokeNetAddr(t *testing.T, cidr string) *netlink.Addr {
	t.Helper()
	addr, err := netlink.ParseAddr(cidr)
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

func startSmokeNetworkServers(t *testing.T, ns netns.NsHandle, peerReady chan<- struct{}) {
	t.Helper()
	type sockets struct {
		http net.Listener
		dns  net.PacketConn
		err  error
	}
	ready := make(chan sockets, 1)
	go func() {
		runtime.LockOSThread()
		if err := netns.Set(ns); err != nil {
			ready <- sockets{err: err}
			return
		}
		var lc net.ListenConfig
		httpListener, err := lc.Listen(t.Context(), "tcp4", "0.0.0.0"+smokeGuestHTTPPort)
		if err != nil {
			ready <- sockets{err: err}
			return
		}
		dns, err := lc.ListenPacket(t.Context(), "udp4", smokeDNS+":53")
		if err != nil {
			ready <- sockets{err: errors.Join(err, httpListener.Close())}
			return
		}
		ready <- sockets{http: httpListener, dns: dns}
	}()
	listeners := <-ready
	if listeners.err != nil {
		t.Fatal(listeners.err)
	}
	serveNetworkSmokeHTTP(t, listeners.http, peerReady)
	dnsDone := make(chan error, 1)
	go func() { dnsDone <- serveSmokeDNS(listeners.dns) }()
	t.Cleanup(func() {
		if err := listeners.dns.Close(); err != nil {
			t.Error(err)
		}
		if err := <-dnsDone; !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
}

func serveNetworkSmokeHTTP(t *testing.T, listener net.Listener, peerReady chan<- struct{}) {
	t.Helper()
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.WriteString(w, "guest egress\n"); err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/peer-ready" && peerReady != nil {
			select {
			case peerReady <- struct{}{}:
			default:
			}
		}
	})}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
}

func serveSmokeDNS(sock net.PacketConn) error {
	var buf [1500]byte
	for {
		n, peer, err := sock.ReadFrom(buf[:])
		if err != nil {
			return err
		}
		var msg dnsmessage.Message
		if err := msg.Unpack(buf[:n]); err != nil || len(msg.Questions) != 1 {
			continue
		}
		q := msg.Questions[0]
		msg.Header.Response, msg.Header.RecursionAvailable = true, true
		if q.Type == dnsmessage.TypeA && q.Name.String() == smokeDomain {
			msg.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 1},
				Body:   &dnsmessage.AResource{A: netip.MustParseAddr(smokeAllowed).As4()},
			}}
		}
		out, err := msg.Pack()
		if err != nil {
			return err
		}
		if _, err := sock.WriteTo(out, peer); err != nil {
			return err
		}
	}
}
