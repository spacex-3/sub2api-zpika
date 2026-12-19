package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

const qualityProbeTimeout = 120 * time.Second
const qualityProbeMaxOutput = 256 << 10

var qualityProbeModel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)

type QualityProbeInput struct {
	ModelID         string `json:"model_id"`
	Prompt          string `json:"prompt"`
	ReasoningEffort string `json:"reasoning_effort"`
}

func (p QualityProbeInput) Validate() error {
	if !qualityProbeModel.MatchString(p.ModelID) {
		return errors.New("invalid model_id")
	}
	if strings.TrimSpace(p.Prompt) == "" || len(p.Prompt) > 16<<10 || !utf8.ValidString(p.Prompt) {
		return errors.New("prompt must contain 1–16384 UTF-8 bytes")
	}
	switch p.ReasoningEffort {
	case "low", "medium", "high", "xhigh":
	default:
		return errors.New("reasoning_effort must be low, medium, high or xhigh")
	}
	return nil
}

type QualityProbeUsage struct {
	InputTokens  *int64 `json:"input_tokens"`
	OutputTokens *int64 `json:"output_tokens"`
	TotalTokens  *int64 `json:"total_tokens"`
}
type QualityProbeEvent struct {
	Type           string             `json:"type"`
	AccountID      int64              `json:"account_id"`
	RequestedModel string             `json:"requested_model"`
	MappedModel    string             `json:"mapped_model"`
	Text           string             `json:"text,omitempty"`
	Status         string             `json:"status,omitempty"`
	Category       string             `json:"category,omitempty"`
	UpstreamStatus int                `json:"upstream_status,omitempty"`
	Complete       bool               `json:"complete"`
	ElapsedMS      int64              `json:"elapsed_ms"`
	Usage          *QualityProbeUsage `json:"usage"`
}

// QualityProbe deliberately does not invoke the connectivity test logger,
// success recovery, quota reconciliation, or any group/scheduling mutation.
func (s *AccountTestService) QualityProbe(c *gin.Context, id int64, input QualityProbeInput, concurrency *ConcurrencyService) {
	if err := input.Validate(); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	account, err := s.accountRepo.GetByID(c.Request.Context(), id)
	if err != nil || account == nil {
		response.NotFound(c, "Account not found")
		return
	}
	if err := scopedAccountAccess(c.Request.Context(), s.accountRepo, account, "accounts.quality-probe", false); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	// Fail closed for special connection and credential types. No parent lookup,
	// plugin transport, alternative account selection, or automatic failover.
	if !account.IsOpenAI() || account.Type != AccountTypeOAuth || account.IsShadow() || account.IsOpenAIAgentIdentity() || account.IsOpenAIPersonalAccessToken() || account.IsSyntheticUITest() || s.pluginManager.ShouldRouteOpenAIOAuth(account) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "unsupported_account", "message": "Only ordinary OpenAI OAuth accounts support quality probes"})
		return
	}
	mapped := normalizeOpenAIModelForUpstream(account, account.GetMappedModel(input.ModelID))
	if !account.IsModelSupported(input.ModelID) || !qualityProbeModel.MatchString(mapped) || isOpenAIImageModel(mapped) {
		response.BadRequest(c, "Unsupported probe model")
		return
	}
	if !account.IsSchedulable() {
		c.JSON(http.StatusConflict, gin.H{"code": "busy", "status": "skipped"})
		return
	}
	timeout := qualityProbeTimeout
	if s.cfg != nil && s.cfg.Gateway.ConcurrencySlotTTLMinutes > 0 {
		// The ordinary slot implementation has no renewal. Always finish before
		// its configured expiry, including installations with a one-minute TTL.
		slotBound := time.Duration(s.cfg.Gateway.ConcurrencySlotTTLMinutes)*time.Minute - 15*time.Second
		if slotBound < timeout {
			timeout = slotBound
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), timeout)
	defer cancel()
	slot, err := concurrency.acquireQualityProbe(ctx, id, account.Concurrency, timeout)
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "concurrency_unavailable"})
		return
	}
	if !slot.Acquired {
		c.JSON(http.StatusConflict, gin.H{"code": "busy", "status": "skipped"})
		return
	}
	defer slot.ReleaseFunc()
	c.Request = c.Request.WithContext(ctx)
	s.runQualityProbe(c, account, input, mapped)
}

