package antigravity

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	lsServicePath           = "/exa.language_server_pb.LanguageServerService/"
	maxUnaryResponseBytes   = 256 << 20 // 256 MiB for long trajectories
	maxConnectEnvelopeBytes = 128 << 20 // 128 MiB
)

// Client is a ConnectRPC JSON client targeting a local Antigravity language_server.
type Client struct {
	baseURL      string
	csrfToken    string
	unaryClient  *http.Client
	streamClient *http.Client
}

// NewClient creates a ConnectRPC client bound to baseURL (e.g. "http://127.0.0.1:43123" or "https://127.0.0.1:43123").
func NewClient(baseURL, csrfToken string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	unaryTransport := &http.Transport{
		Proxy: nil, // always direct to localhost
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // loopback self-signed cert only
		},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	streamTransport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true,
		},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	}
	return &Client{
		baseURL:      baseURL,
		csrfToken:    strings.TrimSpace(csrfToken),
		unaryClient:  &http.Client{Transport: unaryTransport},
		streamClient: &http.Client{Transport: streamTransport},
	}
}

// BaseURL returns the configured loopback URL (never includes credentials).
func (c *Client) BaseURL() string {
	if c == nil {
		return ""
	}
	return c.baseURL
}

// CloseIdleConnections releases idle HTTP connections.
func (c *Client) CloseIdleConnections() {
	if c == nil {
		return
	}
	if c.unaryClient != nil {
		c.unaryClient.CloseIdleConnections()
	}
	if c.streamClient != nil {
		c.streamClient.CloseIdleConnections()
	}
}

// RPCError represents a non-200 ConnectRPC response.
type RPCError struct {
	Method     string
	StatusCode int
	Code       string
	Message    string
	Body       string
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	detail := strings.TrimSpace(e.Message)
	if detail == "" {
		detail = strings.TrimSpace(e.Body)
	}
	if e.Code != "" && detail != "" {
		return fmt.Sprintf("antigravity rpc %s (%s): %s", e.Method, e.Code, detail)
	}
	if detail != "" {
		return fmt.Sprintf("antigravity rpc %s (http %d): %s", e.Method, e.StatusCode, detail)
	}
	return fmt.Sprintf("antigravity rpc %s returned http %d", e.Method, e.StatusCode)
}

func (e *RPCError) IsNotFound() bool {
	if e == nil {
		return false
	}
	if e.StatusCode == http.StatusNotFound || strings.EqualFold(e.Code, "not_found") {
		return true
	}
	lower := strings.ToLower(e.Message + " " + e.Body)
	return strings.Contains(lower, "not found") || strings.Contains(lower, "could not find")
}

func (e *RPCError) IsUnimplemented() bool {
	if e == nil {
		return false
	}
	if e.StatusCode == http.StatusNotImplemented || e.StatusCode == http.StatusNotFound || strings.EqualFold(e.Code, "unimplemented") {
		return true
	}
	lower := strings.ToLower(e.Message + " " + e.Body)
	return strings.Contains(lower, "unimplemented")
}

