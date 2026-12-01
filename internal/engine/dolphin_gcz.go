package engine

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"hash/adler32"
	"io"

	"github.com/olsonb97/romcompressor.go/internal/fileops"
)

// Dolphin can log a GCZ block checksum mismatch and still return a logical
// disc hash. Check the stored block bytes before trusting that hash.
func verifyGCZBlocks(ctx context.Context, path string) error {
	file, info, err := fileops.OpenRegular(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var header [32]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return fmt.Errorf("read GCZ header: %w", err)
	}
	if binary.LittleEndian.Uint32(header[:4]) != 0xb10bc001 {
		return fmt.Errorf("invalid GCZ signature")
	}
	packedSize := binary.LittleEndian.Uint64(header[8:16])
	discSize := binary.LittleEndian.Uint64(header[16:24])
	blockSize := uint64(binary.LittleEndian.Uint32(header[24:28]))
	count := int64(binary.LittleEndian.Uint32(header[28:32]))
	if blockSize == 0 || discSize == 0 || (discSize-1)/blockSize+1 != uint64(count) {
		return fmt.Errorf("GCZ block count disagrees with the disc size")
	}
	hashStart := int64(len(header)) + count*8
	dataStart := hashStart + count*4
	if dataStart > info.Size() || packedSize > uint64(info.Size()-dataStart) {
		return fmt.Errorf("GCZ block table or data is truncated")
	}
	offsets := bufio.NewReader(io.NewSectionReader(file, int64(len(header)), count*8))
	hashes := bufio.NewReader(io.NewSectionReader(file, hashStart, count*4))
	var pointer [8]byte
	if _, err := io.ReadFull(offsets, pointer[:]); err != nil {
		return err
	}
	const rawBlock = uint64(1) << 63
	offset := binary.LittleEndian.Uint64(pointer[:]) &^ rawBlock
	if offset >= packedSize {
		return fmt.Errorf("GCZ first block lies outside its data")
	}
	data := io.NewSectionReader(file, dataStart+int64(offset), int64(packedSize-offset))
	reader := io.LimitedReader{R: &fileops.ContextReader{Context: ctx, Reader: bufio.NewReaderSize(data, 64<<10)}}
	buffer := make([]byte, 32<<10)
	hash := adler32.New()
	var expected [4]byte
	for i := int64(0); i < count; i++ {
		entry := binary.LittleEndian.Uint64(pointer[:])
		end := packedSize
		if i+1 < count {
			if _, err := io.ReadFull(offsets, pointer[:]); err != nil {
				return err
			}
			end = binary.LittleEndian.Uint64(pointer[:]) &^ rawBlock
		}
		if end <= offset || end > packedSize || entry&rawBlock != 0 && end-offset != blockSize {
			return fmt.Errorf("invalid GCZ block %d extent", i)
		}
		if end-offset > blockSize+64 { // Dolphin's compressed-block buffer includes 64 bytes of slack.
			return fmt.Errorf("GCZ block %d exceeds its maximum stored size", i)
		}
		if _, err := io.ReadFull(hashes, expected[:]); err != nil {
			return err
		}
		hash.Reset()
		reader.N = int64(end - offset)
		if _, err := io.CopyBuffer(hash, &reader, buffer); err != nil {
			return err
		}
		if reader.N != 0 {
			return io.ErrUnexpectedEOF
		}
		if hash.Sum32() != binary.LittleEndian.Uint32(expected[:]) {
			return fmt.Errorf("GCZ checksum mismatch in block %d", i)
		}
		offset = end
	}
	return ctx.Err()
}
