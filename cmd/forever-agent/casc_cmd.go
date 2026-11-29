package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/pjerra/forever-agent/internal/casc"
)

const cascCatUsage = "usage: forever-agent casc-cat --install <install dir> [--product P] --fdid N --out FILE [--cdn-cache DIR | --no-cdn]\n" +
	"  writes the one file the install's root names with FileDataID N; --out must not exist yet\n" +
	"  --install is the CASC install folder holding .build.info; --product picks its row when several are active\n" +
	"  --cdn-cache caches spans fetched from the build's CDN (default ~/forever-agent/cdn-cache); --no-cdn keeps it local"

// cascCatCmd writes one CASC file by FileDataID: the live check for the native reader, whose encoding and root tables
// nothing else reads yet.
func cascCatCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("casc-cat", flag.ContinueOnError)
	fs.SetOutput(stderr)
	install := fs.String("install", "", "the CASC install folder, holding .build.info")
	product := fs.String("product", "", "the .build.info product row to read; the only active row by default")
	fdid := fs.Uint64("fdid", 0, "the FileDataID of the file to write")
	out := fs.String("out", "", "the file to write; an existing file is refused")
	cacheDir := fs.String("cdn-cache", casc.DefaultCDNCacheDir, "cache for spans fetched from the build's CDN; ~ is expanded")
	noCDN := fs.Bool("no-cdn", false, "do not fetch a file the local install does not hold")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "fdid" {
			given = true
		}
	})
	if fs.NArg() != 0 || *install == "" || *out == "" || !given || *fdid > math.MaxUint32 {
		fmt.Fprintln(stderr, cascCatUsage)
		return exitUsage
	}
	// The output file is created exclusively first: a path that already holds a file is refused before any install is
	// opened, and a failed read removes the empty file again.
	f, err := os.OpenFile(expandHome(*out), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		fmt.Fprintln(stderr, "casc-cat:", err)
		return 1
	}
	written := false
	defer func() {
		if !written {
			f.Close()
			os.Remove(f.Name())
		}
	}()
	opts := casc.DefaultCDNOptions()
	opts.CacheDir = *cacheDir
	opts.Disabled = *noCDN
	s, err := casc.OpenWithOptions(expandHome(*install), *product, opts)
	if err != nil {
		fmt.Fprintln(stderr, "casc-cat:", err)
		return 1
	}
	defer s.Close()
	data, err := s.ReadFileDataID(uint32(*fdid))
	if err != nil {
		fmt.Fprintln(stderr, "casc-cat:", err)
		return 1
	}
	if _, err := f.Write(data); err != nil {
		fmt.Fprintln(stderr, "casc-cat:", err)
		return 1
	}
	if err := f.Close(); err != nil {
		fmt.Fprintln(stderr, "casc-cat:", err)
		return 1
	}
	written = true
	if st := s.CDNStats(); st.Spans > 0 || st.CacheHits > 0 {
		fmt.Fprintf(stdout, "casc-cat: FileDataID %d, %d bytes (CDN: %d fetched, %d cached, %d bytes, %s)\n",
			*fdid, len(data), st.Spans, st.CacheHits, st.Bytes, st.Duration.Round(time.Millisecond))
	} else {
		fmt.Fprintf(stdout, "casc-cat: FileDataID %d, %d bytes\n", *fdid, len(data))
	}
	return exitOK
}
