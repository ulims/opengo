// Command ci checks module installation the way downstream consumers use it.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"golang.org/x/mod/zip"
)

const core = "github.com/ulims/opengo"
const consumer = "example.com/opengo-installcheck"

// The i18n module first ships with the v1.1 line. Older releases have no
// i18n tag to download, diff against or roll back to.
func hasI18n(version string) bool {
	return version == candidateVersion || semver.Compare(version, "v1.1.0-0") >= 0
}

var integrationContracts = map[string]string{
	"i18n":       "var _ opengo.Renderer = addon.Renderer(nil)",
	"bson":       "var _ opengo.MediaCodec = addon.Codec{}",
	"gojson":     "var _ opengo.JSONCodec = addon.Codec{}",
	"http3":      "var _ func(context.Context, *opengo.App, string, *tls.Config) error = addon.ListenAndServe",
	"jsoniter":   "var _ opengo.JSONCodec = addon.Codec{}",
	"msgpack":    "var _ opengo.MediaCodec = addon.Codec{}",
	"playground": "var _ opengo.Validator = addon.New(\"validate\")",
	"protobuf":   "var _ opengo.MediaCodec = addon.Codec{}",
	"sonic":      "var _ opengo.JSONCodec = addon.Codec{}",
	"toml":       "var _ opengo.MediaCodec = addon.Codec{}",
	"yaml":       "var _ opengo.YAMLCodec = addon.Codec{}",
}

type installTarget struct {
	module.Version
	dir       string
	test      string
	coreFloor string
}

