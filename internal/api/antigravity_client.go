package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Custom errors for Antigravity API failures.
var (
	ErrAntigravityProcessNotFound  = errors.New("antigravity: language server process not found")
	ErrAntigravityPortNotFound     = errors.New("antigravity: no listening port found")
	ErrAntigravityConnectionFailed = errors.New("antigravity: connection failed")
	ErrAntigravityInvalidResponse  = errors.New("antigravity: invalid response")
	ErrAntigravityNotAuthenticated = errors.New("antigravity: not authenticated")
)

// AntigravityProcessInfo contains detected process information.
type AntigravityProcessInfo struct {
	PID                 int
	CSRFToken           string
	ExtensionServerPort int
	CommandLine         string
}

// AntigravityConnection contains verified connection details.
type AntigravityConnection struct {
	BaseURL   string
	CSRFToken string
	Port      int
	Protocol  string // "https" or "http"
}

// AntigravityClient is a client for the Antigravity local language server API.
type AntigravityClient struct {
	httpClient *http.Client
	connection *AntigravityConnection
	logger     *slog.Logger
	// manualHost is the host of a connection the user configured by hand
	// (ANTIGRAVITY_BASE_URL, for Docker). Like a loopback host, it may serve
	// the language server's self-signed certificate.
	manualHost string
	// runCommand runs a discovery tool (ps, lsof, ss, netstat, PowerShell,
	// WMIC) and returns its stdout. Tests swap it to feed canned output on
	// any host OS.
	runCommand func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// runExternalCommand is the default AntigravityClient.runCommand.
func runExternalCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

// AntigravityOption configures an AntigravityClient.
type AntigravityOption func(*AntigravityClient)

// WithAntigravityConnection sets a pre-configured connection (for testing).
func WithAntigravityConnection(conn *AntigravityConnection) AntigravityOption {
	return func(c *AntigravityClient) {
		c.connection = conn
		if conn != nil {
			if u, err := url.Parse(conn.BaseURL); err == nil {
				c.manualHost = u.Hostname()
			}
		}
	}
}

// WithAntigravityTimeout sets a custom timeout.
func WithAntigravityTimeout(d time.Duration) AntigravityOption {
	return func(c *AntigravityClient) {
		c.httpClient.Timeout = d
	}
}

// NewAntigravityClient creates a new Antigravity API client.
func NewAntigravityClient(logger *slog.Logger, opts ...AntigravityOption) *AntigravityClient {
	transport := &http.Transport{
		MaxIdleConns:          1,
		MaxIdleConnsPerHost:   1,
		ResponseHeaderTimeout: 10 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   antigravityTLSHandshakeTimeout,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}
	client := &AntigravityClient{
		httpClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
			// Every request carries the language server's CSRF token, and the
			// server never redirects. Following a redirect would hand the
			// token to wherever it points, so none is followed.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errAntigravityRedirect
			},
		},
		logger:     logger,
		runCommand: runExternalCommand,
	}
	// TLS is dialled here so certificate checks can depend on the host: the
	// language server's certificate is self-signed, so it is accepted only
	// from loopback or the host the user configured by hand.
	transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return client.dialTLS(ctx, transport.DialContext, network, addr)
	}

	for _, opt := range opts {
		opt(client)
	}

	return client
}

// errAntigravityRedirect is returned for a redirect, which is never followed.
var errAntigravityRedirect = errors.New("antigravity: redirect refused")

// antigravityTLSHandshakeTimeout bounds the TLS handshake with the language
// server.
const antigravityTLSHandshakeTimeout = 5 * time.Second

// antigravitySkipVerify reports whether a TLS connection to host may skip
// certificate checks: only a loopback address, localhost, or the host of a
// connection the user configured by hand.
func (c *AntigravityClient) antigravitySkipVerify(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return c.manualHost != "" && strings.EqualFold(host, c.manualHost)
}

