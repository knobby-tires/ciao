# ciao

![Rom conversion example](ciao-screenshot.png)

Converts decrypted Nintendo 3DS ROMs (`.3ds`, `.cci`) to `.cia` files. It is a Go rewrite of [3ds-to-cia](https://github.com/drizzt/3ds-to-cia) by drizzt.

Encrypted ROMs are not supported yet.

## Install

You need Go and [makerom](https://github.com/3DSGuy/Project_CTR).

```sh
go install github.com/knobby-tires/ciao@latest
```

## Usage

```sh
ciao [options] <rom or folder>...
```

Folders are searched recursively. Options must come before file names.

```sh
ciao game.3ds
ciao -j 4 -o out roms/
```

| Option | Default | Description |
| --- | --- | --- |
| `-o <dir>` | `cia` | Output folder |
| `-j <n>` | `1` | Number of ROMs to convert at once |
| `-f` | off | Overwrite existing `.cia` files |
| `-v` | off | Show makerom output |
| `-makerom <path>` | `makerom` | makerom program to use |
| `-tmp <dir>` | output folder | Folder for temporary files |
| `-ignore-bad-hashes` | off | Build even if the ExeFS or RomFS hash does not match |

## How it works

A `.3ds` or `.cci` file is a cartridge image in the [NCSD](https://www.3dbrew.org/wiki/NCSD) format: a header followed by up to eight partitions, each an [NCCH](https://www.3dbrew.org/wiki/NCCH) container. Partition 0 is the game. For each ROM, ciao:

1. **Parses the NCSD header** to get the title ID and partition table, rejecting images with a partition that runs past the end of the file.
2. **Checks that the game is decrypted** by comparing the SHA-256 of its extended header with the stored hash. Some decrypted dumps never set the "not encrypted" flag, so the flag alone is not trusted.
3. **Verifies the ExeFS and RomFS** against the hashes in the NCCH header. These cover only the start of each region, so passing does not prove the whole dump is intact.
4. **Extracts partitions 0 to 5** into temporary files. Partitions 6 and 7 hold update data and are left out.
5. **Patches the game partition** so it can be installed to an SD card: sets the SD application flag, recomputes the extended header hash, marks the contents as not encrypted, then reads the header back to verify it.
6. **Builds the `.cia` with makerom**, writing to a `.partial.cia` file that is renamed only on success.

With `-j`, a pool of workers converts several ROMs at once. Ctrl-C cancels the running jobs and removes their temporary files.

## Behaviour

- Existing output files are skipped, so an interrupted batch can be run again.
- A failed ROM does not stop the batch. Failures are listed at the end and the exit status is 1.
- Two inputs with the same file name would write the same output, so the second is reported as failed.
- Temporary files go in the output folder by default, because `/tmp` is often held in RAM. Allow space for one ROM per job, plus the finished files.

## Development

```sh
go test ./...
```

The tests build small synthetic cartridge images, so no real ROM is needed.

| File | Contents |
| --- | --- |
| `main.go` | Command line, input discovery, worker pool |
| `convert.go` | Conversion of a single ROM |
| `ncsd.go` | NCSD and NCCH parsing, hash checks, patching |

## License

[GPL-2.0-only](LICENSE) — see [LICENSE](LICENSE) for the full text.
