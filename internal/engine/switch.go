package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/olsonb97/romcompressor.go/internal/fileops"
	kind "github.com/olsonb97/romcompressor.go/internal/format"
	"github.com/olsonb97/romcompressor.go/internal/process"
)

func checkSwitchDirectoryFile(ctx context.Context, path, format string, sourceLimit int64) error {
	file, info, err := fileops.OpenRegular(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if sourceLimit > 0 && info.Size() > sourceLimit {
		return fmt.Errorf("Switch source exceeds the expanded size limit")
	}
	return readSwitchDirectory(ctx, file, info.Size(), format)
}

// NSP/NSZ packages use PFS0, while XCZ contains an HFS0 root at 0xf000.
// Member extents describe stored bytes, even for compressed content.
func readSwitchDirectory(ctx context.Context, file io.ReaderAt, fileSize int64, format string) error {
	magic, entrySize, start := "PFS0", 24, int64(0)
	if format == kind.XCZ {
		magic, entrySize, start = "HFS0", 64, 0xf000
	}
	if fileSize < start+16 {
		return fmt.Errorf("read Switch %s header: %w", magic, io.ErrUnexpectedEOF)
	}
	reader := bufio.NewReader(io.NewSectionReader(file, start, fileSize-start))
	var header [16]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return fmt.Errorf("read Switch %s header: %w", magic, err)
	}
	if string(header[:4]) != magic {
		return fmt.Errorf("Switch input lacks its %s signature", magic)
	}
	count := binary.LittleEndian.Uint32(header[4:])
	names := binary.LittleEndian.Uint32(header[8:])
	headerEnd := 16 + uint64(count)*uint64(entrySize) + uint64(names)
	if count == 0 || names == 0 || headerEnd > uint64(fileSize-start) {
		return fmt.Errorf("invalid Switch %s directory size", magic)
	}
	// NSZ allocates the name table and an object for every member.
	if count > 100000 || headerEnd > 64<<20 {
		return fmt.Errorf("Switch %s directory exceeds metadata limits", magic)
	}
	available := uint64(fileSize-start) - headerEnd
	var entry [64]byte
	for i := range count {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := io.ReadFull(reader, entry[:entrySize]); err != nil {
			return fmt.Errorf("read Switch %s entry: %w", magic, err)
		}
		offset := binary.LittleEndian.Uint64(entry[:])
		size := binary.LittleEndian.Uint64(entry[8:])
		if format == kind.XCZ && (size < 16 || available < 16 || offset > available-16) {
			return fmt.Errorf("Switch HFS0 partition lacks a complete header")
		}
		end := available
		// NSZ 5's XCZ writer includes up to one unwritten alignment sector
		// in the last partition's declared size, even for aligned content.
		if format == kind.XCZ && i == count-1 && size%0x200 == 0 {
			end += 0x200
		}
		if offset > available || size > end-offset || binary.LittleEndian.Uint32(entry[16:]) >= names {
			return fmt.Errorf("Switch %s member extent or name offset is out of bounds", magic)
		}
	}
	return nil
}

// NSZ 5 copies the first 512 bytes and starts a new HFS0 at 0xf000 in both
// directions. Any data in between, including a certificate, would disappear.
func checkSwitchCardHeader(ctx context.Context, path string, compress bool, limit int64) error {
	file, info, err := fileops.OpenRegular(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if compress && info.Size() > limit {
		return fmt.Errorf("Switch source exceeds the expanded size limit")
	}
	var header [0xf004]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return fmt.Errorf("read Switch gamecard header: %w", err)
	}
	if string(header[0x100:0x104]) != "HEAD" || binary.LittleEndian.Uint64(header[0x130:]) != 0xf000 || string(header[0xf000:]) != "HFS0" {
		return fmt.Errorf("NSZ requires a Switch gamecard with its root HFS0 at offset 0xf000")
	}
	for _, b := range header[0x200:0xf000] {
		if b != 0 {
			return fmt.Errorf("NSZ cannot preserve nonzero gamecard header or certificate bytes between offsets 0x200 and 0xf000")
		}
	}
	if compress {
		return checkSwitchRootLayout(file, info.Size())
	}
	return readSwitchDirectory(ctx, file, info.Size(), kind.XCZ)
}

