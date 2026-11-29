package casc

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testTACTEntry is one row of a synthetic TACT archive index.
type testTACTEntry struct {
	key     []byte
	archive uint32
	offset  uint64
	size    uint32
}

// testTACTIndex builds an archive index: 4096-byte pages of entries, a table of contents with the last key of each
// page and a 28-byte footer. offsetBytes is 6 for the archive-group index and 4 for a per-archive index.
func testTACTIndex(entries []testTACTEntry, offsetBytes int) []byte {
	sort.Slice(entries, func(i, j int) bool { return bytes.Compare(entries[i].key, entries[j].key) < 0 })
	const ekeyLen, sizeBytes, hashBytes = 16, 4, 8
	entrySize := ekeyLen + sizeBytes + offsetBytes
	perPage := cdnPageSize / entrySize
	pages := (len(entries) + perPage - 1) / perPage
	b := make([]byte, 0, pages*cdnPageSize+pages*(ekeyLen+hashBytes)+tactFooterSize)
	last := make([][]byte, pages)
	for p := 0; p < pages; p++ {
		page := make([]byte, 0, cdnPageSize)
		for i := p * perPage; i < len(entries) && i < (p+1)*perPage; i++ {
			e := entries[i]
			if len(e.key) != ekeyLen {
				panic("test TACT key is not 16 bytes")
			}
			var sz [4]byte
			binary.BigEndian.PutUint32(sz[:], e.size)
			raw := e.offset
			if offsetBytes == 6 {
				raw = uint64(e.archive)<<32 | e.offset&0xffffffff
			}
			page = append(page, e.key...)
			page = append(page, sz[:]...)
			for k := offsetBytes - 1; k >= 0; k-- {
				page = append(page, byte(raw>>(8*k)))
			}
			last[p] = e.key
		}
		page = append(page, make([]byte, cdnPageSize-len(page))...)
		b = append(b, page...)
	}
	for _, key := range last {
		b = append(b, key...)
	}
	for range last {
		b = append(b, make([]byte, hashBytes)...)
	}
	footer := make([]byte, tactFooterSize)
	footer[8] = 1
	footer[11] = 4
	footer[12] = byte(offsetBytes)
	footer[13] = sizeBytes
	footer[14] = ekeyLen
	footer[15] = hashBytes
	binary.LittleEndian.PutUint32(footer[16:], uint32(len(entries)))
	b = append(b, footer...)
	return b
}

func keyBucket(k []byte) byte {
	var i byte
	for j := 0; j < 9; j++ {
		i ^= k[j]
	}
	return (i & 0xf) ^ (i >> 4)
}

func localSpan(encoded []byte) []byte {
	span := make([]byte, 30)
	binary.LittleEndian.PutUint32(span[16:], uint32(30+len(encoded)))
	return append(span, encoded...)
}

// cdnTest is a synthetic install with one root FileDataID whose content is only on a fake CDN.
type cdnTest struct {
	dir        string
	cacheDir   string
	archiveKey string
	span       []byte // the raw BLTE span on the CDN
	targetFDID uint32
	ckey, ekey []byte
	server     *httptest.Server
	body       []byte
	requests   atomic.Int64
	failFirst  atomic.Int32
	lastUA     string
	lastRange  string
	lastAccept string
}

func (c *cdnTest) handler(w http.ResponseWriter, r *http.Request) {
	c.requests.Add(1)
	c.lastUA = r.UserAgent()
	c.lastRange = r.Header.Get("Range")
	c.lastAccept = r.Header.Get("Accept-Encoding")
	if c.failFirst.Load() > 0 {
		c.failFirst.Add(-1)
		http.Error(w, "try again", http.StatusServiceUnavailable)
		return
	}
	http.ServeContent(w, r, "archive", time.Time{}, bytes.NewReader(c.body))
}

