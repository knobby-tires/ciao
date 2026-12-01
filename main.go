package main

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
)

func main() {
	// byte positions in the NCSD header. A media unit is 512 bytes.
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
	}

	// titleID stored in little endian
	titleID := binary.LittleEndian.Uint64(buf[titleIDOffset : titleIDOffset+8])
	fmt.Printf("Title ID: %016X\n", titleID)

}