// dialTLS opens a TLS connection to addr over dial, skipping certificate
// checks only for the hosts antigravitySkipVerify allows. Any other host gets
// full verification.
func (c *AntigravityClient) dialTLS(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	raw, err := dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{ServerName: host}
	if c.antigravitySkipVerify(host) {
		cfg.InsecureSkipVerify = true // the language server's self-signed certificate
	}
	conn := tls.Client(raw, cfg)
	hsCtx, cancel := context.WithTimeout(ctx, antigravityTLSHandshakeTimeout)
	defer cancel()
	if err := conn.HandshakeContext(hsCtx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

// Detect finds and verifies connection to the Antigravity language server.
func (c *AntigravityClient) Detect(ctx context.Context) (*AntigravityConnection, error) {
	if c.connection != nil {
		return c.connection, nil
	}

	c.logger.Debug("detecting Antigravity process")

	// Step 1: Find the process
	processInfo, err := c.detectProcess(ctx)
	if err != nil {
		return nil, err
	}

	c.logger.Debug("found Antigravity process",
		"pid", processInfo.PID,
		"hasToken", processInfo.CSRFToken != "",
		"extensionPort", processInfo.ExtensionServerPort,
	)

	// Step 2: Find listening ports
	ports, err := c.discoverPorts(ctx, processInfo.PID)
	if err != nil || len(ports) == 0 {
		return nil, ErrAntigravityPortNotFound
	}

	c.logger.Debug("found listening ports", "ports", ports)

	// Step 3: Probe ports to find the Connect RPC endpoint
	conn, err := c.probeForConnectAPI(ctx, ports, processInfo.CSRFToken)
	if err != nil {
		return nil, err
	}

	c.connection = conn
	c.logger.Info("connected to Antigravity language server",
		"port", conn.Port,
		"protocol", conn.Protocol,
	)

	return conn, nil
}

// FetchQuotas retrieves the current quota information from the Antigravity API.
func (c *AntigravityClient) FetchQuotas(ctx context.Context) (*AntigravityUserStatusResponse, error) {
	conn, err := c.Detect(ctx)
	if err != nil {
		return nil, err
	}

	endpoint := conn.BaseURL + "/exa.language_server_pb.LanguageServerService/GetUserStatus"

	reqBody := `{"metadata":{"ideName":"antigravity","extensionName":"antigravity","locale":"en"}}`

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("antigravity: creating request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if conn.CSRFToken != "" {
		req.Header.Set("X-Codeium-Csrf-Token", conn.CSRFToken)
	}

	c.logger.Debug("fetching Antigravity quotas", "url", endpoint)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Reset connection on error to force re-detection
		c.connection = nil
		return nil, fmt.Errorf("%w: %v", ErrAntigravityConnectionFailed, err)
	}
	defer resp.Body.Close()

	c.logger.Debug("Antigravity quota response received", "status", resp.StatusCode)

	if resp.StatusCode != http.StatusOK {
		c.connection = nil // Reset connection
		return nil, fmt.Errorf("antigravity: unexpected status code %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16)) // 64KB limit
	if err != nil {
		return nil, fmt.Errorf("%w: reading body: %v", ErrAntigravityInvalidResponse, err)
	}

	if len(body) == 0 {
		return nil, fmt.Errorf("%w: empty response body", ErrAntigravityInvalidResponse)
	}

	var quotaResp AntigravityUserStatusResponse
	if err := json.Unmarshal(body, &quotaResp); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAntigravityInvalidResponse, err)
	}

	if quotaResp.UserStatus == nil {
		if quotaResp.Message != "" {
			return nil, fmt.Errorf("%w: %s", ErrAntigravityNotAuthenticated, quotaResp.Message)
		}
		return nil, ErrAntigravityNotAuthenticated
	}

	if modelIDs := quotaResp.ActiveModelIDs(); len(modelIDs) > 0 {
		c.logger.Debug("Antigravity quotas fetched successfully",
			"models", len(modelIDs),
			"email", quotaResp.UserStatus.Email,
		)
	}

	return &quotaResp, nil
}

// IsConnected returns true if a valid connection exists.
func (c *AntigravityClient) IsConnected() bool {
	return c.connection != nil
}

// Reset clears the cached connection, forcing re-detection.
func (c *AntigravityClient) Reset() {
	c.connection = nil
}

// detectProcess finds the Antigravity language server process.
func (c *AntigravityClient) detectProcess(ctx context.Context) (*AntigravityProcessInfo, error) {
	switch runtime.GOOS {
	case "darwin", "linux":
		return c.detectProcessUnix(ctx)
	case "windows":
		return c.detectProcessWindows(ctx)
	default:
		return nil, fmt.Errorf("antigravity: unsupported platform %s", runtime.GOOS)
	}
}

// detectProcessUnix finds the process on Unix-like systems.
func (c *AntigravityClient) detectProcessUnix(ctx context.Context) (*AntigravityProcessInfo, error) {
	output, err := c.runCommand(ctx, "ps", "aux")
	if err != nil {
		return nil, fmt.Errorf("antigravity: ps command failed: %w", err)
	}

	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		lower := strings.ToLower(line)
		if !strings.Contains(lower, "antigravity") {
			continue
		}

		// Skip installation scripts
		if strings.Contains(lower, "server installation script") {
			continue
		}

		// Look for language server indicators
		hasServerSignal := strings.Contains(line, "language-server") ||
			strings.Contains(line, "lsp") ||
			strings.Contains(line, "--csrf_token") ||
			strings.Contains(line, "--extension_server_port") ||
			strings.Contains(line, "exa.language_server_pb")

		if !hasServerSignal {
			continue
		}

		return c.parseUnixProcessLine(line)
	}

	return nil, ErrAntigravityProcessNotFound
}

