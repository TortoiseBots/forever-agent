package casc

// The CDN fallback reads a file the local CASC install does not hold from the build's own content distribution
// network. It is opt-in: Open stays local-only and OpenWithOptions turns it on, with a cache directory for the raw
// fetched spans. Everything fetched is the user's own client data for their own install; it is never committed or
// served to another machine. Fetches are polite: at most four at a time, three attempts per host with backoff, one
// range per span, and a generic forever-agent user agent.

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultCDNCacheDir is where fetched spans are cached when no directory is given. ~ is expanded to the user's home.
const DefaultCDNCacheDir = "~/forever-agent/cdn-cache"

const (
	cdnUserAgent       = "forever-agent"
	cdnMaxConcurrent   = 4
	cdnAttemptsPerHost = 3
	cdnRequestTimeout  = 2 * time.Minute
	cdnRetryBase       = 250 * time.Millisecond
	cdnMaxRetryDelay   = 2 * time.Second
	cdnPageSize        = 4096
)

// CDNOptions controls the fallback. The zero value is the default policy with the default cache directory; set
// Disabled to stay local-only. HTTPClient, UserAgent, MaxConcurrent and RetryDelay exist for tests and for a caller
// that already has a configured client.
type CDNOptions struct {
	Disabled      bool
	CacheDir      string
	HTTPClient    *http.Client
	UserAgent     string
	MaxConcurrent int
	RetryDelay    time.Duration
}

// DefaultCDNOptions is the fallback enabled with the default cache directory.
func DefaultCDNOptions() CDNOptions { return CDNOptions{CacheDir: DefaultCDNCacheDir} }

// CDNStats is what the fallback did: HTTP attempts, successful spans, raw bytes fetched, cache hits, and the wall time
// spent in the fetch path (cache hits excluded).
type CDNStats struct {
	Requests  int64
	Spans     int64
	Bytes     int64
	CacheHits int64
	Duration  time.Duration
}

// cdnSource is the fallback of one open install: its CDN hosts and path, the build's archive list and group index,
// and the cache directory. A source whose initErr is set leaves local reads alone and fails a remote read with that
// reason.
type cdnSource struct {
	client     *http.Client
	userAgent  string
	bases      []string
	path       string
	archives   []string
	groupPath  string
	indicesDir string
	cacheDir   string
	sem        chan struct{}
	retryDelay time.Duration
	initErr    error

	mu sync.Mutex
	st CDNStats
}

// newCDNSource builds the fallback from the selected build row and the install's Data/indices. A missing CDN host,
// config or cache directory is kept in initErr instead of failing OpenWithOptions, so local files still read.
func newCDNSource(installDir string, row BuildRow, opts CDNOptions) *cdnSource {
	c := &cdnSource{
		client:     opts.HTTPClient,
		userAgent:  opts.UserAgent,
		path:       strings.Trim(strings.TrimSpace(row.Get("CDN Path")), "/"),
		indicesDir: filepath.Join(installDir, "Data", "indices"),
		sem:        make(chan struct{}, cdnConcurrency(opts.MaxConcurrent)),
		retryDelay: opts.RetryDelay,
	}
	if c.client == nil {
		c.client = &http.Client{Timeout: cdnRequestTimeout}
	}
	if c.userAgent == "" {
		c.userAgent = cdnUserAgent
	}
	if c.retryDelay == 0 {
		c.retryDelay = cdnRetryBase
	}
	c.bases = cdnBases(row)
	dir, err := expandCDNCacheDir(opts.CacheDir)
	if err != nil {
		c.initErr = err
		return c
	}
	c.cacheDir = dir
	if err := os.MkdirAll(c.cacheDir, 0o755); err != nil {
		c.initErr = fmt.Errorf("CDN cache directory %s: %w", c.cacheDir, err)
		return c
	}
	if c.path == "" {
		c.initErr = fmt.Errorf("the build row has no CDN Path")
		return c
	}
	if len(c.bases) == 0 {
		c.initErr = fmt.Errorf("the build row has no CDN host")
		return c
	}
	key := strings.TrimSpace(row.Get("CDN Key"))
	if values, err := readCDNConfig(installDir, key); err == nil {
		c.archives = append(c.archives, values["archives"]...)
		if group := firstToken(values["archive-group"]); group != "" {
			path := filepath.Join(c.indicesDir, group+".index")
			if _, err := os.Stat(path); err == nil {
				c.groupPath = path
			}
		}
	}
	if c.groupPath == "" && len(c.archives) == 0 {
		// Without a group index and archive list the fallback can still scan every per-archive index.
		if entries, err := os.ReadDir(c.indicesDir); err != nil || len(entries) == 0 {
			c.initErr = fmt.Errorf("no CDN archive indices in %s", c.indicesDir)
		}
	}
	return c
}