// NSZ 5's Hfs0Stream rebuilds the root table with zeroed hash fields and
// places its first partition at 0x8000 from the root. Check only raw inputs:
// an existing XCZ need not reproduce its compressed layout when restored.
func checkSwitchRootLayout(src io.ReaderAt, size int64) error {
	var root [0x8000]byte
	if _, err := src.ReadAt(root[:], 0xf000); err != nil {
		return fmt.Errorf("NSZ cannot reproduce this XCI root layout: %w", err)
	}
	count := uint64(binary.LittleEndian.Uint32(root[4:8]))
	names := uint64(binary.LittleEndian.Uint32(root[8:12]))
	tableEnd := 16 + 64*count
	headerEnd := tableEnd + names
	if count == 0 || names == 0 || headerEnd > uint64(len(root)) {
		return fmt.Errorf("NSZ cannot reproduce this XCI root partition table")
	}
	available := uint64(size-0xf000) - headerEnd
	for at := uint64(16); at < tableEnd; at += 64 {
		offset := binary.LittleEndian.Uint64(root[at:])
		length := binary.LittleEndian.Uint64(root[at+8:])
		if offset > available || length > available-offset || uint64(binary.LittleEndian.Uint32(root[at+16:])) >= names {
			return fmt.Errorf("XCI root partition extent or name offset is out of bounds")
		}
		if len(bytes.Trim(root[at+20:at+64], "\x00")) != 0 {
			return fmt.Errorf("NSZ cannot preserve XCI root partition hash metadata; use a lossless archive such as ZIP")
		}
	}
	firstOffset := binary.LittleEndian.Uint64(root[16:24])
	if firstOffset != uint64(len(root))-headerEnd || binary.LittleEndian.Uint32(root[12:16]) != 0 ||
		len(bytes.Trim(root[headerEnd:], "\x00")) != 0 {
		return fmt.Errorf("NSZ cannot preserve XCI root partition placement or padding; use a lossless archive such as ZIP")
	}
	return nil
}

func convertSwitch(ctx context.Context, source, output string, input string, opts Config) error {
	ext := strings.ToLower(filepath.Ext(source))
	compress := input == kind.Raw
	if compress {
		if (ext != ".nsp" || opts.Format != kind.NSZ) && (ext != ".xci" || opts.Format != kind.XCZ) {
			return fmt.Errorf("NSZ requires NSP input; XCZ requires XCI input")
		}
	} else if opts.Format != kind.Raw {
		return fmt.Errorf("NSZ and XCZ decompression requires raw output")
	}
	tool, keys, err := resolveSwitch(opts)
	if err != nil {
		return err
	}
	engineStage, err := fileops.NewStage(filepath.Dir(output), "nsz-")
	if err != nil {
		return err
	}
	defer engineStage.Cleanup()
	engineDir := engineStage.Path()
	engineSource, err := prepareSwitchInput(ctx, source, ext, engineDir, opts.MaxOutput)
	if err != nil {
		return err
	}
	targetExt := ".nsp"
	if input == kind.XCZ {
		targetExt = ".xci"
	}
	args := []string{"-D", "--output", engineDir, "--keys", keys}
	if compress {
		targetExt = "." + string(opts.Format)
		args = []string{"-C", "--block", "--keep", "--verify", "--threads", "2", "--multi", "1", "--level", "5", "--output", engineDir, "--keys", keys}
	}
	stem := strings.TrimSuffix(filepath.Base(engineSource), filepath.Ext(engineSource))
	generated := filepath.Join(engineDir, stem+targetExt)
	if err = runSwitchConversion(ctx, tool, engineStage, engineSource, generated, args...); err != nil {
		return err
	}
	if filepath.Dir(engineSource) == engineDir {
		if err = os.Remove(engineSource); err != nil {
			return err
		}
	}
	if compress {
		roundtrip, err := fileops.NewStage(engineDir, "roundtrip-")
		if err != nil {
			return err
		}
		defer roundtrip.Cleanup()
		restored := filepath.Join(roundtrip.Path(), stem+ext)
		if err = runSwitchConversion(ctx, tool, engineStage, generated, restored, "-D", "--output", roundtrip.Path(), "--keys", keys); err != nil {
			return err
		}
		if err = roundtrip.Check(); err != nil {
			return err
		}
		if err = fileops.CompareFiles(ctx, source, restored); err != nil {
			if opts.Format == kind.XCZ && errors.Is(err, fileops.ErrRestoredBytesDiffer) {
				return fmt.Errorf("NSZ could not reproduce this XCI layout exactly (use ZIP to preserve the gamecard image): %w", err)
			}
			return err
		}
	} else {
		if err = runSwitchVerify(ctx, tool, engineStage, keys, generated); err != nil {
			return fmt.Errorf("verify restored %s: %w", strings.ToUpper(targetExt[1:]), err)
		}
	}
	// The outer conversion monitor's last scan runs after this nested stage
	// is removed. Check it strictly here, after all NSZ workers have exited.
	if err := fileops.Scan(ctx, engineDir, opts.MaxOutput, 10000); err != nil {
		return err
	}
	return os.Rename(generated, output)
}