// parseUnixProcessLine extracts process info from a ps aux line.
func (c *AntigravityClient) parseUnixProcessLine(line string) (*AntigravityProcessInfo, error) {
	// ps aux format: USER PID %CPU %MEM VSZ RSS TTY STAT START TIME COMMAND...
	parts := strings.Fields(line)
	if len(parts) < 11 {
		return nil, ErrAntigravityProcessNotFound
	}

	pid, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, ErrAntigravityProcessNotFound
	}

	commandLine := strings.Join(parts[10:], " ")

	return &AntigravityProcessInfo{
		PID:                 pid,
		CSRFToken:           extractArgument(commandLine, "--csrf_token"),
		ExtensionServerPort: extractPortArgument(commandLine, "--extension_server_port"),
		CommandLine:         commandLine,
	}, nil
}

// detectProcessWindows finds the process on Windows.
func (c *AntigravityClient) detectProcessWindows(ctx context.Context) (*AntigravityProcessInfo, error) {
	// Primary: Use Get-CimInstance (modern, works on all Windows 10/11)
	// Search for both "antigravity" and "language_server" in command lines,
	// because the language server runs as a separate binary (language_server_windows_x64.exe).
	if info, err := c.detectProcessWindowsCIM(ctx); err == nil {
		return info, nil
	}

	// Fallback 1: PowerShell Get-Process (matches by process name)
	if info, err := c.detectProcessWindowsPowerShell(ctx); err == nil {
		return info, nil
	}

	// Fallback 2: WMIC (deprecated on newer Windows 11 but works on older builds)
	output, err := c.runCommand(ctx, "wmic", "process", "where",
		"name like '%antigravity%' or commandline like '%antigravity%'",
		"get", "processid,commandline", "/format:csv")
	if err == nil {
		if info := c.parseWMICOutput(string(output)); info != nil {
			return info, nil
		}
	}

	return nil, ErrAntigravityProcessNotFound
}