// cdnConcurrency maps the option to the polite range 1..4.
func cdnConcurrency(n int) int {
	if n <= 0 {
		return cdnMaxConcurrent
	}
	if n > cdnMaxConcurrent {
		return cdnMaxConcurrent
	}
	return n
}

// cdnBases lists scheme://host bases for this build. CDN Servers URLs are used first (https before http), then the
// bare CDN Hosts over https. A URL with a path or query contributes only its scheme and host.
func cdnBases(row BuildRow) []string {
	var https, http []string
	seen := map[string]bool{}
	add := func(base string, secure bool) {
		if base == "" || seen[strings.ToLower(base)] {
			return
		}
		seen[strings.ToLower(base)] = true
		if secure {
			https = append(https, base)
		} else {
			http = append(http, base)
		}
	}
	for _, token := range strings.Fields(row.Get("CDN Servers")) {
		u, err := url.Parse(token)
		if err != nil || u.Host == "" {
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme == "" {
			scheme = "https"
		}
		if scheme != "http" && scheme != "https" {
			continue
		}
		add(scheme+"://"+u.Host, scheme == "https")
	}
	for _, token := range strings.Fields(row.Get("CDN Hosts")) {
		host := token
		if u, err := url.Parse(token); err == nil && u.Host != "" {
			host = u.Host
		} else if i := strings.IndexAny(host, "/?"); i >= 0 {
			host = host[:i]
		}
		if host == "" {
			continue
		}
		add("https://"+host, true)
	}
	return append(https, http...)
}

// expandCDNCacheDir expands a leading ~ and returns the cache root, or the default when dir is empty.
func expandCDNCacheDir(dir string) (string, error) {
	if dir == "" {
		dir = DefaultCDNCacheDir
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("CDN cache directory: %w", err)
		}
		if dir == "~" {
			dir = home
		} else {
			dir = filepath.Join(home, dir[2:])
		}
	}
	return filepath.Clean(dir), nil
}

// readCDNConfig reads the CDN configuration the row's CDN Key names. Unlike the build config it has no encoding/root
// pair, so it is read as plain key/value text.
func readCDNConfig(installDir, key string) (map[string][]string, error) {
	h := strings.ToLower(strings.TrimSpace(key))
	if len(h) != 32 {
		return nil, fmt.Errorf("CDN Key %q is not 32 hex characters", key)
	}
	if _, err := hex.DecodeString(h); err != nil {
		return nil, fmt.Errorf("CDN Key %q is not hex: %w", key, err)
	}
	data, err := os.ReadFile(filepath.Join(installDir, "Data", "config", h[:2], h[2:4], h))
	if err != nil {
		return nil, err
	}
	return parseConfigValues(data), nil
}

func firstToken(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

// read returns the decoded content for ekey after verifying it hashes to ckey. The raw fetched BLTE span is cached
// under its encoding key; a cache hit is decoded and verified the same way.
func (c *cdnSource) read(ekey, ckey []byte) ([]byte, error) {
	if c.initErr != nil {
		return nil, fmt.Errorf("CDN fallback: %w", c.initErr)
	}
	if len(ekey) < 16 || len(ckey) != 16 {
		return nil, fmt.Errorf("CDN fallback: a key is not 16 bytes")
	}
	path := c.cachePath(ekey)
	if data, ok := c.cached(path, ckey); ok {
		return data, nil
	}
	archive, offset, size, err := c.lookup(ekey)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	raw, err := c.fetch(archive, offset, size)
	c.mu.Lock()
	c.st.Duration += time.Since(start)
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out, err := DecodeBLTE(raw)
	if err != nil {
		return nil, fmt.Errorf("CDN span for encoding key %x: %w", ekey[:16], err)
	}
	if got := md5.Sum(out); !bytes.Equal(got[:], ckey) {
		return nil, fmt.Errorf("CDN span decodes to content %x, the root says %x", got, ckey)
	}
	c.writeCache(path, raw)
	c.mu.Lock()
	c.st.Spans++
	c.st.Bytes += int64(len(raw))
	c.mu.Unlock()
	return out, nil
}

// cached returns a decoded, verified cache entry: the cached bytes are the raw BLTE span, as fetched from the CDN.
func (c *cdnSource) cached(path string, ckey []byte) ([]byte, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	out, err := DecodeBLTE(raw)
	if err != nil || func() bool { got := md5.Sum(out); return !bytes.Equal(got[:], ckey) }() {
		os.Remove(path) // a truncated or foreign cache entry is fetched again
		return nil, false
	}
	c.mu.Lock()
	c.st.CacheHits++
	c.mu.Unlock()
	return out, true
}

func (c *cdnSource) writeCache(path string, raw []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cdn-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
	}
}

