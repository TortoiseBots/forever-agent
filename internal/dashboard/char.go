package dashboard

// GET /api/view3d/char?spec=<base64url JSON> builds one dressed character from the viewer's spec and answers
// the GLB. The client folder and the server's dbc folder are opened once; a character is built at most twice at
// a time and kept under --scene3d-dir/characters/<hash>.glb, so a repeat request is a file read.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/pjerra/forever-agent/internal/casc"
	"github.com/pjerra/forever-agent/internal/scene3d"
)

const (
	characterBuilds  = 2        // concurrent exports: each one reads and composes a few hundred kilobytes
	characterSpecMax = 32 << 10 // a spec is a few hundred bytes; this keeps a hostile query small
)

type characterService struct {
	dir     string
	install string
	product string
	db2Dir  string

	mu       sync.Mutex
	st       *casc.Storage
	cat      *scene3d.CharacterCatalog
	openErr  error
	inflight map[string]*characterBuild
	sem      chan struct{}
}

func newCharacterService(dir, install, product, db2Dir string) *characterService {
	return &characterService{
		dir: dir, install: install, product: product, db2Dir: db2Dir,
		inflight: map[string]*characterBuild{},
		sem:      make(chan struct{}, characterBuilds),
	}
}

func (s *characterService) ready() bool {
	return s.dir != "" && s.install != "" && s.db2Dir != ""
}

// export returns the cached GLB path for a spec, building it once. Concurrent requests for the same character
// wait for the first build instead of racing it.
func (s *characterService) export(spec scene3d.CharacterSpec) (string, error) {
	if !s.ready() {
		return "", errCharacterConfig
	}
	hash, err := scene3d.CharacterHash(spec)
	if err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, "characters", hash+".glb")
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		return path, nil
	}
	s.mu.Lock()
	if b, ok := s.inflight[hash]; ok {
		s.mu.Unlock()
		<-b.done
		return b.path, b.err
	}
	b := &characterBuild{done: make(chan struct{})}
	s.inflight[hash] = b
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.inflight, hash)
		s.mu.Unlock()
		close(b.done)
	}()

	s.sem <- struct{}{}
	defer func() { <-s.sem }()
	st, cat, err := s.open()
	if err != nil {
		b.err = err
		return "", err
	}
	built, err := scene3d.ExportCharacter(st, cat, spec, s.dir)
	if err != nil {
		b.err = err
		return "", err
	}
	b.path = built
	return built, nil
}

type characterBuild struct {
	done chan struct{}
	path string
	err  error
}

func (s *characterService) open() (*casc.Storage, *scene3d.CharacterCatalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st != nil || s.openErr != nil {
		return s.st, s.cat, s.openErr
	}
	cat, err := scene3d.OpenCharacterCatalog(s.db2Dir)
	if err != nil {
		s.openErr = fmt.Errorf("character catalog: %w", err)
		return nil, nil, s.openErr
	}
	st, err := casc.OpenWithOptions(s.install, s.product, casc.DefaultCDNOptions())
	if err != nil {
		s.openErr = err
		return nil, nil, s.openErr
	}
	s.cat, s.st = cat, st
	return st, cat, nil
}

var errCharacterConfig = errors.New("no client: start the dashboard with --install (the CASC install) and --db2 (the server's dbc folder)")

// serveView3DChar answers GET /api/view3d/char?spec=<base64url JSON>.
func serveView3DChar(w http.ResponseWriter, r *http.Request, p *Poller) {
	if !p.chars.ready() {
		http.Error(w, "character export: "+errCharacterConfig.Error(), http.StatusServiceUnavailable)
		return
	}
	param := r.URL.Query().Get("spec")
	if param == "" {
		http.Error(w, "spec is empty: it is the base64url JSON of a character", http.StatusBadRequest)
		return
	}
	if len(param) > characterSpecMax {
		http.Error(w, "spec is too large", http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(param, "="))
	if err != nil {
		if raw, err = base64.URLEncoding.DecodeString(param); err != nil {
			http.Error(w, "spec is not base64url JSON", http.StatusBadRequest)
			return
		}
	}
	var spec scene3d.CharacterSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		http.Error(w, "spec: "+err.Error(), http.StatusBadRequest)
		return
	}
	path, err := p.chars.export(spec)
	if err != nil {
		http.Error(w, "character export: "+err.Error(), http.StatusInternalServerError)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, "character export: "+err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		http.Error(w, "character export: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "model/gltf-binary")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, filepath.Base(path), fi.ModTime(), f)
}