// detectProcessWindowsCIM uses Get-CimInstance to find the language server process.
// This is the most reliable method on modern Windows as it searches command lines
// for both "antigravity" and "language_server" process names.
func (c *AntigravityClient) detectProcessWindowsCIM(ctx context.Context) (*AntigravityProcessInfo, error) {
	// Single PowerShell command that finds all candidate processes by command line content.
	// The filter text itself contains "antigravity" and "language_server", so the
	// querying powershell.exe would match its own filter; $PID excludes it here and
	// isAntigravityProbeProcess drops any other probe (e.g. a concurrent instance).
	psCmd := `Get-CimInstance Win32_Process | Where-Object {` +
		` $_.ProcessId -ne $PID -and $_.CommandLine -and (` +
		`$_.CommandLine -like '*antigravity*' -or ` +
		`$_.Name -like '*language_server*'` +
		`)} | Select-Object ProcessId, Name, CommandLine | ConvertTo-Json`

	output, err := c.runCommand(ctx, "powershell", "-NoProfile", "-Command", psCmd)
	if err != nil {
		return nil, fmt.Errorf("antigravity: CIM query failed: %w", err)
	}

	trimmed := strings.TrimSpace(string(output))
	if trimmed == "" {
		return nil, ErrAntigravityProcessNotFound
	}

	type cimProcess struct {
		ProcessId   int    `json:"ProcessId"`
		Name        string `json:"Name"`
		CommandLine string `json:"CommandLine"`
	}

	var processes []cimProcess
	if err := json.Unmarshal([]byte(trimmed), &processes); err != nil {
		// PowerShell returns a single object (not array) when only one match
		var single cimProcess
		if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
			return nil, ErrAntigravityProcessNotFound
		}
		processes = append(processes, single)
	}

	var best *AntigravityProcessInfo
	bestScore := -1

	for _, proc := range processes {
		cmdLine := proc.CommandLine
		if cmdLine == "" || isAntigravityProbeProcess(cmdLine) {
			continue
		}

		// Filter: must have "antigravity" somewhere in the command line
		if !strings.Contains(strings.ToLower(cmdLine), "antigravity") {
			continue
		}

		info := &AntigravityProcessInfo{
			PID:                 proc.ProcessId,
			CSRFToken:           extractArgument(cmdLine, "--csrf_token"),
			ExtensionServerPort: extractPortArgument(cmdLine, "--extension_server_port"),
			CommandLine:         cmdLine,
		}

		score := scoreWindowsCandidate(info)
		if score > bestScore {
			best = info
			bestScore = score
		}
	}

	if best == nil {
		return nil, ErrAntigravityProcessNotFound
	}

	return best, nil
}

// parseWMICOutput parses WMIC CSV output.
func (c *AntigravityClient) parseWMICOutput(output string) *AntigravityProcessInfo {
	lines := strings.Split(output, "\n")
	var best *AntigravityProcessInfo
	bestScore := -1

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "CommandLine,ProcessId") {
			continue
		}

		parts := strings.Split(line, ",")
		if len(parts) < 3 {
			continue
		}

		commandLine := strings.Join(parts[1:len(parts)-1], ",")
		if !strings.Contains(strings.ToLower(commandLine), "antigravity") || isAntigravityProbeProcess(commandLine) {
			continue
		}

		pid, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
		if err != nil {
			continue
		}

		info := &AntigravityProcessInfo{
			PID:                 pid,
			CSRFToken:           extractArgument(commandLine, "--csrf_token"),
			ExtensionServerPort: extractPortArgument(commandLine, "--extension_server_port"),
			CommandLine:         commandLine,
		}

		score := scoreWindowsCandidate(info)
		if score > bestScore {
			best = info
			bestScore = score
		}
	}

	return best
}

