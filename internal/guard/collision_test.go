// A different archived file of a live rotation's name stays listed beside
// the live copy so its bytes still count toward the archive bound; only
// copies of the same content merge.

package guard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArchivedCollisionCountsInBudget(t *testing.T) {
	t.Parallel()
	active := "orders-security.log"
	name := "orders-security-2026-01-01T00-00-00.000.log"
	refused := `{"kind":"request.refused","time":"2026-01-01T00:00:01Z"}` + "\n"
	admitted := `{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}` + "\n"

	t.Run("different", func(t *testing.T) {
		t.Parallel()
		other, live, archive := t.TempDir(), t.TempDir(), t.TempDir()
		src := filepath.Join(other, name)
		if err := os.WriteFile(src, []byte(refused), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, live, unboundedArchive); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(src); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, []byte(admitted), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, archive, unboundedArchive); err != nil {
			t.Fatal(err)
		}
		files, err := rotatedFiles(t.Context(), filepath.Join(live, active), archive)
		if err != nil {
			t.Fatal(err)
		}
		archived := 0
		for _, f := range files {
			if f.Archived {
				archived++
			}
		}
		if len(files) != 2 || archived != 1 {
			t.Fatalf("a different archived file of the same name merged: %d entries, %d archived, want 2 and 1", len(files), archived)
		}
	})

	t.Run("same", func(t *testing.T) {
		t.Parallel()
		other, live, archive := t.TempDir(), t.TempDir(), t.TempDir()
		src := filepath.Join(other, name)
		if err := os.WriteFile(src, []byte(admitted), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, live, unboundedArchive); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, archive, unboundedArchive); err != nil {
			t.Fatal(err)
		}
		files, err := rotatedFiles(t.Context(), filepath.Join(live, active), archive)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 || files[0].Dir != live {
			t.Fatalf("copies of one file listed apart: %+v, want the live copy", files)
		}
	})

	t.Run("plain", func(t *testing.T) {
		t.Parallel()
		other, live, archive := t.TempDir(), t.TempDir(), t.TempDir()
		src := filepath.Join(other, name)
		if err := os.WriteFile(src, []byte(admitted), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, archive, unboundedArchive); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(src, filepath.Join(live, name)); err != nil {
			t.Fatal(err)
		}
		files, err := rotatedFiles(t.Context(), filepath.Join(live, active), archive)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 || files[0].Dir != live || files[0].Packed {
			t.Fatalf("a live plain file and its packed copy listed apart: %+v, want the live plain file", files)
		}
	})
}
