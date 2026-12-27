// Compressing a rotated file, as the gateway does: one pass describes it
// (size, SHA-256, first and last record times), a second writes it gzip-
// compressed (RFC 1952, Go's default level) to a temporary name, syncs it,
// renames it and syncs the folder, so a crash leaves either no compressed
// file or a complete one. The description goes in the gzip header comment.

package guard

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// stoppable reads from its reader until ctx ends.
type stoppable struct {
	ctx context.Context
	io.Reader
}

func (s stoppable) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.Reader.Read(p)
}

// describe reads the records of a plain file once: their size, SHA-256 and
// the times of the first and last. A zero tail that a failed write left in a
// replaced file is no part of them.
func describe(ctx context.Context, path string) (r record, err error) {
	// #nosec G304 -- a file in the configured security log folder
	file, err := os.Open(path)
	if err != nil {
		return record{}, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	return describeRecords(ctx, file)
}

// describeRecords is describe for the open file.
func describeRecords(ctx context.Context, file *os.File) (r record, err error) {
	end, err := logicalEnd(file)
	if err != nil {
		return record{}, err
	}
	sum := sha256.New()
	reader := bufio.NewReaderSize(io.TeeReader(stoppable{ctx, io.NewSectionReader(file, 0, end)}, sum), 64<<10)
	for {
		line, err := reader.ReadSlice('\n')
		r.Bytes += int64(len(line))
		if at, ok := lineTime(line); ok && err == nil {
			if r.First.IsZero() {
				r.First = at
			}
			r.Last = at
		}
		if err == io.EOF {
			break
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return record{}, err
		}
	}
	r.Digest = hex.EncodeToString(sum.Sum(nil))
	return r, nil
}

// lineTime reads a record's time without decoding the rest of it.
func lineTime(line []byte) (time.Time, bool) {
	_, rest, found := bytes.Cut(line, []byte(`"time":"`))
	text, _, closed := bytes.Cut(rest, []byte(`"`))
	if !found || !closed {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, string(text))
	return at, err == nil
}

// pack is packInto for the folder dir.
func pack(ctx context.Context, src, dir string, room int64) (e placed, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return placed{}, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return packInto(ctx, src, root, room)
}

// packInto publishes the file src compressed in root only when its stored size
// fits room. It replaces a copy there only when the new one holds what its header
// says: the second reading of src may differ from the first. When ctx ends before
// the copy has its name, it leaves none.
func packInto(ctx context.Context, src string, root *os.Root, room int64) (placed, error) {
	r, err := describe(ctx, src)
	if stop := ctx.Err(); stop != nil {
		return placed{}, stop
	}
	if err != nil {
		return placed{}, unreadable(err)
	}
	name := filepath.Base(src) + securitylog.PackedSuffix
	old, err := vacant(root, name, r.Digest)
	if err != nil {
		return placed{}, err
	}
	out, err := securitylog.Temporary(root, name)
	if err != nil {
		return placed{}, err
	}
	temporary := filepath.Base(out.Name())
	if r.Archived, err = writePacked(ctx, src, out, r); err != nil {
		return placed{}, errors.Join(err, root.Remove(temporary))
	}
	if r.Archived > room {
		if err := root.Remove(temporary); err != nil {
			return placed{}, err
		}
		return placed{}, errArchiveFull
	}
	if old != nil {
		err = intact(root, temporary, r)
	}
	if err == nil {
		err = ctx.Err()
	}
	var file os.FileInfo
	if err == nil {
		file, err = publish(root, temporary, name, old)
	}
	if err != nil {
		return placed{}, errors.Join(err, root.Remove(temporary))
	}
	return placed{r, file}, securitylog.SyncRoot(root)
}

// writePacked writes the records of src compressed to out, syncs and closes out
// and returns its size.
func writePacked(ctx context.Context, src string, out *os.File, r record) (size int64, err error) {
	defer func() { err = errors.Join(err, out.Close()) }()
	// #nosec G304 -- a file in the configured security log folder
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer func() {
		err = errors.Join(err, in.Close())
	}()
	end, err := logicalEnd(in)
	if err != nil {
		return 0, err
	}
	zw, err := gzip.NewWriterLevel(out, gzip.DefaultCompression)
	if err != nil {
		return 0, err
	}
	zw.Name, zw.Comment, zw.ModTime = filepath.Base(src), securitylog.Header{First: r.First, Last: r.Last, Digest: r.Digest, Bytes: r.Bytes}.Comment(), r.Last
	_, err = io.Copy(zw, stoppable{ctx, io.NewSectionReader(in, 0, end)})
	if err == nil {
		err = zw.Close()
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = out.Sync()
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return 0, err
	}
	info, err := out.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// stored describes f in root, its folder, as it is stored: Bytes is its stored size and
// Digest the SHA-256 of the stored bytes. The record times come from the
// header of a compressed file, else from its records.
func stored(ctx context.Context, root *os.Root, f securitylog.File) (r record, err error) {
	file, _, err := securitylog.OpenIn(root, f.Name)
	if err != nil {
		return record{}, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	if f.Packed {
		r, err = readHeader(file)
	} else {
		r, err = describeRecords(ctx, file)
	}
	if err != nil {
		return record{}, err
	}
	r.Bytes = f.Bytes
	if r.Digest, err = sumOf(stoppable{ctx, io.NewSectionReader(file, 0, math.MaxInt64)}); err != nil {
		return record{}, err
	}
	return r, nil
}

// header reads the description pack wrote in a compressed file's gzip header
// comment: the original file's size, SHA-256 and first and last record times.
func header(path string) (r record, err error) {
	// #nosec G304 -- a file in the configured security log folders
	file, err := os.Open(path)
	if err != nil {
		return record{}, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	return readHeader(file)
}

// readHeader is header for the open file.
func readHeader(file *os.File) (r record, err error) {
	zr, err := gzip.NewReader(file)
	if err != nil {
		return record{}, err
	}
	defer func() {
		err = errors.Join(err, zr.Close())
	}()
	h, err := securitylog.ParseComment(zr.Comment, math.MaxInt64)
	if err != nil {
		return record{}, fmt.Errorf("archive header: %w", err)
	}
	return record{First: h.First, Last: h.Last, Digest: h.Digest, Bytes: h.Bytes}, nil
}
