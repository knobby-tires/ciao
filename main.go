// Ciao converts Nintendo 3DS .3ds and .cci ROMs to .cia files.
//
// A Go rewrite of 3ds-to-cia: https://github.com/drizzt/3ds-to-cia
// Original work by drizzt.
// Modifications Copyright (C) 2026 knobby-tires.
//
// SPDX-License-Identifier: GPL-2.0-only
package main

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

func usage() {
	fmt.Fprint(os.Stderr, `usage: ciao [options] <rom or folder>...

Converts decrypted Nintendo 3DS ROMs (.3ds, .cci) to .cia files with makerom.
Folders are searched for .3ds and .cci files. Options go before the file names.

options:
`)
	flag.PrintDefaults()
}

type job struct {
	input, output string
}

func main() {
	os.Exit(run())
}

func run() int {
	var opts options
	var workers int
	flag.StringVar(&opts.OutDir, "o", "cia", "folder for the .cia files")
	flag.IntVar(&workers, "j", 1, "number of ROMs to convert at the same time")
	flag.BoolVar(&opts.Force, "f", false, "overwrite .cia files that already exist")
	flag.BoolVar(&opts.Verbose, "v", false, "show the output of makerom")
	flag.BoolVar(&opts.IgnoreBadHashes, "ignore-bad-hashes", false, "build even if the ExeFS or RomFS hash does not match")
	flag.StringVar(&opts.Makerom, "makerom", "makerom", "name or path of the makerom program")
	flag.StringVar(&opts.TmpDir, "tmp", "", "folder for temporary files (default: the output folder)")
	flag.Usage = usage
	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		return 2
	}
	if workers < 1 {
		fmt.Fprintln(os.Stderr, "ciao: -j must be at least 1")
		return 2
	}

	makerom, err := exec.LookPath(opts.Makerom)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ciao: cannot find makerom (%v)\n", err)
		fmt.Fprintln(os.Stderr, "Install it from https://github.com/3DSGuy/Project_CTR or pass -makerom <path>")
		return 2
	}
	opts.Makerom = makerom

	inputs, err := collectInputs(flag.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, "ciao:", err)
		return 2
	}
	if len(inputs) == 0 {
		fmt.Fprintln(os.Stderr, "ciao: no .3ds or .cci files found")
		return 2
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "ciao:", err)
		return 2
	}

	// two ROMs with the same file name would write the same .cia
	var todo []job
	var early []result
	seen := map[string]string{}
	for _, in := range inputs {
		out := outputName(opts.OutDir, in)
		if other, ok := seen[out]; ok {
			early = append(early, result{
				Input: in, Output: out, Status: statusFailed,
				Err: fmt.Errorf("output name is the same as for %s", other),
			})
			continue
		}
		seen[out] = in
		todo = append(todo, job{input: in, output: out})
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	jobs := make(chan job)
	results := make(chan result)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				results <- convert(ctx, j.input, j.output, opts)
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, j := range todo {
			select {
			case jobs <- j:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	total := len(inputs)
	done := 0
	counts := map[status]int{}
	var failed []result
	handle := func(r result) {
		done++
		counts[r.Status]++
		report(r, done, total, opts.Verbose)
		if r.Status == statusFailed {
			failed = append(failed, r)
		}
	}
	for _, r := range early {
		handle(r)
	}
	for r := range results {
		handle(r)
	}

	fmt.Printf("\n%d converted, %d skipped, %d failed\n",
		counts[statusConverted], counts[statusSkipped], counts[statusFailed])
	if len(failed) > 0 {
		fmt.Println("Failed:")
		for _, r := range failed {
			fmt.Printf("  %s\n", filepath.Base(r.Input))
		}
	}
	if ctx.Err() != nil {
		fmt.Printf("Interrupted: %d of %d ROMs were not processed\n", total-done, total)
		return 1
	}
	if len(failed) > 0 {
		return 1
	}
	return 0
}

func report(r result, n, total int, verbose bool) {
	name := filepath.Base(r.Input)
	prefix := fmt.Sprintf("[%d/%d]", n, total)
	switch r.Status {
	case statusConverted:
		fmt.Printf("%s converted  %s  %016X  (%s)\n", prefix, name, r.TitleID, r.Elapsed.Round(100*time.Millisecond))
	case statusSkipped:
		fmt.Printf("%s skipped    %s  (output exists, use -f to overwrite)\n", prefix, name)
	default:
		fmt.Printf("%s FAILED     %s\n    %v\n", prefix, name, r.Err)
	}
	for _, w := range r.Warnings {
		fmt.Printf("    warning: %s\n", w)
	}
	if verbose && r.Log != "" {
		fmt.Println(tail(r.Log, 1000))
	}
}

// collectInputs expands folders into the .3ds and .cci files inside them
func collectInputs(args []string) ([]string, error) {
	var files []string
	for _, a := range args {
		st, err := os.Stat(a)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			files = append(files, a)
			continue
		}
		err = filepath.WalkDir(a, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".3ds", ".cci":
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}