// doUnary executes a ConnectRPC unary POST request and returns the open HTTP
// response along with a decompressed body reader and cleanup function.
// Non-200 responses are translated into *RPCError with a bounded body snippet.
func (c *Client) doUnary(ctx context.Context, method string, reqBody any) (*http.Response, io.Reader, func(), error) {
	if c == nil || c.baseURL == "" {
		return nil, nil, nil, errors.New("antigravity client not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var payload []byte
	var err error
	if reqBody == nil {
		payload = []byte("{}")
	} else if raw, ok := reqBody.(json.RawMessage); ok {
		payload = raw
		if len(bytes.TrimSpace(payload)) == 0 {
			payload = []byte("{}")
		}
	} else {
		payload, err = json.Marshal(reqBody)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("marshal %s request: %w", method, err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+lsServicePath+method, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if c.csrfToken != "" {
		req.Header.Set("x-codeium-csrf-token", c.csrfToken)
	}

	resp, err := c.unaryClient.Do(req)
	if err != nil {
		return nil, nil, nil, err
	}

	var reader io.Reader = resp.Body
	var gz *gzip.Reader
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		var gzErr error
		gz, gzErr = gzip.NewReader(resp.Body)
		if gzErr != nil {
			_ = resp.Body.Close()
			return nil, nil, nil, fmt.Errorf("decompress %s response: %w", method, gzErr)
		}
		reader = gz
	}
	cleanup := func() {
		if gz != nil {
			_ = gz.Close()
		}
		_ = resp.Body.Close()
	}

	if resp.StatusCode != http.StatusOK {
		const maxErrorBodyBytes = 64 << 10
		body, readErr := io.ReadAll(io.LimitReader(reader, maxErrorBodyBytes))
		cleanup()
		if readErr != nil {
			return nil, nil, nil, fmt.Errorf("read %s error response: %w", method, readErr)
		}
		var cerr struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &cerr)
		trimmed := strings.TrimSpace(string(body))
		if len(trimmed) > 512 {
			trimmed = trimmed[:512] + "..."
		}
		return nil, nil, nil, &RPCError{
			Method:     method,
			StatusCode: resp.StatusCode,
			Code:       strings.TrimSpace(cerr.Code),
			Message:    strings.TrimSpace(cerr.Message),
			Body:       trimmed,
		}
	}
	return resp, reader, cleanup, nil
}

// CallUnaryRaw invokes a ConnectRPC unary method and returns raw JSON bytes.
func (c *Client) CallUnaryRaw(ctx context.Context, method string, reqBody any) ([]byte, error) {
	_, reader, cleanup, err := c.doUnary(ctx, method, reqBody)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	body, err := io.ReadAll(io.LimitReader(reader, maxUnaryResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", method, err)
	}
	if len(body) > maxUnaryResponseBytes {
		return nil, fmt.Errorf("%s response exceeded %d bytes", method, maxUnaryResponseBytes)
	}
	return body, nil
}

// CallUnary invokes a ConnectRPC unary method and streams the JSON response
// directly into out (avoiding an intermediate full-body buffer for large
// trajectories).
func (c *Client) CallUnary(ctx context.Context, method string, reqBody any, out any) error {
	_, reader, cleanup, err := c.doUnary(ctx, method, reqBody)
	if err != nil {
		return err
	}
	defer cleanup()

	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(reader, 64<<10))
		return nil
	}
	limited := &io.LimitedReader{R: reader, N: maxUnaryResponseBytes + 1}
	dec := json.NewDecoder(limited)
	if err := dec.Decode(out); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		if limited.N <= 0 {
			return fmt.Errorf("%s response exceeded %d bytes", method, maxUnaryResponseBytes)
		}
		return fmt.Errorf("decode %s response: %w", method, err)
	}
	if limited.N <= 0 {
		return fmt.Errorf("%s response exceeded %d bytes", method, maxUnaryResponseBytes)
	}
	return nil
}

