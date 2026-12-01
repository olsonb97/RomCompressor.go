package engine

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/adler32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	kind "github.com/olsonb97/romcompressor.go/internal/format"
	"github.com/olsonb97/romcompressor.go/internal/testfixture"
)

func TestDolphinHashOutput(t *testing.T) {
	want := sha1.Sum([]byte("generated disc"))
	valid := fmt.Sprintf("%x", want)
	for _, tc := range []struct {
		name string
		text string
		ok   bool
	}{
		{"single checksum", strings.ToUpper(valid) + "\r\n", true},
		{"missing checksum", "", false},
		{"diagnostic with checksum", "different verification mode\n" + valid + "\n", false},
		{"multiple checksums", valid + "\n" + valid + "\n", false},
		{"nonhex checksum", strings.Repeat("z", 40), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseDolphinHash(tc.text)
			if tc.ok && (err != nil || got != want) || !tc.ok && err == nil {
				t.Fatalf("parseDolphinHash = %x, %v", got, err)
			}
		})
	}
}

func TestDolphinRawHashUsesSourceBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "game.iso")
	data := make([]byte, 512)
	copy(data, "GTEST1")
	binary.BigEndian.PutUint32(data[28:], 0xc2339f3d)
	data[len(data)-1] = 1
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkDolphinISO(path); err != nil {
		t.Fatal(err)
	}
	hash, err := dolphinDiscHash(context.Background(), filepath.Join(dir, "absent-engine"), path, dir, kind.Raw, int64(len(data)))
	if err != nil || hash != sha1.Sum(data) {
		t.Fatalf("raw hash = %x, %v", hash, err)
	}
}

func TestGCZStoredBlockIntegrity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "raw-blocks.gcz")
	blocks := []byte("abcdefgh")
	image := make([]byte, 32+2*12)
	binary.LittleEndian.PutUint32(image, 0xb10bc001)
	binary.LittleEndian.PutUint64(image[8:], uint64(len(blocks)))
	binary.LittleEndian.PutUint64(image[16:], 7) // The final block is padded to four bytes.
	binary.LittleEndian.PutUint32(image[24:], 4)
	binary.LittleEndian.PutUint32(image[28:], 2)
	binary.LittleEndian.PutUint64(image[32:], 1<<63)
	binary.LittleEndian.PutUint64(image[40:], 1<<63|4)
	binary.LittleEndian.PutUint32(image[48:], adler32.Checksum(blocks[:4]))
	binary.LittleEndian.PutUint32(image[52:], adler32.Checksum(blocks[4:]))
	image = append(image, blocks...)
	if err := os.WriteFile(path, image, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyGCZBlocks(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := verifyGCZBlocks(canceled, path); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation returned %v", err)
	}
	for _, tc := range []struct {
		name string
		at   int
		want string
	}{
		{"wrong block count", 28, "block count"},
		{"truncated declared data", 8, "truncated"},
		{"wrong raw block size", 40, "extent"},
		{"damaged checksum", 48, "checksum mismatch in block 0"},
		{"damaged payload", 63, "checksum mismatch in block 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := append([]byte(nil), image...)
			modified[tc.at] ^= 1
			if err := os.WriteFile(path, modified, 0600); err != nil {
				t.Fatal(err)
			}
			if err := verifyGCZBlocks(t.Context(), path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestDolphinHashChecksProducedDiscSizeBeforeReading(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stage.gcz")
	var header [32]byte
	binary.LittleEndian.PutUint32(header[:], 0xb10bc001)
	binary.LittleEndian.PutUint64(header[16:24], 4096)
	if err := os.WriteFile(path, header[:], 0600); err != nil {
		t.Fatal(err)
	}
	_, err := dolphinDiscHash(context.Background(), filepath.Join(dir, "absent-engine"), path, dir, kind.GCZ, 4095)
	if err == nil || !strings.Contains(err.Error(), "expanded size limit") {
		t.Fatalf("expected the staged disc size to be checked before the engine runs, got %v", err)
	}
}

func TestDolphinConversionProfileCountsTowardFinalScratchLimit(t *testing.T) {
	parent := t.TempDir()
	source := filepath.Join(parent, "source.wia")
	header := testfixture.RVZHeader(128)
	copy(header, "WIA")
	if err := os.WriteFile(source, header, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROMCOMPRESSOR_TEST_VERIFY_ENGINE", "dolphin-convert")
	opts := Config{Format: kind.RVZ, Tools: map[string]string{"dolphin-tool": os.Args[0]},
		Inspect: func(_ context.Context, path string) (string, int64, error) {
			size, err := DolphinDiscSize(path, kind.RVZ, 0)
			return kind.RVZ, size, err
		}}
	// The RVZ alone fits the budget. Adding the generated profile exceeds it.
	for _, limit := range []int64{256, 1 << 20} {
		stage := t.TempDir()
		output := filepath.Join(stage, "out.rvz")
		opts.MaxOutput = limit
		err := convertDolphin(t.Context(), source, output, kind.WIA, opts)
		if limit == 256 && (err == nil || !strings.Contains(err.Error(), "output limit")) {
			t.Fatalf("conversion missed the engine profile: %v", err)
		}
		if limit > 256 && err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(stage)
		if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(output) {
			t.Fatalf("profile survived conversion: %v, %v", entries, err)
		}
	}
}