// detectProcessWindowsPowerShell uses PowerShell as fallback.
func (c *AntigravityClient) detectProcessWindowsPowerShell(ctx context.Context) (*AntigravityProcessInfo, error) {
	// Search both "antigravity" and "language_server" process names
	output, err := c.runCommand(ctx, "powershell", "-NoProfile", "-Command",
		"Get-Process | Where-Object { $_.ProcessName -like '*antigravity*' -or $_.ProcessName -like '*language_server*' } | Select-Object Id, ProcessName | ConvertTo-Json")
	if err != nil {
		return nil, ErrAntigravityProcessNotFound
	}

	if len(strings.TrimSpace(string(output))) == 0 {
		return nil, ErrAntigravityProcessNotFound
	}

	var processes []struct {
		Id int `json:"Id"`
	}

	// Handle both single object and array responses
	if err := json.Unmarshal(output, &processes); err != nil {
		var single struct {
			Id int `json:"Id"`
		}
		if err := json.Unmarshal(output, &single); err != nil {
			return nil, ErrAntigravityProcessNotFound
		}
		processes = append(processes, single)
	}

	var best *AntigravityProcessInfo
	bestScore := -1

	for _, proc := range processes {
		// -NoProfile: output from a user profile script would otherwise be
		// prepended to the command line read back here.
		cmdOutput, err := c.runCommand(ctx, "powershell", "-NoProfile", "-Command",
			fmt.Sprintf("(Get-CimInstance Win32_Process -Filter 'ProcessId = %d').CommandLine", proc.Id))
		if err != nil {
			continue
		}

		commandLine := strings.TrimSpace(string(cmdOutput))
		if !strings.Contains(strings.ToLower(commandLine), "antigravity") || isAntigravityProbeProcess(commandLine) {
			continue
		}

		info := &AntigravityProcessInfo{
			PID:                 proc.Id,
			CSRFToken:           extractArgument(commandLine, "--csrf_token"),
			ExtensionServerPort: extractPortArgument(commandLine, "--extension_server_port"),
			CommandLine:         commandLine,
		}

		score := scoreWindowsCandidate(info)
		if score > bestScore {
			best = info
			bestScore = score
		}
	}

	if best == nil {
		return nil, ErrAntigravityProcessNotFound
	}

	return best, nil
}

// discoverPorts finds listening ports for a process.
func (c *AntigravityClient) discoverPorts(ctx context.Context, pid int) ([]int, error) {
	switch runtime.GOOS {
	case "darwin":
		return c.discoverPortsMacOS(ctx, pid)
	case "linux":
		return c.discoverPortsLinux(ctx, pid)
	case "windows":
		return c.discoverPortsWindows(ctx, pid)
	default:
		return nil, fmt.Errorf("antigravity: unsupported platform %s", runtime.GOOS)
	}
}

// discoverPortsMacOS uses lsof to find listening ports.
func (c *AntigravityClient) discoverPortsMacOS(ctx context.Context, pid int) ([]int, error) {
	output, err := c.runCommand(ctx, "lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-a", "-p", strconv.Itoa(pid))
	if err != nil {
		return nil, err
	}

	return parsePortsFromLsof(string(output)), nil
}

// discoverPortsLinux uses ss or netstat to find listening ports.
func (c *AntigravityClient) discoverPortsLinux(ctx context.Context, pid int) ([]int, error) {
	// Try ss first
	output, err := c.runCommand(ctx, "ss", "-tlnp")
	if err == nil {
		ports := parsePortsFromSS(string(output), pid)
		if len(ports) > 0 {
			return ports, nil
		}
	}

	// Fallback to netstat
	output, err = c.runCommand(ctx, "netstat", "-tlnp")
	if err != nil {
		return nil, err
	}

	return parsePortsFromNetstat(string(output), pid), nil
}

// discoverPortsWindows uses netstat to find listening ports.
func (c *AntigravityClient) discoverPortsWindows(ctx context.Context, pid int) ([]int, error) {
	output, err := c.runCommand(ctx, "netstat", "-ano")
	if err != nil {
		return nil, err
	}

	return parsePortsFromWindowsNetstat(string(output), pid), nil
}

// probeForConnectAPI probes ports to find the Connect RPC endpoint.
//
// A port whose first route answered 404 and whose fallback RPCs only timed
// out is kept as a last resort: an agy 1.5.x language server answers that way
// while its upstream is slow. It is used only when no port proves itself.
func (c *AntigravityClient) probeForConnectAPI(ctx context.Context, ports []int, csrfToken string) (*AntigravityConnection, error) {
	var slow *AntigravityConnection
	for _, port := range ports {
		// Try HTTPS first (language server typically uses self-signed certs),
		// then HTTP.
		for _, protocol := range []string{"https", "http"} {
			conn, timedOut := c.probePortResult(ctx, port, protocol, csrfToken)
			if conn != nil {
				return conn, nil
			}
			if timedOut != nil && slow == nil {
				slow = timedOut
			}
		}
	}
	if slow != nil && ctx.Err() == nil {
		return slow, nil
	}

	return nil, ErrAntigravityConnectionFailed
}

