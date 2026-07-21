package main

import (
	"archive/zip"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidatePlanRejectsUnknownAdapterAndCheck(t *testing.T) {
	m := manifest{SchemaVersion: "sdk-test-adapter/v1", SDK: "go", Adapters: map[string]manifestAdapter{
		"event.dispatcher": {Checks: []string{"handler_routing"}},
	}}
	base := plan{
		SchemaVersion: "resolved-test-plan/v1", ExecutionLevel: "dev", Target: planTarget{SDK: "go"},
		Selected: []selected{{ID: "event.dispatcher", Required: true, Binding: binding{Status: "required", Adapter: "event.dispatcher"}, Checks: []string{"handler_routing"}}},
	}
	if err := validatePlan(base, m); err != nil {
		t.Fatalf("valid plan rejected: %v", err)
	}
	unknownAdapter := base
	unknownAdapter.Selected = append([]selected(nil), base.Selected...)
	unknownAdapter.Selected[0].Binding.Adapter = "unknown"
	if err := validatePlan(unknownAdapter, m); err == nil {
		t.Fatal("unknown adapter accepted")
	}
	unknownCheck := base
	unknownCheck.Selected = append([]selected(nil), base.Selected...)
	unknownCheck.Selected[0].Checks = []string{"unknown"}
	if err := validatePlan(unknownCheck, m); err == nil {
		t.Fatal("unknown check accepted")
	}
}

func TestCountPassedTestsRejectsSilentZeroMatch(t *testing.T) {
	zero := []byte(`{"Action":"pass","Package":"example.test"}` + "\n")
	if got := countPassedTests(zero); got != 0 {
		t.Fatalf("zero-match count = %d", got)
	}
	matched := append(zero, []byte(`{"Action":"pass","Package":"example.test","Test":"TestOwned"}`+"\n")...)
	if got := countPassedTests(matched); got != 1 {
		t.Fatalf("matched count = %d", got)
	}
}

func TestNotApplicableBindingProducesTerminalChecks(t *testing.T) {
	item := selected{
		ID:       "file.transfer",
		Required: true,
		Binding: binding{
			Status: "not_applicable",
			Reason: "public surface absent",
		},
		Checks: []string{"upload", "get_url"},
	}
	checks := notApplicableChecks(item)
	if len(checks) != 2 {
		t.Fatalf("checks = %d, want 2", len(checks))
	}
	for _, check := range checks {
		if check.Status != "not_applicable" || check.Evidence != item.Binding.Reason || check.AdapterID != "" {
			t.Fatalf("unexpected terminal check: %#v", check)
		}
	}
}

func TestWriteReleaseArtifactsRepresentsUnavailableSurfaceAsEmptyArray(t *testing.T) {
	dir := t.TempDir()
	p := plan{Target: planTarget{Version: "0.0.0-candidate"}, Selected: []selected{{ID: "package.install", Required: true, Binding: binding{Status: "required", Adapter: "package.install"}, Checks: []string{"clean_install"}}}}
	checks := []checkResult{{CapabilityID: "package.install", AdapterID: "package.install", CheckID: "clean_install", Status: "blocked", Blocker: "exact_module_version_unavailable"}}
	if _, err := writeReleaseArtifacts(filepath.Join(dir, "result.json"), p, moduleArtifact{Version: "0.0.0-candidate"}, nil, checks, "exact_module_version_unavailable"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "public-surface.json"))
	if err != nil {
		t.Fatal(err)
	}
	var surface struct {
		PublicMethods []publicMethod `json:"public_methods"`
	}
	if err := json.Unmarshal(data, &surface); err != nil {
		t.Fatal(err)
	}
	if surface.PublicMethods == nil || len(surface.PublicMethods) != 0 {
		t.Fatalf("public_methods = %#v, want non-nil empty array", surface.PublicMethods)
	}
}

func TestInternalPublicMethodBelongsToPackageInstall(t *testing.T) {
	method := publicMethod{Package: modulePath + "/internal/wire", ID: modulePath + "/internal/wire.Envelope.Encode"}
	if !isInternalPackage(method.Package) {
		t.Fatal("internal package was not recognized")
	}
}

func TestSnapshotExcludesReleaseAndTestInfrastructure(t *testing.T) {
	for _, name := range []string{".sdk-smoke/adapter.json", ".sdk-test/adapter.json", "scripts/regression_test/main.go", ".env.local"} {
		if !excludedSnapshotPath(name) {
			t.Errorf("excludedSnapshotPath(%q) = false", name)
		}
	}
	if excludedSnapshotPath("client.go") {
		t.Fatal("production source was excluded")
	}
}

