// Command packagezip builds and checks the portable release in the current directory.
package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"

	"sinsulhardworker/internal/updater"
)

const (
	exe   = "sinsulhardworker.exe"
	asset = "sinsulhardworker-windows-amd64.zip"
)

func main() {
	if len(os.Args) != 2 {
		log.Fatal("usage: packagezip vX.Y.Z")
	}
	if err := build(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func build(version string) error {
	source, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer source.Close()
	out, err := os.Create(asset)
	if err != nil {
		return err
	}
	exeHash, zipHash := sha256.New(), sha256.New()
	zw := zip.NewWriter(io.MultiWriter(out, zipHash))
	w, err := zw.Create(exe)
	if err == nil {
		_, err = io.Copy(io.MultiWriter(w, exeHash), source)
	}
	if err == nil {
		_, err = zw.Create("data/")
	} // synthetic, even when data already exists
	if err = errors.Join(err, zw.Close(), out.Close()); err != nil {
		return err
	}
	m := updater.Manifest{Version: version, Asset: asset, SHA256: fmt.Sprintf("%x", zipHash.Sum(nil)), ExeSHA256: fmt.Sprintf("%x", exeHash.Sum(nil))}
	z, err := zip.OpenReader(asset)
	if err != nil {
		return err
	}
	defer z.Close()
	if len(z.File) != 2 || z.File[0].Name != exe || !z.File[0].Mode().IsRegular() || z.File[1].Name != "data/" || !z.File[1].Mode().IsDir() || z.File[1].UncompressedSize64 != 0 {
		return errors.New("unexpected portable ZIP entries")
	}
	r, err := z.File[0].Open()
	if err != nil {
		return err
	}
	defer r.Close()
	verify := sha256.New()
	n, err := io.Copy(verify, r)
	if err != nil {
		return err
	}
	if n == 0 || fmt.Sprintf("%x", verify.Sum(nil)) != m.ExeSHA256 {
		return errors.New("extracted executable hash mismatch")
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err = os.WriteFile("manifest.json", append(raw, '\n'), 0644); err != nil {
		return err
	}
	return os.WriteFile("SHA256SUMS", fmt.Appendf(nil, "%s  %s\n", m.SHA256, asset), 0644)
}
