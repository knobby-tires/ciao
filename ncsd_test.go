// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testTitleID = 0x00040000001B8700

type romSpec struct {
	encrypted bool // scramble the extended header so its hash fails
	noCrypto  bool // set the "not encrypted" flag
	badRomFS  bool // damage the RomFS so its hash fails
	badMagic  bool
}

// buildROM makes a tiny but structurally valid cartridge image:
// header, game partition (0), manual (1) and update data (7)
func buildROM(spec romSpec) []byte {
	const ncchUnits = 10
	put := binary.LittleEndian.PutUint32

	ncch := make([]byte, ncchUnits*mediaUnit)
	copy(ncch[ncchMagicOffset:], "NCCH")
	put(ncch[0x104:], ncchUnits)

	exh := ncch[exheaderOffset : exheaderOffset+exheaderSize]
	copy(exh, "TESTGAME")
	sum := sha256.Sum256(exh)
	copy(ncch[ncchExhdrHashOffset:], sum[:])

	put(ncch[ncchExeFSOffset:], 5)
	put(ncch[0x1A4:], 2)
	put(ncch[ncchExeFSHashSize:], 1)
	for i := 5 * mediaUnit; i < 7*mediaUnit; i++ {
		ncch[i] = byte(i)
	}
	exefsSum := sha256.Sum256(ncch[5*mediaUnit : 6*mediaUnit])
	copy(ncch[ncchExeFSHash:], exefsSum[:])

	put(ncch[ncchRomFSOffset:], 7)
	put(ncch[0x1B4:], 3)
	put(ncch[ncchRomFSHashSize:], 1)
	for i := 7 * mediaUnit; i < 10*mediaUnit; i++ {
		ncch[i] = byte(i * 3)
	}
	romfsSum := sha256.Sum256(ncch[7*mediaUnit : 8*mediaUnit])
	copy(ncch[ncchRomFSHash:], romfsSum[:])

	if spec.badRomFS {
		ncch[7*mediaUnit] ^= 0xFF
	}
	if spec.noCrypto {
		ncch[ncchNoCryptoOffset] |= noCryptoBit
	}
	if spec.encrypted {
		for i := range exh {
			exh[i] ^= 0xFF
		}
	}

	hdr := make([]byte, 0x4000)
	copy(hdr[ncsdMagicOffset:], "NCSD")
	binary.LittleEndian.PutUint64(hdr[ncsdTitleIDOffset:], testTitleID)
	set := func(i int, off, size uint32) {
		e := ncsdTableOffset + i*8
		put(hdr[e:], off)
		put(hdr[e+4:], size)
	}
	set(0, 0x20, ncchUnits)
	set(1, 0x2A, 2)
	set(7, 0x2C, 1)
	if spec.badMagic {
		copy(hdr[ncsdMagicOffset:], "XXXX")
	}

	manual := make([]byte, 2*mediaUnit)
	copy(manual, "MANUAL")
	update := make([]byte, mediaUnit)
	return bytes.Join([][]byte{hdr, ncch, manual, update}, nil)
}

func TestParseNCSD(t *testing.T) {
	data := buildROM(romSpec{})
	info, err := parseNCSD(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if info.TitleID != testTitleID {
		t.Errorf("title ID %016X, want %016X", info.TitleID, uint64(testTitleID))
	}
	var idx []int
	for _, p := range info.Partitions {
		idx = append(idx, p.Index)
	}
	if !slices.Equal(idx, []int{0, 1, 7}) {
		t.Errorf("partitions %v, want [0 1 7]", idx)
	}
	if p := info.Partitions[0]; p.Offset != 0x4000 || p.Size != 0x1400 {
		t.Errorf("partition 0 at 0x%X size 0x%X", p.Offset, p.Size)
	}
}

func TestParseNCSDErrors(t *testing.T) {
	full := buildROM(romSpec{})
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"bad magic", buildROM(romSpec{badMagic: true}), "NCSD magic"},
		{"too small", full[:100], "too small"},
		{"truncated", full[:len(full)-0x200], "past the end"},
	}
	for _, tc := range tests {
		_, err := parseNCSD(bytes.NewReader(tc.data), int64(len(tc.data)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", tc.name, err, tc.want)
		}
	}
}

