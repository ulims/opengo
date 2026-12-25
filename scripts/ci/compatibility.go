package main

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/exp/apidiff"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"golang.org/x/tools/go/packages"
)

// This prerelease is reserved for the temporary candidate proxy.
const candidateVersion = "v0.999999999.0-compat"

//go:embed testdata/compatibility_test.go
var compatibilityTest string

func checkCompatibility(root, baseline, baselineDir, upgradeTo string) error {
	if !validRelease(baseline) {
		return fmt.Errorf("invalid baseline release version %q", baseline)
	}
	targetVersion := candidateVersion
	if upgradeTo != "" {
		if baselineDir != "" {
			return errors.New("-upgrade-to requires a published baseline")
		}
		if !validRelease(upgradeTo) {
			return fmt.Errorf("invalid published upgrade version %q", upgradeTo)
		}
		targetVersion = upgradeTo
	}
	targets, err := readTargets(root, targetVersion)
	if err != nil {
		return err
	}
	if upgradeTo == "" && (semver.Major(baseline) == "v1" || slices.ContainsFunc(targets, func(target installTarget) bool {
		return semver.Major(target.coreFloor) == "v1"
	})) {
		targetVersion = "v1" + strings.TrimPrefix(candidateVersion, "v0")
		for i := range targets {
			targets[i].Version.Version = targetVersion
		}
	}
	if semver.Compare(baseline, targetVersion) >= 0 {
		return fmt.Errorf("expected a release tag below %s, got %q", targetVersion, baseline)
	}
	scratch, err := os.MkdirTemp("", "opengo-compat-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	env := consumerEnv(scratch)
	proxyDir := filepath.Join(scratch, "proxy")
	if baselineDir != "" {
		fixtures, err := readTargets(baselineDir, baseline)
		if err != nil {
			return fmt.Errorf("read fixture baseline: %w", err)
		}
		for _, fixture := range fixtures {
			if err := publishModule(proxyDir, fixture); err != nil {
				return fmt.Errorf("package fixture baseline %s: %w", fixture.Version, err)
			}
		}
		env, err = useFixtureProxy(scratch, env, proxyDir)
		if err != nil {
			return err
		}
		fmt.Printf("Checking local fixture baseline %s with %s\n", baseline, runtime.Version())
	} else {
		fmt.Printf("Verifying published baseline %s with %s\n", baseline, runtime.Version())
	}
	var baselineTargets []installTarget
	previous := map[string]installTarget{}
	for _, target := range targets {
		if target.Path == core+"/integrations/i18n" && !hasI18n(baseline) {
			continue
		}
		target.Version.Version, target.coreFloor = baseline, baseline
		baselineTargets = append(baselineTargets, target)
		previous[target.Path] = target
	}
	if err := downloadRelease(scratch, env, baselineTargets); err != nil {
		return fmt.Errorf("resolve baseline %s: %w", baseline, err)
	}
	candidateEnv := env
	if upgradeTo != "" {
		fmt.Printf("Verifying published upgrade target %s\n", upgradeTo)
		if err := downloadRelease(scratch, env, targets); err != nil {
			return fmt.Errorf("resolve upgrade target %s: %w", upgradeTo, err)
		}
	} else {
		for _, target := range targets {
			if semver.Compare(target.coreFloor, targetVersion) > 0 {
				return fmt.Errorf("%s requires core %s above the fixture version", target.Path, target.coreFloor)
			}
			if err := publishModule(proxyDir, target); err != nil {
				return fmt.Errorf("package candidate %s: %w", target.Version, err)
			}
		}
		if baselineDir == "" {
			candidateEnv, err = useFixtureProxy(scratch, env, proxyDir)
			if err != nil {
				return err
			}
		}
	}
	var failures []error
	for i, target := range targets {
		target.coreFloor = targetVersion
		dir := filepath.Join(scratch, fmt.Sprintf("consumer-%d", i))
		old, exists := previous[target.Path]
		if !exists {
			// New package: exercise its consumer with the candidate core too.
			if err := installConsumer(dir, candidateEnv, target, true); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", target.Path, err))
			}
			continue
		}
		if err := checkCompatibilityConsumer(dir, env, candidateEnv, old, target, compatibilityTest); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", target.Path, err))
		}
	}
	return errors.Join(failures...)
}

func validRelease(version string) bool {
	return version != "" && module.CanonicalVersion(version) == version && !module.IsPseudoVersion(version) &&
		module.Check(core, version) == nil
}

func downloadRelease(dir string, env []string, targets []installTarget) error {
	args := []string{"mod", "download"}
	for _, target := range targets {
		args = append(args, target.Path+"@"+target.Version.Version)
	}
	_, err := runGo(dir, env, args...)
	return err
}