// antigravityProbeRoute is one Connect RPC that probePort may call to decide
// whether a port serves the language server's Connect API.
type antigravityProbeRoute struct {
	path    string
	body    string
	timeout time.Duration
}

// antigravityProbeRoutes are tried in order. GetUnleashData is what older
// language servers answer; agy 1.5.x no longer serves it and answers a plain
// 404, while GetUserStatus and RetrieveUserQuotaSummary, the RPCs onWatch
// actually reads quota from, still answer (issue #168).
//
// The first probe keeps the short timeout, so ports that never answer stay
// cheap to rule out. The fallback RPCs are only tried after a port has already
// answered 404, and they are real calls that can take longer than a liveness
// check, so they get more time.
var antigravityProbeRoutes = []antigravityProbeRoute{
	{path: "/exa.language_server_pb.LanguageServerService/GetUnleashData", body: `{"wrapper_data":{}}`, timeout: 500 * time.Millisecond},
	{path: "/exa.language_server_pb.LanguageServerService/GetUserStatus", body: agyMetadataBody, timeout: 3 * time.Second},
	{path: "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary", body: agyMetadataBody, timeout: 3 * time.Second},
}

// probePort tests if a port has the Connect RPC endpoint. A route answering
// 200 or 401 proves the Connect API is there. A 404, or a Connect
// "unimplemented" error, only means that route is missing, so the next route
// is tried. A fallback route that times out is
// inconclusive, so the next route is tried too. Any other answer, or any other
// transport error (refused, reset, TLS mismatch, cancelled), means this port
// and protocol are not the Connect API.
func (c *AntigravityClient) probePort(ctx context.Context, port int, protocol, csrfToken string) *AntigravityConnection {
	conn, _ := c.probePortResult(ctx, port, protocol, csrfToken)
	return conn
}

// probePortResult is probePort that also returns, as timedOut, the port's
// connection when every fallback route timed out after a missing-route
// answer, so the caller can fall back to it if no port proves itself.
func (c *AntigravityClient) probePortResult(ctx context.Context, port int, protocol, csrfToken string) (conn, timedOut *AntigravityConnection) {
	baseURL := fmt.Sprintf("%s://127.0.0.1:%d", protocol, port)
	candidate := &AntigravityConnection{
		BaseURL:   baseURL,
		CSRFToken: csrfToken,
		Port:      port,
		Protocol:  protocol,
	}
	fallbacksAllTimedOut := true

	for i, route := range antigravityProbeRoutes {
		status, connectCode, err := c.probeRoute(ctx, baseURL+route.path, route.body, csrfToken, route.timeout)
		if err != nil {
			if i > 0 && ctx.Err() == nil && isTimeoutError(err) {
				continue
			}
			return nil, nil
		}
		if i > 0 {
			fallbacksAllTimedOut = false
		}
		switch status {
		case http.StatusOK, http.StatusUnauthorized:
			return candidate, nil
		case http.StatusNotFound:
			continue
		}
		// A Connect "unimplemented" answer means this RPC is missing on an
		// otherwise working server, the same as a 404, so try the next route.
		if connectCode == "unimplemented" {
			continue
		}
		// The fallback routes are real RPCs, so a signed-out or picky
		// language server can answer them with a Connect error (403
		// permission_denied, 400 failed_precondition, 503 unavailable). That
		// answer still proves the Connect API is there. Another server's
		// error page has no Connect code and rules the port out.
		if i > 0 && connectProvesLanguageServer(connectCode) {
			return candidate, nil
		}
		// Another Connect error (invalid_argument, internal) shows a Connect
		// server, but not that it is the language server, so try the next
		// route rather than take or rule out the port.
		if i > 0 && connectCode != "" {
			continue
		}
		return nil, nil
	}

	// Every route was missing or slow. Only a port that reached the fallback
	// RPCs and saw nothing but timeouts there is worth keeping.
	if fallbacksAllTimedOut && len(antigravityProbeRoutes) > 1 {
		return nil, candidate
	}
	return nil, nil
}