func main() {
	root := flag.String("root", "../..", "opengo checkout")
	version := flag.String("version", "v1.1.0", "version of the core and integration tags")
	published := flag.Bool("published", false, "install published tags through the configured Go proxy")
	baseline := flag.String("baseline", "", "published version to check for API compatibility and rollback")
	baselineDir := flag.String("baseline-dir", "", "package a local baseline checkout for a fixture run")
	upgradeTo := flag.String("upgrade-to", "", "use a published target instead of packaging the candidate checkout")
	flag.Parse()
	log.SetFlags(0)
	if *baseline != "" {
		if *published {
			log.Fatal("-baseline and -published select different checks")
		}
		if err := checkCompatibility(*root, *baseline, *baselineDir, *upgradeTo); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *baselineDir != "" || *upgradeTo != "" {
		log.Fatal("-baseline-dir and -upgrade-to require -baseline")
	}
	if err := checkInstalls(*root, *version, *published); err != nil {
		log.Fatal(err)
	}
}

func checkInstalls(root, version string, published bool) error {
	if module.CanonicalVersion(version) != version || version == "" {
		return fmt.Errorf("expected a canonical Go module version, got %q", version)
	}
	targets, err := readTargets(root, version)
	if err != nil {
		return err
	}
	scratch, err := os.MkdirTemp("", "opengo-installcheck-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	env := consumerEnv(scratch)
	goVersion, err := runGo(scratch, env, "env", "GOVERSION")
	if err != nil {
		return err
	}
	if strings.TrimSpace(goVersion) != runtime.Version() {
		return fmt.Errorf("consumer Go version %q differs from checker %s", strings.TrimSpace(goVersion), runtime.Version())
	}
	fmt.Printf("Checking clean installs with %s\n", runtime.Version())
	if !published {
		proxyDir := filepath.Join(scratch, "proxy")
		for _, target := range targets {
			if err := publishModule(proxyDir, target); err != nil {
				return fmt.Errorf("package %s: %w", target.Path, err)
			}
		}
		env, err = useFixtureProxy(scratch, env, proxyDir)
		if err != nil {
			return err
		}
	}
	var failures []error
	for i, target := range targets {
		if err := checkConsumer(filepath.Join(scratch, fmt.Sprintf("consumer-%d", i)), env, target); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", target.Version, err))
		}
	}
	return errors.Join(failures...)
}

func consumerEnv(scratch string) []string {
	// Keep the isolated module cache writable so its owner can remove it after the check.
	return append(os.Environ(), "GOWORK=off", "GOFLAGS=-modcacherw", "GOTOOLCHAIN=local",
		"GOROOT="+runtime.GOROOT(), "PATH="+filepath.Join(runtime.GOROOT(), "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GOMODCACHE="+filepath.Join(scratch, "modcache"))
}

func useFixtureProxy(dir string, env []string, proxyDir string) ([]string, error) {
	upstream, err := runGo(dir, env, "env", "GOPROXY")
	if err != nil {
		return nil, fmt.Errorf("read GOPROXY: %w", err)
	}
	noSumDB, err := runGo(dir, env, "env", "GONOSUMDB")
	if err != nil {
		return nil, fmt.Errorf("read GONOSUMDB: %w", err)
	}
	proxyPath := filepath.ToSlash(proxyDir)
	if filepath.VolumeName(proxyDir) != "" {
		proxyPath = "/" + proxyPath
	}
	proxy := (&url.URL{Scheme: "file", Path: proxyPath}).String()
	// Exempt the fixture modules while preserving existing checksum policy.
	return append(append([]string(nil), env...), "GOPROXY="+proxy+","+strings.TrimSpace(upstream),
		"GONOPROXY=none", "GONOSUMDB="+strings.Trim(strings.TrimSpace(noSumDB)+","+core, ",")), nil
}

func readTargets(root, version string) ([]installTarget, error) {
	expected := len(integrationContracts) + 1
	if !hasI18n(version) {
		expected--
	}
	targets := []installTarget{{
		Version: module.Version{Path: core, Version: version}, dir: root,
		test: coreTest, coreFloor: version,
	}}
	integrations := filepath.Join(root, "integrations")
	entries, err := os.ReadDir(integrations)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(integrations, entry.Name())
		if entry.Name() == "i18n" && !hasI18n(version) {
			continue
		}
		name := filepath.Join(dir, "go.mod")
		data, err := os.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		file, err := modfile.ParseLax(name, data, nil)
		if err != nil {
			return nil, err
		}
		path := core + "/integrations/" + entry.Name()
		if file.Module == nil || file.Module.Mod.Path != path {
			return nil, fmt.Errorf("%s: expected module %s", name, path)
		}
		contract, ok := integrationContracts[entry.Name()]
		if !ok {
			return nil, fmt.Errorf("%s: add an install contract for this integration", path)
		}
		floor := ""
		for _, requirement := range file.Require {
			if requirement.Mod.Path == core {
				floor = requirement.Mod.Version
			}
		}
		if floor == "" {
			return nil, fmt.Errorf("%s: missing required core version", path)
		}
		imports := ""
		if entry.Name() == "http3" {
			imports = "import \"context\"\nimport \"crypto/tls\""
		}
		targets = append(targets, installTarget{
			Version: module.Version{Path: path, Version: version}, dir: dir, coreFloor: floor,
			test: fmt.Sprintf("package installcheck\nimport %q\nimport addon %q\n%s\n%s\n",
				core, path, imports, contract),
		})
	}
	if len(targets) != expected {
		return nil, errors.New("integration modules and clean-install contracts differ")
	}
	return targets, nil
}

func publishModule(proxy string, target installTarget) error {
	path, err := module.EscapePath(target.Path)
	if err != nil {
		return err
	}
	version, err := module.EscapeVersion(target.Version.Version)
	if err != nil {
		return err
	}
	dir := filepath.Join(proxy, filepath.FromSlash(path), "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := filepath.Join(dir, version)
	manifest, err := os.ReadFile(filepath.Join(target.dir, "go.mod"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(name+".mod", manifest, 0o644); err != nil {
		return err
	}
	info, err := json.Marshal(struct {
		Version string
		Time    time.Time
	}{target.Version.Version, time.Unix(0, 0).UTC()})
	if err != nil {
		return err
	}
	if err := os.WriteFile(name+".info", info, 0o644); err != nil {
		return err
	}
	archive, err := os.Create(name + ".zip")
	if err != nil {
		return err
	}
	zipErr := zip.CreateFromDir(archive, target.Version, target.dir)
	return errors.Join(zipErr, archive.Close())
}

func checkConsumer(dir string, env []string, target installTarget) error {
	return installConsumer(dir, env, target, false)
}

func installConsumer(dir string, env []string, target installTarget, pinCore bool) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	manifest := fmt.Sprintf("module %s\n\ngo 1.26.0\n\nrequire %s %s\n", consumer, target.Path, target.Version.Version)
	if pinCore {
		manifest += fmt.Sprintf("require %s %s\n", core, target.coreFloor)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(manifest), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "install_test.go"), []byte(target.test), 0o644); err != nil {
		return err
	}
	if _, err := runGo(dir, env, "mod", "tidy"); err != nil {
		return err
	}
	return testConsumer(dir, env, target)
}

func testConsumer(dir string, env []string, target installTarget) error {
	graph, err := runGo(dir, env, "list", "-mod=readonly", "-m", "-json", "all")
	if err != nil {
		return err
	}
	if err := checkGraph(graph, target); err != nil {
		return err
	}
	if _, err := runGo(dir, env, "test", "-mod=readonly", "-count=1", "."); err != nil {
		return err
	}
	fmt.Printf("Installed %s@%s with core %s\n", target.Path, target.Version.Version, target.coreFloor)
	return nil
}

func runGo(dir string, env []string, args ...string) (string, error) {
	// Follow the checker's own toolchain when it was selected through
	// GOTOOLCHAIN rather than using a different Go binary on PATH.
	binary := "go"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	cmd := exec.Command(filepath.Join(runtime.GOROOT(), "bin", binary), args...)
	cmd.Dir, cmd.Env = dir, env
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("go %s: %w\n%s%s", strings.Join(args, " "), err, output, exit.Stderr)
		}
		return "", err
	}
	return string(output), nil
}

func checkGraph(graph string, target installTarget) error {
	selected := make(map[string]string)
	decoder := json.NewDecoder(strings.NewReader(graph))
	for {
		var item struct {
			Path, Version string
			Replace       *module.Version
		}
		if err := decoder.Decode(&item); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return err
		}
		if item.Replace != nil {
			return fmt.Errorf("module graph uses a replacement for %s", item.Path)
		}
		selected[item.Path] = item.Version
	}
	if selected[target.Path] != target.Version.Version || selected[core] != target.coreFloor {
		return fmt.Errorf("resolved %s@%s and core@%s, want %s and %s",
			target.Path, selected[target.Path], selected[core], target.Version.Version, target.coreFloor)
	}
	if target.Path == core && len(selected) != 2 {
		return fmt.Errorf("core install resolved dependencies beyond %s and %s: %v", consumer, core, selected)
	}
	return nil
}

const coreTest = `package installcheck

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ulims/opengo"
)

func TestInstalledCore(t *testing.T) {
	app := opengo.New()
	app.GET("/health", func(c *opengo.Context) error {
		return c.String(http.StatusOK, "ready")
	})
	response := httptest.NewRecorder()
	app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/health", nil))
	if response.Code != http.StatusOK || response.Body.String() != "ready" {
		t.Fatalf("installed core returned %d %q", response.Code, response.Body.String())
	}
}
`