func TestInspectNCCH(t *testing.T) {
	tests := []struct {
		name string
		spec romSpec
		want ncchInfo
	}{
		{"decrypted without flag", romSpec{}, ncchInfo{Plain: true, ExeFSOK: true, RomFSOK: true}},
		{"decrypted with flag", romSpec{noCrypto: true}, ncchInfo{Plain: true, NoCrypto: true, ExeFSOK: true, RomFSOK: true}},
		{"encrypted", romSpec{encrypted: true}, ncchInfo{}},
		{"bad RomFS", romSpec{badRomFS: true}, ncchInfo{Plain: true, ExeFSOK: true}},
	}
	for _, tc := range tests {
		data := buildROM(tc.spec)
		got, err := inspectNCCH(bytes.NewReader(data), 0x4000, 0x1400)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if *got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, *got, tc.want)
		}
	}
}

// writeFakeMakerom makes a script that stands in for makerom: it records its
// arguments, keeps a copy of the game file it was given, and writes the output
func writeFakeMakerom(t *testing.T) string {
	t.Helper()
	script := `#!/bin/sh
if [ -n "$FAKE_FAIL" ]; then echo boom >&2; exit 3; fi
out=""; first=""; prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  if [ "$prev" = "-i" ] && [ -z "$first" ]; then first="${a%%:*}"; fi
  prev="$a"
done
printf '%s\n' "$@" > "$out.args"
cp "$first" "$out.cxi"
echo fake > "$out"
`
	path := filepath.Join(t.TempDir(), "makerom")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func setup(t *testing.T, spec romSpec) (rom, outDir string, opts options) {
	t.Helper()
	dir := t.TempDir()
	rom = filepath.Join(dir, "game.cci")
	if err := os.WriteFile(rom, buildROM(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir = filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return rom, outDir, options{OutDir: outDir, Makerom: writeFakeMakerom(t)}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestConvert(t *testing.T) {
	rom, outDir, opts := setup(t, romSpec{})
	output := outputName(outDir, rom)
	res := convert(context.Background(), rom, output, opts)
	if res.Status != statusConverted || res.Err != nil {
		t.Fatalf("status %s, err %v", res.Status, res.Err)
	}
	if res.TitleID != testTitleID {
		t.Errorf("title ID %016X", res.TitleID)
	}
	if !exists(output) {
		t.Fatal("output was not created")
	}
	if exists(partialName(output)) {
		t.Error("partial file was left behind")
	}
	entries, _ := os.ReadDir(outDir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".ciao-") {
			t.Errorf("temp folder %s was left behind", e.Name())
		}
	}

	argsData, err := os.ReadFile(partialName(output) + ".args")
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(argsData)), "\n")
	if !slices.Contains(args, "-ignoresign") {
		t.Errorf("args %v lack -ignoresign", args)
	}
	var contents []string
	for i, a := range args {
		if a == "-i" {
			contents = append(contents, args[i+1])
		}
	}
	if len(contents) != 2 || !strings.HasSuffix(contents[0], "0.cxi:0:0") || !strings.HasSuffix(contents[1], "1.cfa:1:1") {
		t.Errorf("content arguments %v", contents)
	}
	if n := len(args); args[n-2] != "-o" || !strings.HasSuffix(args[n-1], ".partial.cia") {
		t.Errorf("args end with %v", args[n-2:])
	}

	// the game file makerom received must be the partition, patched in three places
	got, err := os.ReadFile(partialName(output) + ".cxi")
	if err != nil {
		t.Fatal(err)
	}
	orig := buildROM(romSpec{})[0x4000 : 0x4000+0x1400]
	if len(got) != len(orig) {
		t.Fatalf("game file is %d bytes, want %d", len(got), len(orig))
	}
	if got[exheaderOffset+exheaderFlagsByte]&sdAppBit == 0 {
		t.Error("SD flag not set")
	}
	if got[ncchNoCryptoOffset]&noCryptoBit == 0 {
		t.Error("not-encrypted flag not set")
	}
	sum := sha256.Sum256(got[exheaderOffset : exheaderOffset+exheaderSize])
	if !bytes.Equal(sum[:], got[ncchExhdrHashOffset:ncchExhdrHashOffset+32]) {
		t.Error("extended header hash was not updated")
	}
	blank := func(b []byte) []byte {
		b = slices.Clone(b)
		b[exheaderOffset+exheaderFlagsByte] = 0
		b[ncchNoCryptoOffset] = 0
		clear(b[ncchExhdrHashOffset : ncchExhdrHashOffset+32])
		return b
	}
	if !bytes.Equal(blank(got), blank(orig)) {
		t.Error("game file differs from the ROM partition outside the patched bytes")
	}
}

func TestConvertSkipsExisting(t *testing.T) {
	rom, outDir, opts := setup(t, romSpec{})
	output := outputName(outDir, rom)
	if err := os.WriteFile(output, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := convert(context.Background(), rom, output, opts); res.Status != statusSkipped {
		t.Errorf("status %s, want skipped", res.Status)
	}
	if data, _ := os.ReadFile(output); string(data) != "old" {
		t.Error("existing output was overwritten")
	}
	opts.Force = true
	if res := convert(context.Background(), rom, output, opts); res.Status != statusConverted {
		t.Errorf("with Force: status %s, err %v", res.Status, res.Err)
	}
}

func TestConvertEncrypted(t *testing.T) {
	rom, outDir, opts := setup(t, romSpec{encrypted: true})
	res := convert(context.Background(), rom, outputName(outDir, rom), opts)
	if res.Status != statusFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "encrypted") {
		t.Errorf("status %s, err %v", res.Status, res.Err)
	}
}

func TestConvertBadHashes(t *testing.T) {
	rom, outDir, opts := setup(t, romSpec{badRomFS: true})
	output := outputName(outDir, rom)
	res := convert(context.Background(), rom, output, opts)
	if res.Status != statusFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "-ignore-bad-hashes") {
		t.Fatalf("status %s, err %v", res.Status, res.Err)
	}
	opts.IgnoreBadHashes = true
	res = convert(context.Background(), rom, output, opts)
	if res.Status != statusConverted || len(res.Warnings) != 1 {
		t.Errorf("status %s, err %v, warnings %v", res.Status, res.Err, res.Warnings)
	}
}

