package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/logging"
)

var errProviderNotApplicable = errors.New("provider does not handle this source")

// interactiveCredentialTimeout bounds one interactive credential provider
// call, long enough to finish a device-code sign-in in a browser.
const interactiveCredentialTimeout = 5 * time.Minute

// Interactive sign-in (--interactive) lets credential providers prompt, as
// dotnet restore --interactive does. Providers get IsNonInteractive=false and
// CanShowDialog=false, so they use a device code and say where to sign in;
// those messages go to promptOutput. Without it, providers run
// non-interactively as before.
var interactive struct {
	mu           sync.Mutex
	on           bool
	promptOutput io.Writer
}

// signIn serialises interactive provider calls, so prompts never interleave
// and a later source can use the token the first sign-in cached.
var signIn sync.Mutex

// setInteractiveCredentials turns interactive sign-in on or off for the
// process, writing provider prompts to prompt. The returned function
// restores the previous state.
func setInteractiveCredentials(on bool, prompt io.Writer) func() {
	if _, isFile := prompt.(*os.File); prompt != nil && !isFile {
		// Provider stderr is copied in from another goroutine.
		prompt = &lockedWriter{w: prompt}
	}
	interactive.mu.Lock()
	previousOn, previousOutput := interactive.on, interactive.promptOutput
	interactive.on, interactive.promptOutput = on, prompt
	interactive.mu.Unlock()
	return func() {
		interactive.mu.Lock()
		interactive.on, interactive.promptOutput = previousOn, previousOutput
		interactive.mu.Unlock()
	}
}

// lockedWriter serialises writes to w.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// interactiveCredentials reports whether credential providers may prompt.
func interactiveCredentials() bool {
	interactive.mu.Lock()
	defer interactive.mu.Unlock()
	return interactive.on
}

// credentialPromptOutput is where provider prompts go: the configured
// writer, else standard error.
func credentialPromptOutput() io.Writer {
	interactive.mu.Lock()
	defer interactive.mu.Unlock()
	if interactive.promptOutput != nil {
		return interactive.promptOutput
	}
	return os.Stderr
}

// providerTimeout is how long one provider call may take.
func providerTimeout() time.Duration {
	if interactiveCredentials() {
		return interactiveCredentialTimeout
	}
	return 10 * time.Second
}

type sourceCredential struct {
	Username string
	Password string
}

type credentialProvider struct {
	path  string
	isDLL bool // requires "dotnet exec"
}

type credentialProviderResponse struct {
	Username  string   `json:"Username"`
	Password  string   `json:"Password"`
	AuthTypes []string `json:"AuthTypes"`
}

type pluginMessage struct {
	RequestId string          `json:"RequestId"`
	Type      string          `json:"Type"`
	Method    string          `json:"Method"`
	Payload   json.RawMessage `json:"Payload"`
}

type v2CredentialPayload struct {
	ResponseCode        string   `json:"ResponseCode"`
	Username            string   `json:"Username"`
	Password            string   `json:"Password"`
	Message             string   `json:"Message"`
	AuthenticationTypes []string `json:"AuthenticationTypes"`
}

// fetchFromCredentialProvider tries all discovered credential providers in parallel for the given source URL.
// When isRetry is true, providers are told this is a retry so they bypass cached tokens.
func fetchFromCredentialProvider(sourceURL, sourceName string, isRetry bool) (*sourceCredential, error) {
	providers := findCredentialProviders()
	if len(providers) == 0 {
		return nil, fmt.Errorf("no credential providers found")
	}
	if interactiveCredentials() {
		signIn.Lock()
		defer signIn.Unlock()
	}

	type providerResult struct {
		cred *sourceCredential
		err  error
		name string
	}

	results := make(chan providerResult, len(providers))
	var wg sync.WaitGroup
	for _, p := range providers {
		wg.Add(1)
		go func(p credentialProvider) {
			defer wg.Done()
			cred, err := invokeProvider(p, sourceURL, isRetry)
			results <- providerResult{cred, err, filepath.Base(p.path)}
		}(p)
	}
	go func() { wg.Wait(); close(results) }()

	for r := range results {
		if r.err == nil && (r.cred.Username != "" || r.cred.Password != "") {
			logging.Debug("[%s] credential provider %s supplied credentials", sourceName, r.name)
			return r.cred, nil
		}
		logging.Debug("[%s] provider %s: %v", sourceName, r.name, r.err)
	}
	return nil, fmt.Errorf("no credential provider succeeded for %q", sourceName)
}

