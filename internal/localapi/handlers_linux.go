package localapi

import (
	"errors"
	"io"
	"net/http"

	"runner/internal/access"
	"runner/internal/sandbox"
)

var (
	errUncertain      = errors.New("operation outcome is unknown")
	sandboxLedgerFull = sandbox.CapacityError{Resource: "idempotency ledger"}
)

func (s *supervisor) readiness(w http.ResponseWriter, _ *http.Request) {
	if !s.ready.Load() || !s.records.healthy() {
		writeError(w, errUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *supervisor) create(w http.ResponseWriter, r *http.Request) {
	if !s.ready.Load() {
		writeError(w, errUnavailable)
		return
	}
	principal := principalFor(r)
	if !requireScope(r, access.ScopeSandboxCreate) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	key := r.Header.Values("Idempotency-Key")
	if len(key) != 1 || !keyPattern.MatchString(key[0]) {
		writeError(w, errInput)
		return
	}
	var input createRequest
	if err := decodeJSON(w, r, &input, 4096); err != nil {
		writeError(w, err)
		return
	}
	launch, err := s.resolveLaunch(input)
	if err != nil {
		writeError(w, err)
		return
	}
	hash, entry, start, err := s.begin(principal.ID, key[0], launch)
	if start && s.disk != nil {
		defer s.disk.release(entry.ID)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	if start {
		entry = s.provision(r, hash, entry)
	}
	writeCreation(w, entry)
}

func (s *supervisor) resolveLaunch(input createRequest) (launchSpec, error) {
	if !templateIDPattern.MatchString(input.TemplateID) || input.TTL < 0 || input.TTL > s.maxTTL {
		return launchSpec{}, errInput
	}
	tmpl, ok := s.templates[input.TemplateID]
	if !ok {
		return launchSpec{}, errInput
	}
	cpus := tmpl.VCPUCount
	if input.VCPUCount != nil {
		cpus = *input.VCPUCount
	}
	memory := tmpl.MemoryMiB
	if input.MemoryMiB != nil {
		memory = *input.MemoryMiB
	}
	if cpus < 1 || cpus > tmpl.MaxVCPUCount || memory < tmpl.MemoryMiB || memory > tmpl.MaxMemoryMiB || memory%128 != 0 {
		return launchSpec{}, errInput
	}
	return launchSpec{
		TemplateID: tmpl.ID, TTL: input.TTL, VCPUs: cpus, MemoryMiB: memory,
		recoveryCgroup: s.recoveryCgroup, networked: tmpl.Egress != nil,
	}, nil
}

func (s *supervisor) begin(owner, key string, launch launchSpec) (string, creation, bool, error) {
	s.admission.Lock()
	defer s.admission.Unlock()
	if !s.ready.Load() {
		return "", creation{}, false, errUnavailable
	}
	return s.records.begin(owner, key, launch, s.lookup, func(id string) error {
		if s.disk == nil {
			return nil
		}
		return s.disk.reserve(id, s.disk.copyBytes(s.templates[launch.TemplateID]))
	})
}

func (s *supervisor) quiesce() {
	s.admission.Lock()
	s.ready.Store(false)
	s.admission.Unlock()
}

func (s *supervisor) provision(r *http.Request, key string, entry creation) creation {
	expires, err := s.start(r.Context(), entry.ID, launchSpec{
		TemplateID: entry.TemplateID, TTL: entry.TTL, VCPUs: entry.VCPUs, MemoryMiB: entry.MemoryMiB,
	})
	entry.Expires, entry.Status = expires, http.StatusCreated
	if err != nil {
		f := classify(err)
		entry.Status, entry.Code = f.status, f.code
	}
	if err := s.records.finish(key, entry); err != nil {
		entry.Status, entry.Code = http.StatusBadGateway, "outcome_unknown"
	}
	return entry
}

func writeCreation(w http.ResponseWriter, entry creation) {
	if entry.Status != http.StatusCreated {
		writeProblem(w, fault{entry.Status, entry.Code})
		return
	}
	w.Header().Set("Location", "/v1/sandboxes/"+entry.ID)
	writeJSON(w, http.StatusCreated, "application/json", sandboxReply{ID: entry.ID, State: "ready", ExpiresAt: entry.Expires})
}

func (s *supervisor) find(id, owner string) (session, error) {
	if !idPattern.MatchString(id) || !s.records.known(id) {
		return nil, errMissing
	}
	storedOwner, exists := s.records.owner(id)
	if !exists || storedOwner != owner {
		return nil, errMissing
	}
	instance, ok := s.lookup(id)
	if !ok {
		return nil, errClosed
	}
	return instance, nil
}

func (s *supervisor) inspect(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !requireScope(r, access.ScopeSandboxRead) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	instance, err := s.find(id, principalFor(r).ID)
	if errors.Is(err, errClosed) {
		writeJSON(w, http.StatusOK, "application/json", sandboxReply{ID: id, State: "released"})
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	expires, closing := instance.Status()
	state := "ready"
	if closing {
		state = "closing"
	}
	writeJSON(w, http.StatusOK, "application/json", sandboxReply{ID: id, State: state, ExpiresAt: expires})
}

func (s *supervisor) stop(w http.ResponseWriter, r *http.Request) {
	if !requireScope(r, access.ScopeSandboxStop) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	instance, err := s.find(r.PathValue("id"), principalFor(r).ID)
	if errors.Is(err, errClosed) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	if s.transfers != nil {
		s.transfers.invalidateSandbox(r.PathValue("id"))
	}
	exit, err := instance.Stop(r.Context())
	if exit.Released {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil && r.Context().Err() != nil {
		writeError(w, r.Context().Err())
		return
	}
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusAccepted)
}

func (s *supervisor) exec(w http.ResponseWriter, r *http.Request) {
	if !requireScope(r, access.ScopeSandboxExec) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return
	}
	instance, err := s.find(r.PathValue("id"), principalFor(r).ID)
	if err != nil {
		writeError(w, err)
		return
	}
	var input sandbox.Command
	if err := decodeJSON(w, r, &input, maxJSON); err != nil {
		writeError(w, err)
		return
	}
	result, err := instance.Exec(r.Context(), input)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, "application/json", result)
}

func (s *supervisor) file(w http.ResponseWriter, r *http.Request) (session, string, bool) {
	scope := access.ScopeSandboxFilesRead
	if r.Method == http.MethodPut {
		scope = access.ScopeSandboxFilesWrite
	}
	if !requireScope(r, scope) {
		writeProblem(w, fault{http.StatusForbidden, "forbidden"})
		return nil, "", false
	}
	instance, err := s.find(r.PathValue("id"), principalFor(r).ID)
	if err != nil {
		writeError(w, err)
		return nil, "", false
	}
	path, err := requestPath(r.URL.RawQuery)
	if err != nil {
		writeError(w, err)
		return nil, "", false
	}
	return instance, path, true
}

func (s *supervisor) writeFile(w http.ResponseWriter, r *http.Request) {
	instance, path, ok := s.file(w, r)
	if !ok {
		return
	}
	source, err := binaryBody(w, r, sandbox.MaxFileBytes)
	if err == nil {
		var data []byte
		data, err = io.ReadAll(source)
		if err == nil {
			err = instance.WriteFile(r.Context(), path, data)
		}
	}
	if err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *supervisor) readFile(w http.ResponseWriter, r *http.Request) {
	instance, path, ok := s.file(w, r)
	if !ok {
		return
	}
	data, err := instance.ReadFile(r.Context(), path)
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	// #nosec G705 -- arbitrary bytes are intentionally served as octet-stream with nosniff, never as HTML.
	if _, err := w.Write(data); err != nil {
		return
	}
}

func (s *supervisor) upload(w http.ResponseWriter, r *http.Request) {
	instance, path, ok := s.file(w, r)
	if !ok {
		return
	}
	source, err := binaryBody(w, r, sandbox.MaxStreamBytes)
	if err == nil {
		err = instance.Upload(r.Context(), path, source)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// downloadWriter defers status 200 until bytes arrive. Even partial
// transfers report an integrity result in the trailer, not a second status.
type downloadWriter struct {
	response http.ResponseWriter
	started  bool
}

func (d *downloadWriter) start() {
	if !d.started {
		d.started = true
		d.response.Header().Set("Content-Type", "application/octet-stream")
		d.response.Header().Set("Trailer", resultTrailer)
		d.response.WriteHeader(http.StatusOK)
	}
}

func (d *downloadWriter) Write(p []byte) (int, error) {
	d.start()
	return d.response.Write(p)
}

func (s *supervisor) download(w http.ResponseWriter, r *http.Request) {
	instance, path, ok := s.file(w, r)
	if !ok {
		return
	}
	dest := downloadWriter{response: w}
	err := instance.Download(r.Context(), path, &dest)
	if err != nil && !dest.started {
		writeError(w, err)
		return
	}
	dest.start()
	result := "ok"
	if err != nil {
		result = classify(err).code
	}
	w.Header().Set(resultTrailer, result)
}
