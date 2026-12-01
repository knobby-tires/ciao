package main

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
)

func main() {
	const titleIDOffset = 0x108
	const ncsdOffset = 0x100

	if len(os.Args) < 2 {
		log.Fatal("usage: ./ciao <path_to_your_rom>.3ds")
	}
	filePath := os.Args[1]

	file, err := os.Open(filePath)
	if err != nil {
		log.Fatal(err)
	}
	defer file.Close()

	// create buffer for 8 bytes for game ID
	buf := make([]byte, 0x200)

	_, err = file.ReadAt(buf, 0)
	if err != nil {
		log.Fatal(err)
	}

	// slice four bytes from buff
	magic := string(buf[ncsdOffset : ncsdOffset+4])
	if magic != "NCSD" {
		log.Fatalf("%s is not an NCSD ROM", filePath)
	}

	titleID := binary.LittleEndian.Uint64(buf[titleIDOffset : titleIDOffset+8])
	fmt.Printf("Title ID: %016X\n", titleID)

}