func resolveSwitch(opts Config) (tool, keys string, err error) {
	if opts.Keys == "" {
		return "", "", fmt.Errorf("Switch conversion and verification require an explicit keys file")
	}
	keys, err = filepath.Abs(opts.Keys)
	if err != nil {
		return "", "", fmt.Errorf("invalid Switch keys file path")
	}
	info, err := os.Stat(keys)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", "", fmt.Errorf("Switch keys path must name an existing nonempty regular file")
	}
	// NSZ loads the entire text file into memory rather than streaming it.
	if info.Size() > 1<<20 {
		return "", "", fmt.Errorf("Switch keys file exceeds 1 MiB")
	}
	tool, err = resolveTool(opts, "nsz")
	return tool, keys, err
}

// NSZ resolves links before matching lowercase filename suffixes. Supply a
// private copy if the resolved source cannot be recognized by its filename.
func prepareSwitchInput(ctx context.Context, source, ext, stage string, limit int64) (string, error) {
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	source, err = filepath.Abs(source)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(source)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("Switch source must be a regular file")
	}
	if filepath.Ext(source) == ext && filepath.Base(source) != ext {
		return source, nil
	}
	if info.Size() > limit {
		return "", fmt.Errorf("Switch input staging exceeds output limit")
	}
	file, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer file.Close()
	path := filepath.Join(stage, "input"+ext)
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(dst, io.LimitReader(&fileops.ContextReader{Context: ctx, Reader: file}, info.Size()))
	closeErr := dst.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n != info.Size() {
		return "", fmt.Errorf("Switch source changed during staging")
	}
	return path, ctx.Err()
}

func runSwitchConversion(ctx context.Context, tool string, stage fileops.Stage, source, output string, flags ...string) error {
	status := &switchStatus{output: filepath.Base(output)}
	if err := runSwitch(ctx, tool, stage, status, source, flags...); err != nil {
		return err
	}
	info, err := os.Lstat(output)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("NSZ did not create the expected output file")
	}
	return nil
}

func runSwitchVerify(ctx context.Context, tool string, stage fileops.Stage, keys, path string) error {
	ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(path), "."))
	status := &switchStatus{verifyMessage: fmt.Sprintf("[VERIFY %s] %s", ext, filepath.Base(path))}
	return runSwitch(ctx, tool, stage, status, path, "--verify", "--keys", keys)
}