// clearCredentialProviderCache removes cached session tokens from the Microsoft
// Credential Provider cache directory. This forces the provider to acquire a
// fresh token on the next invocation.
func clearCredentialProviderCache() {
	var dirs []string

	// Microsoft Credential Provider stores session tokens under:
	//   Windows: %LocalAppData%\MicrosoftCredentialProvider
	//   Linux/macOS: ~/.local/share/MicrosoftCredentialProvider
	if runtime.GOOS == "windows" {
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, "MicrosoftCredentialProvider"))
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "MicrosoftCredentialProvider"))
	}

	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		logging.Debug("clearing credential provider cache: %s", dir)
		if err := os.RemoveAll(dir); err != nil {
			logging.Debug("failed to clear credential cache %s: %v", dir, err)
		}
	}
}

// findCredentialProviders discovers NuGet credential provider plugins using the
// full NuGet specification search order:
//  1. NUGET_NETCORE_PLUGIN_PATHS — full paths to .NET Core plugins (highest priority)
//  2. NUGET_PLUGIN_PATHS          — full paths to plugins
//  3. NUGET_CREDENTIALPROVIDER_PLUGIN_PATHS — directories to scan (legacy)
//  4. ~/.nuget/plugins/netcore/   — cross-platform convention directory
//  5. ~/.nuget/plugins/netfx/     — Windows .NET Framework convention directory
//  6. %LocalAppData%\NuGet\CredentialProviders — legacy V1 provider directory (Windows)
//  7. PATH scan for nuget-plugin-* — .NET tool-installed providers
func findCredentialProviders() []credentialProvider {
	var providers []credentialProvider
	seen := make(map[string]bool)

	add := func(p credentialProvider) {
		abs, err := filepath.Abs(p.path)
		if err != nil {
			abs = p.path
		}
		key := strings.ToLower(abs)
		if seen[key] {
			logging.Trace("findCredentialProviders: skipping duplicate %q", p.path)
			return
		}
		seen[key] = true
		providers = append(providers, p)
	}

	if envPaths := os.Getenv("NUGET_NETCORE_PLUGIN_PATHS"); envPaths != "" {
		logging.Trace("findCredentialProviders: NUGET_NETCORE_PLUGIN_PATHS=%q", envPaths)
		for _, p := range strings.Split(envPaths, string(os.PathListSeparator)) {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if _, err := os.Stat(p); err == nil {
				add(credentialProvider{path: p, isDLL: strings.HasSuffix(strings.ToLower(p), ".dll")})
			}
		}
	}

	if envPaths := os.Getenv("NUGET_PLUGIN_PATHS"); envPaths != "" {
		logging.Trace("findCredentialProviders: NUGET_PLUGIN_PATHS=%q", envPaths)
		for _, p := range strings.Split(envPaths, string(os.PathListSeparator)) {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if _, err := os.Stat(p); err == nil {
				add(credentialProvider{path: p, isDLL: strings.HasSuffix(strings.ToLower(p), ".dll")})
			}
		}
	}

	if envPaths := os.Getenv("NUGET_CREDENTIALPROVIDER_PLUGIN_PATHS"); envPaths != "" {
		logging.Trace("findCredentialProviders: NUGET_CREDENTIALPROVIDER_PLUGIN_PATHS=%q", envPaths)
		for _, dir := range strings.Split(envPaths, string(os.PathListSeparator)) {
			for _, p := range findProvidersInDir(dir) {
				add(p)
			}
		}
	}

	if home, err := os.UserHomeDir(); err == nil {
		netcoreDir := filepath.Join(home, ".nuget", "plugins", "netcore")
		logging.Trace("findCredentialProviders: scanning %q", netcoreDir)
		for _, p := range findProvidersInDir(netcoreDir) {
			add(p)
		}

		if runtime.GOOS == "windows" {
			netfxDir := filepath.Join(home, ".nuget", "plugins", "netfx")
			logging.Trace("findCredentialProviders: scanning %q", netfxDir)
			for _, p := range findProvidersInDir(netfxDir) {
				add(p)
			}
		}
	}

	if runtime.GOOS == "windows" {
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			v1Dir := filepath.Join(localAppData, "NuGet", "CredentialProviders")
			logging.Trace("findCredentialProviders: scanning V1 dir %q", v1Dir)
			for _, p := range findV1ProvidersInDir(v1Dir) {
				add(p)
			}
		}
	}

	for _, p := range findPluginsOnPath() {
		add(p)
	}

	logging.Trace("findCredentialProviders: found %d provider(s)", len(providers))
	return providers
}

