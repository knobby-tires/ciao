// Ciao will convert Nintendo 3DS .3ds ROMs to .cia files.
//
// A Go rewrite of 3ds-to-cia: https://github.com/drizzt/3ds-to-cia
// Original work by drizzt.
// Modifications Copyright (C) 2026 knobby-tires.
//
// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	// NCSD header layout (byte offsets):
	//   0x000  signature         (0x100 bytes)
	//   0x100  magic "NCSD"      (4 bytes)
	//   0x104  image size        (4 bytes, media units)
	//   0x108  title ID          (8 bytes)
	//   0x120  partition table   (8 entries of 8 bytes)
	//
	// Partitions: 0 game, 1 manual, 2 Download Play,
	// 6 New 3DS update data, 7 update data.
	// A media unit is 0x200 bytes.
	// Source: https://www.3dbrew.org/wiki/NCSD

	const titleIDOffset = 0x108
	const ncsdOffset = 0x100
	const tableOffset = 0x120
	const mediaUnit = 0x200

	if len(os.Args) < 2 {
		log.Fatal("usage: ./ciao <path_to_your_rom>.3ds")
	}
	filePath := os.Args[1]

	file, err := os.Open(filePath)
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()

	// red the 512-byte header from the start of the file
	buf := make([]byte, 0x200)

	_, err = file.ReadAt(buf, 0)
	if err != nil {
		log.Fatal(err)
	}

	// sanity check this is an NCSD ROM before trusting other fields
	magic := string(buf[ncsdOffset : ncsdOffset+4])
	if magic != "NCSD" {
		log.Fatalf("%s is not an NCSD ROM", filePath)
	}

	tmpDir, err := os.MkdirTemp("", "ciao-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// start of the makerom argument list, partitions get added in the loop
	args := []string{"-f", "cia", "-ignoresign", "-target", "t"}

	// table has 8 partitions each with 4-byte offset and 4-size
	for i := range 8 {
		entry := tableOffset + (i * 8)
		partOffset := binary.LittleEndian.Uint32(buf[entry : entry+4])
		partSize := binary.LittleEndian.Uint32(buf[entry+4 : entry+8])
		// offset of 0 means slot is unused
		if partOffset == 0 {
			continue
		}
		// convert media units to bytes with int64 to avoid overflow
		startByte := int64(partOffset) * mediaUnit
		sizeBytes := int64(partSize) * mediaUnit
		fmt.Printf("Partition %d: offset 0x%X, %d bytes\n", i, startByte, sizeBytes)
		// partitions 6 and 7 are update data, the original script left them out of the cia
		if i >= 6 {
			continue
		}
		ext := ".cfa"
		if i == 0 {
			ext = ".cxi"
		}
		outPath := filepath.Join(tmpDir, fmt.Sprintf("%d%s", i, ext))

		out, err := os.Create(outPath)
		if err != nil {
			log.Fatal(err)
		}
		section := io.NewSectionReader(file, startByte, sizeBytes)
		_, err = io.Copy(out, section)
		out.Close()
		if err != nil {
			log.Fatal(err)
		}
		// makerom content argument is file:index:id
		args = append(args, "-i", fmt.Sprintf("%s:%d:%d", outPath, i, i))
	}

	part0 := int64(binary.LittleEndian.Uint32(buf[tableOffset:tableOffset+4])) * mediaUnit

	ncch := make([]byte, 0x200)
	_, err = file.ReadAt(ncch, part0)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("NCCH magic: %s\n", ncch[0x100:0x104])

	flag := ncch[0x18F]

	fmt.Printf("Flag byte: 0x%02X\n", flag)

	exheader := make([]byte, 0x400)
	_, err = file.ReadAt(exheader, part0+0x200)
	if err != nil {
		log.Fatal(err)
	}

	sum := sha256.Sum256(exheader)
	decrypted := bytes.Equal(sum[:], ncch[0x160:0x180])
	if decrypted {
		fmt.Println("Decrypted: no xorpad needed")
	} else {
		fmt.Println("Encrypted: xorpad required")
	}

	// checks on the game's own header, to see why makerom calls it corrupt
	fmt.Printf("NCCH flags: % X\n", ncch[0x188:0x190])
	ncchSize := int64(binary.LittleEndian.Uint32(ncch[0x104:0x108])) * mediaUnit
	partSize0 := int64(binary.LittleEndian.Uint32(buf[tableOffset+4:tableOffset+8])) * mediaUnit
	fmt.Printf("NCCH size: %d, partition 0 size: %d\n", ncchSize, partSize0)

	exefsOff := int64(binary.LittleEndian.Uint32(ncch[0x1A0:0x1A4])) * mediaUnit
	exefsLen := int64(binary.LittleEndian.Uint32(ncch[0x1A8:0x1AC])) * mediaUnit
	exefsData := make([]byte, exefsLen)
	_, err = file.ReadAt(exefsData, part0+exefsOff)
	if err != nil {
		log.Fatal(err)
	}
	exefsSum := sha256.Sum256(exefsData)
	fmt.Println("ExeFS hash matches:", bytes.Equal(exefsSum[:], ncch[0x1C0:0x1E0]))

	romfsOff := int64(binary.LittleEndian.Uint32(ncch[0x1B0:0x1B4])) * mediaUnit
	romfsLen := int64(binary.LittleEndian.Uint32(ncch[0x1B8:0x1BC])) * mediaUnit
	romfsData := make([]byte, romfsLen)
	_, err = file.ReadAt(romfsData, part0+romfsOff)
	if err != nil {
		log.Fatal(err)
	}
	romfsSum := sha256.Sum256(romfsData)
	fmt.Println("RomFS hash matches:", bytes.Equal(romfsSum[:], ncch[0x1E0:0x200]))

	// open extracted game file for r/w
	cxiPath := filepath.Join(tmpDir, "0.cxi")
	cxi, err := os.OpenFile(cxiPath, os.O_RDWR, 0)
	if err != nil {
		log.Fatal(err)
	}
	defer cxi.Close()

	exh := make([]byte, 0x400)
	_, err = cxi.ReadAt(exh, 0x200)
	if err != nil {
		log.Fatal(err)
	}

	exh[0xD] |= 0x2

	_, err = cxi.WriteAt(exh, 0x200)
	if err != nil {
		log.Fatal(err)
	}

	newSum := sha256.Sum256(exh)
	_, err = cxi.WriteAt(newSum[:], 0x160)
	if err != nil {
		log.Fatal(err)
	}

	saveSize := binary.LittleEndian.Uint64(exh[0x1C0:0x1C8]) / 1024
	fmt.Printf("Save data size: %d KB\n", saveSize)

	check := make([]byte, 0x400)
	_, err = cxi.ReadAt(check, 0x200)
	if err != nil {
		log.Fatal(err)
	}
	stored := make([]byte, 0x20)
	_, err = cxi.ReadAt(stored, 0x160)
	if err != nil {
		log.Fatal(err)
	}
	checkSum := sha256.Sum256(check)
	if !bytes.Equal(checkSum[:], stored) {
		log.Fatal("extended header hash mismatch after patching")
	}
	fmt.Println("Patched extended header verified, SD flag:", check[0xD]&0x2 != 0)

	if decrypted {
		_, err = cxi.WriteAt([]byte{flag | 0x4}, 0x18F)
		if err != nil {
			log.Fatal(err)
		}
	}

	// output goes in ./cia with the same name as the rom
	err = os.MkdirAll("cia", 0o755)
	if err != nil {
		log.Fatal(err)
	}
	base := filepath.Base(filePath)
	name := strings.TrimSuffix(base, filepath.Ext(base))
	ciaPath := filepath.Join("cia", name+".cia")
	args = append(args, "-o", ciaPath)

	cmd := exec.Command("makerom", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Wrote", ciaPath)

	// titleID stored in little endian
	titleID := binary.LittleEndian.Uint64(buf[titleIDOffset : titleIDOffset+8])
	fmt.Printf("Title ID: %016X\n", titleID)

}
