// The container files against the launcher: the folder that the Dockerfile
// fills holds what up -programs reads, and the launcher accepts each command
// that compose.yaml and the Dockerfile start it with.

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

var (
	buildLine = regexp.MustCompile(`(?m)^\s*go build .*-o (\S+)/ (\./cmd/.*)$`)
	copyLine  = regexp.MustCompile(`(?m)^COPY --from=(\w+) (\S+) (\S+)$`)
	execLine  = regexp.MustCompile(`(?m)^(?:ENTRYPOINT|\s+CMD) (\[.*\])$`)
)

// image is what the Dockerfile puts into the container: the folder of the
// programs, their names, the shop's folder in it, and the commands it names.
type image struct {
	folder   string
	programs []string
	shop     string
	commands [][]string
}

func readImage(t *testing.T) image {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n") // a Windows checkout has both forms
	build := buildLine.FindStringSubmatch(text)
	if build == nil {
		t.Fatal("the Dockerfile builds no programs")
	}
	var made image
	for source := range strings.FieldsSeq(build[2]) {
		if _, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(source), "main.go")); err != nil {
			t.Errorf("a program that the Dockerfile builds: %v", err)
		}
		made.programs = append(made.programs, path.Base(source))
	}
	for _, line := range copyLine.FindAllStringSubmatch(text, -1) {
		switch from, source, target := line[1], line[2], line[3]; {
		case from == "shop":
			made.shop = strings.TrimPrefix(target, build[1]+"/")
		case source == build[1]:
			made.folder = target
		}
	}
	for _, line := range execLine.FindAllStringSubmatch(text, -1) {
		var command []string
		if err := json.Unmarshal([]byte(line[1]), &command); err != nil {
			t.Fatalf("%s: %v", line[1], err)
		}
		made.commands = append(made.commands, command)
	}
	if made.folder == "" || made.shop == "" || len(made.commands) != 2 {
		t.Fatalf("the Dockerfile's image: %+v", made)
	}
	return made
}

