//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

const probeText = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"42\"}\n\n"
const probeDone = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"

func TestQualityProbeStream(t *testing.T) {
	cases := []struct {
		name, stream, category string
		complete               bool
	}{
		{"complete", probeText + probeDone, "", true},
		{"eof", probeText, "missing_completion", false},
		{"done only", probeText + "data: [DONE]\n\n", "missing_completion", false},
		{"unterminated frame", probeText + strings.TrimSuffix(probeDone, "\n\n"), "missing_completion", false},
		{"incomplete", probeText + "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\"}}\n\n", "incomplete", false},
		{"failed", probeText + "data: {\"type\":\"response.failed\"}\n\n", "failed", false},
		{"cancelled", probeText + "data: {\"type\":\"response.cancelled\"}\n\n", "cancelled", false},
		{"missing status", probeText + "data: {\"type\":\"response.completed\"}\n\n", "invalid_completion", false},
		{"wrong status", probeText + "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"incomplete\"}}\n\n", "invalid_completion", false},
		{"truncation", probeText + "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n", "invalid_completion", false},
		{"invalid json", "data: {\n\n", "invalid_stream", false},
		{"empty output", probeDone, "empty_output", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := readQualityProbeStream(context.Background(), strings.NewReader(tc.stream), func(string) bool { return true })
			require.Equal(t, tc.complete, got.Complete)
			require.Equal(t, tc.category, got.Category)
			require.Nil(t, got.Usage)
		})
	}
	t.Run("usage", func(t *testing.T) {
		done := strings.Replace(probeDone, `"status":"completed"`, `"status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}`, 1)
		got := readQualityProbeStream(context.Background(), strings.NewReader(probeText+done), func(string) bool { return true })
		require.True(t, got.Complete)
		require.EqualValues(t, 12, *got.Usage.InputTokens)
	})
	t.Run("output limit", func(t *testing.T) {
		event, _ := json.Marshal(map[string]string{"type": "response.output_text.delta", "delta": strings.Repeat("x", qualityProbeMaxOutput+1)})
		got := readQualityProbeStream(context.Background(), strings.NewReader("data: "+string(event)+"\n\n"+probeDone), func(string) bool { return true })
		require.Equal(t, "output_limit", got.Category)
		require.False(t, got.Complete)
	})
	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		got := readQualityProbeStream(ctx, strings.NewReader(probeText+probeDone), func(string) bool { return true })
		require.Equal(t, "cancelled", got.Category)
	})
	t.Run("client write failure", func(t *testing.T) {
		got := readQualityProbeStream(context.Background(), strings.NewReader(probeText+probeDone), func(string) bool { return false })
		require.Equal(t, "cancelled", got.Category)
	})
}

type qualityProbeCache struct {
	ConcurrencyCache
	mu     sync.Mutex
	slots  int
	leased bool
}

func (f *qualityProbeCache) AcquireQualityProbeLease(_ context.Context, _ int64, _ string, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leased {
		return false, nil
	}
	f.leased = true
	return true, nil
}
func (f *qualityProbeCache) ReleaseQualityProbeLease(context.Context, int64, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leased = false
	return nil
}
func (f *qualityProbeCache) AcquireAccountSlot(_ context.Context, _ int64, limit int, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.slots >= limit {
		return false, nil
	}
	f.slots++
	return true, nil
}
func (f *qualityProbeCache) ReleaseAccountSlot(context.Context, int64, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slots--
	return nil
}

func TestQualityProbeSharedConcurrency(t *testing.T) {
	cache := &qualityProbeCache{}
	a := NewConcurrencyService(cache)
	b := NewConcurrencyService(cache)
	ctx := context.Background()
	business, err := a.AcquireAccountSlot(ctx, 1, 2)
	require.NoError(t, err)
	probe, err := b.acquireQualityProbe(ctx, 1, 2, time.Minute)
	require.NoError(t, err)
	require.True(t, probe.Acquired)
	blocked, err := a.acquireQualityProbe(ctx, 1, 2, time.Minute)
	require.NoError(t, err)
	require.False(t, blocked.Acquired)
	full, err := a.AcquireAccountSlot(ctx, 1, 2)
	require.NoError(t, err)
	require.False(t, full.Acquired)
	probe.ReleaseFunc()
	require.Equal(t, 1, cache.slots)
	require.False(t, cache.leased)
	blocked, err = a.acquireQualityProbe(ctx, 1, 1, time.Minute)
	require.NoError(t, err)
	require.False(t, blocked.Acquired)
	require.False(t, cache.leased)
	business.ReleaseFunc()
	require.Zero(t, cache.slots)
}

type qualityProbeUpstream struct {
	inspect func(*http.Request, string, int64)
	status  int
	stream  string
	err     error
}

