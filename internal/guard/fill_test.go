// Logical-end scans read past zero tails and reject short reads instead of trusting stale bytes.

package guard

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type readerAtFunc func([]byte, int64) (int, error)

func (fn readerAtFunc) ReadAt(p []byte, off int64) (int, error) {
	return fn(p, off)
}

func TestLogicalEndCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data []byte
		want int64
	}{
		{name: "empty", data: nil, want: 0},
		{name: "appended", data: []byte("{}\n{}\n"), want: 6},
		{name: "zero tail", data: append([]byte("{}\n"), make([]byte, 2*fillStep+17)...), want: 3},
		{name: "only zeros", data: make([]byte, fillStep+16), want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "security.log")
			if err := os.WriteFile(path, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			got, err := logicalEnd(file)
			if err != nil || got != tc.want {
				t.Fatalf("logicalEnd = (%d, %v), want (%d, nil)", got, err, tc.want)
			}
		})
	}
}

func TestLogicalEndRejectsShortRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		actual   []byte
		staleEnd int64
	}{
		{name: "truncated to empty", actual: nil, staleEnd: 64},
		{name: "truncated mid-file", actual: []byte("{}\n"), staleEnd: 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "security.log")
			if err := os.WriteFile(path, tc.actual, 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			got, err := logicalEndAt(file, tc.staleEnd)
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("logicalEndAt(stale=%d) = (%d, %v), want (0, %v)", tc.staleEnd, got, err, io.ErrUnexpectedEOF)
			}
		})
	}

	t.Run("exact EOF read succeeds", func(t *testing.T) {
		t.Parallel()
		content := []byte("{}\n\x00\x00")
		got, err := logicalEndAt(readerAtFunc(func(p []byte, off int64) (int, error) {
			n := copy(p, content[off:])
			return n, io.EOF
		}), int64(len(content)))
		if err != nil || got != 3 {
			t.Fatalf("logicalEndAt(exact EOF) = (%d, %v), want (3, nil)", got, err)
		}
	})

	t.Run("non-EOF error propagates", func(t *testing.T) {
		t.Parallel()
		wantErr := errors.New("disk read failed")
		_, err := logicalEndAt(readerAtFunc(func(p []byte, _ int64) (int, error) {
			copy(p, bytes.Repeat([]byte{'x'}, len(p)))
			return len(p), wantErr
		}), 16)
		if !errors.Is(err, wantErr) {
			t.Fatalf("logicalEndAt(io err) = %v, want %v", err, wantErr)
		}
	})
}