// connectProvesLanguageServer reports whether a fallback route's Connect error
// shows the language server is there but refused this call: the method exists
// and the caller is signed out, not allowed, or early.
func connectProvesLanguageServer(code string) bool {
	switch code {
	case "unauthenticated", "permission_denied", "failed_precondition", "unavailable", "resource_exhausted":
		return true
	}
	return false
}

// isTimeoutError reports whether err is a request timeout rather than a
// refused, reset or otherwise failed connection.
func isTimeoutError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// probeRoute posts one Connect RPC probe and returns the HTTP status and, for a non-200
// JSON answer, the Connect error code in its body ("" when there is none).
func (c *AntigravityClient) probeRoute(ctx context.Context, endpoint, body, csrfToken string, timeout time.Duration) (int, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if csrfToken != "" {
		req.Header.Set("X-Codeium-Csrf-Token", csrfToken)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	// A Connect error body is small; read at most 4KB of any answer, then
	// close.
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	code := ""
	if resp.StatusCode != http.StatusOK && strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		var connectErr struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(head, &connectErr) == nil && isConnectErrorCode(connectErr.Code) {
			code = connectErr.Code
		}
	}
	return resp.StatusCode, code, nil
}

// isConnectErrorCode reports whether code is one of the Connect protocol's
// error codes.
func isConnectErrorCode(code string) bool {
	switch code {
	case "canceled", "unknown", "invalid_argument", "deadline_exceeded", "not_found",
		"already_exists", "permission_denied", "resource_exhausted", "failed_precondition",
		"aborted", "out_of_range", "unimplemented", "internal", "unavailable",
		"data_loss", "unauthenticated":
		return true
	}
	return false
}

// Helper functions

func extractArgument(commandLine, argName string) string {
	// Try --arg=value format
	eqPattern := regexp.MustCompile(argName + `=([^\s"']+|"[^"]*"|'[^']*')`)
	if match := eqPattern.FindStringSubmatch(commandLine); len(match) > 1 {
		return strings.Trim(match[1], `"'`)
	}

	// Try --arg value format
	spacePattern := regexp.MustCompile(argName + `\s+([^\s"']+|"[^"]*"|'[^']*')`)
	if match := spacePattern.FindStringSubmatch(commandLine); len(match) > 1 {
		return strings.Trim(match[1], `"'`)
	}

	return ""
}

func extractPortArgument(commandLine, argName string) int {
	portStr := extractArgument(commandLine, argName)
	if portStr == "" {
		return 0
	}
	port, _ := strconv.Atoi(portStr)
	return port
}

func scoreWindowsCandidate(info *AntigravityProcessInfo) int {
	lower := strings.ToLower(info.CommandLine)
	score := 0

	if strings.Contains(lower, "antigravity") {
		score++
	}
	if strings.Contains(lower, "lsp") {
		score += 5
	}
	if info.ExtensionServerPort > 0 {
		score += 10
	}
	if info.CSRFToken != "" {
		score += 20
	}
	if strings.Contains(lower, "language_server") ||
		strings.Contains(lower, "language-server") ||
		strings.Contains(lower, "exa.language_server_pb") {
		score += 50
	}

	return score
}