func TestImageHoldsWhatTheLauncherRuns(t *testing.T) {
	t.Parallel()
	made := readImage(t)
	folder := t.TempDir()
	for _, name := range made.programs {
		if err := os.WriteFile(filepath.Join(folder, executable(name)), nil, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	shop := filepath.Join(folder, filepath.FromSlash(made.shop))
	if err := os.MkdirAll(shop, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shop, "index.html"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := fetchPrograms(filepath.Join(t.TempDir(), "home"), folder); err != nil {
		t.Errorf("the image's folder: %v", err)
	}
	for _, command := range made.commands {
		if path.Dir(command[0]) != made.folder || !slices.Contains(made.programs, path.Base(command[0])) {
			t.Errorf("the image starts %s, which it does not hold", command[0])
		}
		for _, name := range command[1:] {
			if commands()[name] == nil {
				t.Errorf("the image runs demo %s, which is no command", name)
			}
		}
	}
}

// container is the part of a compose service that the launcher meets.
type container struct {
	Image   string   `yaml:"image"`
	Pull    string   `yaml:"pull_policy"`
	Command []string `yaml:"command"`
	Tmpfs   []string `yaml:"tmpfs"`
	Volumes []string `yaml:"volumes"`
	Memory  string   `yaml:"mem_limit"`
	Pids    int      `yaml:"pids_limit"`
}

// writable returns the folders of c in memory, without their options.
func (c container) writable() []string {
	var folders []string
	for _, mount := range c.Tmpfs {
		folder, _, _ := strings.Cut(mount, ":")
		folders = append(folders, folder)
	}
	return folders
}

// target reports whether a volume of c is mounted at folder.
func (c container) target(folder string) bool {
	return slices.ContainsFunc(c.Volumes, func(volume string) bool {
		return strings.HasSuffix(volume, ":"+folder+":ro")
	})
}

func readCompose(t *testing.T) map[string]container {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Services map[string]container `yaml:"services"`
	}
	if err := yaml.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	return file.Services
}

// replaceValue puts value after the flag name in args and returns what was there.
func replaceValue(t *testing.T, args []string, name, value string) string {
	t.Helper()
	at := slices.Index(args, name) + 1
	if at == 0 || at == len(args) {
		t.Fatalf("the command %q gives no %s", args, name)
	}
	old := args[at]
	args[at] = value
	return old
}

// The images exist on this host only. Without the policy, Compose asks a
// registry for an absent one before it builds it.
func TestComposeNeverPulls(t *testing.T) {
	t.Parallel()
	for name, service := range readCompose(t) {
		if service.Pull != "never" {
			t.Errorf("%s: pull_policy %q of %s, want never", name, service.Pull, service.Image)
		}
	}
}

// Without a limit, one container can take all memory or all process IDs of the
// host, and the other one stops with it.
func TestComposeLimitsEachContainer(t *testing.T) {
	t.Parallel()
	for name, service := range readCompose(t) {
		if service.Memory == "" || service.Pids <= 0 {
			t.Errorf("%s: mem_limit %q and pids_limit %d, want both", name, service.Memory, service.Pids)
		}
		for _, mount := range service.Tmpfs {
			if !strings.Contains(mount, "size=") {
				t.Errorf("%s: the folder in memory %q has no size", name, mount)
			}
		}
	}
}

// An image copied to another host carries the licence texts with it.
func TestImageHoldsTheLicences(t *testing.T) {
	t.Parallel()
	for file, line := range map[string]string{
		"Dockerfile":    "COPY LICENSE NOTICE THIRD_PARTY_NOTICES /licenses/",
		".dockerignore": "!LICENSE\n!NOTICE\n!THIRD_PARTY_NOTICES",
	} {
		data, err := os.ReadFile(filepath.Join("..", "..", file))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(data), "\r\n", "\n") // a Windows checkout has both forms
		if !strings.Contains(text, "\n"+line+"\n") {
			t.Errorf("%s has no line %q", file, line)
		}
	}
}

func TestLauncherAcceptsComposeUp(t *testing.T) {
	t.Parallel()
	service := readCompose(t)["fetch"]
	if len(service.Command) == 0 || service.Command[0] != "up" {
		t.Fatalf("the fetch service runs %q", service.Command)
	}
	args := service.Command[1:]
	// The refusal of this address comes after every flag and the mode were accepted.
	replaceValue(t, args, "-bind", "127.0.0.1")
	if home := replaceValue(t, args, "-home", t.TempDir()); !slices.Contains(service.writable(), home) {
		t.Errorf("-home %s is not a writable folder of the container", home)
	}
	if programs, held := replaceValue(t, args, "-programs", t.TempDir()), readImage(t).folder; programs != held {
		t.Errorf("-programs %s, but the image holds them in %s", programs, held)
	}
	if certs := replaceValue(t, args, "-certs", t.TempDir()); !service.target(certs) {
		t.Errorf("-certs %s is not mounted", certs)
	}
	if err := up(args); !errors.Is(err, errInternalBind) {
		t.Errorf("demo up %q: %v", args, err)
	}
}

func TestLauncherAcceptsComposePrepare(t *testing.T) {
	t.Parallel()
	service := readCompose(t)["setup"]
	if len(service.Command) == 0 || service.Command[0] != "prepare" {
		t.Fatalf("the setup service runs %q", service.Command)
	}
	args, folder := service.Command[1:], t.TempDir()
	certs := replaceValue(t, args, "-certs", folder)
	for _, name := range []string{baselineFile, denyAllFile} {
		if !service.target(certs + "/" + name) {
			t.Errorf("%s/%s is not mounted", certs, name)
		}
	}
	// An empty folder stops prepare after its flags, before it looks for a gateway.
	var missing missingFile
	if err := prepare(args); !errors.As(err, &missing) || missing.name != baselineFile {
		t.Errorf("demo prepare %q: %v", args, err)
	}
}
