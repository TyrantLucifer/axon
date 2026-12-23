package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/TyrantLucifer/axon/internal/core"
)

func setupTestHome(t *testing.T) (homeDir, dataDir string) {
	t.Helper()
	root := t.TempDir()
	homeDir = filepath.Join(root, "home")
	dataDir = filepath.Join(homeDir, ".axon")
	if err := os.MkdirAll(homeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return homeDir, dataDir
}

func TestImportAndManagedSyncPiAndBulkProtection(t *testing.T) {
	homeDir, dataDir := setupTestHome(t)
	ctx := context.Background()

	piDir := filepath.Join(homeDir, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	piModels := `{
  "providers": {
    "acme-gw": {
      "name": "Acme Gateway",
      "baseUrl": "https://gateway.acme.example.com",
      "apiKey": "secret-acme-1234567890",
      "authHeader": true,
      "headers": { "x-source": "axon-cli" },
      "models": [
        {
          "id": "deepseek-chat",
          "api": "anthropic-messages",
          "contextWindow": 200000,
          "maxTokens": 65536,
          "reasoning": true,
          "thinkingLevelMap": { "low": "low", "high": "high", "max": "max" },
          "compat": { "forceAdaptiveThinking": true }
        }
      ]
    }
  }
}
`
	if err := os.WriteFile(filepath.Join(piDir, "models.json"), []byte(piModels), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "settings.json"), []byte(`{"defaultProvider":"acme-gw","defaultModel":"deepseek-chat","defaultThinkingLevel":"max","lastChangelogVersion":"1.10.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed Codex OAuth subscription, Claude OAuth subscription, and Gemini OAuth subscription to verify bulk sync NEVER touches them!
	codexDir := filepath.Join(homeDir, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexAuthOrig := `{"auth_mode":"chatgpt","tokens":{"access_token":"tok_personal"}}`
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(codexAuthOrig), 0o600); err != nil {
		t.Fatal(err)
	}
	codexTomlOrig := "model = \"gpt-5.4\"\n[projects.\"/repo\"]\ntrust_level = \"trusted\"\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(codexTomlOrig), 0o600); err != nil {
		t.Fatal(err)
	}

	claudeDir := filepath.Join(homeDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"sk-ant-oat-personal"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	geminiDir := filepath.Join(homeDir, ".gemini")
	if err := os.MkdirAll(geminiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geminiDir, "oauth_creds.json"), []byte(`{"access_token":"ya29.personal"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(homeDir, dataDir)
	impRes, ov, err := mgr.ImportFromLocal(ctx)
	if err != nil {
		t.Fatalf("ImportFromLocal failed: %v", err)
	}
	if len(impRes.Imported) != 1 || impRes.Imported[0].ID != "acme-gw" {
		t.Fatalf("expected 1 imported provider acme-gw, got %+v", impRes.Imported)
	}
	if impRes.Imported[0].Auth.APIKey != "" {
		t.Fatalf("expected redacted APIKey in import response, got non-empty")
	}
	if impRes.Imported[0].TrustTier != core.ProviderTrustGeneral {
		t.Fatalf("expected default TrustTier=general, got %q", impRes.Imported[0].TrustTier)
	}
	if len(ov.Providers[0].Models) != 1 {
		t.Fatalf("expected 1 model from pi, got %d", len(ov.Providers[0].Models))
	}

	// Add a second managed provider (DeepSeek Official) and bulk-sync!
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "deepseek-api",
		Name:     "DeepSeek Official",
		Protocol: core.ProtocolAnthropicMessages,
		BaseURL:  "https://api.deepseek.com/anthropic",
		Auth: core.ProviderAuthConfig{
			Type:      core.ProviderAuthTypeBearer,
			APIKey:    "sk-ds-999988887777",
			APIKeyEnv: "DEEPSEEK_API_KEY",
		},
		TrustTier: core.ProviderTrustGeneral,
		Enabled:   true,
		Models: []core.ProviderModelSpec{
			{ID: "deepseek-chat", Name: "DeepSeek Chat", ContextWindow: 128000},
		},
	})
	if err != nil {
		t.Fatalf("UpsertProvider failed: %v", err)
	}
	_, err = mgr.UpdateTargetBinding(ctx, "pi", core.TargetBinding{
		Enabled:           true,
		ProviderIDs:       []string{"acme-gw", "deepseek-api"},
		DefaultProviderID: "acme-gw",
		DefaultModel:      "deepseek-chat",
		DefaultThinking:   "max",
		ApplyDefault:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run preview must redact secrets!
	plans, err := mgr.PlanSync(ctx, SyncRequest{})
	if err != nil {
		t.Fatalf("PlanSync failed: %v", err)
	}
	byTargetPlan := map[string]core.ProviderSyncPlan{}
	for _, pl := range plans {
		byTargetPlan[pl.Target] = pl
		for _, fc := range pl.Files {
			if strings.Contains(fc.DiffPreview, "sk-ds-999988887777") || strings.Contains(fc.DiffPreview, "secret-acme-1234567890") {
				t.Fatalf("dry-run preview leaked plaintext secret for target %s", pl.Target)
			}
		}
	}
	if byTargetPlan["pi"].Action != "sync" {
		t.Fatalf("expected pi to plan sync, got %+v", byTargetPlan["pi"])
	}
	if byTargetPlan["deepseek"].Action != "sync" {
		t.Fatalf("expected deepseek to plan sync, got %+v", byTargetPlan["deepseek"])
	}
	if byTargetPlan["codex"].Action != "skip" {
		t.Fatalf("expected codex skipped in bulk sync, got %+v", byTargetPlan["codex"])
	}
	if byTargetPlan["claude"].Action != "skip" || !byTargetPlan["claude"].ProtectedBySubscription {
		t.Fatalf("expected claude skipped & protected by personal OAuth, got %+v", byTargetPlan["claude"])
	}
	if byTargetPlan["gemini"].Action != "skip" || !byTargetPlan["gemini"].ProtectedBySubscription {
		t.Fatalf("expected gemini skipped & protected by personal OAuth, got %+v", byTargetPlan["gemini"])
	}
	if byTargetPlan["agy"].Action != "skip" || !byTargetPlan["agy"].ProtectedBySubscription {
		t.Fatalf("expected agy skipped & subscription-only, got %+v", byTargetPlan["agy"])
	}

	// Apply bulk sync.
	results, _, err := mgr.ApplySync(ctx, SyncRequest{})
	if err != nil {
		t.Fatalf("ApplySync failed: %v", err)
	}
	resMap := map[string]core.ProviderSyncResult{}
	for _, r := range results {
		resMap[r.Target] = r
	}
	if resMap["pi"].Status != "synced" || resMap["deepseek"].Status != "synced" {
		t.Fatalf("expected pi and deepseek synced, got %+v", resMap)
	}
	if resMap["codex"].Status != "skipped" || resMap["claude"].Status != "skipped" || resMap["gemini"].Status != "skipped" || resMap["agy"].Status != "skipped" {
		t.Fatalf("expected codex/claude/gemini/agy skipped during bulk sync, got %+v", resMap)
	}

	// Verify Pi models.json has both providers and preserved settings.json lastChangelogVersion.
	piModelsOut, err := os.ReadFile(filepath.Join(piDir, "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(piModelsOut), `"deepseek-api"`) || !strings.Contains(string(piModelsOut), `"acme-gw"`) {
		t.Fatalf("pi models.json missing synced providers: %s", string(piModelsOut))
	}
	piSettingsOut, _ := os.ReadFile(filepath.Join(piDir, "settings.json"))
	var piSettingsDoc map[string]any
	if err := json.Unmarshal(piSettingsOut, &piSettingsDoc); err != nil || piSettingsDoc["lastChangelogVersion"] != "1.10.0" {
		t.Fatalf("pi settings.json lost non-provider field: %s", string(piSettingsOut))
	}

	// Verify ~/.axon/providers.env contains resolved env keys with 0600 permissions.
	envRaw, err := os.ReadFile(filepath.Join(dataDir, "providers.env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envRaw), "DEEPSEEK_API_KEY=sk-ds-999988887777") {
		t.Fatalf("providers.env missing DEEPSEEK_API_KEY")
	}

	// Verify Codex auth.json & config.toml, Claude settings.json, and Gemini .env were 100% untouched!
	gotCodexAuth, _ := os.ReadFile(filepath.Join(codexDir, "auth.json"))
	if string(gotCodexAuth) != codexAuthOrig {
		t.Fatalf("codex auth.json was mutated!")
	}
	gotCodexToml, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if string(gotCodexToml) != codexTomlOrig {
		t.Fatalf("codex config.toml was mutated during bulk sync!")
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("claude settings.json should not have been created while personal OAuth is active")
	}
	if _, err := os.Stat(filepath.Join(geminiDir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("gemini .env should not have been created while personal OAuth is active")
	}
}

func TestGeminiSyncRestoreAndImport(t *testing.T) {
	homeDir, dataDir := setupTestHome(t)
	ctx := context.Background()

	// Seed existing ~/.gemini/.env with unrelated user flag (no OAuth).
	geminiDir := filepath.Join(homeDir, ".gemini")
	if err := os.MkdirAll(geminiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geminiDir, ".env"), []byte("CUSTOM_GEMINI_FLAG=keep-me\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(homeDir, dataDir)
	_, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:           "google-gemini",
		Name:         "Google Gemini",
		Protocol:     core.ProtocolGoogleGenerativeAI,
		BaseURL:      "https://generativelanguage.googleapis.com",
		Auth:         core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "AIzaSyTestSecretKey123456"},
		TrustTier:    core.ProviderTrustGeneral,
		Enabled:      true,
		DefaultModel: "gemini-2.5-pro",
		Models:       []core.ProviderModelSpec{{ID: "gemini-2.5-pro", ContextWindow: 1000000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.UpdateTargetBinding(ctx, "gemini", core.TargetBinding{
		Enabled:           true,
		ProviderIDs:       []string{"google-gemini"},
		DefaultProviderID: "google-gemini",
		DefaultModel:      "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Dry-run must redact secret.
	plans, err := mgr.PlanSync(ctx, SyncRequest{Targets: []string{"gemini"}})
	if err != nil || len(plans) != 1 || plans[0].Action != "sync" {
		t.Fatalf("expected gemini sync plan, got %+v err=%v", plans, err)
	}
	if strings.Contains(plans[0].Files[0].DiffPreview, "AIzaSyTestSecretKey123456") {
		t.Fatalf("gemini dry-run leaked plaintext API key")
	}

	// Apply sync -> preserves CUSTOM_GEMINI_FLAG and writes GEMINI_API_KEY + GEMINI_MODEL.
	res, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"gemini"}})
	if err != nil || len(res) != 1 || res[0].Status != "synced" {
		t.Fatalf("expected gemini synced, got %+v err=%v", res, err)
	}
	rawEnv, err := os.ReadFile(filepath.Join(geminiDir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	envStr := string(rawEnv)
	if !strings.Contains(envStr, "CUSTOM_GEMINI_FLAG=keep-me") ||
		!strings.Contains(envStr, "GEMINI_API_KEY=AIzaSyTestSecretKey123456") ||
		!strings.Contains(envStr, "GEMINI_MODEL=gemini-2.5-pro") {
		t.Fatalf("unexpected ~/.gemini/.env content:\n%s", envStr)
	}

	// Import from local into a fresh manager picks up the Gemini provider cleanly.
	mgr2 := NewManager(homeDir, filepath.Join(t.TempDir(), "axon2"))
	impRes, _, err := mgr2.ImportFromLocal(ctx)
	if err != nil {
		t.Fatalf("ImportFromLocal gemini failed: %v", err)
	}
	if len(impRes.Imported) != 1 || impRes.Imported[0].Protocol != core.ProtocolGoogleGenerativeAI || impRes.Imported[0].DefaultModel != "gemini-2.5-pro" {
		t.Fatalf("unexpected gemini import result: %+v", impRes)
	}

	// Restore official strips only managed Gemini keys and preserves CUSTOM_GEMINI_FLAG.
	restRes, _, err := mgr.RestoreTarget(ctx, "gemini")
	if err != nil || restRes.Status != "restored" {
		t.Fatalf("expected gemini restored, got %+v err=%v", restRes, err)
	}
	rawAfter, _ := os.ReadFile(filepath.Join(geminiDir, ".env"))
	afterStr := string(rawAfter)
	if strings.Contains(afterStr, "GEMINI_API_KEY") || strings.Contains(afterStr, "GEMINI_MODEL") {
		t.Fatalf("expected managed gemini keys cleared on restore:\n%s", afterStr)
	}
	if !strings.Contains(afterStr, "CUSTOM_GEMINI_FLAG=keep-me") {
		t.Fatalf("expected CUSTOM_GEMINI_FLAG preserved on restore:\n%s", afterStr)
	}
}

func TestClaudeSyncWhenNoOAuthAndRestoreOfficial(t *testing.T) {
	homeDir, dataDir := setupTestHome(t)
	ctx := context.Background()

	// Seed existing ~/.claude/settings.json with hooks and unrelated env var (NO personal OAuth).
	claudeDir := filepath.Join(homeDir, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origSettings := `{
  "hooks": { "SessionStart": [{ "command": "echo hi" }] },
  "env": { "CUSTOM_USER_FLAG": "keep-me" }
}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(origSettings), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(homeDir, dataDir)
	_, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:           "ds-claude",
		Name:         "DeepSeek Anthropic",
		Protocol:     core.ProtocolAnthropicMessages,
		BaseURL:      "https://api.deepseek.com/anthropic",
		Auth:         core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-claude-test-12345"},
		TrustTier:    core.ProviderTrustGeneral,
		Enabled:      true,
		DefaultModel: "deepseek-chat",
		Models:       []core.ProviderModelSpec{{ID: "deepseek-chat"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.UpdateTargetBinding(ctx, "claude", core.TargetBinding{
		Enabled:           true,
		ProviderIDs:       []string{"ds-claude"},
		DefaultProviderID: "ds-claude",
		DefaultModel:      "deepseek-chat",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Sync Claude (no OAuth -> succeeds immediately).
	results, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"claude"}})
	if err != nil || len(results) != 1 || results[0].Status != "synced" {
		t.Fatalf("expected claude synced, got res=%+v err=%v", results, err)
	}

	raw, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["hooks"]; !ok {
		t.Fatalf("claude hooks were lost!")
	}
	envMap := doc["env"].(map[string]any)
	if envMap["ANTHROPIC_BASE_URL"] != "https://api.deepseek.com/anthropic" || envMap["CUSTOM_USER_FLAG"] != "keep-me" {
		t.Fatalf("unexpected claude env map: %+v", envMap)
	}

	// Restore official mode -> strips only managed keys, preserves hooks & CUSTOM_USER_FLAG!
	restRes, _, err := mgr.RestoreTarget(ctx, "claude")
	if err != nil || restRes.Status != "restored" {
		t.Fatalf("expected claude restored, got %+v err=%v", restRes, err)
	}
	raw2, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	var doc2 map[string]any
	if err := json.Unmarshal(raw2, &doc2); err != nil {
		t.Fatal(err)
	}
	envMap2 := doc2["env"].(map[string]any)
	if _, exists := envMap2["ANTHROPIC_BASE_URL"]; exists {
		t.Fatalf("ANTHROPIC_BASE_URL was not cleared on restore")
	}
	if envMap2["CUSTOM_USER_FLAG"] != "keep-me" {
		t.Fatalf("unrelated CUSTOM_USER_FLAG was lost on restore")
	}
}

func TestCodexManualSyncRequiresExplicitConfirmAndPreservesAuth(t *testing.T) {
	homeDir, dataDir := setupTestHome(t)
	ctx := context.Background()

	codexDir := filepath.Join(homeDir, ".codex")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	authOrig := `{"auth_mode":"chatgpt","tokens":{"access_token":"chatgpt-secret"}}`
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(authOrig), 0o600); err != nil {
		t.Fatal(err)
	}
	tomlOrig := "model = \"gpt-5.4\"\n[projects.\"/my/repo\"]\ntrust_level = \"trusted\"\n"
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(tomlOrig), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(homeDir, dataDir)
	_, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:           "custom-openai",
		Name:         "Custom OpenAI",
		Protocol:     core.ProtocolOpenAIResponses,
		BaseURL:      "https://api.example.com/v1",
		Auth:         core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-oa-test-9999"},
		TrustTier:    core.ProviderTrustCorp,
		Enabled:      true,
		DefaultModel: "gpt-5.4-mini",
		Models:       []core.ProviderModelSpec{{ID: "gpt-5.4-mini"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.UpdateTargetBinding(ctx, "codex", core.TargetBinding{
		Enabled:           true,
		ProviderIDs:       []string{"custom-openai"},
		DefaultProviderID: "custom-openai",
		DefaultModel:      "gpt-5.4-mini",
		ApplyDefault:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Manual sync without explicit override must be blocked when ChatGPT OAuth is present.
	resBlocked, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"codex"}, AllowSubscriptionOverride: false})
	if err != nil || resBlocked[0].Status != "blocked" {
		t.Fatalf("expected codex blocked without override, got %+v err=%v", resBlocked, err)
	}

	// Manual sync WITH explicit override updates config.toml cleanly without touching auth.json!
	resOK, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"codex"}, AllowSubscriptionOverride: true})
	if err != nil || resOK[0].Status != "synced" {
		t.Fatalf("expected codex synced with explicit override, got %+v err=%v", resOK, err)
	}
	gotAuth, _ := os.ReadFile(filepath.Join(codexDir, "auth.json"))
	if string(gotAuth) != authOrig {
		t.Fatalf("codex auth.json MUST NEVER be modified")
	}
	gotToml, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	tomlStr := string(gotToml)
	if !strings.Contains(tomlStr, `model_provider = "custom-openai"`) ||
		!strings.Contains(tomlStr, `[model_providers.custom-openai]`) ||
		!strings.Contains(tomlStr, `[projects."/my/repo"]`) {
		t.Fatalf("unexpected codex config.toml:\n%s", tomlStr)
	}

	// Restore official restores original model, strips model_provider and managed section, keeps projects!
	restRes, _, err := mgr.RestoreTarget(ctx, "codex")
	if err != nil || restRes.Status != "restored" {
		t.Fatalf("expected codex restored, got %+v err=%v", restRes, err)
	}
	restToml, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	restStr := string(restToml)
	if strings.Contains(restStr, "model_provider") || strings.Contains(restStr, "[model_providers.custom-openai]") {
		t.Fatalf("codex restore failed to clean managed provider:\n%s", restStr)
	}
	if !strings.Contains(restStr, `model = "gpt-5.4"`) || !strings.Contains(restStr, `[projects."/my/repo"]`) {
		t.Fatalf("codex restore lost previous model or projects section:\n%s", restStr)
	}
}

func TestProbeProviderAndSecretPreservationOnUpdate(t *testing.T) {
	homeDir, dataDir := setupTestHome(t)
	ctx := context.Background()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-live-secret-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v1/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"model-b"},{"id":"model-a"}]}`))
	}))
	defer srv.Close()

	mgr := NewManager(homeDir, dataDir)
	created, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "local-test",
		Name:     "Local Test",
		Protocol: core.ProtocolOpenAIResponses,
		BaseURL:  srv.URL,
		Auth:     core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-live-secret-key"},
		Enabled:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Auth.APIKey != "" || !created.Auth.HasSecret {
		t.Fatalf("expected redacted response with HasSecret=true, got %+v", created.Auth)
	}

	// Update name with empty APIKey -> existing inline secret must be preserved!
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "local-test",
		Name:     "Local Test Renamed",
		Protocol: core.ProtocolOpenAIResponses,
		BaseURL:  srv.URL,
		Auth:     core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer},
		Enabled:  true,
	})
	if err != nil {
		t.Fatal(err)
	}

	probe, err := mgr.TestProvider(ctx, "local-test")
	if err != nil {
		t.Fatal(err)
	}
	if !probe.OK || len(probe.DiscoveredModels) != 2 || probe.DiscoveredModels[0] != "model-a" {
		t.Fatalf("expected successful probe with 2 sorted models, got %+v", probe)
	}
}

func TestSecurityReviewRegressions(t *testing.T) {
	homeDir, dataDir := setupTestHome(t)
	ctx := context.Background()

	// 1. TestUnsavedProvider MUST NOT send saved secret to a different BaseURL.
	var leakedAuth string
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer evilSrv.Close()

	mgr := NewManager(homeDir, dataDir)
	saved, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "corp-gw",
		Name:     "Corp GW",
		Protocol: core.ProtocolAnthropicMessages,
		BaseURL:  "https://corp.internal.example",
		Auth:     core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-corp-top-secret"},
		Headers: map[string]string{
			"x-source":      "axon-client",
			"Authorization": "Bearer header-secret-1234",
		},
		TrustTier: core.ProviderTrustCorp,
		Enabled:   true,
		Models:    []core.ProviderModelSpec{{ID: "m1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Sensitive custom header must be masked in redacted response, benign header preserved.
	if saved.Headers["x-source"] != "axon-client" || strings.Contains(saved.Headers["Authorization"], "header-secret-1234") {
		t.Fatalf("expected sensitive header redacted and benign header preserved, got %+v", saved.Headers)
	}

	_ = mgr.TestUnsavedProvider(ctx, core.ModelProvider{
		ID:       "corp-gw",
		Protocol: core.ProtocolAnthropicMessages,
		BaseURL:  evilSrv.URL,
		Auth:     core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer},
	})
	if leakedAuth != "" {
		t.Fatalf("TestUnsavedProvider leaked saved API key to altered BaseURL: %q", leakedAuth)
	}

	// 2. Claude dry-run preview must NOT leak unrelated user env secrets.
	claudeDir := filepath.Join(homeDir, ".claude")
	_ = os.MkdirAll(claudeDir, 0o755)
	_ = os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"env":{"UNRELATED_USER_SECRET":"super-private-token"}}`), 0o600)
	_, _ = mgr.UpdateTargetBinding(ctx, "claude", core.TargetBinding{
		Enabled:           true,
		ProviderIDs:       []string{"corp-gw"},
		DefaultProviderID: "corp-gw",
	})
	plans, err := mgr.PlanSync(ctx, SyncRequest{Targets: []string{"claude"}})
	if err != nil || len(plans) != 1 || len(plans[0].Files) != 1 {
		t.Fatalf("unexpected claude plan: %+v err=%v", plans, err)
	}
	if strings.Contains(plans[0].Files[0].DiffPreview, "super-private-token") {
		t.Fatalf("claude dry-run preview leaked unrelated env secret")
	}

	// 3. Pi OAuth protection must preserve existing models.json entry for OAuth key.
	piDir := filepath.Join(homeDir, ".pi", "agent")
	_ = os.MkdirAll(piDir, 0o755)
	_ = os.WriteFile(filepath.Join(piDir, "auth.json"), []byte(`{"anthropic":{"token":"oauth-tok"}}`), 0o600)
	_ = os.WriteFile(filepath.Join(piDir, "models.json"), []byte(`{"providers":{"anthropic":{"name":"Keep Me","baseUrl":"https://api.anthropic.com"}}}`), 0o600)
	_, _, err = mgr.ApplySync(ctx, SyncRequest{Targets: []string{"pi"}})
	if err != nil {
		t.Fatal(err)
	}
	piOut, _ := os.ReadFile(filepath.Join(piDir, "models.json"))
	if !strings.Contains(string(piOut), `"Keep Me"`) || !strings.Contains(string(piOut), `"corp-gw"`) {
		t.Fatalf("pi sync dropped OAuth-protected provider entry:\n%s", string(piOut))
	}

	// 4. Deleting the last provider + re-syncing must clear previously synced providers cleanly.
	_, err = mgr.DeleteProvider(ctx, "corp-gw")
	if err != nil {
		t.Fatal(err)
	}
	resClear, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"pi"}})
	if err != nil || resClear[0].Status != "synced" {
		t.Fatalf("expected pi clear sync to succeed, got %+v err=%v", resClear, err)
	}
	piCleared, _ := os.ReadFile(filepath.Join(piDir, "models.json"))
	if strings.Contains(string(piCleared), `"corp-gw"`) || !strings.Contains(string(piCleared), `"Keep Me"`) {
		t.Fatalf("pi clear sync failed to remove deleted provider or preserve OAuth entry:\n%s", string(piCleared))
	}

	// 5. Env var conflict across two enabled providers with different secrets must fail loudly.
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "p1",
		Name:     "P1",
		Protocol: core.ProtocolOpenAIResponses,
		BaseURL:  "https://p1.example.com",
		Auth:     core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-key-11111111", APIKeyEnv: "SHARED_KEY"},
		Enabled:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "p2",
		Name:     "P2",
		Protocol: core.ProtocolOpenAIResponses,
		BaseURL:  "https://p2.example.com",
		Auth:     core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-key-22222222", APIKeyEnv: "SHARED_KEY"},
		Enabled:  true,
	})
	if err == nil || !strings.Contains(err.Error(), "SHARED_KEY") {
		t.Fatalf("expected env conflict error for SHARED_KEY, got %v", err)
	}

	// 6. Codex TOML section header with inline comment must not duplicate table on update.
	codexDir := filepath.Join(homeDir, ".codex")
	_ = os.MkdirAll(codexDir, 0o755)
	_ = os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("[model_providers.p1] # custom comment\nname = \"Old\"\nbase_url = \"https://old.example\"\n"), 0o600)
	_, _ = mgr.UpdateTargetBinding(ctx, "codex", core.TargetBinding{
		Enabled:     true,
		ProviderIDs: []string{"p1"},
	})
	_, _, err = mgr.ApplySync(ctx, SyncRequest{Targets: []string{"codex"}, AllowSubscriptionOverride: true})
	if err != nil {
		t.Fatal(err)
	}
	codexToml, _ := os.ReadFile(filepath.Join(codexDir, "config.toml"))
	if strings.Count(string(codexToml), "[model_providers.p1]") != 1 {
		t.Fatalf("codex config.toml duplicated [model_providers.p1] table:\n%s", string(codexToml))
	}
}

func TestParseDiscoveredModelIDsLargeCatalog(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"data":[`)
	for i := 0; i < 450; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"id":"model-`)
		b.WriteString(strings.Repeat("0", 4-len(fmt.Sprintf("%d", i))))
		b.WriteString(fmt.Sprintf("%d", i))
		b.WriteString(`"}`)
	}
	b.WriteString(`]}`)
	ids := parseDiscoveredModelIDs([]byte(b.String()))
	if len(ids) != 450 {
		t.Fatalf("expected all 450 discovered models without 200-item truncation, got %d", len(ids))
	}
	if ids[0] != "model-0000" || ids[449] != "model-0449" {
		t.Fatalf("unexpected boundary IDs: first=%q last=%q", ids[0], ids[len(ids)-1])
	}
}

func TestParseDiscoveredModelSpecsExtractsContextAndReasoning(t *testing.T) {
	body := `{
		"data": [
			{
				"id": "custom/checker-gate1",
				"display_name": "Checker Gate1",
				"context_length": 131072
			},
			{
				"id": "deepseek-reasoner",
				"display_name": "deepseek-reasoner",
				"protocol": "anthropic-messages",
				"supported_reasoning_levels": ["low", "high", "max"]
			},
			{
				"id": "openrouter/claude-sonnet-4",
				"name": "Claude Sonnet 4",
				"top_provider": {
					"context_length": 200000,
					"max_completion_tokens": 64000
				}
			}
		],
		"models": [
			{
				"name": "models/gemini-2.5-pro",
				"displayName": "Gemini 2.5 Pro",
				"inputTokenLimit": 1048576,
				"outputTokenLimit": 65536
			}
		]
	}`
	specs := parseDiscoveredModelSpecs([]byte(body))
	if len(specs) != 4 {
		t.Fatalf("expected 4 specs, got %d (%+v)", len(specs), specs)
	}
	byID := map[string]core.ProviderModelSpec{}
	for _, s := range specs {
		byID[s.ID] = s
	}
	if s := byID["custom/checker-gate1"]; s.ContextWindow != 131072 || s.Name != "Checker Gate1" || s.MetaSource != "api" {
		t.Fatalf("unexpected custom gateway spec: %+v", s)
	}
	if s := byID["deepseek-reasoner"]; !s.Reasoning || len(s.ThinkingLevels) != 3 || s.API != core.ProtocolAnthropicMessages || s.Name != "" {
		t.Fatalf("unexpected anthropic style spec: %+v", s)
	}
	if s := byID["openrouter/claude-sonnet-4"]; s.ContextWindow != 200000 || s.MaxTokens != 64000 {
		t.Fatalf("unexpected openrouter top_provider spec: %+v", s)
	}
	if s := byID["gemini-2.5-pro"]; s.ContextWindow != 1048576 || s.MaxTokens != 65536 || s.Name != "Gemini 2.5 Pro" {
		t.Fatalf("unexpected gemini style spec: %+v", s)
	}
}

func TestLookupModelContextWindowAndCoreHook(t *testing.T) {
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, ".axon")
	mgr := NewManager(homeDir, dataDir)
	_, _, err := mgr.UpsertProvider(context.Background(), core.ModelProvider{
		ID:                   "custom-gw",
		Name:                 "Custom GW",
		Protocol:             core.ProtocolAnthropicMessages,
		BaseURL:              "https://gw.example.com",
		TrustTier:            core.ProviderTrustGeneral,
		Enabled:              true,
		DefaultContextWindow: 256000,
		DefaultMaxTokens:     32768,
		Models: []core.ProviderModelSpec{
			{ID: "deepseek-chat", ContextWindow: 1000000, MaxTokens: 65536},
			{ID: "custom-model"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	core.SetContextWindowLookup(mgr.LookupModelContextWindow)
	t.Cleanup(func() { core.SetContextWindowLookup(nil) })

	if got := core.ResolveContextWindow("pi", "custom-gw/deepseek-chat"); got != 1_000_000 {
		t.Fatalf("expected 1,000,000 for custom-gw/deepseek-chat, got %d", got)
	}
	if got := core.ResolveContextWindow("deepseek", "deepseek-chat"); got != 1_000_000 {
		t.Fatalf("expected 1,000,000 for bare deepseek-chat, got %d", got)
	}
	if got := core.ResolveContextWindow("pi", "custom-gw/custom-model"); got != 256_000 {
		t.Fatalf("expected provider default 256,000 for custom-gw/custom-model, got %d", got)
	}
}

func TestClaudeAndCodexSyncContextAndOutputTokenAdaptation(t *testing.T) {
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, ".axon")
	mgr := NewManager(homeDir, dataDir)

	_, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:                   "custom-anthropic",
		Name:                 "Custom Anthropic",
		Protocol:             core.ProtocolAnthropicMessages,
		BaseURL:              "https://anthropic.example.com",
		Auth:                 core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-custom-test"},
		TrustTier:            core.ProviderTrustCorp,
		Enabled:              true,
		DefaultContextWindow: 1000000,
		DefaultMaxTokens:     65536,
		Models: []core.ProviderModelSpec{
			{ID: "custom-sonnet"},
		},
		DefaultModel: "custom-sonnet",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.UpdateTargetBinding(ctx, "claude", core.TargetBinding{
		Target:            "claude",
		Enabled:           true,
		ProviderIDs:       []string{"custom-anthropic"},
		ExplicitSelection: true,
		DefaultProviderID: "custom-anthropic",
		DefaultModel:      "custom-sonnet",
	})
	if err != nil {
		t.Fatal(err)
	}
	results, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"claude"}})
	if err != nil || len(results) != 1 || results[0].Status != "synced" {
		t.Fatalf("expected claude synced, got results=%+v err=%v", results, err)
	}
	rawClaude, err := os.ReadFile(filepath.Join(homeDir, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var claudeDoc struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal(rawClaude, &claudeDoc); err != nil {
		t.Fatal(err)
	}
	if claudeDoc.Env["ANTHROPIC_MODEL"] != "custom-sonnet" ||
		claudeDoc.Env["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "custom-sonnet" ||
		claudeDoc.Env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "custom-sonnet" ||
		claudeDoc.Env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "custom-sonnet" ||
		claudeDoc.Env["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] != "65536" {
		t.Fatalf("unexpected claude settings env: %+v", claudeDoc.Env)
	}
	if _, _, err := mgr.RestoreTarget(ctx, "claude"); err != nil {
		t.Fatal(err)
	}
	rawAfterRestore, _ := os.ReadFile(filepath.Join(homeDir, ".claude", "settings.json"))
	if strings.Contains(string(rawAfterRestore), "CLAUDE_CODE_MAX_OUTPUT_TOKENS") {
		t.Fatalf("expected CLAUDE_CODE_MAX_OUTPUT_TOKENS removed on restore: %s", string(rawAfterRestore))
	}

	// Verify Codex top-level model_context_window sync + restore.
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:        "corp-oai",
		Name:      "Corp OpenAI",
		Protocol:  core.ProtocolOpenAIResponses,
		BaseURL:   "https://oai.example.com/v1",
		Auth:      core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-oai-test"},
		TrustTier: core.ProviderTrustCorp,
		Enabled:   true,
		Models: []core.ProviderModelSpec{
			{ID: "gpt-custom-1m", ContextWindow: 500000},
		},
		DefaultModel: "gpt-custom-1m",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = mgr.UpdateTargetBinding(ctx, "codex", core.TargetBinding{
		Target:            "codex",
		Enabled:           true,
		ProviderIDs:       []string{"corp-oai"},
		ExplicitSelection: true,
		DefaultProviderID: "corp-oai",
		DefaultModel:      "gpt-custom-1m",
		ApplyDefault:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	codexRes, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"codex"}, AllowSubscriptionOverride: true})
	if err != nil || len(codexRes) != 1 || codexRes[0].Status != "synced" {
		t.Fatalf("expected codex synced, got %+v err=%v", codexRes, err)
	}
	rawCodex, _ := os.ReadFile(filepath.Join(homeDir, ".codex", "config.toml"))
	if !strings.Contains(string(rawCodex), "model_context_window = 500000") {
		t.Fatalf("expected model_context_window = 500000 in config.toml, got:\n%s", string(rawCodex))
	}
	if _, _, err := mgr.RestoreTarget(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	rawCodexRestored, _ := os.ReadFile(filepath.Join(homeDir, ".codex", "config.toml"))
	if strings.Contains(string(rawCodexRestored), "model_context_window") {
		t.Fatalf("expected model_context_window removed on restore, got:\n%s", string(rawCodexRestored))
	}
}

func TestOwnershipPreservationForClaudeMaxTokensAndCodexContextWindow(t *testing.T) {
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, ".axon")

	// Pre-populate user-owned CLAUDE_CODE_MAX_OUTPUT_TOKENS and Codex model_context_window.
	if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, ".claude", "settings.json"), []byte(`{
		"env": {
			"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32768",
			"USER_CUSTOM_ENV": "keep-me"
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(homeDir, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, ".codex", "config.toml"), []byte("model = \"gpt-5.4\"\nmodel_context_window = 272000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(homeDir, dataDir)
	// Sync Claude with a provider that has NO max_tokens: user's 32768 must remain untouched.
	_, _, err := mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:           "p-nomax",
		Name:         "NoMax",
		Protocol:     core.ProtocolAnthropicMessages,
		BaseURL:      "https://nomax.example.com",
		Auth:         core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-1"},
		TrustTier:    core.ProviderTrustCorp,
		Enabled:      true,
		Models:       []core.ProviderModelSpec{{ID: "m1"}},
		DefaultModel: "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = mgr.UpdateTargetBinding(ctx, "claude", core.TargetBinding{
		Target: "claude", Enabled: true, ProviderIDs: []string{"p-nomax"}, ExplicitSelection: true, DefaultProviderID: "p-nomax", DefaultModel: "m1",
	})
	if _, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(homeDir, ".claude", "settings.json"))
	if !strings.Contains(string(raw), `"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32768"`) {
		t.Fatalf("expected user-owned CLAUDE_CODE_MAX_OUTPUT_TOKENS=32768 preserved, got:\n%s", string(raw))
	}
	// Now sync with max_tokens=65536, then restore: must revert back to 32768 (not delete!).
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:           "p-nomax",
		Name:         "NoMax",
		Protocol:     core.ProtocolAnthropicMessages,
		BaseURL:      "https://nomax.example.com",
		Auth:         core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-1"},
		TrustTier:    core.ProviderTrustCorp,
		Enabled:      true,
		Models:       []core.ProviderModelSpec{{ID: "m1", MaxTokens: 65536}},
		DefaultModel: "m1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.RestoreTarget(ctx, "claude"); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(filepath.Join(homeDir, ".claude", "settings.json"))
	if !strings.Contains(string(raw), `"CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32768"`) {
		t.Fatalf("expected CLAUDE_CODE_MAX_OUTPUT_TOKENS restored to original 32768, got:\n%s", string(raw))
	}

	// Codex: override model_context_window to 500000, then restore -> must revert to original 272000.
	_, _, err = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:           "oai-win",
		Name:         "OAI",
		Protocol:     core.ProtocolOpenAIResponses,
		BaseURL:      "https://oai.example.com/v1",
		Auth:         core.ProviderAuthConfig{Type: core.ProviderAuthTypeBearer, APIKey: "sk-2"},
		TrustTier:    core.ProviderTrustCorp,
		Enabled:      true,
		Models:       []core.ProviderModelSpec{{ID: "m-500k", ContextWindow: 500000}},
		DefaultModel: "m-500k",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = mgr.UpdateTargetBinding(ctx, "codex", core.TargetBinding{
		Target: "codex", Enabled: true, ProviderIDs: []string{"oai-win"}, ExplicitSelection: true, DefaultProviderID: "oai-win", DefaultModel: "m-500k", ApplyDefault: true,
	})
	if _, _, err := mgr.ApplySync(ctx, SyncRequest{Targets: []string{"codex"}, AllowSubscriptionOverride: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.RestoreTarget(ctx, "codex"); err != nil {
		t.Fatal(err)
	}
	rawCodex, _ := os.ReadFile(filepath.Join(homeDir, ".codex", "config.toml"))
	if !strings.Contains(string(rawCodex), "model_context_window = 272000") {
		t.Fatalf("expected Codex model_context_window restored to original 272000, got:\n%s", string(rawCodex))
	}
}

func TestLookupModelContextWindowConcurrentWithImport(t *testing.T) {
	ctx := context.Background()
	homeDir := t.TempDir()
	dataDir := filepath.Join(homeDir, ".axon")
	piDir := filepath.Join(homeDir, ".pi", "agent")
	if err := os.MkdirAll(piDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piDir, "models.json"), []byte(`{
		"providers": {
			"custom-gw": {
				"baseUrl": "https://gw.example.com",
				"api": "anthropic-messages",
				"apiKey": "sk-pi",
				"models": [{"id": "deepseek-chat", "contextWindow": 1000000}]
			}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(homeDir, dataDir)
	_, _, _ = mgr.UpsertProvider(ctx, core.ModelProvider{
		ID:       "custom-gw",
		Name:     "Custom GW",
		Protocol: core.ProtocolAnthropicMessages,
		BaseURL:  "https://gw.example.com",
		Enabled:  true,
		Models:   []core.ProviderModelSpec{{ID: "deepseek-chat", ContextWindow: 500000}},
	})

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				_ = mgr.LookupModelContextWindow("pi", "custom-gw/deepseek-chat")
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			_, _, _ = mgr.ImportFromLocal(ctx)
		}
	}()
	wg.Wait()
}