// newCDNTest builds the synthetic install and fake CDN for one payload. Only the root and encoding files are local;
// the payload's span exists only in the fake archive.
func newCDNTest(t *testing.T, payload []byte) *cdnTest {
	t.Helper()
	const targetFDID = 700001
	encoded := testBlteSingle('N', payload)
	ckey, ekey := sum16(payload), sum16(encoded)
	rootBytes := testRoot(0, []testRootBlock{{
		contentFlags: 0x08, localeFlags: 0x02,
		ids: []uint32{targetFDID}, ckeys: [][]byte{ckey}, names: []uint64{0},
	}})
	rootCKey, rootEncoded := sum16(rootBytes), testBlteZ(rootBytes)
	rootEKey := sum16(rootEncoded)
	encEntries := []testEncEntry{{ckey: ckey, ekey: ekey}, {ckey: rootCKey, ekey: rootEKey}}
	sort.Slice(encEntries, func(i, j int) bool { return bytes.Compare(encEntries[i].ckey, encEntries[j].ckey) < 0 })
	encBytes := testEncodingFile([][]testEncEntry{encEntries})
	encCKey, encEncoded := sum16(encBytes), testBlteZ(encBytes)
	encEKey := sum16(encEncoded)
	rootSpan, encSpan := localSpan(rootEncoded), localSpan(encEncoded)
	data := append(append([]byte{}, rootSpan...), encSpan...)

	const buildKey = "00112233445566778899aabbccddeeff"
	const cdnKey = "ffeeddccbbaa99887766554433221100"
	archiveKey := hex.EncodeToString(sum16([]byte("archive")))
	groupKey := hex.EncodeToString(sum16([]byte("group")))
	dir := t.TempDir()
	writeBuildInfoCDN(t, dir, buildKey, cdnKey, "tpr/wow", "")
	writeConfig(t, dir, buildKey, strings.Join([]string{
		"root = " + hex.EncodeToString(rootCKey),
		"encoding = " + hex.EncodeToString(encCKey) + " " + hex.EncodeToString(encEKey),
	}, "\n")+"\n")
	writeConfig(t, dir, cdnKey, "archive-group = "+groupKey+"\narchives = "+archiveKey+"\n")
	dataDir := filepath.Join(dir, "Data", "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "data.000"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	byBucket := map[byte][]testIdxEntry{}
	for _, s := range []struct {
		key  []byte
		span []byte
		at   uint64
	}{{rootEKey, rootSpan, 0}, {encEKey, encSpan, uint64(len(rootSpan))}} {
		k9 := key9(s.key)
		byBucket[keyBucket(s.key[:])] = append(byBucket[keyBucket(s.key[:])], testIdxEntry{
			key: k9, archive: 0, offset: s.at, size: uint32(len(s.span)),
		})
	}
	for b, entries := range byBucket {
		writeIdx(t, dataDir, b, 0x2f, entries)
	}
	indicesDir := filepath.Join(dir, "Data", "indices")
	if err := os.MkdirAll(indicesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	groupIndex := testTACTIndex([]testTACTEntry{{key: ekey, archive: 0, offset: 128, size: uint32(len(encoded))}}, 6)
	if err := os.WriteFile(filepath.Join(indicesDir, groupKey+".index"), groupIndex, 0o644); err != nil {
		t.Fatal(err)
	}
	c := &cdnTest{
		dir: dir, cacheDir: filepath.Join(dir, "cache"), archiveKey: archiveKey,
		span: encoded, targetFDID: targetFDID, ckey: ckey, ekey: ekey,
		body: append(make([]byte, 128), encoded...),
	}
	c.server = httptest.NewServer(http.HandlerFunc(c.handler))
	t.Cleanup(c.server.Close)
	writeBuildInfoCDN(t, dir, buildKey, cdnKey, "tpr/wow", c.server.URL)
	return c
}

func writeBuildInfoCDN(t *testing.T, dir, buildKey, cdnKey, cdnPath, server string) {
	t.Helper()
	header := "Branch!STRING:0|Active!DEC:1|Build Key!HEX:16|CDN Key!HEX:16|CDN Path!STRING:0|CDN Hosts!STRING:0|CDN Servers!STRING:0|Product!STRING:0|Version!STRING:0"
	row := fmt.Sprintf("eu|1|%s|%s|%s||%s|wow|1.18.1", buildKey, cdnKey, cdnPath, server)
	if err := os.WriteFile(filepath.Join(dir, ".build.info"), []byte(header+"\n"+row+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (c *cdnTest) open(t *testing.T, opts CDNOptions) *Storage {
	t.Helper()
	if opts.CacheDir == "" {
		opts.CacheDir = c.cacheDir
	}
	if opts.RetryDelay == 0 {
		opts.RetryDelay = time.Millisecond
	}
	s, err := OpenWithOptions(c.dir, "wow", opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func (c *cdnTest) cachePath() string {
	h := hex.EncodeToString(c.ekey)
	return filepath.Join(c.cacheDir, h[:2], h)
}

func TestTACTIndexFind(t *testing.T) {
	var entries []testTACTEntry
	for i := 0; i < 500; i++ {
		key := bytes.Repeat([]byte{byte(i)}, 16)
		key[15] = byte(i >> 8)
		entries = append(entries, testTACTEntry{key: key, archive: uint32(i % 3), offset: uint64(i) * 1000, size: uint32(100 + i)})
	}
	path := filepath.Join(t.TempDir(), "group.index")
	if err := os.WriteFile(path, testTACTIndex(entries, 6), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{0, 156, 157, 300, 499} {
		e := entries[want]
		off, size, archive, _, ok, err := tactIndexLookup(path, e.key)
		if err != nil || !ok {
			t.Fatalf("entry %d: ok=%v err=%v", want, ok, err)
		}
		if off != e.offset || size != e.size || archive != e.archive {
			t.Errorf("entry %d = archive %d offset %d size %d, want %d/%d/%d", want, archive, off, size, e.archive, e.offset, e.size)
		}
	}
	missing := bytes.Repeat([]byte{0xEE}, 16)
	if _, _, _, _, ok, err := tactIndexLookup(path, missing); err != nil || ok {
		t.Errorf("missing key: ok=%v err=%v", ok, err)
	}
}

func TestCDNFallbackFetchesAndCaches(t *testing.T) {
	payload := []byte("the WMO texture bytes, fetched once")
	c := newCDNTest(t, payload)
	s := c.open(t, CDNOptions{})
	got, err := s.ReadFileDataID(c.targetFDID)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("content = %q, want %q", got, payload)
	}
	if n := c.requests.Load(); n != 1 {
		t.Errorf("%d HTTP requests, want 1", n)
	}
	st := s.CDNStats()
	if st.Requests != 1 || st.Spans != 1 || st.Bytes != int64(len(c.span)) || st.CacheHits != 0 {
		t.Errorf("stats = %+v, want one fetch of %d bytes", st, len(c.span))
	}
	raw, err := os.ReadFile(c.cachePath())
	if err != nil {
		t.Fatalf("cache file: %v", err)
	}
	if !bytes.Equal(raw, c.span) {
		t.Errorf("cache holds %d bytes, want the raw %d-byte span", len(raw), len(c.span))
	}
	if c.lastUA != cdnUserAgent || c.lastAccept != "identity" {
		t.Errorf("request headers User-Agent=%q Accept-Encoding=%q", c.lastUA, c.lastAccept)
	}
	wantRange := fmt.Sprintf("bytes=128-%d", 128+len(c.span)-1)
	if c.lastRange != wantRange {
		t.Errorf("Range=%q, want %q", c.lastRange, wantRange)
	}

	// A second read, and a new Storage on the same cache, are cache hits.
	if _, err := s.ReadFileDataID(c.targetFDID); err != nil {
		t.Fatal(err)
	}
	s2 := c.open(t, CDNOptions{})
	if _, err := s2.ReadFileDataID(c.targetFDID); err != nil {
		t.Fatal(err)
	}
	if n := c.requests.Load(); n != 1 {
		t.Errorf("%d HTTP requests after cache hits, want 1", n)
	}
	if hit := s.CDNStats().CacheHits; hit != 1 {
		t.Errorf("first storage cache hits = %d, want 1", hit)
	}
	if hit := s2.CDNStats().CacheHits; hit != 1 {
		t.Errorf("second storage cache hits = %d, want 1", hit)
	}
}

func TestCDNFallbackRetries(t *testing.T) {
	c := newCDNTest(t, []byte("retry me"))
	c.failFirst.Store(2)
	s := c.open(t, CDNOptions{RetryDelay: time.Millisecond})
	if _, err := s.ReadFileDataID(c.targetFDID); err != nil {
		t.Fatal(err)
	}
	if n := c.requests.Load(); n != 3 {
		t.Errorf("%d requests, want two failures and one success", n)
	}
	if st := s.CDNStats(); st.Requests != 3 || st.Spans != 1 {
		t.Errorf("stats = %+v, want 3 requests and 1 span", st)
	}
}

func TestCDNFallbackVerifiesContentKey(t *testing.T) {
	payload := bytes.Repeat([]byte{0x11}, 64)
	c := newCDNTest(t, payload)
	corrupt := bytes.Repeat([]byte{0x22}, len(payload))
	c.body = append(make([]byte, 128), testBlteSingle('N', corrupt)...)
	s := c.open(t, CDNOptions{})
	if _, err := s.ReadFileDataID(c.targetFDID); err == nil || !strings.Contains(err.Error(), "root says") {
		t.Fatalf("corrupt content error = %v, want a content-key mismatch", err)
	}
	if _, err := os.Stat(c.cachePath()); !os.IsNotExist(err) {
		t.Errorf("a failed verification left a cache file (%v)", err)
	}
}

func TestCDNFallbackCorruptCacheRefetches(t *testing.T) {
	c := newCDNTest(t, []byte("cache me again"))
	if err := os.MkdirAll(filepath.Dir(c.cachePath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.cachePath(), []byte("not a BLTE span"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := c.open(t, CDNOptions{})
	if _, err := s.ReadFileDataID(c.targetFDID); err != nil {
		t.Fatal(err)
	}
	if n := c.requests.Load(); n != 1 {
		t.Errorf("%d requests, want one refetch after the corrupt cache", n)
	}
}

func TestCDNNoCDNStaysLocal(t *testing.T) {
	c := newCDNTest(t, []byte("local only"))
	s := c.open(t, CDNOptions{Disabled: true})
	if _, err := s.ReadFileDataID(c.targetFDID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled fallback error = %v, want ErrNotFound", err)
	}
	if n := c.requests.Load(); n != 0 {
		t.Errorf("%d HTTP requests with the fallback disabled", n)
	}
}

func TestCDNConcurrencyCap(t *testing.T) {
	for in, want := range map[int]int{0: 4, 1: 1, 4: 4, 9: 4, -2: 4} {
		if got := cdnConcurrency(in); got != want {
			t.Errorf("cdnConcurrency(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestExpandCDNCacheDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := expandCDNCacheDir("~/forever-agent/cdn-cache")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "forever-agent", "cdn-cache"); got != want {
		t.Errorf("expanded %q, want %q", got, want)
	}
	if got, _ := expandCDNCacheDir(""); got != filepath.Join(home, "forever-agent", "cdn-cache") {
		t.Errorf("empty cache dir = %q", got)
	}
	if got, _ := expandCDNCacheDir("/var/tmp/c"); got != "/var/tmp/c" {
		t.Errorf("absolute cache dir = %q", got)
	}
}

func TestCDNBases(t *testing.T) {
	row := BuildRow{values: map[string]string{
		"CDN Servers": "http://a.example/?maxhosts=8 https://b.example/path",
		"CDN Hosts":   "c.example d.example/path",
	}}
	got := cdnBases(row)
	want := []string{"https://b.example", "https://c.example", "https://d.example", "http://a.example"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("bases = %v, want %v", got, want)
	}
}

func TestCDNStatsZeroWithoutFallback(t *testing.T) {
	s := &Storage{}
	if st := s.CDNStats(); st != (CDNStats{}) {
		t.Errorf("stats = %+v, want zero", st)
	}
}
