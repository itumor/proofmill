//go:build ignore

// Packs its input with gzip. The gzip programs of two systems give different bytes, and this one
// comes with the Go version of the release.
package main

import (
	"compress/gzip"
	"io"
	"log"
	"os"
)

func main() {
	z := gzip.NewWriter(os.Stdout)
	if _, err := io.Copy(z, os.Stdin); err != nil {
		log.Fatal(err)
	}
	if err := z.Close(); err != nil {
		log.Fatal(err)
	}
}
