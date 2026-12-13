package guestnet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strings"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

const recoveryFile = ".network-recovery"

type hostScope struct {
	Boot      string `json:"boot"`
	Namespace string `json:"namespace"`
}

type recoveryRecord struct {
	Host  hostScope    `json:"host"`
	Token string       `json:"token"`
	Block netip.Prefix `json:"block"`
}

var (
	tokenPattern = regexp.MustCompile(`^[a-z2-7]{26}$`)
	bootPattern  = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	nsPattern    = regexp.MustCompile(`^net:\[[0-9]+\]$`)
)

func currentHostScope() (hostScope, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return hostScope{}, err
	}
	ns, err := os.Readlink("/proc/thread-self/ns/net")
	return hostScope{Boot: strings.TrimSpace(string(boot)), Namespace: ns}, err
}

func saveRecovery(workspace *os.Root, token string, block netip.Prefix) (failure error) {
	host, err := currentHostScope()
	if err != nil {
		return err
	}
	record := recoveryRecord{Host: host, Token: token, Block: block}
	if !record.valid() {
		return errors.New("invalid guest network recovery identity")
	}
	dir, err := workspace.Open(".")
	if err != nil {
		return err
	}
	defer func() { failure = errors.Join(failure, dir.Close()) }()
	tmp := recoveryFile + ".tmp"
	file, err := workspace.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(file).Encode(record), file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := workspace.Rename(tmp, recoveryFile); err != nil {
		return err
	}
	return dir.Sync()
}

func (record recoveryRecord) valid() bool {
	return tokenPattern.MatchString(record.Token) && bootPattern.MatchString(record.Host.Boot) &&
		nsPattern.MatchString(record.Host.Namespace) && record.Block.Bits() == blockBits &&
		record.Block.Addr().Is4() && record.Block.Addr().IsPrivate() && record.Block == record.Block.Masked()
}

func readRecovery(workspace *os.Root) (recoveryRecord, error) {
	file, err := workspace.OpenFile(recoveryFile, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return recoveryRecord{}, err
	}
	info, err := file.Stat()
	if err != nil {
		return recoveryRecord{}, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return recoveryRecord{}, errors.Join(errors.New("invalid guest network recovery file"), file.Close())
	}
	const limit = 1024
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return recoveryRecord{}, err
	}
	var record recoveryRecord
	if len(data) > limit || json.Unmarshal(data, &record) != nil || !record.valid() {
		return recoveryRecord{}, errors.New("invalid guest network recovery record")
	}
	return record, nil
}

// Recover releases recorded network resources after the supervisor has
// confirmed the sandbox has no live processes. It may be called repeatedly.
func Recover(ctx context.Context, workspace *os.Root) error {
	record, err := readRecovery(workspace)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	host, err := currentHostScope()
	if err != nil {
		return err
	}
	if record.Host.Boot != host.Boot {
		return nil // Host network objects are kernel state from the old boot.
	}
	if record.Host.Namespace != host.Namespace {
		return errors.New("guest network recovery requires the original host network namespace")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return record.release()
}

func (record recoveryRecord) release() error {
	host, err := netlink.NewHandle(unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	n := &Instance{
		ns: netns.None(), host: host, owner: "jj_" + record.Token,
		guestIP: (Lease{Block: record.Block}).address(2), firewall: true,
	}
	defer func() {
		if n.host != nil {
			n.host.Close()
		}
	}()
	if err := host.SetSocketTimeout(netlinkTimeout); err != nil {
		return err
	}
	n.reservation = reservationRoute(record.Block, n.owner)
	routes, err := n.ownedRoutes()
	if err != nil {
		return fmt.Errorf("verify guest address reservation: %w", err)
	}
	// If the address has already been released, its flows can now belong
	// to another sandbox. Release always clears flows before its route.
	n.online = len(routes) != 0
	link, err := host.LinkByAlias(n.owner)
	var notFound netlink.LinkNotFoundError
	if err == nil {
		n.linkIndex = link.Attrs().Index
	} else if !errors.As(err, &notFound) {
		return fmt.Errorf("find owned guest veth: %w", err)
	}
	return n.Release()
}
