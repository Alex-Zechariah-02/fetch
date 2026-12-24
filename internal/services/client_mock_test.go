// The development stand-in (client/src/dev) answers for the services while a
// screen is built. These tests read its route table and its copies of the
// services' numbers from the source, and fail when one no longer agrees with
// Operations or the service's constant.

package services

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStandInRoutesMatchTheOperations(t *testing.T) {
	t.Parallel()
	row := regexp.MustCompile(`(?m)^\s*on(?:Auth)?\('([A-Z]+)', /\^(\S+)\$/, '([^']+)', (null|all|\[[^\]]*\]), '(\w+)'`)
	source := clientSource(t, "dev/mock.ts") + clientSource(t, "dev/orders.ts")
	var answered []string
	for _, route := range row.FindAllStringSubmatch(source, -1) {
		target := strings.NewReplacer(`\/`, "/", `([^/]+)`, "*").Replace(route[2])
		roles := []string{}
		switch route[4] {
		case "null":
		case "all":
			roles = clientList(t, "roles")
		default:
			for _, quoted := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(route[4], -1) {
				roles = append(roles, quoted[1])
			}
		}
		slices.Sort(roles)
		answered = append(answered, strings.Join([]string{route[3], route[5], route[1], target, strings.Join(roles, "+")}, " "))
	}
	if calls := regexp.MustCompile(`(?m)^\s*on(?:Auth)?\(`).FindAllString(source, -1); len(calls) != len(answered) {
		t.Fatalf("the stand-in adds %d routes and the test reads %d", len(calls), len(answered))
	}
	var operations []string
	for _, op := range Operations() {
		operations = append(operations, strings.Join([]string{op.ID, op.API, op.Method, op.Target, strings.Join(slices.Sorted(slices.Values(op.Roles)), "+")}, " "))
	}
	for _, route := range answered {
		if !slices.Contains(operations, route) {
			t.Errorf("no operation is the stand-in's %q", route)
		}
	}
	for _, op := range operations {
		if !slices.Contains(answered, op) {
			t.Errorf("the stand-in does not answer %q", op)
		}
	}
}

func TestStandInMarksACutPreview(t *testing.T) {
	t.Parallel()
	mark := regexp.MustCompile(`letters\.slice\(0, previewLength\)\.join\(''\) \+ '([^']*)'`).FindStringSubmatch(clientSource(t, "dev/mock.ts"))
	if mark == nil {
		t.Fatal("dev/mock.ts: no cut preview")
	}
	kept := strings.Repeat("a", previewRunes)
	if got := preview(kept + "a"); got != kept+mark[1] {
		t.Errorf("the service ends a cut preview with %q, the stand-in with %q", strings.TrimPrefix(got, kept), mark[1])
	}
}

func TestStandInNumbersMatchTheServices(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		path, pattern string
		want          int
	}{
		{"dev/routes.ts", `free <= ([0-9]+) \? 'low'`, lowStock},
		{"dev/orders.ts", `length >= ([0-9]+)\) return err\(409, 'delivery_limit'`, maxCarried},
		{"dev/mock.ts", `(?m)^const lifetime = ([0-9]+) \* 60_000$`, int(TokenLifetime / time.Minute)},
		{"dev/mock.ts", `(?m)^const previewLength = ([0-9]+)$`, previewRunes},
	} {
		if got := clientNumber(t, c.path, c.pattern); got != c.want {
			t.Errorf("%s %s = %d, the service's number is %d", c.path, c.pattern, got, c.want)
		}
	}
}