func checkCompatibilityConsumer(dir string, baselineEnv, candidateEnv []string, baseline, candidate installTarget, smoke string) (result error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	for name, contents := range map[string]string{
		"go.mod":           fmt.Sprintf("module %s\n\ngo 1.26.0\n", consumer),
		"install_test.go":  baseline.test,
		"behavior_test.go": smoke,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			return err
		}
	}
	if err := selectRelease(dir, baselineEnv, baseline); err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	if err := testConsumer(dir, baselineEnv, baseline); err != nil {
		return fmt.Errorf("baseline consumer: %w", err)
	}
	oldAPI, err := loadAPI(dir, baselineEnv, baseline.Version)
	if err != nil {
		return fmt.Errorf("baseline API: %w", err)
	}
	oldGraph, err := runGo(dir, baselineEnv, "list", "-mod=readonly", "-m", "all")
	if err != nil {
		return err
	}
	lock := make(map[string][]byte)
	for _, name := range []string{"go.mod", "go.sum"} {
		file := filepath.Join(dir, name)
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		lock[file] = data
	}
	defer func() {
		if err := restoreRelease(dir, baselineEnv, baseline, lock, oldGraph); err != nil {
			result = errors.Join(result, fmt.Errorf("rollback: %w", err))
		} else {
			fmt.Printf("Rolled back %s to %s\n", baseline.Path, baseline.Version.Version)
		}
	}()
	if err := selectRelease(dir, candidateEnv, candidate); err != nil {
		return fmt.Errorf("upgrade: %w", err)
	}
	var smokeErr error
	if err := testConsumer(dir, candidateEnv, candidate); err != nil {
		smokeErr = fmt.Errorf("upgraded consumer: %w", err)
	}
	newAPI, err := loadAPI(dir, candidateEnv, candidate.Version)
	if err != nil {
		return errors.Join(smokeErr, fmt.Errorf("candidate API: %w", err))
	}
	return errors.Join(smokeErr, checkAPI(oldAPI, newAPI))
}

func selectRelease(dir string, env []string, target installTarget) error {
	// Pin the module paths together. A package lookup can resolve the
	// integration path against the enclosing core module during an upgrade.
	args := []string{"mod", "edit", "-require=" + core + "@" + target.coreFloor}
	if target.Path != core {
		args = append(args, "-require="+target.Path+"@"+target.Version.Version)
	}
	if _, err := runGo(dir, env, args...); err != nil {
		return err
	}
	_, err := runGo(dir, env, "mod", "tidy")
	return err
}

func restoreRelease(dir string, env []string, target installTarget, lock map[string][]byte, oldGraph string) error {
	for file, data := range lock {
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return err
		}
	}
	graph, err := runGo(dir, env, "list", "-mod=readonly", "-m", "all")
	if err != nil {
		return err
	}
	if graph != oldGraph {
		return fmt.Errorf("module graph differs from baseline\nwant:\n%s\ngot:\n%s", oldGraph, graph)
	}
	return testConsumer(dir, env, target)
}

func loadAPI(dir string, env []string, version module.Version) (*apidiff.Module, error) {
	loaded, err := packages.Load(&packages.Config{
		Dir: dir, Env: append(slices.Clone(env), "GOPACKAGESDRIVER=off"), Mode: packages.LoadSyntax | packages.NeedModule,
		BuildFlags: []string{"-mod=readonly"},
	}, version.Path+"/...")
	if err != nil {
		return nil, err
	}
	if packages.PrintErrors(loaded) != 0 {
		return nil, fmt.Errorf("could not load types for %s", version)
	}
	api := &apidiff.Module{Path: version.Path}
	for _, pkg := range loaded {
		if pkg.Module == nil || pkg.Module.Path != version.Path || pkg.Module.Version != version.Version || pkg.Module.Replace != nil {
			return nil, fmt.Errorf("package %s was not loaded from %s", pkg.PkgPath, version)
		}
		if pkg.Name != "main" && !slices.Contains(strings.Split(strings.TrimPrefix(pkg.PkgPath, version.Path), "/"), "internal") {
			api.Packages = append(api.Packages, pkg.Types)
		}
	}
	if len(api.Packages) == 0 {
		return nil, fmt.Errorf("no importable packages found for %s", version)
	}
	return api, nil
}

func checkAPI(oldAPI, newAPI *apidiff.Module) error {
	report := apidiff.ModuleChanges(oldAPI, newAPI)
	if len(report.Changes) > 0 {
		fmt.Printf("API report for %s\n%s", oldAPI.Path, report.String())
	}
	var breaking int
	for _, change := range report.Changes {
		if !change.Compatible {
			breaking++
		}
	}
	if breaking != 0 {
		return fmt.Errorf("%d incompatible API changes", breaking)
	}
	fmt.Printf("API compatible for %s (%d additions or compatible changes)\n", oldAPI.Path, len(report.Changes))
	return nil
}
