//go:build !windows

package engine

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/olsonb97/romcompressor.go/internal/fileops"
)

func switchTempDir(stage fileops.Stage) (string, func(), error) {
	// Python's multiprocessing.Manager appends pymp-*/listener-* and binds
	// an AF_UNIX socket, whose pathname must fit in the kernel's fixed buffer.
	if len(stage.Path()) <= 64 {
		return stage.Path(), func() {}, nil
	}
	alias, err := fileops.NewStage("/tmp", "rc-nsz-")
	if err != nil {
		return "", nil, fmt.Errorf("create short NSZ scratch path: %w", err)
	}
	target, err := filepath.Abs(stage.Path())
	link := filepath.Join(alias.Path(), "t")
	if err == nil {
		err = os.Symlink(target, link)
	}
	if err != nil {
		alias.Cleanup()
		return "", nil, fmt.Errorf("link short NSZ scratch path: %w", err)
	}
	return link, alias.Cleanup, nil
}