// OpenConnectStream opens a Connect server-streaming RPC using the 5-byte envelope wire format.
func (c *Client) OpenConnectStream(ctx context.Context, method string, reqBody any) (*http.Response, error) {
	if c == nil || c.baseURL == "" {
		return nil, errors.New("antigravity client not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	jsonBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal %s stream request: %w", method, err)
	}
	var frame bytes.Buffer
	var hdr [5]byte
	hdr[0] = 0
	binary.BigEndian.PutUint32(hdr[1:5], uint32(len(jsonBytes)))
	frame.Write(hdr[:])
	frame.Write(jsonBytes)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+lsServicePath+method, bytes.NewReader(frame.Bytes()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/connect+json")
	req.Header.Set("Connect-Protocol-Version", "1")
	if c.csrfToken != "" {
		req.Header.Set("x-codeium-csrf-token", c.csrfToken)
	}

	resp, err := c.streamClient.Do(req)
	if err != nil {
		return nil, err
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(ct, "application/connect") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, &RPCError{
			Method:     method,
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}
	return resp, nil
}

// readConnectEnvelope reads a single Connect framing envelope from r.
// Returns (flag, payload, err). flag&0x02 indicates end-of-stream trailer JSON.
func readConnectEnvelope(r io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}
	flag := header[0]
	length := binary.BigEndian.Uint32(header[1:5])
	if length > maxConnectEnvelopeBytes {
		return 0, nil, fmt.Errorf("connect envelope too large: %d bytes", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, err
	}
	if flag&0x01 != 0 && len(body) > 0 {
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return 0, nil, fmt.Errorf("decompress connect envelope: %w", err)
		}
		decompressed, err := io.ReadAll(io.LimitReader(gz, maxConnectEnvelopeBytes))
		_ = gz.Close()
		if err != nil {
			return 0, nil, fmt.Errorf("read decompressed connect envelope: %w", err)
		}
		body = decompressed
		flag &^= 0x01
	}
	return flag, body, nil
}

func (c *Client) GetStatus(ctx context.Context) error {
	return c.CallUnary(ctx, "GetStatus", nil, nil)
}

// GetAuthStatus reports whether the language server finished its own OAuth setup.
func (c *Client) GetAuthStatus(ctx context.Context) (bool, error) {
	var resp struct {
		AuthResult *struct {
			HasValidAuth bool `json:"hasValidAuth"`
		} `json:"authResult"`
		HasValidAuth bool `json:"hasValidAuth"`
	}
	if err := c.CallUnary(ctx, "GetAuthStatus", nil, &resp); err != nil {
		var rpcErr *RPCError
		if errors.As(err, &rpcErr) && strings.EqualFold(rpcErr.Code, "unauthenticated") {
			return false, nil
		}
		return false, err
	}
	if resp.AuthResult != nil {
		return resp.AuthResult.HasValidAuth, nil
	}
	return resp.HasValidAuth, nil
}

func (c *Client) StartCascade(ctx context.Context, workspacePath, requestedModelEnum string) (string, error) {
	payload := map[string]any{}
	if uri := PathToFileURI(workspacePath); uri != "" {
		payload["source"] = "CORTEX_TRAJECTORY_SOURCE_INTERACTIVE_CASCADE"
		payload["workspaceUris"] = []string{uri}
	} else {
		payload["source"] = "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT"
		payload["workspaceUris"] = []string{}
	}
	if strings.TrimSpace(requestedModelEnum) != "" {
		payload["requestedModel"] = strings.TrimSpace(requestedModelEnum)
	}
	var resp struct {
		CascadeID string `json:"cascadeId"`
	}
	if err := c.CallUnary(ctx, "StartCascade", payload, &resp); err != nil {
		return "", err
	}
	cid := strings.TrimSpace(resp.CascadeID)
	if cid == "" {
		return "", errors.New("StartCascade returned empty cascadeId")
	}
	return cid, nil
}

// StartSideQuestionCascade creates a native Antigravity /btw side-question cascade
// via StartCascade with trajectoryType=CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION.
// When forkAtStepIndex is non-nil (and >= 0), it branches from that historical
// step boundary via baseTrajectoryIdentifier.forkFrom; otherwise it attaches to
// the parent conversation's current tip via baseTrajectoryIdentifier.cascadeId.
func (c *Client) StartSideQuestionCascade(ctx context.Context, parentCascadeID string, forkAtStepIndex *int) (string, error) {
	parentID := strings.TrimSpace(parentCascadeID)
	payload := map[string]any{
		"source":         "CORTEX_TRAJECTORY_SOURCE_CASCADE_CLIENT",
		"trajectoryType": "CORTEX_TRAJECTORY_TYPE_SIDE_QUESTION",
	}
	if parentID != "" {
		if forkAtStepIndex != nil && *forkAtStepIndex >= 0 {
			payload["baseTrajectoryIdentifier"] = map[string]any{
				"forkFrom": map[string]any{
					"cascadeId":     parentID,
					"stepIndex":     *forkAtStepIndex,
					"referenceType": "CORTEX_TRAJECTORY_REFERENCE_TYPE_FORK",
				},
			}
		} else {
			payload["baseTrajectoryIdentifier"] = map[string]any{
				"cascadeId": parentID,
			}
		}
	}
	var resp struct {
		CascadeID string `json:"cascadeId"`
	}
	if err := c.CallUnary(ctx, "StartCascade", payload, &resp); err != nil {
		return "", err
	}
	cid := strings.TrimSpace(resp.CascadeID)
	if cid == "" {
		return "", errors.New("StartCascade (side question) returned empty cascadeId")
	}
	return cid, nil
}

func (c *Client) LoadTrajectory(ctx context.Context, cascadeID string) error {
	return c.CallUnary(ctx, "LoadTrajectory", map[string]any{
		"cascadeId": strings.TrimSpace(cascadeID),
	}, nil)
}

const (
	DeliveryStrategyUnspecified    = 0
	DeliveryStrategyNextInvocation = 1
	DeliveryStrategyWhenIdle       = 2
)

func (c *Client) SendUserCascadeMessage(ctx context.Context, cascadeID string, items []map[string]any, cascadeConfig map[string]any) error {
	return c.SendUserCascadeMessageWithDeliveryStrategy(ctx, cascadeID, items, cascadeConfig, DeliveryStrategyUnspecified)
}

func (c *Client) SendUserCascadeMessageWithDeliveryStrategy(ctx context.Context, cascadeID string, items []map[string]any, cascadeConfig map[string]any, deliveryStrategy int) error {
	payload := map[string]any{
		"cascadeId": strings.TrimSpace(cascadeID),
		"items":     items,
	}
	if len(cascadeConfig) > 0 {
		payload["cascadeConfig"] = cascadeConfig
	}
	if deliveryStrategy > DeliveryStrategyUnspecified {
		payload["deliveryStrategy"] = deliveryStrategy
	}
	return c.CallUnary(ctx, "SendUserCascadeMessage", payload, nil)
}

func (c *Client) CancelCascadeInvocation(ctx context.Context, cascadeID string, killBackgroundTasks bool) error {
	return c.CallUnary(ctx, "CancelCascadeInvocation", map[string]any{
		"cascadeId":           strings.TrimSpace(cascadeID),
		"killBackgroundTasks": killBackgroundTasks,
	}, nil)
}

func (c *Client) ForceStopCascadeTree(ctx context.Context, conversationID string) error {
	return c.CallUnary(ctx, "ForceStopCascadeTree", map[string]any{
		"conversationId": strings.TrimSpace(conversationID),
	}, nil)
}

func (c *Client) UpdateConversationAnnotations(ctx context.Context, cascadeID string, annotations map[string]any) error {
	return c.CallUnary(ctx, "UpdateConversationAnnotations", map[string]any{
		"cascadeId":        strings.TrimSpace(cascadeID),
		"mergeAnnotations": true,
		"annotations":      annotations,
	}, nil)
}

func (c *Client) HandleCascadeUserInteraction(ctx context.Context, cascadeID string, interaction map[string]any) error {
	return c.CallUnary(ctx, "HandleCascadeUserInteraction", map[string]any{
		"cascadeId":   strings.TrimSpace(cascadeID),
		"interaction": interaction,
	}, nil)
}

func (c *Client) GetCascadeTrajectory(ctx context.Context, cascadeID string) (*UpstreamTrajectoryResp, error) {
	var resp UpstreamTrajectoryResp
	if err := c.CallUnary(ctx, "GetCascadeTrajectory", map[string]any{
		"cascadeId": strings.TrimSpace(cascadeID),
	}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) GetCascadeTrajectorySteps(ctx context.Context, cascadeID string, stepOffset int) ([]TrajectoryStep, error) {
	payload := map[string]any{
		"cascadeId":  strings.TrimSpace(cascadeID),
		"stepOffset": stepOffset,
	}
	var resp struct {
		Steps []TrajectoryStep `json:"steps"`
	}
	if err := c.CallUnary(ctx, "GetCascadeTrajectorySteps", payload, &resp); err != nil {
		return nil, err
	}
	return resp.Steps, nil
}

func (c *Client) GetAllCascadeTrajectories(ctx context.Context) (map[string]CascadeTrajectorySummary, error) {
	var resp struct {
		TrajectorySummaries map[string]CascadeTrajectorySummary `json:"trajectorySummaries"`
	}
	if err := c.CallUnary(ctx, "GetAllCascadeTrajectories", nil, &resp); err != nil {
		return nil, err
	}
	return resp.TrajectorySummaries, nil
}

// GetCascadeTrajectoryStatus reads the lightweight summary status for a single
// cascade so active turn polling can avoid downloading the full trajectory JSON
// when the cascade status has not changed.
func (c *Client) GetCascadeTrajectoryStatus(ctx context.Context, cascadeID string) (string, bool, error) {
	summaries, err := c.GetAllCascadeTrajectories(ctx)
	if err != nil {
		return "", false, err
	}
	summary, ok := summaries[strings.TrimSpace(cascadeID)]
	if !ok {
		return "", false, nil
	}
	return strings.TrimSpace(summary.Status), true, nil
}

// ListBackgroundTasks returns currently active background tasks reported by the local language_server.
func (c *Client) ListBackgroundTasks(ctx context.Context) ([]UpstreamBackgroundTask, error) {
	var resp UpstreamListBackgroundTasksResp
	if err := c.CallUnary(ctx, "ListBackgroundTasks", nil, &resp); err != nil {
		return nil, err
	}
	return resp.Normalized(), nil
}

// GetCascadeTrajectoryGeneratorMetadata fetches incremental per-call model usage metadata starting at offset.
func (c *Client) GetCascadeTrajectoryGeneratorMetadata(ctx context.Context, cascadeID string, offset int) ([]UpstreamGeneratorMetadata, error) {
	if offset < 0 {
		offset = 0
	}
	payload := map[string]any{
		"cascadeId":               strings.TrimSpace(cascadeID),
		"generatorMetadataOffset": offset,
		"includeMessages":         false,
	}
	var resp struct {
		GeneratorMetadata []UpstreamGeneratorMetadata `json:"generatorMetadata"`
	}
	if err := c.CallUnary(ctx, "GetCascadeTrajectoryGeneratorMetadata", payload, &resp); err != nil {
		return nil, err
	}
	return resp.GeneratorMetadata, nil
}

func (c *Client) ForkConversation(ctx context.Context, sourceCascadeID string, forkAtStepIndex int) (string, error) {
	payload := map[string]any{
		"sourceCascadeId":     strings.TrimSpace(sourceCascadeID),
		"forkAtStepIndex":     forkAtStepIndex,
		"targetForkWorkspace": "FORK_TARGET_CURRENT_WORKSPACE",
	}
	var resp struct {
		NewCascadeID string `json:"newCascadeId"`
		CascadeID    string `json:"cascadeId"`
		CascadeID2   string `json:"cascade_id"`
	}
	if err := c.CallUnary(ctx, "ForkConversation", payload, &resp); err != nil {
		return "", err
	}
	cid := firstNonEmpty(resp.NewCascadeID, resp.CascadeID, resp.CascadeID2)
	if cid == "" {
		return "", errors.New("ForkConversation returned empty cascadeId")
	}
	return cid, nil
}

func (c *Client) StreamAgentStateUpdates(ctx context.Context, cascadeID, subscriberID string) (*http.Response, error) {
	reqPayload := map[string]any{
		"conversationId":                      strings.TrimSpace(cascadeID),
		"subscriberId":                        subscriberID,
		"initialStepsPageBounds":              map[string]int{"startIndex": 0, "endIndexExclusive": 0},
		"initialGeneratorMetadatasPageBounds": map[string]int{"startIndex": 0, "endIndexExclusive": 0},
		"initialExecutorMetadatasPageBounds":  map[string]int{"startIndex": 0, "endIndexExclusive": 0},
	}
	return c.OpenConnectStream(ctx, "StreamAgentStateUpdates", reqPayload)
}

// PathToFileURI converts a local filesystem path into a canonical file:// URI.
func PathToFileURI(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		return trimmed
	}
	if abs, err := filepath.Abs(trimmed); err == nil && abs != "" {
		trimmed = abs
	}
	slashed := filepath.ToSlash(trimmed)
	if runtime.GOOS == "windows" || (len(slashed) >= 2 && slashed[1] == ':' && ((slashed[0] >= 'a' && slashed[0] <= 'z') || (slashed[0] >= 'A' && slashed[0] <= 'Z'))) {
		if !strings.HasPrefix(slashed, "/") {
			slashed = "/" + slashed
		}
	}
	u := &url.URL{Scheme: "file", Path: slashed}
	return u.String()
}

// FileURIToPath converts a file:// URI back into a local filesystem path.
func FileURIToPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		return filepath.Clean(trimmed)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return strings.TrimPrefix(trimmed, "file://")
	}
	p := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		p = "//" + u.Host + p
	}
	if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	return filepath.Clean(filepath.FromSlash(p))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