func (s *AccountTestService) runQualityProbe(c *gin.Context, account *Account, input QualityProbeInput, mapped string) {
	start := time.Now()
	base := QualityProbeEvent{AccountID: account.ID, RequestedModel: input.ModelID, MappedModel: mapped}
	emit := func(event QualityProbeEvent) bool {
		event.AccountID = base.AccountID
		event.RequestedModel = base.RequestedModel
		event.MappedModel = base.MappedModel
		event.ElapsedMS = time.Since(start).Milliseconds()
		// Bound writes as well as upstream reads so a stalled client cannot
		// hold reservations beyond the deadline.
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(5 * time.Second))
		data, _ := json.Marshal(event)
		if _, err := c.Writer.Write(append(append([]byte("data: "), data...), '\n', '\n')); err != nil {
			return false
		}
		c.Writer.Flush()
		return true
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	c.Writer.Flush()
	fail := func(category string, status int) {
		emit(QualityProbeEvent{Type: "probe_complete", Status: "failed", Category: category, UpstreamStatus: status})
	}
	if !emit(QualityProbeEvent{Type: "probe_start", Status: "running"}) {
		return
	}
	ctx := c.Request.Context()
	// Disabling refresh also makes quality probes safe for isolated snapshots:
	// never rotate the original installation's shared OAuth credentials.
	token := ""
	var err error
	if s.cfg != nil && !s.cfg.TokenRefresh.Enabled {
		expires := account.GetCredentialAsTime("expires_at")
		if expires == nil || time.Until(*expires) <= qualityProbeTimeout+time.Minute {
			fail("credential_expired", 0)
			return
		}
		token = account.GetOpenAIAccessToken()
	} else {
		if s.openaiGatewayService == nil || s.openaiGatewayService.openAITokenProvider == nil {
			fail("token_provider_unavailable", 0)
			return
		}
		token, err = s.openaiGatewayService.openAITokenProvider.GetAccessToken(ctx, account)
	}
	if err != nil || token == "" {
		fail("credential_unavailable", 0)
		return
	}
	payload := createOpenAITestPayload(mapped, true)
	payload["input"] = []map[string]any{{"role": "user", "content": []map[string]any{{"type": "input_text", "text": input.Prompt}}}}
	payload["reasoning"] = map[string]any{"effort": input.ReasoningEffort}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI), http.MethodPost, chatgptCodexAPIURL, bytes.NewReader(body))
	if err != nil {
		fail("request_invalid", 0)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	req.Header.Set("Authorization", "Bearer "+token)
	identity := resolveCodexOutboundIdentity("")
	req.Header.Set("Originator", identity.originator)
	req.Header.Set("User-Agent", identity.userAgent)
	setOpenAIChatGPTAccountHeaders(req.Header, account)
	enforceCodexIdentityHeadersWithUA(req.Header, account.GetOpenAIUserAgent())
	account.ApplyHeaderOverrides(ctx, req.Header)
	// Preserve the selected account's auth even if an override attempts to
	// replace it. Account administrators can still configure identity headers.
	req.Header.Set("Authorization", "Bearer "+token)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	// Directly reuse the existing HTTP/TLS transport; plugins are intentionally
	// excluded until their account identity and completion contracts are tested.
	upstream, err := s.httpUpstream.DoWithTLS(req, proxy, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
	if err != nil {
		fail(qualityProbeContextCategory(ctx, "transport_error"), 0)
		return
	}
	defer func() { _ = upstream.Body.Close() }()
	if upstream.StatusCode != http.StatusOK {
		category := "upstream_error"
		switch upstream.StatusCode {
		case 401:
			category = "upstream_auth"
		case 429:
			category = "upstream_rate_limit"
		}
		// Retain only the status as evidence, never upstream bodies or URLs.
		if upstream.StatusCode == 401 {
			_ = s.accountRepo.SetError(ctx, account.ID, "Authentication failed (401) during quality probe")
		}
		fail(category, upstream.StatusCode)
		return
	}
	result := readQualityProbeStream(ctx, upstream.Body, func(text string) bool { return emit(QualityProbeEvent{Type: "content", Text: text}) })
	result.UpstreamStatus = upstream.StatusCode
	emit(result)
}
func qualityProbeContextCategory(ctx context.Context, fallback string) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timeout"
	}
	if ctx.Err() != nil {
		return "cancelled"
	}
	return fallback
}

// readQualityProbeStream accepts a complete SSE frame only. EOF, [DONE] alone,
// and a completed event with no response.status cannot certify completeness.
func readQualityProbeStream(ctx context.Context, reader io.Reader, emit func(string) bool) QualityProbeEvent {
	result := QualityProbeEvent{Type: "probe_complete", Status: "failed", Category: "missing_completion"}
	scanner := bufio.NewScanner(io.LimitReader(reader, 2<<20))
	scanner.Buffer(make([]byte, 4096), 512<<10)
	var data strings.Builder
	outputBytes := 0
	for scanner.Scan() {
		if ctx.Err() != nil {
			result.Category = qualityProbeContextCategory(ctx, "cancelled")
			return result
		}
		line := scanner.Text()
		if line != "" {
			if strings.HasPrefix(line, "data:") {
				if data.Len() > 0 {
					_ = data.WriteByte('\n')
				}
				_, _ = data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
			if data.Len() > 512<<10 {
				result.Category = "stream_limit"
				return result
			}
			continue
		}
		if data.Len() == 0 {
			continue
		}
		raw := data.String()
		data.Reset()
		if raw == "[DONE]" {
			return result
		}
		var event struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Response *struct {
				Status            string             `json:"status"`
				Usage             *QualityProbeUsage `json:"usage"`
				IncompleteDetails json.RawMessage    `json:"incomplete_details"`
				Error             json.RawMessage    `json:"error"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(raw), &event) != nil {
			result.Category = "invalid_stream"
			return result
		}
		switch event.Type {
		case "response.output_text.delta", "response.refusal.delta":
			outputBytes += len(event.Delta)
			if outputBytes > qualityProbeMaxOutput {
				result.Category = "output_limit"
				return result
			}
			if !emit(event.Delta) {
				result.Category = "cancelled"
				return result
			}
		case "response.completed":
			if event.Response == nil || event.Response.Status != "completed" || hasQualityProbeJSON(event.Response.IncompleteDetails) || hasQualityProbeJSON(event.Response.Error) {
				result.Category = "invalid_completion"
				return result
			}
			if outputBytes == 0 {
				result.Category = "empty_output"
				return result
			}
			result.Status = "completed"
			result.Complete = true
			result.Category = ""
			result.Usage = event.Response.Usage
			return result
		case "response.incomplete", "response.failed", "response.cancelled", "error":
			result.Status = strings.TrimPrefix(event.Type, "response.")
			result.Category = result.Status
			if event.Response != nil {
				result.Usage = event.Response.Usage
			}
			return result
		}
	}
	if scanner.Err() != nil {
		result.Category = "stream_error"
	}
	result.Category = qualityProbeContextCategory(ctx, result.Category)
	return result
}
func hasQualityProbeJSON(raw json.RawMessage) bool { return len(raw) > 0 && string(raw) != "null" }
