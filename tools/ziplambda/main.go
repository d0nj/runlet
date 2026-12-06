package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const distDir = "dist"

func packageBootstrap(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("open bootstrap %s: %w", srcPath, err)
	}
	defer src.Close()

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	out, err := os.Create(dstPath)
	if err != nil {
		return fmt.Errorf("create zip %s: %w", dstPath, err)
	}

	zw := zip.NewWriter(out)
	header := &zip.FileHeader{
		Name:           "bootstrap",
		Method:         zip.Deflate,
		CreatorVersion: 3 << 8,
		Modified:       time.Unix(0, 0).UTC(),
	}
	header.SetMode(0o755)

	entry, err := zw.CreateHeader(header)
	if err != nil {
		_ = zw.Close()
		_ = out.Close()
		return fmt.Errorf("create zip header: %w", err)
	}

	if _, err := io.Copy(entry, src); err != nil {
		_ = zw.Close()
		_ = out.Close()
		return fmt.Errorf("write bootstrap to zip: %w", err)
	}

	if err := zw.Close(); err != nil {
		_ = out.Close()
		return fmt.Errorf("close zip writer: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close zip file: %w", err)
	}
	return nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: ziplambda <target>...")
		os.Exit(2)
	}
	for _, target := range os.Args[1:] {
		src := filepath.Join(distDir, target, "bootstrap")
		dst := filepath.Join(distDir, target+".zip")
		if err := packageBootstrap(src, dst); err != nil {
			fmt.Fprintf(os.Stderr, "package %s: %v\n", target, err)
			os.Exit(1)
		}
	}
}
