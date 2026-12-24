package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/module"
)

func TestCompatibilityConsumerRestoresBaselineAfterAPIBreak(t *testing.T) {
	scratch := t.TempDir()
	proxy := filepath.Join(scratch, "proxy")
	addon := core + "/integrations/sample"
	makeRelease := func(path, version, requirements, source string) installTarget {
		t.Helper()
		target := installTarget{
			Version:   module.Version{Path: path, Version: version},
			coreFloor: version,
			dir:       t.TempDir(),
			test:      "package installcheck\nimport \"" + addon + "\"\nvar _ func() int = sample.Stable\n",
		}
		for name, content := range map[string]string{
			"go.mod": "module " + path + "\n\ngo 1.26.0\n" + requirements,
			"api.go": source,
		} {
			if err := os.WriteFile(filepath.Join(target.dir, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := publishModule(proxy, target); err != nil {
			t.Fatal(err)
		}
		return target
	}
	const baseline = "v0.2.0"
	for _, version := range []string{baseline, candidateVersion} {
		makeRelease(core, version, "", "package opengo\nfunc Status() int { return 200 }\n")
	}
	source := "package sample\nimport \"" + core + "\"\nfunc Stable() int { return opengo.Status() }\n"
	requirements := "\nrequire " + core + " " + baseline + "\n"
	old := makeRelease(addon, baseline, requirements, source+"func Removed() string { return \"old\" }\n")
	new := makeRelease(addon, candidateVersion, requirements, source)
	env, err := useFixtureProxy(scratch, append(consumerEnv(scratch), "GOPROXY=off"), proxy)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(scratch, "consumer")
	err = checkCompatibilityConsumer(dir, env, env, old, new, "package installcheck\n")
	if err == nil || !strings.Contains(err.Error(), "1 incompatible API changes") || strings.Contains(err.Error(), "rollback:") {
		t.Fatalf("expected only the API break, got %v", err)
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), old.Version.Version) || strings.Contains(string(data), candidateVersion) {
			t.Errorf("%s did not restore the baseline: %s", name, data)
		}
	}
}
