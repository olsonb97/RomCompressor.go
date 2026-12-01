package romcompressor

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlaylistRawCDCopiesPreserveSBI(t *testing.T) {
	for _, extension := range []string{".cdr", ".toast", ".cdi", ".nrg"} {
		t.Run(extension, func(t *testing.T) {
			dir := t.TempDir()
			image := filepath.Join(dir, "disc"+extension)
			playlist := filepath.Join(dir, "game.m3u")
			sidecar := filepath.Join(dir, "disc.sBi")
			originals := map[string][]byte{
				image:    []byte("generated raw CD image"),
				playlist: []byte("disc" + extension + "\n"),
				sidecar:  []byte("SBI\x00generated companion"),
			}
			for path, data := range originals {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			output := filepath.Join(dir, "restored.m3u")
			if _, err := ConvertPlaylist(context.Background(), playlist, output, Options{Format: Raw}); err != nil {
				t.Fatal(err)
			}
			for name, expected := range map[string][]byte{"disc" + extension: originals[image], "disc.sbi": originals[sidecar]} {
				actual, err := os.ReadFile(filepath.Join(dir, "restored", name))
				if err != nil || !bytes.Equal(actual, expected) {
					t.Fatalf("restored %s: %v", name, err)
				}
			}
			assertPlaylistOriginals(t, originals)
		})
	}
}

func TestPlaylistDetectsNewCompanionForEarlierDisc(t *testing.T) {
	for _, format := range []Format{CSO, Raw} {
		t.Run(string(format), func(t *testing.T) {
			source, _ := playlistFixture(t)
			dir := filepath.Dir(source)
			output := filepath.Join(dir, "out.m3u")
			sbi := filepath.Join(dir, "first", "disc.sBi")
			data := []byte("SBI\x00new subchannel data")
			var added bool
			_, err := ConvertPlaylist(t.Context(), source, output, Options{Format: format, Progress: func(p Progress) {
				if !added && strings.HasPrefix(p.Phase, "disc 2/2 ") {
					if err := os.WriteFile(sbi, data, 0600); err != nil {
						t.Fatal(err)
					}
					added = true
				}
			}})
			if !added || err == nil {
				t.Fatalf("companion added = %v, conversion = %v", added, err)
			}
			for _, path := range []string{output, filepath.Join(dir, "out")} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatalf("unexpected output at %s: %v", path, err)
				}
			}
			if got, err := os.ReadFile(sbi); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("new source companion changed: %v", err)
			}
		})
	}
}