func (c *cdnSource) cachePath(ekey []byte) string {
	h := hex.EncodeToString(ekey[:16])
	return filepath.Join(c.cacheDir, h[:2], h)
}

// lookup finds the archive that holds ekey and the span's offset and encoded size. The archive-group index is the
// fast path; a per-archive index is scanned only when it does not answer.
func (c *cdnSource) lookup(ekey []byte) (string, uint64, uint32, error) {
	if c.groupPath != "" {
		offset, size, archive, _, ok, err := tactIndexLookup(c.groupPath, ekey)
		if err == nil && ok && int(archive) < len(c.archives) {
			return c.archives[archive], offset, size, nil
		}
	}
	entries, err := os.ReadDir(c.indicesDir)
	if err != nil {
		return "", 0, 0, fmt.Errorf("CDN archive indices: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, de := range entries {
		if !de.IsDir() && strings.HasSuffix(de.Name(), ".index") {
			names = append(names, de.Name())
		}
	}
	sort.Strings(names)
	groupName := ""
	if c.groupPath != "" {
		groupName = filepath.Base(c.groupPath)
	}
	var lastErr error
	for _, name := range names {
		if name == groupName {
			continue
		}
		path := filepath.Join(c.indicesDir, name)
		offset, size, _, isGroup, ok, err := tactIndexLookup(path, ekey)
		if err != nil {
			lastErr = err
			continue
		}
		if ok && !isGroup {
			return strings.TrimSuffix(name, ".index"), offset, size, nil
		}
	}
	if lastErr != nil {
		return "", 0, 0, fmt.Errorf("CDN archive indices: %w", lastErr)
	}
	return "", 0, 0, fmt.Errorf("not in the local index or the CDN archive indices")
}

// fetch requests the span's byte range from the build's CDN hosts, one host at a time, with three attempts and
// exponential backoff per host. A 4xx other than 408/429 tries the next host immediately.
func (c *cdnSource) fetch(archive string, offset uint64, size uint32) ([]byte, error) {
	if archive == "" || size == 0 || uint64(size) > maxSpanSize {
		return nil, fmt.Errorf("CDN span of %d bytes is outside 1..%d", size, maxSpanSize)
	}
	if len(archive) < 4 {
		return nil, fmt.Errorf("CDN archive key %q is not four characters", archive)
	}
	c.sem <- struct{}{}
	defer func() { <-c.sem }()
	urlPath := "/" + c.path + "/data/" + archive[:2] + "/" + archive[2:4] + "/" + archive
	var last error
	for _, base := range c.bases {
		for attempt := 0; attempt < cdnAttemptsPerHost; attempt++ {
			if attempt > 0 {
				c.backoff(attempt)
			}
			c.mu.Lock()
			c.st.Requests++
			c.mu.Unlock()
			body, retry, err := c.get(base+urlPath, offset, size)
			if err == nil {
				return body, nil
			}
			last = err
			if !retry {
				break
			}
		}
	}
	if last == nil {
		last = fmt.Errorf("no CDN host")
	}
	return nil, fmt.Errorf("CDN fetch: %w", last)
}

// get performs one range request. retry says whether the same host is worth another attempt.
func (c *cdnSource) get(rawurl string, offset uint64, size uint32) ([]byte, bool, error) {
	req, err := http.NewRequest(http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+uint64(size)-1))
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		retry := resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retry, fmt.Errorf("%s: HTTP %s", rawurl, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(size)+1))
	if err != nil {
		return nil, true, err
	}
	if len(body) != int(size) {
		return nil, true, fmt.Errorf("%s: %d span bytes, want %d", rawurl, len(body), size)
	}
	return body, false, nil
}

func (c *cdnSource) backoff(attempt int) {
	if c.retryDelay <= 0 {
		return
	}
	d := c.retryDelay
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= cdnMaxRetryDelay {
			d = cdnMaxRetryDelay
			break
		}
	}
	time.Sleep(d)
}

func (c *cdnSource) stats() CDNStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

// tactIndex is an open TACT archive index: a footer describes the entry width and count, entries sit in 4096-byte
// pages, and a table of contents stores the last key of each page for binary search.
type tactIndex struct {
	file        *os.File
	pageSize    int
	entrySize   int
	ekeyLen     int
	sizeBytes   int
	offsetBytes int
	hashBytes   int
	count       int
	pages       int
	tocOffset   int64
}

const tactFooterSize = 28

