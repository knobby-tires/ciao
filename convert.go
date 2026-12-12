// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type options struct {
	OutDir          string
	TmpDir          string
	Makerom         string
	Force           bool
	Verbose         bool
	IgnoreBadHashes bool
}

type status string

const (
	statusConverted status = "converted"
	statusSkipped   status = "skipped"
	statusFailed    status = "FAILED"
)

type result struct {
	Input    string
	Output   string
	Status   status
	Err      error
	Warnings []string
	Log      string // output of makerom
	TitleID  uint64
	Elapsed  time.Duration
}

// partialName is where makerom writes while it is working, still ending in
// .cia in case makerom cares about the extension
func partialName(output string) string {
	return strings.TrimSuffix(output, ".cia") + ".partial.cia"
}

// outputName gives the .cia path for a ROM: same name, new extension
func outputName(outDir, input string) string {
	base := filepath.Base(input)
	return filepath.Join(outDir, strings.TrimSuffix(base, filepath.Ext(base))+".cia")
}

// convert turns one ROM into one .cia file
func convert(ctx context.Context, input, output string, opts options) (res result) {
	start := time.Now()
	res = result{Input: input, Output: output, Status: statusFailed}
	defer func() { res.Elapsed = time.Since(start) }()

	if !opts.Force {
		if _, err := os.Stat(output); err == nil {
			res.Status = statusSkipped
			return res
		}
	}
	if err := doConvert(ctx, input, output, opts, &res); err != nil {
		res.Err = err
		return res
	}
	res.Status = statusConverted
	return res
}

func doConvert(ctx context.Context, input, output string, opts options, res *result) error {
	f, err := os.Open(input)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}

	info, err := parseNCSD(f, st.Size())
	if err != nil {
		return err
	}
	res.TitleID = info.TitleID

	game := info.Partitions[0]
	nc, err := inspectNCCH(f, game.Offset, game.Size)
	if err != nil {
		return err
	}
	switch {
	case !nc.Plain && nc.NoCrypto:
		return errors.New("extended header hash does not match although the ROM is marked decrypted (corrupt dump?)")
	case !nc.Plain:
		return errors.New("ROM is encrypted; xorpad support is not implemented yet")
	case !nc.ExeFSOK || !nc.RomFSOK:
		var bad []string
		if !nc.ExeFSOK {
			bad = append(bad, "ExeFS")
		}
		if !nc.RomFSOK {
			bad = append(bad, "RomFS")
		}
		msg := strings.Join(bad, " and ") + " hash does not match (corrupt dump, or only partly decrypted)"
		if !opts.IgnoreBadHashes {
			return fmt.Errorf("%s; use -ignore-bad-hashes to build anyway", msg)
		}
		res.Warnings = append(res.Warnings, msg)
	}

	// temporary files go next to the output by default, because /tmp is
	// often held in RAM and a ROM can be 2 GB or more
	tmpRoot := opts.TmpDir
	if tmpRoot == "" {
		tmpRoot = opts.OutDir
	}
	tmpDir, err := os.MkdirTemp(tmpRoot, ".ciao-")
	if err != nil {
		return fmt.Errorf("creating temp folder: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	args := []string{"-f", "cia", "-ignoresign", "-target", "t"}
	for _, p := range info.Partitions {
		// partitions 6 and 7 are update data, the original script left them out
		if p.Index >= 6 {
			continue
		}
		ext := ".cfa"
		if p.Index == 0 {
			ext = ".cxi"
		}
		path := filepath.Join(tmpDir, fmt.Sprintf("%d%s", p.Index, ext))
		if err := extractPartition(ctx, f, p, path); err != nil {
			return fmt.Errorf("extracting partition %d: %w", p.Index, err)
		}
		// makerom content argument is file:index:id
		args = append(args, "-i", fmt.Sprintf("%s:%d:%d", path, p.Index, p.Index))
	}
	if err := patchCXI(filepath.Join(tmpDir, "0.cxi")); err != nil {
		return fmt.Errorf("patching game header: %w", err)
	}

	// build under a temporary name so an interrupted run never leaves a
	// half-written .cia that would later be skipped as "already done"
	partial := partialName(output)
	args = append(args, "-o", partial)
	cmd := exec.CommandContext(ctx, opts.Makerom, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	res.Log = out.String()
	if err != nil {
		os.Remove(partial)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("makerom failed: %w\n%s", err, tail(res.Log, 6))
	}
	if err := os.Rename(partial, output); err != nil {
		os.Remove(partial)
		return err
	}
	return nil
}

// tail returns the last n non-empty lines of s, indented
func tail(s string, n int) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, "    "+strings.TrimSpace(l))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
