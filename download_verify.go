package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// finalizeOMDownload completes a download that om reported as successful but
// left behind as "<file>.partial".
//
// om (up to at least 7.22.4) renames the .partial file while it still holds it
// open and ignores the rename error. macOS and Linux allow that; Windows does
// not, so on Windows the file is left as .partial even though om exits 0.
//
// Before renaming, the file is verified: its SHA256 must match the checksum
// published by the Broadcom API. If no checksum is published, a .pivotal file
// must pass a full zip integrity check (every entry's CRC-32). Anything that
// can't be verified is left as .partial and reported as an error.
//
// Only call this after om exited successfully.
func (b *BroadcomService) finalizeOMDownload(outputDir, awsObjectKey, expectedSHA256 string, fileID int) error {
	// om names the downloaded file after the base name of the file's AWS object key
	name := awsObjectKey
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if name == "" {
		return nil
	}

	finalPath := filepath.Join(outputDir, name)
	partialPath := finalPath + ".partial"

	if _, err := os.Stat(partialPath); os.IsNotExist(err) {
		return nil // om renamed it itself (macOS/Linux), or downloaded a different file
	} else if err != nil {
		return fmt.Errorf("could not check %s: %w", partialPath, err)
	}

	if _, err := os.Stat(finalPath); err == nil {
		// A finished copy already exists; leave both files untouched
		return nil
	}

	b.emitVerifying(fileID)

	if expectedSHA256 != "" {
		actual, err := sha256File(partialPath)
		if err != nil {
			return fmt.Errorf("could not verify %s: %w", partialPath, err)
		}
		if !strings.EqualFold(actual, expectedSHA256) {
			return fmt.Errorf("checksum mismatch for %s: expected %s, got %s; left as %s",
				name, expectedSHA256, actual, partialPath)
		}
	} else if strings.HasSuffix(strings.ToLower(name), ".pivotal") {
		if err := verifyZip(partialPath); err != nil {
			return fmt.Errorf("%s failed the zip integrity check: %w; left as %s", name, err, partialPath)
		}
	} else {
		return fmt.Errorf("no checksum is published for %s, so it could not be verified; left as %s", name, partialPath)
	}

	// Antivirus scanners on Windows can briefly hold a newly written file, so retry
	var renameErr error
	for attempt := 0; attempt < 5; attempt++ {
		if renameErr = os.Rename(partialPath, finalPath); renameErr == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("verified %s but could not rename it: %w", partialPath, renameErr)
}

func (b *BroadcomService) emitVerifying(fileID int) {
	if b.ctx == nil {
		return
	}
	runtime.EventsEmit(b.ctx, "download-progress", map[string]interface{}{
		"fileID":   fileID,
		"progress": 100,
		"status":   "Verifying download...",
	})
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// verifyZip reads every entry in full; archive/zip returns zip.ErrChecksum when
// an entry's CRC-32 doesn't match, and a truncated file fails to open because
// the zip directory lives at the end of the file.
func verifyZip(path string) error {
	r, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer r.Close()

	if len(r.File) == 0 {
		return fmt.Errorf("archive is empty")
	}
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
		_, err = io.Copy(io.Discard, rc)
		rc.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}
