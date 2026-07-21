// Command regression_test executes a control-plane resolved test plan and
// writes normalized, redacted evidence. Release plans always consume the exact
// requested module version from an isolated temporary module.
package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const modulePath = "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
const candidateVersion = "v0.0.0-candidate.20260721"

type plan struct {
	SchemaVersion  string     `json:"schema_version"`
	PlanID         string     `json:"plan_id"`
	SuiteID        string     `json:"suite_id"`
	ExecutionLevel string     `json:"execution_level"`
	Target         planTarget `json:"target"`
	Selected       []selected `json:"selected"`
}

type planTarget struct {
	SDK     string `json:"sdk"`
	Version string `json:"version"`
}

type selected struct {
	ID       string   `json:"id"`
	Required bool     `json:"required"`
	Binding  binding  `json:"binding"`
	Checks   []string `json:"checks"`
}

type binding struct {
	Status  string `json:"status"`
	Adapter string `json:"adapter"`
	Reason  string `json:"reason"`
}

type manifest struct {
	SchemaVersion string                     `json:"schema_version"`
	SDK           string                     `json:"sdk"`
	Adapters      map[string]manifestAdapter `json:"adapters"`
}

type manifestAdapter struct {
	Checks   []string `json:"checks"`
	Selector string   `json:"selector"`
}

type result struct {
	SchemaVersion  string        `json:"schema_version"`
	PlanID         string        `json:"plan_id"`
	SDK            string        `json:"sdk"`
	ExecutionLevel string        `json:"execution_level"`
	Artifact       any           `json:"artifact,omitempty"`
	Status         string        `json:"status"`
	StartedAt      string        `json:"started_at"`
	FinishedAt     string        `json:"finished_at"`
	Checks         []checkResult `json:"checks"`
}

type checkResult struct {
	CapabilityID string `json:"capability_id"`
	AdapterID    string `json:"adapter_id"`
	CheckID      string `json:"check_id"`
	Status       string `json:"status"`
	Selector     string `json:"selector,omitempty"`
	DurationMS   int64  `json:"duration_ms"`
	Evidence     string `json:"evidence,omitempty"`
	Blocker      string `json:"blocker,omitempty"`
}

type packageInfo struct {
	ImportPath string
	Dir        string
	GoFiles    []string
}

