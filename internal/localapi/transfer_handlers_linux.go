package localapi

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"strings"

	"runner/internal/access"
	"runner/internal/sandbox"
)

func (s *supervisor) startTransfer(w http.ResponseWriter, r *http.Request) {
	if s.transfers == nil {
		writeError(w, errUnavailable)
		return
	}
	var input transferRequest
	if err := decodeJSON(w, r, &input, 4096); err != nil {
		writeError(w, err)
		return
	}
	scope, err := transferScope(input)
	if err != nil {
		writeError(w, err)
		return
	}
	if !requireScope(r, scope) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	key := r.Header.Values("Idempotency-Key")
	if len(key) != 1 || !keyPattern.MatchString(key[0]) {
		writeError(w, errInput)
		return
	}
	owner, id := principalFor(r).ID, r.PathValue("id")
	instance, err := s.find(id, owner)
	if err != nil {
		writeError(w, err)
		return
	}
	reply, err := s.transfers.reserve(r.Context(), owner, id, key[0], instance, input)
	if err == nil && input.Direction == "download" {
		reply, err = s.prepareDownload(r, owner, id, reply.ID)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, "application/json", reply)
}

func transferScope(input transferRequest) (access.Scope, error) {
	if !validTransferPath(input.Path) {
		return "", sandbox.ErrFilePath
	}
	switch input.Direction {
	case "download":
		if input.Size != 0 || input.Digest != "" {
			return "", errInput
		}
		return access.ScopeSandboxFilesRead, nil
	case "upload":
		if input.Size < 0 || input.Size > sandbox.MaxStreamBytes {
			return "", sandbox.ErrFileLimit
		}
		digest, err := hex.DecodeString(input.Digest)
		empty := sha256.Sum256(nil)
		if err != nil || len(digest) != sha256.Size || strings.ToLower(input.Digest) != input.Digest ||
			(input.Size == 0 && input.Digest != hex.EncodeToString(empty[:])) {
			return "", errInput
		}
		return access.ScopeSandboxFilesWrite, nil
	default:
		return "", errInput
	}
}

func validTransferPath(path string) bool {
	if len(path) > 1024 || path == "." || !fs.ValidPath(path) || strings.ContainsRune(path, 0) {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		if len(part) > 255 {
			return false
		}
	}
	return true
}

func (s *supervisor) prepareDownload(r *http.Request, owner, id, transferID string) (transferReply, error) {
	run, item, reply, err := s.transfers.claim(r.Context(), id, owner, transferID, "download")
	if item == nil {
		return reply, err
	}
	reply, err = s.transfers.exportFile(run, item)
	return reply, s.transfers.finish(item, reply, err, true)
}

func (s *supervisor) completeTransfer(w http.ResponseWriter, r *http.Request) {
	if s.transfers == nil {
		writeError(w, errUnavailable)
		return
	}
	if !requireScope(r, access.ScopeSandboxFilesWrite) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	run, item, reply, err := s.transfers.claim(r.Context(), r.PathValue("id"), principalFor(r).ID, r.PathValue("transfer"), "upload")
	if item != nil {
		err = s.transfers.importFile(run, item)
		err = s.transfers.finish(item, reply, err, false)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *supervisor) cancelTransfer(w http.ResponseWriter, r *http.Request) {
	if s.transfers == nil {
		writeError(w, errUnavailable)
		return
	}
	if !s.transfers.cancel(r.PathValue("id"), principalFor(r).ID, r.PathValue("transfer"), func(scope access.Scope) bool {
		return requireScope(r, scope)
	}) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	// Repeated cleanup and unknown leases have identical responses.
	w.WriteHeader(http.StatusNoContent)
}