// isAntigravityProbeProcess reports whether a candidate command line is one of
// onWatch's own discovery queries rather than Antigravity. The CIM and WMIC
// filters carry the literal "antigravity" (and "language_server") in their own
// command lines, so the querying powershell.exe or wmic.exe - or a concurrent
// probe from another onWatch instance - otherwise matches itself. Left in, it
// outscores nothing-found, which masks "not running" as a port failure and
// skips the fallbacks; with an equally scored real server it can win outright.
func isAntigravityProbeProcess(commandLine string) bool {
	lower := strings.ToLower(commandLine)
	return strings.Contains(lower, "win32_process") ||
		(strings.Contains(lower, "wmic") && strings.Contains(lower, "process where"))
}

func parsePortsFromLsof(output string) []int {
	var ports []int
	portPattern := regexp.MustCompile(`:(\d+)\s+\(LISTEN\)`)

	for _, line := range strings.Split(output, "\n") {
		if match := portPattern.FindStringSubmatch(line); len(match) > 1 {
			if port, err := strconv.Atoi(match[1]); err == nil {
				ports = append(ports, port)
			}
		}
	}

	return ports
}

func parsePortsFromSS(output string, pid int) []int {
	var ports []int
	pidPattern := fmt.Sprintf("pid=%d,", pid)
	portPattern := regexp.MustCompile(`:(\d+)\s`)

	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, pidPattern) {
			continue
		}
		if match := portPattern.FindStringSubmatch(line); len(match) > 1 {
			if port, err := strconv.Atoi(match[1]); err == nil {
				ports = append(ports, port)
			}
		}
	}

	return ports
}

func parsePortsFromNetstat(output string, pid int) []int {
	var ports []int
	pidPattern := fmt.Sprintf("%d/", pid)
	portPattern := regexp.MustCompile(`:(\d+)\s`)

	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, pidPattern) {
			continue
		}
		if match := portPattern.FindStringSubmatch(line); len(match) > 1 {
			if port, err := strconv.Atoi(match[1]); err == nil {
				ports = append(ports, port)
			}
		}
	}

	return ports
}

// parsePortsFromWindowsNetstat reads `netstat -ano` TCP rows:
// Proto, Local Address, Foreign Address, State, PID. Rows whose state is
// LISTENING are preferred. The State column is localized (e.g. "ABHÖREN" on
// German Windows) and printed in the OEM code page, so when no row for the PID
// says LISTENING, a listener is recognized by its unconnected foreign address
// (port 0, as in 0.0.0.0:0 or [::]:0) instead. Bound-but-not-listening sockets
// also show port 0 there, so rows in a known English non-listening state
// (BOUND, CLOSED, ...) are skipped by that fallback.
func parsePortsFromWindowsNetstat(output string, pid int) []int {
	var listening, fallback []int
	portPattern := regexp.MustCompile(`:(\d+)$`)

	for _, line := range strings.Split(output, "\n") {
		parts := strings.Fields(line)
		if len(parts) < 5 || !strings.EqualFold(parts[0], "TCP") {
			continue
		}

		linePID, err := strconv.Atoi(parts[len(parts)-1])
		if err != nil || linePID != pid {
			continue
		}

		match := portPattern.FindStringSubmatch(parts[1])
		if len(match) < 2 {
			continue
		}
		port, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}

		state := strings.ToUpper(strings.Join(parts[3:len(parts)-1], " "))
		switch {
		case state == "LISTENING":
			listening = append(listening, port)
		case strings.HasSuffix(parts[2], ":0") && !windowsNetstatNonListeningStates[state]:
			fallback = append(fallback, port)
		}
	}

	if len(listening) > 0 {
		return listening
	}
	return fallback
}

// windowsNetstatNonListeningStates are the English netstat TCP states other
// than LISTENING. The foreign-port-0 fallback skips them.
var windowsNetstatNonListeningStates = map[string]bool{
	"BOUND":        true,
	"CLOSED":       true,
	"CLOSE_WAIT":   true,
	"CLOSING":      true,
	"DELETE_TCB":   true,
	"ESTABLISHED":  true,
	"FIN_WAIT_1":   true,
	"FIN_WAIT_2":   true,
	"LAST_ACK":     true,
	"SYN_RECEIVED": true,
	"SYN_SENT":     true,
	"TIME_WAIT":    true,
}
