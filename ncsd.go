// SPDX-License-Identifier: GPL-2.0-only

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// Layout of the 3DS cartridge format, see https://www.3dbrew.org/wiki/NCSD
// and https://www.3dbrew.org/wiki/NCCH
const (
	// every offset in the headers is counted in media units
	mediaUnit = 0x200

	ncsdHeaderSize     = 0x200
	ncsdMagicOffset    = 0x100
	ncsdTitleIDOffset  = 0x108
	ncsdTableOffset    = 0x120
	ncsdMediaUnitFlag  = 0x18E
	ncsdPartitionCount = 8

	ncchHeaderSize      = 0x200
	ncchMagicOffset     = 0x100
	ncchExhdrHashOffset = 0x160
	ncchNoCryptoOffset  = 0x18F
	ncchExeFSOffset     = 0x1A0
	ncchExeFSHashSize   = 0x1A8
	ncchRomFSOffset     = 0x1B0
	ncchRomFSHashSize   = 0x1B8
	ncchExeFSHash       = 0x1C0
	ncchRomFSHash       = 0x1E0

	exheaderOffset    = 0x200
	exheaderSize      = 0x400
	exheaderFlagsByte = 0xD

	noCryptoBit = 0x4
	sdAppBit    = 0x2

	// sanity limit for the part of ExeFS/RomFS that the header hashes
	maxHashRegion = 64 << 20
)

// partition is one entry of the NCSD partition table, in bytes
type partition struct {
	Index  int
	Offset int64
	Size   int64
}

type ncsdInfo struct {
	TitleID    uint64
	Partitions []partition
}

// ncchInfo is what we learn from the header of the game partition
type ncchInfo struct {
	Plain    bool // extended header hash matches, so the contents are not encrypted
	NoCrypto bool // header carries the "not encrypted" flag
	ExeFSOK  bool
	RomFSOK  bool
}

func le32(b []byte) uint32 {
	return binary.LittleEndian.Uint32(b)
}

func readAt(r io.ReaderAt, off int64, n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(io.NewSectionReader(r, off, int64(n)), buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func parseNCSD(r io.ReaderAt, fileSize int64) (*ncsdInfo, error) {
	hdr, err := readAt(r, 0, ncsdHeaderSize)
	if err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errors.New("file is too small to be a 3DS ROM")
		}
		return nil, fmt.Errorf("reading header: %w", err)
	}
	if string(hdr[ncsdMagicOffset:ncsdMagicOffset+4]) != "NCSD" {
		return nil, errors.New("not a 3DS cartridge image (NCSD magic is missing)")
	}
	if hdr[ncsdMediaUnitFlag] != 0 {
		return nil, fmt.Errorf("unsupported media unit size flag 0x%02X", hdr[ncsdMediaUnitFlag])
	}

	info := &ncsdInfo{TitleID: binary.LittleEndian.Uint64(hdr[ncsdTitleIDOffset:])}
	for i := range ncsdPartitionCount {
		entry := ncsdTableOffset + i*8
		off := int64(le32(hdr[entry:])) * mediaUnit
		size := int64(le32(hdr[entry+4:])) * mediaUnit
		// an offset of zero means the slot is unused
		if off == 0 || size == 0 {
			continue
		}
		if off+size > fileSize {
			return nil, fmt.Errorf("partition %d runs past the end of the file (truncated dump?)", i)
		}
		info.Partitions = append(info.Partitions, partition{Index: i, Offset: off, Size: size})
	}
	if len(info.Partitions) == 0 || info.Partitions[0].Index != 0 {
		return nil, errors.New("image has no game partition (partition 0)")
	}
	return info, nil
}

