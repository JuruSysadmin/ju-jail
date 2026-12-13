package localapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	maxRecords   = 1024
	replayWindow = time.Hour
	ledgerName   = "creations.json"
	ledgerTemp   = "creations.tmp"
	maxLedger    = 2 << 20
)

type creation struct {
	ID                    string    `json:"id"`
	Owner                 string    `json:"owner,omitempty"`
	TemplateID            string    `json:"template_id"`
	TTL                   int       `json:"ttl"`
	VCPUs                 uint8     `json:"vcpu_count"`
	MemoryMiB             uint64    `json:"memory_mib"`
	Started               time.Time `json:"started"`
	Expires               time.Time `json:"expires,omitzero"`
	Status                int       `json:"status,omitempty"`
	Code                  string    `json:"code,omitempty"`
	RecoveryCgroup        string    `json:"recovery_cgroup,omitempty"`
	NetworkRecoveryCgroup string    `json:"network_recovery_cgroup,omitempty"`
}

type ledger struct {
	dir     *os.Root
	lock    *os.File
	mu      sync.Mutex
	entries map[string]creation
	pending map[string]bool
	failed  bool
}

func openLedger(path string) (*ledger, error) {
	dir, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	lock, err := dir.Open(".")
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(err, lock.Close(), dir.Close())
	}
	l := &ledger{dir: dir, lock: lock, entries: make(map[string]creation), pending: make(map[string]bool)}
	if err := l.load(); err != nil {
		return nil, errors.Join(err, l.close())
	}
	return l, nil
}

func (l *ledger) load() error {
	file, err := l.dir.Open(ledgerName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxLedger+1))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if len(raw) > maxLedger {
		return errUnavailable
	}
	if err := json.Unmarshal(raw, &l.entries); err != nil {
		return err
	}
	if l.entries == nil || len(l.entries) > maxRecords {
		return errUnavailable
	}
	seen := make(map[string]bool, len(l.entries))
	for key, entry := range l.entries {
		digest, err := hex.DecodeString(key)
		if err != nil || len(digest) != sha256.Size || !entry.valid() || seen[entry.ID] {
			return errUnavailable
		}
		if !entry.validRecoveryBinding() {
			return errUnavailable
		}
		seen[entry.ID] = true
	}
	return nil
}

func (entry creation) validRecoveryBinding() bool {
	if entry.NetworkRecoveryCgroup != "" {
		return entry.RecoveryCgroup == "" && canonicalPath(entry.NetworkRecoveryCgroup)
	}
	return entry.RecoveryCgroup == "" || canonicalPath(entry.RecoveryCgroup)
}

func (entry creation) validResources() bool {
	return templateIDPattern.MatchString(entry.TemplateID) && entry.VCPUs >= 1 &&
		entry.MemoryMiB >= 128 && entry.MemoryMiB%128 == 0
}

func (entry creation) valid() bool {
	if !idPattern.MatchString(entry.ID) || entry.Started.IsZero() || entry.TTL < 0 || entry.TTL > 86400 ||
		!entry.validResources() {
		return false
	}
	switch entry.Status {
	case 0:
		return entry.Expires.IsZero() && entry.Code == ""
	case http.StatusCreated:
		return entry.Expires.After(entry.Started) && entry.Code == ""
	default:
		return entry.Status >= 400 && entry.Status <= 599 && entry.Code != "" && entry.Expires.IsZero()
	}
}

func (l *ledger) close() error {
	return errors.Join(l.lock.Close(), l.dir.Close())
}

func (l *ledger) healthy() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.failed
}

// begin persists the reservation before any VM is admitted. Pending records
// loaded after a crash represent unknown outcomes and cannot be replayed.
func (l *ledger) begin(owner, key string, launch launchSpec, active func(string) (session, bool), beforeWrite func(string) error) (string, creation, bool, error) {
	material := key
	if owner != "" {
		material = owner + "\x00" + key
	}
	digest := sha256.Sum256([]byte(material))
	hash := hex.EncodeToString(digest[:])
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed {
		return "", creation{}, false, errUnavailable
	}
	now := time.Now().UTC()
	l.prune(now, active)
	if entry, ok := l.entries[hash]; ok {
		return hash, entry, false, l.replayError(hash, launch, entry)
	}
	if len(l.entries) == maxRecords {
		return "", creation{}, false, &sandboxLedgerFull
	}
	entry := creation{
		ID: "j" + strings.ToLower(rand.Text()), Owner: owner, TemplateID: launch.TemplateID,
		TTL: launch.TTL, VCPUs: launch.VCPUs, MemoryMiB: launch.MemoryMiB, Started: now,
	}
	// Older supervisors only know how to recover the offline binding.
	if launch.networked {
		entry.NetworkRecoveryCgroup = launch.recoveryCgroup
	} else {
		entry.RecoveryCgroup = launch.recoveryCgroup
	}
	if beforeWrite != nil {
		if err := beforeWrite(entry.ID); err != nil {
			return "", creation{}, false, err
		}
	}
	l.entries[hash], l.pending[hash] = entry, true
	return hash, entry, true, l.save()
}

func (l *ledger) owner(id string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, entry := range l.entries {
		if entry.ID == id {
			return entry.Owner, true
		}
	}
	return "", false
}

func (l *ledger) prune(now time.Time, active func(string) (session, bool)) {
	for key, e := range l.entries {
		if e.Status != 0 && now.Sub(e.Started) > replayWindow {
			if _, exists := active(e.ID); !exists {
				delete(l.entries, key)
			}
		}
	}
}

func (l *ledger) replayError(hash string, launch launchSpec, entry creation) error {
	switch {
	case entry.TTL != launch.TTL || entry.TemplateID != launch.TemplateID ||
		entry.VCPUs != launch.VCPUs || entry.MemoryMiB != launch.MemoryMiB:
		return errConflict
	case l.pending[hash]:
		return errPending
	case entry.Status == 0:
		return errUncertain
	default:
		return nil
	}
}

func (l *ledger) finish(key string, entry creation) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.pending, key)
	l.entries[key] = entry
	return l.save()
}

func (l *ledger) known(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, entry := range l.entries {
		if entry.ID == id {
			return true
		}
	}
	return false
}

func (l *ledger) ids() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	ids := make([]string, 0, len(l.entries))
	for _, entry := range l.entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

func (l *ledger) save() error {
	if err := l.persist(); err != nil {
		l.failed = true
		return errors.Join(errUnavailable, err)
	}
	return nil
}

func (l *ledger) persist() error {
	if err := l.dir.Remove(ledgerTemp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := l.dir.OpenFile(ledgerTemp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(json.NewEncoder(tmp).Encode(l.entries), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := l.dir.Rename(ledgerTemp, ledgerName); err != nil {
		return err
	}
	return l.lock.Sync()
}