func (u *qualityProbeUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	return nil, errors.New("unexpected transport")
}
func (u *qualityProbeUpstream) DoWithTLS(req *http.Request, proxy string, id int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	if u.inspect != nil {
		u.inspect(req, proxy, id)
	}
	if u.err != nil {
		return nil, u.err
	}
	return &http.Response{StatusCode: u.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(u.stream))}, nil
}
func qualityProbeFixture() (*AccountTestService, *Account, *qualityProbeCache) {
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 2, Credentials: map[string]any{"access_token": "private-token", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "model_mapping": map[string]any{"public-model": "gpt-6.1-sol"}}}
	repo := &openAIAccountTestRepo{mockAccountRepoForGemini: mockAccountRepoForGemini{accountsByID: map[int64]*Account{42: account}}}
	svc := &AccountTestService{accountRepo: repo, openaiGatewayService: &OpenAIGatewayService{openAITokenProvider: NewOpenAITokenProvider(repo, nil, nil)}}
	return svc, account, &qualityProbeCache{}
}
func TestQualityProbeRequestAndRelease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		stream   string
		err      error
		category string
	}{
		{"success", 200, probeText + probeDone, nil, ""},
		{"auth", 401, "private-token private upstream URL", nil, "upstream_auth"},
		{"rate", 429, "private upstream body", nil, "upstream_rate_limit"},
		{"server", 503, "private upstream body", nil, "upstream_error"},
		{"truncated", 200, probeText, nil, "missing_completion"},
		{"transport", 0, "", errors.New("private proxy password"), "transport_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, cache := qualityProbeFixture()
			ctx, rec := newTestContext()
			requests := 0
			svc.httpUpstream = &qualityProbeUpstream{status: tc.status, stream: tc.stream, err: tc.err, inspect: func(req *http.Request, proxy string, id int64) {
				requests++
				require.Equal(t, account.ID, id)
				require.Equal(t, "", proxy)
				require.Equal(t, "Bearer private-token", req.Header.Get("Authorization"))
				require.NotEmpty(t, req.Header.Get("User-Agent"))
				var body map[string]any
				require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
				require.Equal(t, "gpt-6.1-sol", body["model"])
				encoded, _ := json.Marshal(body)
				require.Contains(t, string(encoded), "custom question")
				require.Equal(t, map[string]any{"effort": "high"}, body["reasoning"])
			}}
			svc.QualityProbe(ctx, 42, QualityProbeInput{ModelID: "public-model", Prompt: "custom question", ReasoningEffort: "high"}, NewConcurrencyService(cache))
			require.Equal(t, 1, requests)
			require.Zero(t, cache.slots)
			require.False(t, cache.leased)
			require.NotContains(t, rec.Body.String(), "private")
			require.Contains(t, rec.Body.String(), `"mapped_model":"gpt-6.1-sol"`)
			if tc.category != "" {
				require.Contains(t, rec.Body.String(), `"category":"`+tc.category+`"`)
			} else {
				require.Contains(t, rec.Body.String(), `"complete":true`)
			}
			repo := svc.accountRepo.(*openAIAccountTestRepo)
			require.Zero(t, repo.clearedErrorID)
			require.Empty(t, repo.bulkUpdatedIDs)
			require.Empty(t, repo.updatedExtra)
			require.True(t, account.Schedulable)
			require.Equal(t, StatusActive, account.Status)
		})
	}
}
func TestQualityProbeScopeAndValidation(t *testing.T) {
	svc, account, cache := qualityProbeFixture()
	input := QualityProbeInput{ModelID: "public-model", Prompt: "question", ReasoningEffort: "high"}
	t.Run("scope", func(t *testing.T) {
		ctx, rec := newTestContext()
		ctx.Request = ctx.Request.WithContext(adminaccess.WithPrincipal(ctx.Request.Context(), &adminaccess.Principal{Policy: adminaccess.Policy{}}))
		svc.QualityProbe(ctx, 42, input, NewConcurrencyService(cache))
		require.Equal(t, 404, rec.Code)
		require.Zero(t, cache.slots)
	})
	t.Run("unsupported", func(t *testing.T) {
		account.Type = AccountTypeAPIKey
		defer func() { account.Type = AccountTypeOAuth }()
		ctx, rec := newTestContext()
		svc.QualityProbe(ctx, 42, input, NewConcurrencyService(cache))
		require.Equal(t, 400, rec.Code)
	})
	t.Run("disabled", func(t *testing.T) {
		account.Schedulable = false
		defer func() { account.Schedulable = true }()
		ctx, rec := newTestContext()
		svc.QualityProbe(ctx, 42, input, NewConcurrencyService(cache))
		require.Equal(t, 409, rec.Code)
		require.False(t, account.Schedulable)
	})
	t.Run("model", func(t *testing.T) {
		ctx, rec := newTestContext()
		bad := input
		bad.ModelID = "other"
		svc.QualityProbe(ctx, 42, bad, NewConcurrencyService(cache))
		require.Equal(t, 400, rec.Code)
	})
	for _, field := range []string{"prompt", "effort", "model"} {
		t.Run(field, func(t *testing.T) {
			ctx, rec := newTestContext()
			bad := input
			switch field {
			case "prompt":
				bad.Prompt = ""
			case "effort":
				bad.ReasoningEffort = "ultra"
			case "model":
				bad.ModelID = "https://bad?x=1"
			}
			svc.QualityProbe(ctx, 42, bad, NewConcurrencyService(cache))
			require.Equal(t, 400, rec.Code)
		})
	}
	require.False(t, cache.leased)
}