// findProvidersInDir scans dir for sub-directories that contain a credential
// provider executable or DLL whose name matches the directory name.
func findProvidersInDir(dir string) []credentialProvider {
	entries, err := os.ReadDir(dir)
	if err != nil {
		logging.Trace("findProvidersInDir: cannot read %q: %v", dir, err)
		return nil
	}
	var providers []credentialProvider
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		subDir := filepath.Join(dir, entry.Name())
		name := entry.Name()

		if runtime.GOOS == "windows" {
			exePath := filepath.Join(subDir, name+".exe")
			if _, err := os.Stat(exePath); err == nil {
				logging.Trace("findProvidersInDir: found exe provider %q", exePath)
				providers = append(providers, credentialProvider{path: exePath, isDLL: false})
				continue
			}
		} else {
			exePath := filepath.Join(subDir, name)
			if _, err := os.Stat(exePath); err == nil {
				logging.Trace("findProvidersInDir: found provider %q", exePath)
				providers = append(providers, credentialProvider{path: exePath, isDLL: false})
				continue
			}
		}

		dllPath := filepath.Join(subDir, name+".dll")
		if _, err := os.Stat(dllPath); err == nil {
			logging.Trace("findProvidersInDir: found DLL provider %q", dllPath)
			providers = append(providers, credentialProvider{path: dllPath, isDLL: true})
			continue
		}

		logging.Trace("findProvidersInDir: no executable or DLL found in %q", subDir)
	}
	return providers
}

// findV1ProvidersInDir scans for credentialprovider*.exe at root level and in subdirectories.
func findV1ProvidersInDir(dir string) []credentialProvider {
	entries, err := os.ReadDir(dir)
	if err != nil {
		logging.Trace("findV1ProvidersInDir: cannot read %q: %v", dir, err)
		return nil
	}
	var providers []credentialProvider
	for _, entry := range entries {
		nameLower := strings.ToLower(entry.Name())
		if !entry.IsDir() {
			if strings.HasPrefix(nameLower, "credentialprovider") && strings.HasSuffix(nameLower, ".exe") {
				p := filepath.Join(dir, entry.Name())
				logging.Trace("findV1ProvidersInDir: found %q", p)
				providers = append(providers, credentialProvider{path: p, isDLL: false})
			}
			continue
		}
		subEntries, err := os.ReadDir(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		for _, sub := range subEntries {
			subLower := strings.ToLower(sub.Name())
			if !sub.IsDir() && strings.HasPrefix(subLower, "credentialprovider") && strings.HasSuffix(subLower, ".exe") {
				p := filepath.Join(dir, entry.Name(), sub.Name())
				logging.Trace("findV1ProvidersInDir: found %q", p)
				providers = append(providers, credentialProvider{path: p, isDLL: false})
			}
		}
	}
	return providers
}

// findPluginsOnPath scans PATH for executables matching nuget-plugin-*.
func findPluginsOnPath() []credentialProvider {
	pathEnv := os.Getenv("PATH")
	if pathEnv == "" {
		return nil
	}
	var providers []credentialProvider
	for _, dir := range strings.Split(pathEnv, string(os.PathListSeparator)) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			nameLower := strings.ToLower(name)
			if !strings.HasPrefix(nameLower, "nuget-plugin-") {
				continue
			}
			fullPath := filepath.Join(dir, name)
			if runtime.GOOS == "windows" {
				if strings.HasSuffix(nameLower, ".exe") || strings.HasSuffix(nameLower, ".bat") {
					logging.Trace("findPluginsOnPath: found %q", fullPath)
					providers = append(providers, credentialProvider{path: fullPath, isDLL: false})
				}
			} else {
				if info, err := entry.Info(); err == nil && info.Mode()&0111 != 0 {
					logging.Trace("findPluginsOnPath: found %q", fullPath)
					isDLL := strings.HasSuffix(nameLower, ".dll")
					providers = append(providers, credentialProvider{path: fullPath, isDLL: isDLL})
				}
			}
		}
	}
	return providers
}