// inspectNCCH reads the header of the game partition and works out whether
// the contents are readable. The flag byte is not trusted on its own, because
// some decrypted dumps never set it. The SHA-256 of the extended header is
// what decides.
func inspectNCCH(r io.ReaderAt, base, size int64) (*ncchInfo, error) {
	if size < exheaderOffset+exheaderSize {
		return nil, errors.New("game partition is too small")
	}
	hdr, err := readAt(r, base, ncchHeaderSize)
	if err != nil {
		return nil, fmt.Errorf("reading game header: %w", err)
	}
	if string(hdr[ncchMagicOffset:ncchMagicOffset+4]) != "NCCH" {
		return nil, errors.New("partition 0 is not an NCCH (NCCH magic is missing)")
	}
	exh, err := readAt(r, base+exheaderOffset, exheaderSize)
	if err != nil {
		return nil, fmt.Errorf("reading extended header: %w", err)
	}

	sum := sha256.Sum256(exh)
	info := &ncchInfo{
		NoCrypto: hdr[ncchNoCryptoOffset]&noCryptoBit != 0,
		Plain:    bytes.Equal(sum[:], hdr[ncchExhdrHashOffset:ncchExhdrHashOffset+sha256.Size]),
	}
	if !info.Plain {
		return info, nil
	}

	if info.ExeFSOK, err = verifyRegion(r, base, size, hdr, ncchExeFSOffset, ncchExeFSHashSize, ncchExeFSHash); err != nil {
		return nil, fmt.Errorf("checking ExeFS: %w", err)
	}
	if info.RomFSOK, err = verifyRegion(r, base, size, hdr, ncchRomFSOffset, ncchRomFSHashSize, ncchRomFSHash); err != nil {
		return nil, fmt.Errorf("checking RomFS: %w", err)
	}
	return info, nil
}

// verifyRegion hashes the start of the ExeFS or RomFS and compares it with
// the hash stored in the header. A region that is not present counts as fine.
func verifyRegion(r io.ReaderAt, base, size int64, hdr []byte, offField, lenField, hashField int) (bool, error) {
	off := int64(le32(hdr[offField:])) * mediaUnit
	n := int64(le32(hdr[lenField:])) * mediaUnit
	if off == 0 || n == 0 {
		return true, nil
	}
	if n > maxHashRegion || off+n > size {
		return false, nil
	}
	data, err := readAt(r, base+off, int(n))
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(data)
	return bytes.Equal(sum[:], hdr[hashField:hashField+sha256.Size]), nil
}

// ctxReader stops a long copy when the context is cancelled
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// extractPartition copies one partition of the ROM into its own file
func extractPartition(ctx context.Context, src io.ReaderAt, p partition, dst string) error {
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	r := &ctxReader{ctx: ctx, r: io.NewSectionReader(src, p.Offset, p.Size)}
	// hiding ReadFrom makes io.CopyBuffer really use our 1 MiB buffer
	_, err = io.CopyBuffer(struct{ io.Writer }{out}, r, make([]byte, 1<<20))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// patchCXI changes the extracted game file so it can be installed from the SD
// card: it sets the SD flag in the extended header, updates the hash of that
// header, and marks the contents as not encrypted so makerom reads them.
func patchCXI(path string) (err error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()

	exh, err := readAt(f, exheaderOffset, exheaderSize)
	if err != nil {
		return fmt.Errorf("reading extended header: %w", err)
	}
	flags, err := readAt(f, ncchNoCryptoOffset, 1)
	if err != nil {
		return fmt.Errorf("reading flags: %w", err)
	}

	exh[exheaderFlagsByte] |= sdAppBit
	flags[0] |= noCryptoBit
	sum := sha256.Sum256(exh)

	if _, err := f.WriteAt(exh, exheaderOffset); err != nil {
		return err
	}
	if _, err := f.WriteAt(sum[:], ncchExhdrHashOffset); err != nil {
		return err
	}
	if _, err := f.WriteAt(flags, ncchNoCryptoOffset); err != nil {
		return err
	}

	// read it back to be sure the file is still consistent
	hdr, err := readAt(f, 0, ncchHeaderSize)
	if err != nil {
		return err
	}
	got, err := readAt(f, exheaderOffset, exheaderSize)
	if err != nil {
		return err
	}
	gotSum := sha256.Sum256(got)
	if !bytes.Equal(gotSum[:], hdr[ncchExhdrHashOffset:ncchExhdrHashOffset+sha256.Size]) ||
		got[exheaderFlagsByte]&sdAppBit == 0 ||
		hdr[ncchNoCryptoOffset]&noCryptoBit == 0 {
		return errors.New("patched header failed verification")
	}
	return nil
}
