// The extended-length form rename gives MoveFileExW, which fails on a long
// plain path where Windows long paths are not enabled (the default).

package guard

import (
	"strings"
	"testing"
)

func TestExtendedPrefixesOnlyLongPaths(t *testing.T) {
	long := `C:\` + strings.Repeat("d", longPath-len(`C:\`))
	short := long[:longPath-1]
	cases := []struct{ path, want string }{
		{`C:\short\name`, `C:\short\name`},
		{short, short},
		{long, `\\?\` + long},
		{`\\?\` + long, `\\?\` + long},
		{`\\server\share\` + strings.Repeat("d", longPath), `\\?\UNC\server\share\` + strings.Repeat("d", longPath)},
	}
	for _, c := range cases {
		got, err := extended(c.path)
		if err != nil || got != c.want {
			t.Errorf("extended(%q) = %q, %v; want %q", c.path, got, err, c.want)
		}
	}
}