// invokeProvider tries V2 first, falling back to V1 if the provider doesn't speak V2.
// When isRetry is true, the credential provider is told this is a retry (e.g. after a 401),
// which causes it to bypass cached tokens and acquire fresh credentials.
func invokeProvider(provider credentialProvider, sourceURL string, isRetry bool) (*sourceCredential, error) {
	name := filepath.Base(provider.path)

	cred, err := invokeProviderV2(provider, sourceURL, isRetry)
	if err == nil && (cred.Username != "" || cred.Password != "") {
		return cred, nil
	}
	if errors.Is(err, errProviderNotApplicable) {
		return nil, err
	}

	logging.Debug("[%s] V2 returned no credentials, trying V1 protocol", name)
	return invokeProviderV1(provider, sourceURL, isRetry)
}

// invokeProviderV1 calls a credential provider using the V1 command-line args protocol.
func invokeProviderV1(provider credentialProvider, sourceURL string, isRetry bool) (*sourceCredential, error) {
	ctx, cancel := context.WithTimeout(context.Background(), providerTimeout())
	defer cancel()

	var cmd *exec.Cmd
	retryStr := "false"
	if isRetry {
		retryStr = "true"
	}
	args := []string{"-Uri", sourceURL, "-NonInteractive", "-IsRetry", retryStr}
	if interactiveCredentials() {
		args = []string{"-Uri", sourceURL, "-IsRetry", retryStr}
	}
	if provider.isDLL {
		dotnetArgs := append([]string{"exec", provider.path}, args...)
		cmd = exec.CommandContext(ctx, "dotnet", dotnetArgs...)
		logging.Trace("invokeProviderV1: running dotnet exec %s", filepath.Base(provider.path))
	} else {
		cmd = exec.CommandContext(ctx, provider.path, args...)
	}
	if interactiveCredentials() {
		cmd.Stderr = credentialPromptOutput()
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("provider exited non-zero: %w", err)
	}
	logging.Trace("invokeProviderV1: %s produced %d bytes of output", filepath.Base(provider.path), len(out))

	// Credential providers sometimes emit informational lines to stdout before
	// the JSON payload (e.g. "INFO: ..."). Find the first '{' to locate the JSON.
	jsonStart := bytes.IndexByte(out, '{')
	if jsonStart >= 0 {
		logging.Trace("invokeProviderV1: JSON found at offset %d (preamble: %d bytes)", jsonStart, jsonStart)
		var resp credentialProviderResponse
		if err := json.Unmarshal(out[jsonStart:], &resp); err != nil {
			return nil, fmt.Errorf("parsing provider output: %w", err)
		}
		logging.Trace("invokeProviderV1: JSON parsed OK (username=%q, password=%d chars)", resp.Username, len(resp.Password))
		return &sourceCredential{Username: resp.Username, Password: resp.Password}, nil
	}

	// Fallback: some providers emit credentials as log lines instead of JSON, e.g.:
	//   [Information] [CredentialProvider]Username: VssSessionToken
	//   [Information] [CredentialProvider]Password: abc123
	logging.Trace("invokeProviderV1: no JSON found, trying log-line parse")
	cred := parseLogLineCredentials(out)
	if cred != nil {
		logging.Trace("invokeProviderV1: log-line parse OK (username=%q, password=%d chars)", cred.Username, len(cred.Password))
		return cred, nil
	}

	return nil, fmt.Errorf("no credentials in V1 output")
}

