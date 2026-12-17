//go:build ignore

package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	library := flag.String("library", "", "Path to the built library")
	archive := flag.String("archive", "", "Output archive path")
	checksum := flag.String("checksum", "", "Output checksum path")
	flag.Parse()

	if *library == "" || *archive == "" || *checksum == "" {
		fmt.Fprintln(os.Stderr, "usage: package-release -library <lib> -archive <zip> -checksum <sha256>")
		os.Exit(1)
	}

	// Create zip archive
	zipFile, err := os.Create(*archive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create archive: %v\n", err)
		os.Exit(1)
	}
	defer zipFile.Close()

	zw := zip.NewWriter(zipFile)

	libFile, err := os.Open(*library)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open library: %v\n", err)
		os.Exit(1)
	}
	defer libFile.Close()

	libInfo, err := libFile.Stat()
	if err != nil {
		fmt.Fprintf(os.Stderr, "stat library: %v\n", err)
		os.Exit(1)
	}

	libHeader, err := zip.FileInfoHeader(libInfo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "file info header: %v\n", err)
		os.Exit(1)
	}
	libHeader.Name = filepath.Base(*library)
	libHeader.Method = zip.Deflate

	writer, err := zw.CreateHeader(libHeader)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create header: %v\n", err)
		os.Exit(1)
	}

	if _, err := io.Copy(writer, libFile); err != nil {
		fmt.Fprintf(os.Stderr, "copy library: %v\n", err)
		os.Exit(1)
	}

	if err := zw.Close(); err != nil {
		fmt.Fprintf(os.Stderr, "close zip: %v\n", err)
		os.Exit(1)
	}

	// Calculate SHA256 of the zip archive
	if _, err := zipFile.Seek(0, 0); err != nil {
		fmt.Fprintf(os.Stderr, "seek archive: %v\n", err)
		os.Exit(1)
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, zipFile); err != nil {
		fmt.Fprintf(os.Stderr, "hash archive: %v\n", err)
		os.Exit(1)
	}
	sum := hash.Sum(nil)

	checksumFile, err := os.Create(*checksum)
	if err != nil {
		fmt.Fprintf(os.Stderr, "create checksum: %v\n", err)
		os.Exit(1)
	}
	defer checksumFile.Close()

	fmt.Fprintf(checksumFile, "%s  %s\n", hex.EncodeToString(sum), filepath.Base(*archive))
	fmt.Printf("Packaged %s -> %s\n", *library, *archive)
}