// Switch tools may include key values in diagnostics. Only their structured
// success status crosses this boundary; raw output is never returned to callers.
func runSwitch(ctx context.Context, tool string, stage fileops.Stage, status *switchStatus, source string, flags ...string) error {
	if err := stage.Check(); err != nil {
		return err
	}
	tempDir, cleanup, err := switchTempDir(stage)
	if err != nil {
		return err
	}
	defer cleanup()
	if err = stage.CheckAlias(tempDir); err != nil {
		return err
	}
	// Keep NSZ's user-profile key fallbacks inside staging. NSZ can also try
	// default files beside its executable after an explicit file fails to load.
	env := []string{"HOME=" + stage.Path(), "USERPROFILE=" + stage.Path(), "XDG_CONFIG_HOME=" + stage.Path()}
	env = append(env, temporaryEnvironment(tempDir)...)
	args := append([]string{"--machine-readable"}, flags...)
	_, err = process.Execute(ctx, status, env, "", tool, append(args, source)...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		scratchHint := ""
		if filepath.Separator == '/' {
			scratchHint = "; the scratch filesystem must support Unix sockets"
		}
		layoutHint := ""
		// Stock machine-readable errors omit the underlying reader failure.
		if strings.EqualFold(filepath.Ext(source), ".xci") && strings.EqualFold(filepath.Ext(status.output), ".xcz") {
			layoutHint = ". NSZ 5 can fail when a ticket precedes content that requires it. Use ZIP to archive the original gamecard image"
		}
		return fmt.Errorf("NSZ could not process this input; check the image layout, keys file and NSZ version (5.0 or newer)%s%s", scratchHint, layoutHint)
	}
	if err = status.consume(); err != nil {
		return err
	}
	if !status.confirmed || status.failed {
		return fmt.Errorf("NSZ did not confirm successful completion; use NSZ 5.0 or newer")
	}
	return stage.CheckAlias(tempDir)
}

type switchStatus struct {
	line          []byte
	output        string
	verifyMessage string
	observed      bool
	checkedHash   bool
	confirmed     bool
	failed        bool
}

func (s *switchStatus) Write(data []byte) (int, error) {
	for i, b := range data {
		if b == '\n' {
			if err := s.consume(); err != nil {
				return i, err
			}
			continue
		}
		if len(s.line) >= 64*1024 {
			return i, fmt.Errorf("NSZ status line exceeded its limit")
		}
		s.line = append(s.line, b)
	}
	return len(data), nil
}

func (s *switchStatus) consume() error {
	if len(s.line) == 0 {
		return nil
	}
	var message struct {
		Type       string `json:"type"`
		Action     string `json:"action"`
		File       string `json:"file"`
		Message    string `json:"message"`
		Success    bool   `json:"success"`
		ErrorCount *int   `json:"errorCount"`
	}
	err := json.Unmarshal(s.line, &message)
	s.line = s.line[:0]
	if err != nil {
		return fmt.Errorf("NSZ returned an invalid status message")
	}
	if message.Type == "error" {
		return fmt.Errorf("NSZ reported a processing error")
	}
	if message.Action == "CORRUPTED" || message.Action == "MISMATCH" || message.Action == "TICKETLESS" {
		s.failed = true
	}
	if message.Type == "complete" && s.output != "" && filepath.Base(message.File) == s.output ||
		message.Type == "info" && s.verifyMessage != "" && message.Message == s.verifyMessage {
		s.observed = true
	}
	if message.Type == "info" && message.Action == "VERIFIED" && s.verifyMessage != "" && s.observed {
		s.checkedHash = true
	}
	if message.Type == "summary" {
		// NSZ can return a successful batch summary after skipping the input.
		s.confirmed = !s.confirmed && s.observed && (s.verifyMessage == "" || s.checkedHash) &&
			message.Success && message.ErrorCount != nil && *message.ErrorCount == 0
		if !s.confirmed {
			s.failed = true
		}
	}
	return nil
}