func TestQualityProbeScopedAccountGroups(t *testing.T) {
	svc, account, cache := qualityProbeFixture()
	account.GroupIDs = []int64{7}
	svc.httpUpstream = &qualityProbeUpstream{status: 200, stream: probeText + probeDone}
	for _, tc := range []struct {
		name       string
		group      int64
		permission string
		status     int
	}{
		{"allowed", 7, "accounts.quality-probe", 200},
		{"other group", 8, "accounts.quality-probe", 404},
		{"wrong permission", 7, "accounts.read", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rec := newTestContext()
			policy := adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{tc.permission}, GroupIDs: []int64{tc.group}, AccountTypes: []string{AccountTypeOAuth}, Platforms: []string{PlatformOpenAI}}}}
			ctx.Request = ctx.Request.WithContext(adminaccess.WithPrincipal(ctx.Request.Context(), &adminaccess.Principal{Policy: policy}))
			svc.QualityProbe(ctx, 42, QualityProbeInput{ModelID: "public-model", Prompt: "question", ReasoningEffort: "high"}, NewConcurrencyService(cache))
			require.Equal(t, tc.status, rec.Code)
			require.Zero(t, cache.slots)
			require.False(t, cache.leased)
		})
	}
}
func TestQualityProbeConcurrentRequestsAndCancellation(t *testing.T) {
	svc, account, cache := qualityProbeFixture()
	concurrency := NewConcurrencyService(cache)
	business, err := concurrency.AcquireAccountSlot(context.Background(), account.ID, 2)
	require.NoError(t, err)
	defer business.ReleaseFunc()
	started := make(chan struct{})
	finished := make(chan struct{})
	svc.httpUpstream = &qualityProbeUpstream{err: context.Canceled, inspect: func(req *http.Request, _ string, _ int64) { close(started); <-req.Context().Done() }}
	ctx, rec := newTestContext()
	cancelCtx, cancel := context.WithCancel(ctx.Request.Context())
	defer cancel()
	ctx.Request = ctx.Request.WithContext(cancelCtx)
	input := QualityProbeInput{ModelID: "public-model", Prompt: "question", ReasoningEffort: "high"}
	go func() { defer close(finished); svc.QualityProbe(ctx, 42, input, concurrency) }()
	<-started
	second, secondRec := newTestContext()
	svc.QualityProbe(second, 42, input, NewConcurrencyService(cache))
	require.Equal(t, 409, secondRec.Code)
	full, err := concurrency.AcquireAccountSlot(context.Background(), 42, 2)
	require.NoError(t, err)
	require.False(t, full.Acquired)
	cancel()
	<-finished
	require.Contains(t, rec.Body.String(), `"category":"cancelled"`)
	require.Equal(t, 1, cache.slots)
	require.False(t, cache.leased)
}
func TestQualityProbeProxyAndIdentity(t *testing.T) {
	svc, account, cache := qualityProbeFixture()
	proxyID := int64(2)
	account.ProxyID = &proxyID
	account.Proxy = &Proxy{ID: 2, Protocol: "http", Host: "proxy.invalid", Port: 7890, Username: "private-user", Password: "private-password"}
	account.Credentials["chatgpt_account_id"] = "selected-account"
	svc.httpUpstream = &qualityProbeUpstream{status: 200, stream: probeText + probeDone, inspect: func(req *http.Request, proxy string, id int64) {
		require.Equal(t, account.Proxy.URL(), proxy)
		require.Equal(t, account.ID, id)
		require.Equal(t, "selected-account", req.Header.Get("ChatGPT-Account-ID"))
	}}
	ctx, rec := newTestContext()
	svc.QualityProbe(ctx, 42, QualityProbeInput{ModelID: "public-model", Prompt: "question", ReasoningEffort: "high"}, NewConcurrencyService(cache))
	require.Contains(t, rec.Body.String(), `"complete":true`)
	require.NotContains(t, rec.Body.String(), "private-")
}

func TestQualityProbeSnapshotNeverRefreshesCredentials(t *testing.T) {
	for _, expired := range []bool{false, true} {
		svc, account, cache := qualityProbeFixture()
		svc.cfg = &config.Config{}
		svc.openaiGatewayService = nil // Would fail if the refresh provider were used.
		calls := 0
		svc.httpUpstream = &qualityProbeUpstream{status: 200, stream: probeText + probeDone, inspect: func(*http.Request, string, int64) { calls++ }}
		if expired {
			account.Credentials["expires_at"] = time.Now().Add(-time.Hour).Format(time.RFC3339)
		}
		ctx, rec := newTestContext()
		svc.QualityProbe(ctx, 42, QualityProbeInput{ModelID: "public-model", Prompt: "question", ReasoningEffort: "high"}, NewConcurrencyService(cache))
		if expired {
			require.Zero(t, calls)
			require.Contains(t, rec.Body.String(), `"category":"credential_expired"`)
		} else {
			require.Equal(t, 1, calls)
			require.Contains(t, rec.Body.String(), `"complete":true`)
		}
		require.Zero(t, cache.slots)
		require.False(t, cache.leased)
	}
}