// invokeProviderV2 calls a credential provider using the V2 stdin/stdout JSON protocol.
func invokeProviderV2(provider credentialProvider, sourceURL string, isRetry bool) (*sourceCredential, error) {
	prompting := interactiveCredentials()
	ctx, cancel := context.WithTimeout(context.Background(), providerTimeout())
	defer cancel()

	// CredentialProvider.Microsoft requires -Plugin to enter V2 mode.
	var args []string
	if strings.Contains(strings.ToLower(filepath.Base(provider.path)), "credentialprovider.microsoft") {
		args = []string{"-Plugin"}
	}

	var cmd *exec.Cmd
	if provider.isDLL {
		dotnetArgs := append([]string{"exec", provider.path}, args...)
		cmd = exec.CommandContext(ctx, "dotnet", dotnetArgs...)
	} else {
		cmd = exec.CommandContext(ctx, provider.path, args...)
	}

	if prompting {
		cmd.Stderr = credentialPromptOutput()
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("creating stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting provider: %w", err)
	}
	defer func() {
		stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	scanner := bufio.NewScanner(stdout)

	// 1. Read Handshake Request from plugin.
	if !scanner.Scan() {
		return nil, fmt.Errorf("V2: no handshake from plugin")
	}
	var handshake pluginMessage
	if err := json.Unmarshal(scanner.Bytes(), &handshake); err != nil {
		return nil, fmt.Errorf("V2: parsing handshake: %w", err)
	}
	if handshake.Method != "Handshake" {
		return nil, fmt.Errorf("V2: expected Handshake, got %q", handshake.Method)
	}
	logging.Trace("invokeProviderV2: received Handshake (RequestId=%s)", handshake.RequestId)

	// Handshake succeeded — provider speaks V2, so all errors below
	// wrap errProviderNotApplicable to skip V1 fallback.

	// 2. Send Handshake Response.
	writePluginMessage(stdin, pluginMessage{
		RequestId: handshake.RequestId,
		Type:      "Response",
		Method:    "Handshake",
		Payload:   json.RawMessage(`{"ResponseCode":"Success","ProtocolVersion":"2.0.0"}`),
	})
	logging.Trace("invokeProviderV2: sent Handshake response")

	// 3. Send GetAuthenticationCredentials Request.
	credReqId := newRequestID()
	payloadJSON, _ := json.Marshal(map[string]any{
		"Uri":              sourceURL,
		"IsRetry":          isRetry,
		"IsNonInteractive": !prompting,
		"CanShowDialog":    false,
	})
	writePluginMessage(stdin, pluginMessage{
		RequestId: credReqId,
		Type:      "Request",
		Method:    "GetAuthenticationCredentials",
		Payload:   json.RawMessage(payloadJSON),
	})
	logging.Trace("invokeProviderV2: sent GetAuthenticationCredentials (RequestId=%s, Uri=%s)", credReqId, sourceURL)

	// 4. Read messages until we get the credential response.
	for scanner.Scan() {
		var msg pluginMessage
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			logging.Trace("invokeProviderV2: skipping unparseable line: %s", scanner.Text())
			continue
		}
		logging.Trace("invokeProviderV2: received %s/%s (RequestId=%s)", msg.Type, msg.Method, msg.RequestId)

		// An interactive provider says how to sign in through Log requests,
		// which NuGet shows at minimal verbosity and acknowledges.
		if prompting && msg.Type == "Request" && msg.Method == "Log" {
			var entry struct {
				LogLevel string `json:"LogLevel"`
				Message  string `json:"Message"`
			}
			if json.Unmarshal(msg.Payload, &entry) == nil && entry.Message != "" {
				switch strings.ToLower(entry.LogLevel) {
				case "minimal", "warning", "error":
					fmt.Fprintln(credentialPromptOutput(), entry.Message)
				}
			}
			writePluginMessage(stdin, pluginMessage{RequestId: msg.RequestId, Type: "Response", Method: "Log", Payload: json.RawMessage(`{"ResponseCode":"Success"}`)})
			continue
		}

		if msg.RequestId == credReqId && msg.Type == "Response" {
			var creds v2CredentialPayload
			if err := json.Unmarshal(msg.Payload, &creds); err != nil {
				return nil, fmt.Errorf("V2: parsing credential payload: %v: %w", err, errProviderNotApplicable)
			}
			if creds.ResponseCode == "NotFound" {
				logging.Trace("invokeProviderV2: provider does not handle this source")
				return nil, errProviderNotApplicable
			}
			if creds.ResponseCode != "Success" {
				return nil, fmt.Errorf("V2: provider returned %s: %s: %w", creds.ResponseCode, creds.Message, errProviderNotApplicable)
			}
			logging.Trace("invokeProviderV2: credentials received (username=%q, password=%d chars)", creds.Username, len(creds.Password))
			return &sourceCredential{Username: creds.Username, Password: creds.Password}, nil
		}
	}

	return nil, fmt.Errorf("V2: plugin closed stdout without credential response: %w", errProviderNotApplicable)
}

// writePluginMessage writes a JSON-encoded plugin message to w.
func writePluginMessage(w interface{ Write([]byte) (int, error) }, msg pluginMessage) {
	data, _ := json.Marshal(msg)
	data = append(data, '\n')
	_, _ = w.Write(data)
}

// newRequestID generates a random UUID v4 string.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// parseLogLineCredentials handles providers that write credentials as log lines rather than JSON.
func parseLogLineCredentials(out []byte) *sourceCredential {
	var username, password string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "]Username: "); i >= 0 {
			username = strings.TrimSpace(line[i+len("]Username: "):])
		} else if i := strings.Index(line, "]Password: "); i >= 0 {
			password = strings.TrimSpace(line[i+len("]Password: "):])
		}
	}
	if username == "" && password == "" {
		return nil
	}
	return &sourceCredential{Username: username, Password: password}
}