type publicMethod struct {
	ID      string `json:"id"`
	Package string `json:"package"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
}

type moduleArtifact struct {
	Version         string `json:"version"`
	Selector        string `json:"candidate_selector,omitempty"`
	SourceSHA256    string `json:"source_snapshot_sha256,omitempty"`
	InfoSHA256      string `json:"info_sha256,omitempty"`
	ModSHA256       string `json:"mod_sha256,omitempty"`
	ZipSHA256       string `json:"zip_sha256,omitempty"`
	SourceFileCount int    `json:"source_file_count,omitempty"`
}

type downloadedModule struct {
	Path    string
	Version string
	Info    string
	GoMod   string
	Zip     string
	Error   string
}

func main() {
	var planArg, outArg string
	flag.StringVar(&planArg, "plan", "", "absolute path to resolved plan")
	flag.StringVar(&outArg, "out", "", "absolute path for normalized result")
	flag.Parse()
	if err := run(planArg, outArg); err != nil {
		fmt.Fprintln(os.Stderr, "regression_test:", err)
		os.Exit(1)
	}
}

func run(planArg, outArg string) error {
	if !filepath.IsAbs(planArg) || !filepath.IsAbs(outArg) {
		return errors.New("--plan and --out must be absolute paths")
	}
	root, err := repositoryRoot()
	if err != nil {
		return err
	}
	var p plan
	if err := readJSON(planArg, &p); err != nil {
		return err
	}
	var m manifest
	if err := readJSON(filepath.Join(root, ".sdk-test", "adapter.json"), &m); err != nil {
		return err
	}
	if err := validatePlan(p, m); err != nil {
		return err
	}
	started := time.Now().UTC()
	var checks []checkResult
	var artifact any
	if p.ExecutionLevel == "dev" {
		checks, err = runDev(root, p, m)
	} else {
		checks, artifact, err = runRelease(root, outArg, p, m)
	}
	if err != nil {
		return err
	}
	status := "passed"
	for _, check := range checks {
		if check.Status == "blocked" {
			status = "blocked"
		}
	}
	r := result{SchemaVersion: "sdk-test-result/v1", PlanID: p.PlanID, SDK: "go", ExecutionLevel: p.ExecutionLevel, Artifact: artifact, Status: status, StartedAt: started.Format(time.RFC3339Nano), FinishedAt: time.Now().UTC().Format(time.RFC3339Nano), Checks: checks}
	return writeJSON(outArg, r)
}

func validatePlan(p plan, m manifest) error {
	if p.SchemaVersion != "resolved-test-plan/v1" || p.Target.SDK != "go" || m.SchemaVersion != "sdk-test-adapter/v1" || m.SDK != "go" {
		return errors.New("unsupported plan or adapter manifest")
	}
	if p.ExecutionLevel != "dev" && p.ExecutionLevel != "release_candidate" && p.ExecutionLevel != "published" {
		return fmt.Errorf("unsupported execution level %q", p.ExecutionLevel)
	}
	for _, item := range p.Selected {
		if !item.Required || item.Binding.Status != "required" {
			continue
		}
		adapter, ok := m.Adapters[item.Binding.Adapter]
		if !ok || item.Binding.Adapter != item.ID {
			return fmt.Errorf("unknown adapter %q for %q", item.Binding.Adapter, item.ID)
		}
		allowed := make(map[string]bool, len(adapter.Checks))
		for _, check := range adapter.Checks {
			allowed[check] = true
		}
		for _, check := range item.Checks {
			if !allowed[check] {
				return fmt.Errorf("unknown check %q for adapter %q", check, item.Binding.Adapter)
			}
		}
	}
	return nil
}

var devCommands = map[string][][]string{
	"event.dispatcher":       {{"go", "test", "./bot/events"}},
	"im.group.lifecycle":     {{"go", "test", "./integration", "-run", "Group"}, {"go", "test", "./scripts/smoke_adapter", "-run", "Group|Disposable"}},
	"im.message.management":  {{"go", "test", "./integration", "-run", "MessageManagement|MessageRead|Voice"}},
	"im.message.send":        {{"go", "test", "./integration", "-run", "Send"}},
	"im.streaming-card":      {{"go", "test", "./integration", "-run", "Streaming"}, {"go", "test", "./scripts/smoke_adapter", "-run", "Streaming"}},
	"legacy.calendar":        {{"go", "test", "./scripts/smoke_adapter", "-run", "Calendar"}},
	"legacy.meeting":         {{"go", "test", "./scripts/smoke_adapter", "-run", "Meeting"}},
	"package.install":        {{"go", "list", "./..."}, {"go", "list", "-m", "-json"}},
	"personal.calendar":      {{"go", "test", "./integration", "-run", "UserCalendar"}, {"go", "test", "./scripts/smoke_adapter", "-run", "UserUGateCalendar"}},
	"personal.identity":      {{"go", "test", "./integration", "-run", "User|Grant|Summary"}, {"go", "test", "./bot/events", "-run", "Summary"}, {"go", "test", "./scripts/smoke_adapter", "-run", "Identity|Grant|Summary"}},
	"personal.meeting":       {{"go", "test", "./integration", "-run", "UserMeeting"}, {"go", "test", "./scripts/smoke_adapter", "-run", "Meeting"}},
	"robot.commands":         {{"go", "test", "./integration", "-run", "Shortcut|GroupWorkbench"}, {"go", "test", "./scripts/smoke_adapter", "-run", "Menu|Shortcut"}},
	"robot.menu-callback":    {{"go", "test", "./integration", "-run", "Callback|Workbench"}, {"go", "test", "./scripts/realtime_smoke", "-run", "Webhook"}},
	"robot.safe-online-core": {{"go", "test", ".", "./integration", "-run", "Auth|Envelope|Error|Robot"}},
	"webhook.runtime":        {{"go", "test", "./bot/webhook"}, {"go", "test", "./integration", "-run", "Webhook"}},
	"websocket.runtime":      {{"go", "test", "./bot/websocket"}, {"go", "test", "./integration", "-run", "WebSocket"}},
}

func runDev(root string, p plan, m manifest) ([]checkResult, error) {
	var results []checkResult
	for _, item := range p.Selected {
		if !item.Required {
			continue
		}
		if item.Binding.Status == "not_applicable" {
			results = append(results, notApplicableChecks(item)...)
			continue
		}
		if item.Binding.Status != "required" {
			continue
		}
		started := time.Now()
		commands, ok := devCommands[item.Binding.Adapter]
		if !ok {
			return nil, fmt.Errorf("adapter %q has no tracked test mapping", item.Binding.Adapter)
		}
		var failure string
		for _, args := range commands {
			if output, err := runTrackedCommand(root, args); err != nil {
				failure = redactFailure(args, output, err)
				break
			}
		}
		duration := time.Since(started).Milliseconds()
		for _, check := range item.Checks {
			r := checkResult{CapabilityID: item.ID, AdapterID: item.Binding.Adapter, CheckID: check, Status: "passed", Selector: m.Adapters[item.Binding.Adapter].Selector, DurationMS: duration, Evidence: "tracked Go tests/probes passed"}
			if failure != "" {
				r.Status, r.Evidence, r.Blocker = "blocked", "", failure
			}
			results = append(results, r)
		}
	}
	return results, nil
}

func runTrackedCommand(root string, args []string) ([]byte, error) {
	tracked := append([]string(nil), args...)
	isTest := len(tracked) >= 2 && tracked[0] == "go" && tracked[1] == "test"
	if isTest {
		tracked = append(tracked, "-json", "-count=1")
	}
	output, err := command(root, tracked...)
	if err != nil {
		return output, err
	}
	if isTest && countPassedTests(output) == 0 {
		return output, errors.New("tracked selector matched zero tests")
	}
	return output, nil
}

func countPassedTests(output []byte) int {
	count := 0
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		var event struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if json.Unmarshal(line, &event) == nil && event.Action == "pass" && event.Test != "" {
			count++
		}
	}
	return count
}

func runRelease(root, outArg string, p plan, m manifest) ([]checkResult, any, error) {
	if p.Target.Version == "" {
		return nil, nil, errors.New("release plan target.version is required")
	}
	temp, err := os.MkdirTemp("", "infoflow-go-release-consumer-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(temp)
	artifact := moduleArtifact{Version: p.Target.Version}
	proxyURL := ""
	if p.ExecutionLevel == "release_candidate" {
		artifact, proxyURL, err = buildCandidateProxy(root, filepath.Join(temp, "proxy"), p.Target.Version)
		if err != nil {
			return nil, nil, fmt.Errorf("build candidate proxy: %w", err)
		}
	}
	goMod := "module infoflow-release-acceptance\n\ngo 1.25\n"
	if err := os.WriteFile(filepath.Join(temp, "go.mod"), []byte(goMod), 0o600); err != nil {
		return nil, nil, err
	}
	moduleCache := filepath.Join(temp, "module-cache")
	buildCache := filepath.Join(temp, "build-cache")
	proxy := proxyURL
	consumerEnv := map[string]string{
		"GOWORK":     "off",
		"GOMODCACHE": moduleCache,
		"GOCACHE":    buildCache,
		"GOPRIVATE":  "none",
		"GONOPROXY":  "none",
		"GONOSUMDB":  modulePath,
		"GOSUMDB":    "off",
	}
	if proxy != "" {
		consumerEnv["GOPROXY"] = proxy
	}
	installStart := time.Now()
	output, installErr := commandEnv(temp, consumerEnv, "go", "get", modulePath+"@"+artifact.Version)
	installMS := time.Since(installStart).Milliseconds()
	if installErr != nil {
		blocker := "exact_module_version_unavailable: " + redactFailure([]string{"go", "get", modulePath + "@<version>"}, output, installErr)
		checks := terminalChecks(p, m, "blocked", blocker, installMS)
		artifacts, err := writeReleaseArtifacts(outArg, p, artifact, nil, checks, blocker)
		return checks, artifacts, err
	}
	moduleJSON, err := commandEnv(temp, consumerEnv, "go", "list", "-m", "-json", modulePath)
	if err != nil {
		return nil, nil, fmt.Errorf("inspect installed module: %w", err)
	}
	var installed struct {
		Path, Version, Dir string
		Replace            any
	}
	if err := json.Unmarshal(moduleJSON, &installed); err != nil {
		return nil, nil, err
	}
	if installed.Path != modulePath || installed.Version != artifact.Version || installed.Replace != nil || pathWithin(installed.Dir, root) || !pathWithin(installed.Dir, moduleCache) {
		return nil, nil, errors.New("clean consumer resolved a replaced, local, or wrong module version")
	}
	if _, statErr := os.Stat(filepath.Join(temp, "go.work")); !errors.Is(statErr, os.ErrNotExist) {
		return nil, nil, errors.New("clean consumer unexpectedly contains go.work")
	}
	probe := "package acceptance\n\nimport (\n  \"testing\"\n  sdk \"" + modulePath + "\"\n  \"" + modulePath + "/bot/events\"\n)\n\nfunc TestPublicImports(t *testing.T) {\n  if _, err := sdk.NewClient(sdk.Config{}); err == nil { t.Fatal(\"empty config unexpectedly accepted\") }\n  if events.NewDispatcher(events.Options{}) == nil { t.Fatal(\"nil dispatcher\") }\n}\n"
	if err := os.WriteFile(filepath.Join(temp, "consumer_test.go"), []byte(probe), 0o600); err != nil {
		return nil, nil, err
	}
	probeOutput, probeErr := commandEnv(temp, consumerEnv, "go", "test", "./...")
	methods, surfaceErr := inspectSurface(temp, installed.Dir, consumerEnv)
	var checks []checkResult
	for _, item := range p.Selected {
		if !item.Required {
			continue
		}
		if item.Binding.Status == "not_applicable" {
			checks = append(checks, notApplicableChecks(item)...)
			continue
		}
		if item.Binding.Status != "required" {
			continue
		}
		for _, check := range item.Checks {
			r := checkResult{CapabilityID: item.ID, AdapterID: item.Binding.Adapter, CheckID: check, Selector: m.Adapters[item.Binding.Adapter].Selector, DurationMS: installMS}
			switch {
			case item.ID == "package.install" && probeErr == nil && surfaceErr == nil:
				r.Status, r.Evidence = "passed", "exact module installed without replace; public probe and AST inventory passed"
			case item.ID == "event.dispatcher" && probeErr == nil:
				r.Status, r.Evidence = "passed", "installed public dispatcher constructed in clean consumer"
			case probeErr != nil:
				r.Status, r.Blocker = "blocked", "installed_public_probe_failed: "+redactFailure([]string{"go", "test", "./..."}, probeOutput, probeErr)
			case surfaceErr != nil:
				r.Status, r.Blocker = "blocked", "public_surface_inventory_failed: "+surfaceErr.Error()
			default:
				r.Status, r.Blocker = "blocked", "safe_online_acceptance_resources_not_configured"
			}
			checks = append(checks, r)
		}
	}
	artifacts, err := writeReleaseArtifacts(outArg, p, artifact, methods, checks, "")
	return checks, artifacts, err
}

func buildCandidateProxy(root, proxyRoot, selector string) (moduleArtifact, string, error) {
	files, err := snapshotFiles(root)
	if err != nil {
		return moduleArtifact{}, "", err
	}
	if err := seedDependencyProxy(root, proxyRoot); err != nil {
		return moduleArtifact{}, "", err
	}
	versionDir := filepath.Join(proxyRoot, filepath.FromSlash(modulePath), "@v")
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		return moduleArtifact{}, "", err
	}
	goMod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return moduleArtifact{}, "", err
	}
	info, err := json.Marshal(map[string]string{"Version": candidateVersion, "Time": "2026-07-20T12:00:00Z"})
	if err != nil {
		return moduleArtifact{}, "", err
	}
	info = append(info, '\n')
	infoPath := filepath.Join(versionDir, candidateVersion+".info")
	modPath := filepath.Join(versionDir, candidateVersion+".mod")
	zipPath := filepath.Join(versionDir, candidateVersion+".zip")
	if err := os.WriteFile(infoPath, info, 0o600); err != nil {
		return moduleArtifact{}, "", err
	}
	if err := os.WriteFile(modPath, goMod, 0o600); err != nil {
		return moduleArtifact{}, "", err
	}
	zipFile, err := os.Create(zipPath)
	if err != nil {
		return moduleArtifact{}, "", err
	}
	zipWriter := zip.NewWriter(zipFile)
	snapshotHash := sha256.New()
	for _, name := range files {
		data, readErr := os.ReadFile(filepath.Join(root, name))
		if readErr != nil {
			_ = zipWriter.Close()
			_ = zipFile.Close()
			return moduleArtifact{}, "", readErr
		}
		snapshotHash.Write([]byte(name))
		snapshotHash.Write([]byte{0})
		snapshotHash.Write(data)
		snapshotHash.Write([]byte{0})
		header := &zip.FileHeader{Name: modulePath + "@" + candidateVersion + "/" + filepath.ToSlash(name), Method: zip.Deflate}
		header.SetMode(0o644)
		header.SetModTime(time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC))
		entry, createErr := zipWriter.CreateHeader(header)
		if createErr != nil {
			_ = zipWriter.Close()
			_ = zipFile.Close()
			return moduleArtifact{}, "", createErr
		}
		if _, writeErr := entry.Write(data); writeErr != nil {
			_ = zipWriter.Close()
			_ = zipFile.Close()
			return moduleArtifact{}, "", writeErr
		}
	}
	if err := zipWriter.Close(); err != nil {
		_ = zipFile.Close()
		return moduleArtifact{}, "", err
	}
	if err := zipFile.Close(); err != nil {
		return moduleArtifact{}, "", err
	}
	if err := os.WriteFile(filepath.Join(versionDir, "list"), []byte(candidateVersion+"\n"), 0o600); err != nil {
		return moduleArtifact{}, "", err
	}
	zipData, err := os.ReadFile(zipPath)
	if err != nil {
		return moduleArtifact{}, "", err
	}
	proxyURL := (&url.URL{Scheme: "file", Path: proxyRoot}).String()
	return moduleArtifact{
		Version: candidateVersion, Selector: selector, SourceSHA256: fmt.Sprintf("%x", snapshotHash.Sum(nil)),
		InfoSHA256: sha256Hex(info), ModSHA256: sha256Hex(goMod), ZipSHA256: sha256Hex(zipData), SourceFileCount: len(files),
	}, proxyURL, nil
}

func seedDependencyProxy(root, proxyRoot string) error {
	moduleMetadata, err := os.MkdirTemp("", "infoflow-go-dependency-metadata-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(moduleMetadata)
	for _, name := range []string{"go.mod", "go.sum"} {
		data, readErr := os.ReadFile(filepath.Join(root, name))
		if readErr != nil {
			return readErr
		}
		if writeErr := os.WriteFile(filepath.Join(moduleMetadata, name), data, 0o600); writeErr != nil {
			return writeErr
		}
	}
	output, err := command(moduleMetadata, "go", "mod", "download", "-json", "all")
	if err != nil {
		return fmt.Errorf("resolve dependency artifacts: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var dependency downloadedModule
		if err := decoder.Decode(&dependency); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("decode dependency artifact metadata: %w", err)
		}
		if dependency.Error != "" {
			return fmt.Errorf("dependency artifact unavailable: %s@%s", dependency.Path, dependency.Version)
		}
		if dependency.Path == "" || dependency.Version == "" {
			continue
		}
		if dependency.Info == "" || dependency.GoMod == "" || dependency.Zip == "" {
			return fmt.Errorf("dependency artifact incomplete: %s@%s", dependency.Path, dependency.Version)
		}
		for _, source := range []string{dependency.Info, dependency.GoMod, dependency.Zip} {
			if pathWithin(source, root) {
				return fmt.Errorf("dependency artifact resolved from source checkout: %s@%s", dependency.Path, dependency.Version)
			}
		}
		versionDir := filepath.Join(proxyRoot, filepath.FromSlash(dependency.Path), "@v")
		if err := os.MkdirAll(versionDir, 0o755); err != nil {
			return err
		}
		for suffix, source := range map[string]string{
			".info": dependency.Info,
			".mod":  dependency.GoMod,
			".zip":  dependency.Zip,
		} {
			if err := copyFile(source, filepath.Join(versionDir, dependency.Version+suffix)); err != nil {
				return fmt.Errorf("copy dependency artifact %s@%s%s: %w", dependency.Path, dependency.Version, suffix, err)
			}
		}
		if err := os.WriteFile(filepath.Join(versionDir, "list"), []byte(dependency.Version+"\n"), 0o600); err != nil {
			return err
		}
	}
}

func copyFile(source, target string) error {
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, data, 0o600)
}

func snapshotFiles(root string) ([]string, error) {
	output, err := command(root, "git", "ls-files", "--cached", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var files []string
	add := func(name string) {
		name = filepath.ToSlash(strings.TrimSpace(name))
		if name == "" || seen[name] || excludedSnapshotPath(name) {
			return
		}
		info, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if statErr == nil && info.Mode().IsRegular() {
			seen[name], files = true, append(files, name)
		}
	}
	for _, name := range strings.Split(string(output), "\x00") {
		add(name)
	}
	sort.Strings(files)
	return files, nil
}

func excludedSnapshotPath(name string) bool {
	for _, prefix := range []string{".claude/", ".git/", ".sdk-factory/", ".sdk-release/", ".sdk-smoke/", ".sdk-test/", "scripts/"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return strings.HasPrefix(name, ".env") || name == "coverage.out" || name == "unittest.txt"
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
}

func terminalChecks(p plan, m manifest, status, blocker string, duration int64) []checkResult {
	var results []checkResult
	for _, item := range p.Selected {
		if !item.Required {
			continue
		}
		if item.Binding.Status == "not_applicable" {
			results = append(results, notApplicableChecks(item)...)
			continue
		}
		if item.Binding.Status != "required" {
			continue
		}
		for _, check := range item.Checks {
			results = append(results, checkResult{CapabilityID: item.ID, AdapterID: item.Binding.Adapter, CheckID: check, Status: status, Selector: m.Adapters[item.Binding.Adapter].Selector, DurationMS: duration, Blocker: blocker})
		}
	}
	return results
}

func notApplicableChecks(item selected) []checkResult {
	reason := strings.TrimSpace(item.Binding.Reason)
	if reason == "" {
		reason = "resolved plan marks this capability not applicable"
	}
	results := make([]checkResult, 0, len(item.Checks))
	for _, check := range item.Checks {
		results = append(results, checkResult{
			CapabilityID: item.ID,
			CheckID:      check,
			Status:       "not_applicable",
			Evidence:     reason,
		})
	}
	return results
}

func inspectSurface(cwd, installedDir string, env map[string]string) ([]publicMethod, error) {
	data, err := commandEnv(cwd, env, "go", "list", "-json", modulePath+"/...")
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var methods []publicMethod
	for {
		var pkg packageInfo
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if !pathWithin(pkg.Dir, installedDir) {
			return nil, fmt.Errorf("package %s resolved outside installed module", pkg.ImportPath)
		}
		for _, name := range pkg.GoFiles {
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkg.Dir, name), nil, 0)
			if err != nil {
				return nil, err
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || !fn.Name.IsExported() {
					continue
				}
				id, kind := pkg.ImportPath+"."+fn.Name.Name, "function"
				if fn.Recv != nil && len(fn.Recv.List) > 0 {
					receiver := receiverName(fn.Recv.List[0].Type)
					if receiver == "" || !ast.IsExported(receiver) {
						continue
					}
					id, kind = pkg.ImportPath+"."+receiver+"."+fn.Name.Name, "method"
				}
				methods = append(methods, publicMethod{ID: id, Package: pkg.ImportPath, Name: fn.Name.Name, Kind: kind})
			}
		}
	}
	sort.Slice(methods, func(i, j int) bool { return methods[i].ID < methods[j].ID })
	return methods, nil
}

func receiverName(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.Ident:
		return value.Name
	case *ast.StarExpr:
		return receiverName(value.X)
	case *ast.IndexExpr:
		return receiverName(value.X)
	case *ast.IndexListExpr:
		return receiverName(value.X)
	default:
		return ""
	}
}

func writeReleaseArtifacts(outArg string, p plan, artifact moduleArtifact, methods []publicMethod, checks []checkResult, packageBlocker string) (any, error) {
	dir := filepath.Dir(outArg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if methods == nil {
		methods = []publicMethod{}
	}
	surface := map[string]any{"schema_version": "go-public-surface/v1", "module": modulePath, "version": artifact.Version, "public_methods": methods}
	if packageBlocker != "" {
		surface["status"], surface["blocker"] = "blocked", packageBlocker
	} else {
		surface["status"] = "passed"
	}
	if err := writeJSON(filepath.Join(dir, "public-surface.json"), surface); err != nil {
		return nil, err
	}
	ledger := map[string]any{"schema_version": "release-resource-ledger/v1", "sdk": "go", "version": artifact.Version, "resources": []any{}}
	if err := writeJSON(filepath.Join(dir, "resource-ledger.json"), ledger); err != nil {
		return nil, err
	}
	capStatus := map[string]string{}
	for _, check := range checks {
		if _, ok := capStatus[check.CapabilityID]; !ok {
			capStatus[check.CapabilityID] = check.Status
		}
		if check.Status == "blocked" {
			capStatus[check.CapabilityID] = "blocked"
		}
	}
	capabilities := make([]map[string]any, 0, len(p.Selected))
	for _, item := range p.Selected {
		if item.Required && (item.Binding.Status == "required" || item.Binding.Status == "not_applicable") {
			entry := map[string]any{"id": item.ID, "status": capStatus[item.ID]}
			if capStatus[item.ID] == "blocked" {
				entry["reason"] = firstBlocker(checks, item.ID)
			} else if item.Binding.Status == "not_applicable" {
				entry["reason"] = item.Binding.Reason
			}
			capabilities = append(capabilities, entry)
		}
	}
	coverageMethods := make([]map[string]any, 0, len(methods))
	for _, method := range methods {
		capability, reason := capabilityForMethod(method), "runtime acceptance capability blocked or not safely runnable"
		if isInternalPackage(method.Package) && !strings.Contains(method.Package, "/user/internal/core") {
			capability, reason = "package.install", "go_internal_package_public_member: exported member is under an internal package path"
		}
		coverageMethods = append(coverageMethods, map[string]any{"id": method.ID, "capability_id": capability, "status": "blocked", "reason": reason})
	}
	totals := map[string]int{"tested": 0, "blocked": len(methods), "waived": 0, "not_applicable": 0, "not_covered_by_catalog": 0}
	resultStatus := "blocked"
	matrix := map[string]any{
		"schema_version": "release-acceptance-matrix/v1", "sdk": "go", "package": modulePath, "version": artifact.Version, "suite": "release-full",
		"capabilities":             capabilities,
		"public_surface_inventory": map[string]any{"total_methods": len(methods), "artifact": "public-surface.json"},
		"resource_lifecycle":       map[string]any{"artifact": "resource-ledger.json", "identifiers_persisted": false},
		"coverage":                 map[string]any{"methods": coverageMethods, "totals": totals, "result": resultStatus},
		"summary":                  map[string]any{"result": resultStatus},
	}
	if err := writeJSON(filepath.Join(dir, "matrix.json"), matrix); err != nil {
		return nil, err
	}
	report := fmt.Sprintf("# Go SDK %s Release Acceptance\n\nResult: **%s**\n\n- Exact module: `%s@%s`\n- Candidate selector: `%s`\n- Public methods inventoried: %d\n- Raw credentials, identifiers, and responses persisted: no\n", artifact.Version, resultStatus, modulePath, artifact.Version, artifact.Selector, len(methods))
	if packageBlocker != "" {
		report += "- Blocker: exact requested module version was unavailable; the source checkout was not substituted.\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(report), 0o600); err != nil {
		return nil, err
	}
	return map[string]any{"module": modulePath, "version": artifact.Version, "candidate_selector": artifact.Selector, "source_snapshot_sha256": artifact.SourceSHA256, "info_sha256": artifact.InfoSHA256, "mod_sha256": artifact.ModSHA256, "zip_sha256": artifact.ZipSHA256, "source_file_count": artifact.SourceFileCount, "public_surface": "public-surface.json", "matrix": "matrix.json", "report": "report.md", "resource_ledger": "resource-ledger.json"}, nil
}

func isInternalPackage(importPath string) bool {
	return strings.Contains(importPath, "/internal/") || strings.HasSuffix(importPath, "/internal")
}

func capabilityForMethod(method publicMethod) string {
	switch {
	case strings.Contains(method.Package, "/user/internal/core") && strings.Contains(method.ID, "UserCalendarService"):
		return "personal.calendar"
	case strings.Contains(method.Package, "/user/internal/core") && strings.Contains(method.ID, "UserMeetingService"):
		return "personal.meeting"
	case strings.Contains(method.Package, "/user/internal/core") && (strings.Contains(method.ID, "UserAuthService") || strings.Contains(method.ID, "Summary") || strings.Contains(method.ID, "Grant") || strings.Contains(method.ID, "LatestContacts")):
		return "personal.identity"
	case strings.Contains(method.Package, "/user/internal/core") && strings.Contains(method.ID, "UserMessageService"):
		return "im.message.send"
	case strings.Contains(method.Package, "/bot/events"):
		return "event.dispatcher"
	case strings.Contains(method.Package, "/bot/webhook"):
		return "webhook.runtime"
	case strings.Contains(method.Package, "/bot/websocket"):
		return "websocket.runtime"
	case strings.Contains(method.ID, "UserCalendar"):
		return "personal.calendar"
	case strings.Contains(method.ID, "UserMeeting"):
		return "personal.meeting"
	case strings.Contains(method.ID, "UserAuth") || strings.Contains(method.ID, "Summary") || strings.Contains(method.ID, "Grant"):
		return "personal.identity"
	case strings.Contains(method.ID, "Streaming") || strings.Contains(method.ID, "VoiceInteraction"):
		return "im.streaming-card"
	case strings.Contains(method.ID, "GroupService"):
		return "im.group.lifecycle"
	case strings.Contains(method.ID, "MessageService.Send") || strings.Contains(method.ID, "UserMessageService.Send"):
		return "im.message.send"
	case strings.Contains(method.ID, "MessageService"):
		return "im.message.management"
	case strings.Contains(method.ID, "Webhook"):
		return "webhook.runtime"
	case strings.Contains(method.ID, "WebSocket"):
		return "websocket.runtime"
	case strings.Contains(method.ID, "RobotService"):
		return "robot.commands"
	default:
		return "robot.safe-online-core"
	}
}

func firstBlocker(checks []checkResult, capability string) string {
	for _, check := range checks {
		if check.CapabilityID == capability && check.Blocker != "" {
			return check.Blocker
		}
	}
	return "capability blocked"
}

func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".sdk-test", "adapter.json")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("cannot locate .sdk-test/adapter.json")
		}
		dir = parent
	}
}

func command(dir string, args ...string) ([]byte, error) {
	return commandEnv(dir, map[string]string{"GOWORK": "off"}, args...)
}

func commandEnv(dir string, overrides map[string]string, args ...string) ([]byte, error) {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	for key, value := range overrides {
		values[key] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir, cmd.Env = dir, env
	return cmd.CombinedOutput()
}

func redactFailure(args []string, _ []byte, err error) string {
	// Command output may contain proxy credentials, request URLs, or registry
	// diagnostics. Persist only the command identity and process-level error.
	return fmt.Sprintf("command %s failed: %s (output omitted)", strings.Join(args, " "), err)
}

func pathWithin(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func readJSON(path string, target any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

func writeJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o600)
}