func TestConvertMakeromFails(t *testing.T) {
	rom, outDir, opts := setup(t, romSpec{})
	output := outputName(outDir, rom)
	t.Setenv("FAKE_FAIL", "1")
	res := convert(context.Background(), rom, output, opts)
	if res.Status != statusFailed || res.Err == nil || !strings.Contains(res.Err.Error(), "makerom failed") {
		t.Fatalf("status %s, err %v", res.Status, res.Err)
	}
	if !strings.Contains(res.Err.Error(), "boom") {
		t.Errorf("makerom output missing from error: %v", res.Err)
	}
	if exists(output) || exists(partialName(output)) {
		t.Error("output files were left behind")
	}
}

func TestConvertCancelled(t *testing.T) {
	rom, outDir, opts := setup(t, romSpec{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := convert(ctx, rom, outputName(outDir, rom), opts)
	if res.Status != statusFailed || res.Err == nil {
		t.Fatalf("status %s, err %v", res.Status, res.Err)
	}
	entries, _ := os.ReadDir(outDir)
	if len(entries) != 0 {
		t.Errorf("files left behind: %v", entries)
	}
}

func TestCollectInputs(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.3ds", "B.CCI", "notes.txt", "sub/d.cci", "sub/e.cia"} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	single := filepath.Join(dir, "notes.txt")
	got, err := collectInputs([]string{dir, single})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(dir, "B.CCI"),
		filepath.Join(dir, "a.3ds"),
		filepath.Join(dir, "sub/d.cci"),
		single,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