// tactIndexLookup opens one archive index and finds ekey. A group index (six offset bytes) returns the archive index
// in the high 16 bits; a per-archive index returns zero there.
func tactIndexLookup(path string, ekey []byte) (offset uint64, size uint32, archive uint32, group, ok bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, false, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, 0, 0, false, false, err
	}
	if info.Size() < tactFooterSize {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s is %d bytes", path, info.Size())
	}
	var footer [tactFooterSize]byte
	if _, err := f.ReadAt(footer[:], info.Size()-tactFooterSize); err != nil {
		return 0, 0, 0, false, false, err
	}
	version := footer[8]
	if version > 1 {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s has version %d", path, version)
	}
	if footer[9] != 0 || footer[10] != 0 {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s has reserved bytes %x", path, footer[9:11])
	}
	if pageKB := footer[11]; pageKB != 4 {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s has a %d KiB page, want 4", path, pageKB)
	}
	idx := tactIndex{
		file:        f,
		pageSize:    cdnPageSize,
		offsetBytes: int(footer[12]),
		sizeBytes:   int(footer[13]),
		ekeyLen:     int(footer[14]),
		hashBytes:   int(footer[15]),
		count:       int(binary.LittleEndian.Uint32(footer[16:20])),
	}
	if idx.offsetBytes < 4 || idx.offsetBytes > 6 || idx.sizeBytes != 4 || idx.ekeyLen < 1 || idx.ekeyLen > 16 || idx.hashBytes < 1 {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s has entry widths %d/%d/%d/%d", path, idx.offsetBytes, idx.sizeBytes, idx.ekeyLen, idx.hashBytes)
	}
	idx.entrySize = idx.ekeyLen + idx.sizeBytes + idx.offsetBytes
	perPage := idx.pageSize / idx.entrySize
	if perPage == 0 {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s has %d byte entries in a %d byte page", path, idx.entrySize, idx.pageSize)
	}
	idx.pages = (idx.count + perPage - 1) / perPage
	idx.tocOffset = int64(idx.pages) * int64(idx.pageSize)
	tocLen := int64(idx.pages) * int64(idx.ekeyLen+idx.hashBytes)
	if int64(info.Size()) < idx.tocOffset+tocLen+tactFooterSize {
		return 0, 0, 0, false, false, fmt.Errorf("archive index %s is %d bytes, its %d pages need %d", path, info.Size(), idx.pages, idx.tocOffset+tocLen+tactFooterSize)
	}
	if idx.count == 0 {
		return 0, 0, 0, idx.offsetBytes == 6, false, nil
	}
	n := idx.ekeyLen
	if len(ekey) < n {
		n = len(ekey)
	}
	if n == 0 {
		return 0, 0, 0, idx.offsetBytes == 6, false, nil
	}
	target := ekey[:n]
	// Find the first page whose last key is not below the target.
	lo, hi := 0, idx.pages-1
	for lo < hi {
		mid := (lo + hi) / 2
		last, err := idx.tocKey(mid)
		if err != nil {
			return 0, 0, 0, idx.offsetBytes == 6, false, err
		}
		if bytes.Compare(last, target) >= 0 {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	if idx.pages == 0 {
		return 0, 0, 0, idx.offsetBytes == 6, false, nil
	}
	last, err := idx.tocKey(lo)
	if err != nil {
		return 0, 0, 0, idx.offsetBytes == 6, false, err
	}
	if bytes.Compare(last, target) < 0 {
		return 0, 0, 0, idx.offsetBytes == 6, false, nil
	}
	onPage := perPage
	if left := idx.count - lo*perPage; left < onPage {
		onPage = left
	}
	if onPage <= 0 {
		return 0, 0, 0, idx.offsetBytes == 6, false, nil
	}
	buf := make([]byte, onPage*idx.entrySize)
	if _, err := f.ReadAt(buf, int64(lo*idx.pageSize)); err != nil {
		return 0, 0, 0, idx.offsetBytes == 6, false, err
	}
	for i := 0; i < onPage; i++ {
		p := i * idx.entrySize
		if bytes.Equal(buf[p:p+n], target) {
			sz := binary.BigEndian.Uint32(buf[p+idx.ekeyLen:])
			raw := readBE(buf[p+idx.ekeyLen+idx.sizeBytes : p+idx.entrySize])
			if idx.offsetBytes == 6 {
				archive = uint32(raw >> 32)
				offset = raw & 0xffffffff
			} else {
				offset = raw
			}
			return offset, sz, archive, idx.offsetBytes == 6, true, nil
		}
	}
	return 0, 0, 0, idx.offsetBytes == 6, false, nil
}

// tocKey reads the last key of one page. The TOC has two sections: every page's last key, then every page's hash.
func (idx *tactIndex) tocKey(page int) ([]byte, error) {
	key := make([]byte, idx.ekeyLen)
	at := idx.tocOffset + int64(page*idx.ekeyLen)
	if _, err := idx.file.ReadAt(key, at); err != nil {
		return nil, err
	}
	return key, nil
}

func readBE(b []byte) uint64 {
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v
}