func TestBuildCandidateProxyCreatesCanonicalModuleTriplet(t *testing.T) {
	root, err := repositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	goSumBefore, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	artifact, proxyURL, err := buildCandidateProxy(root, t.TempDir(), "0.0.0-candidate")
	if err != nil {
		t.Fatal(err)
	}
	goSumAfter, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if string(goSumAfter) != string(goSumBefore) {
		t.Fatal("candidate proxy construction mutated go.sum")
	}
	if artifact.Version != candidateVersion || artifact.SourceFileCount == 0 || artifact.InfoSHA256 == "" || artifact.ModSHA256 == "" || artifact.ZipSHA256 == "" {
		t.Fatalf("incomplete candidate artifact: %#v", artifact)
	}
	parsed, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(filepath.Join(parsed.Path, filepath.FromSlash(modulePath), "@v", candidateVersion+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	prefix := modulePath + "@" + candidateVersion + "/"
	for _, file := range archive.File {
		if !strings.HasPrefix(file.Name, prefix) {
			t.Fatalf("zip entry %q lacks canonical module prefix %q", file.Name, prefix)
		}
		relative := strings.TrimPrefix(file.Name, prefix)
		if excludedSnapshotPath(relative) {
			t.Fatalf("zip contains excluded infrastructure %q", relative)
		}
	}
}

func TestCandidateProxySupportsOfflineExactVersionInstall(t *testing.T) {
	root, err := repositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	_, proxyURL, err := buildCandidateProxy(root, filepath.Join(t.TempDir(), "proxy"), "0.0.0-candidate")
	if err != nil {
		t.Fatal(err)
	}
	consumer := t.TempDir()
	if err := os.WriteFile(filepath.Join(consumer, "go.mod"), []byte("module clean-consumer\n\ngo 1.25\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	moduleCache := filepath.Join(consumer, "module-cache")
	env := map[string]string{
		"GOWORK":     "off",
		"GOMODCACHE": moduleCache,
		"GOCACHE":    filepath.Join(consumer, "build-cache"),
		"GOPROXY":    proxyURL,
		"GOPRIVATE":  "none",
		"GONOPROXY":  "none",
		"GONOSUMDB":  modulePath,
		"GOSUMDB":    "off",
	}
	defer func() { _, _ = commandEnv(consumer, env, "go", "clean", "-modcache") }()
	if output, err := commandEnv(consumer, env, "go", "get", modulePath+"@"+candidateVersion); err != nil {
		t.Fatalf("offline exact-version install failed: %v (%s)", err, output)
	}
	moduleJSON, err := commandEnv(consumer, env, "go", "list", "-m", "-json", modulePath)
	if err != nil {
		t.Fatal(err)
	}
	var installed struct {
		Path, Version, Dir string
		Replace            any
	}
	if err := json.Unmarshal(moduleJSON, &installed); err != nil {
		t.Fatal(err)
	}
	if installed.Path != modulePath || installed.Version != candidateVersion || installed.Replace != nil {
		t.Fatalf("unexpected installed module: %#v", installed)
	}
	if pathWithin(installed.Dir, root) || !pathWithin(installed.Dir, moduleCache) {
		t.Fatalf("module resolved outside isolated cache: %q", installed.Dir)
	}
}

func TestReleaseCandidatePackageInstallChecksPassWithNonzeroSurface(t *testing.T) {
	root, err := repositoryRoot()
	if err != nil {
		t.Fatal(err)
	}
	p := plan{
		ExecutionLevel: "release_candidate",
		Target:         planTarget{SDK: "go", Version: "0.0.0-candidate"},
		Selected: []selected{{
			ID:       "package.install",
			Required: true,
			Binding:  binding{Status: "required", Adapter: "package.install"},
			Checks:   []string{"clean_install", "import", "version", "public_surface"},
		}},
	}
	m := manifest{Adapters: map[string]manifestAdapter{
		"package.install": {Selector: "go list/go test clean consumer"},
	}}
	out := filepath.Join(t.TempDir(), "candidate", "candidate-result.json")
	checks, _, err := runRelease(root, out, p, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != 4 {
		t.Fatalf("checks = %d, want 4", len(checks))
	}
	for _, check := range checks {
		if check.Status != "passed" {
			t.Errorf("%s status = %q, blocker = %q", check.CheckID, check.Status, check.Blocker)
		}
	}
	var surface struct {
		PublicMethods []publicMethod `json:"public_methods"`
	}
	if err := readJSON(filepath.Join(filepath.Dir(out), "public-surface.json"), &surface); err != nil {
		t.Fatal(err)
	}
	if len(surface.PublicMethods) == 0 {
		t.Fatal("release candidate public surface is empty")
	}
}

func TestCapabilityForMethodUsesPublicPackageAndReceiver(t *testing.T) {
	tests := []struct {
		method publicMethod
		want   string
	}{
		{publicMethod{Package: modulePath + "/bot/events", ID: modulePath + "/bot/events.Dispatcher.Dispatch"}, "event.dispatcher"},
		{publicMethod{Package: modulePath + "/user/internal/core", ID: modulePath + "/user/internal/core.UserCalendarService.List"}, "personal.calendar"},
		{publicMethod{Package: modulePath, ID: modulePath + ".MessageService.SendToUser"}, "im.message.send"},
	}
	for _, test := range tests {
		if got := capabilityForMethod(test.method); got != test.want {
			t.Errorf("capabilityForMethod(%q) = %q, want %q", test.method.ID, got, test.want)
		}
	}
}
