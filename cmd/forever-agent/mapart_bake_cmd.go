package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pjerra/forever-agent/internal/mapart"
)

const mapartBakeUsage = "usage: forever-agent mapart-bake --casc <install> --product wowf --db2 <dir> --out <dir> --maps 0,1 [--check] [--verbose]\n" +
	"  bakes the client-only map-art source folder the dashboard's export_mapart.py reads (maps.json and its\n" +
	"  minimap tiles, atlas.json, city.json, zone/947_full.png, zones.json, zone_shapes.json, atlas_fill_<id>.png)\n" +
	"  --casc is the CASC install folder holding .build.info; --product picks its row (default wowf)\n" +
	"  --db2 is the server's dbc/<locale> folder holding Map.db2; --out is a folder to create or an empty one\n" +
	"  --check verifies a finished --out folder and writes nothing; --verbose logs every phase and skipped tile"

// mapartBakeCmd bakes the map-art source folder from the client install and the server's DB2, with no add-on and
// no extracted client files: the WDT, ADT, minimap and map-art textures are read from CASC by FileDataID.
func mapartBakeCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mapart-bake", flag.ContinueOnError)
	fs.SetOutput(stderr)
	casc := fs.String("casc", "", "the CASC install folder, holding .build.info")
	product := fs.String("product", "wowf", "the .build.info product row to read")
	db2Dir := fs.String("db2", "", "the server's dbc/<locale> folder holding Map.db2")
	out := fs.String("out", "", "the folder to bake into; it must not exist or be empty")
	mapsFlag := fs.String("maps", "", "the Map.db2 ids to bake, comma separated (for example 0,1)")
	check := fs.Bool("check", false, "verify a finished --out folder instead of baking; writes nothing")
	verbose := fs.Bool("verbose", false, "log every phase and every skipped tile to stderr")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, mapartBakeUsage)
		return exitUsage
	}
	if *out == "" || !filepath.IsAbs(expandHome(*out)) {
		fmt.Fprintln(stderr, "mapart-bake: --out must be an absolute path")
		fmt.Fprintln(stderr, mapartBakeUsage)
		return exitUsage
	}
	ids, err := parseMapIDs(*mapsFlag)
	if err != nil {
		fmt.Fprintln(stderr, "mapart-bake:", err)
		return exitUsage
	}
	opts := mapart.Options{
		CASCInstall: expandHome(*casc),
		Product:     *product,
		DB2Dir:      expandHome(*db2Dir),
		OutDir:      expandHome(*out),
		Maps:        ids,
		Check:       *check,
	}
	if *verbose {
		opts.Logf = func(format string, args ...any) { fmt.Fprintf(stderr, format+"\n", args...) }
	}

	if *check {
		if _, err := os.Stat(opts.OutDir); err != nil {
			fmt.Fprintln(stderr, "mapart-bake:", err)
			return 1
		}
		if err := mapart.Run(ctx, opts); err != nil {
			fmt.Fprintln(stderr, "mapart-bake:", err)
			return 1
		}
		fmt.Fprintf(stdout, "mapart-bake: %s: check passed\n", opts.OutDir)
		return exitOK
	}

	if err := checkInstall(opts.CASCInstall, opts.DB2Dir); err != nil {
		fmt.Fprintln(stderr, "mapart-bake:", err)
		return exitUsage
	}
	if err := mapart.Run(ctx, opts); err != nil {
		fmt.Fprintln(stderr, "mapart-bake:", err)
		return 1
	}
	fmt.Fprintf(stdout, "mapart-bake: baked maps %s into %s\n", joinIDs(ids), opts.OutDir)
	return exitOK
}

// checkInstall refuses the two folders a bake cannot start without, before anything is read: --casc must hold a
// .build.info and --db2 a Map.db2, so a wrong path is a usage error rather than a half run.
func checkInstall(cascDir, db2 string) error {
	if cascDir == "" {
		return fmt.Errorf("--casc is required: the CASC install folder holding .build.info")
	}
	fi, err := os.Stat(filepath.Join(cascDir, ".build.info"))
	if err != nil || fi.IsDir() {
		return fmt.Errorf("%s is not a CASC install: no .build.info", cascDir)
	}
	if db2 == "" {
		return fmt.Errorf("--db2 is required: the server's dbc/<locale> folder holding Map.db2")
	}
	fi, err = os.Stat(filepath.Join(db2, "Map.db2"))
	if err != nil || fi.IsDir() {
		return fmt.Errorf("%s has no Map.db2", db2)
	}
	return nil
}

// parseMapIDs reads the --maps list: at least one Map.db2 id, comma separated.
func parseMapIDs(s string) ([]uint32, error) {
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("--maps is required: the Map.db2 ids to bake, comma separated")
	}
	var out []uint32
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("--maps %q has an empty id", s)
		}
		v, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("--maps %q: %q is not a map id", s, part)
		}
		out = append(out, uint32(v))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--maps is required: the Map.db2 ids to bake, comma separated")
	}
	return out, nil
}

// joinIDs prints the requested ids the way the flag read them.
func joinIDs(ids []uint32) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatUint(uint64(id), 10)
	}
	return strings.Join(parts, ", ")
}
