package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type feishuCLIStatus struct {
	AppID              string `json:"app_id"`
	HasAppSecret       bool   `json:"has_app_secret"`
	Brand              string `json:"brand"`
	BotName            string `json:"bot_name"`
	BotOpenID          string `json:"bot_open_id"`
	OwnerOpenID        string `json:"owner_open_id"`
	BotReady           bool   `json:"bot_ready"`
	BotEnabled         bool   `json:"bot_enabled"`
	BotRunning         bool   `json:"bot_running"`
	UserReady          bool   `json:"user_ready"`
	UserName           string `json:"user_name"`
	UserOpenID         string `json:"user_open_id"`
	PublicURL          string `json:"public_url,omitempty"`
	EffectivePublicURL string `json:"effective_public_url,omitempty"`
	Hint               string `json:"hint,omitempty"`
}

type feishuCLIRegisterState struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Brand       string `json:"brand"`
	QRURL       string `json:"qr_url,omitempty"`
	ExpireIn    int    `json:"expire_in,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	OwnerOpenID string `json:"owner_open_id,omitempty"`
	Error       string `json:"error,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type feishuCLIOptions struct {
	BaseURL      string
	AdminToken   string
	HTTPClient   *http.Client
	Stdin        io.Reader
	Stdout       io.Writer
	Stderr       io.Writer
	PollInterval time.Duration
	RenderQR     func(w io.Writer, qrURL string)
}

func runFeishu(args []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	opts := feishuCLIOptions{
		BaseURL:      baseAddr(),
		AdminToken:   strings.TrimSpace(os.Getenv("AXON_ADMIN_TOKEN")),
		HTTPClient:   &http.Client{Timeout: 30 * time.Second},
		Stdin:        os.Stdin,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
		PollInterval: 2 * time.Second,
		RenderQR:     renderTerminalQR,
	}
	if err := executeFeishuCommand(ctx, args, opts); err != nil {
		fatalf("%v", err)
	}
}

func executeFeishuCommand(ctx context.Context, args []string, opts feishuCLIOptions) error {
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 2 * time.Second
	}
	opts.BaseURL = strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")

	sub := "status"
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}

	switch sub {
	case "help", "-h", "--help":
		printFeishuUsage(opts.Stdout)
		return nil
	case "status":
		return runFeishuStatus(ctx, args, opts)
	case "setup", "init":
		return runFeishuSetup(ctx, args, opts)
	case "register-status":
		return runFeishuRegisterStatus(ctx, args, opts)
	case "test":
		return runFeishuTest(ctx, args, opts)
	case "chats":
		return runFeishuChats(ctx, args, opts)
	case "send":
		return runFeishuSend(ctx, args, opts, false)
	case "reply":
		return runFeishuSend(ctx, args, opts, true)
	case "patch":
		return runFeishuPatch(ctx, args, opts)
	case "outbound":
		return runFeishuOutbound(ctx, args, opts)
	default:
		printFeishuUsage(opts.Stderr)
		return fmt.Errorf("unknown feishu subcommand %q (expected: status | setup | register-status | test | chats | send | reply | patch | outbound)", sub)
	}
}

func printFeishuUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage:
  axon feishu status [--json] [--token TOKEN]
  axon feishu setup [options]
  axon feishu register-status [--id REG_ID] [--json] [--token TOKEN]
  axon feishu test [--receive-id OPEN_OR_CHAT_ID] [--json] [--token TOKEN]
  axon feishu chats [--query KEYWORD] [--json]
  axon feishu send (--chat oc_... | --user ou_...) (--text ... | --markdown ... | --card ...) [--mention ou_...] [--yes] [--wait] [--dry-run] [--json]
  axon feishu reply --message om_... [--in-thread] (--text ... | --markdown ... | --card ...) [--yes] [--wait] [--dry-run] [--json]
  axon feishu patch --message om_... --card ... [--json]
  axon feishu outbound <status|approvals|approve|reject|audit> [options]

Setup options:
  --qr                       One-click Feishu Open Platform QR app creation (default when --app-id is empty)
  --app-id ID                Bind an existing Feishu/Lark app ID (switches to credential mode)
  --app-secret SECRET        App Secret (or set FEISHU_APP_SECRET env var)
  --brand feishu|lark        Tenant brand (default: feishu)
  --app-name NAME            Preset bot display name for QR creation (default: "{user}的 Axon 助手")
  --app-desc DESC            Preset bot description for QR creation
  --owner-open-id OPEN_ID    Optional owner open_id for DM receipts & test card
  --public-url URL           Optional external Web URL embedded in Feishu cards
  --no-wait                  In QR mode, return qr_url + registration id immediately without blocking (Agent-friendly)
  --timeout SEC              Max seconds to wait for QR scan confirmation (default: 300)
  --send-test                Send a welcome test card after bot setup completes
  --token TOKEN              Optional admin token (defaults to AXON_ADMIN_TOKEN)
  --json                     Print structured JSON output to stdout`)
}

func runFeishuStatus(ctx context.Context, args []string, opts feishuCLIOptions) error {
	fs := flag.NewFlagSet("feishu status", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	asJSON := fs.Bool("json", false, "print raw JSON")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)

	var st feishuCLIStatus
	if err := opts.doJSON(ctx, http.MethodGet, "/api/v1/feishu/status", nil, &st); err != nil {
		return fmt.Errorf("query feishu status: %w", err)
	}
	if *asJSON {
		return writePrettyJSON(opts.Stdout, st)
	}

	fmt.Fprintf(opts.Stdout, "Feishu Bot Status (%s)\n", opts.BaseURL)
	fmt.Fprintf(opts.Stdout, "  Brand       : %s\n", emptyFallback(st.Brand, "feishu"))
	fmt.Fprintf(opts.Stdout, "  App ID      : %s\n", emptyFallback(st.AppID, "(not configured)"))
	fmt.Fprintf(opts.Stdout, "  App Secret  : %v\n", st.HasAppSecret)
	fmt.Fprintf(opts.Stdout, "  Bot Name    : %s\n", emptyFallback(st.BotName, "-"))
	fmt.Fprintf(opts.Stdout, "  Bot Ready   : %v (enabled=%v, running=%v)\n", st.BotReady, st.BotEnabled, st.BotRunning)
	fmt.Fprintf(opts.Stdout, "  Owner OpenID: %s\n", emptyFallback(st.OwnerOpenID, "-"))
	fmt.Fprintf(opts.Stdout, "  User OAuth  : ready=%v (%s)\n", st.UserReady, emptyFallback(st.UserName, "-"))
	if st.EffectivePublicURL != "" {
		fmt.Fprintf(opts.Stdout, "  Public URL  : %s\n", st.EffectivePublicURL)
	}
	if st.Hint != "" {
		fmt.Fprintf(opts.Stdout, "  Hint        : %s\n", st.Hint)
	}
	return nil
}

func runFeishuRegisterStatus(ctx context.Context, args []string, opts feishuCLIOptions) error {
	fs := flag.NewFlagSet("feishu register-status", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	regID := fs.String("id", "", "registration session ID (defaults to latest)")
	asJSON := fs.Bool("json", false, "print raw JSON")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)

	path := "/api/v1/feishu/register/status"
	if id := strings.TrimSpace(*regID); id != "" {
		path += "?id=" + url.QueryEscape(id)
	}
	var st feishuCLIRegisterState
	if err := opts.doJSON(ctx, http.MethodGet, path, nil, &st); err != nil {
		return fmt.Errorf("query feishu registration status: %w", err)
	}
	if *asJSON {
		return writePrettyJSON(opts.Stdout, st)
	}
	fmt.Fprintf(opts.Stdout, "Registration ID : %s\n", emptyFallback(st.ID, "-"))
	fmt.Fprintf(opts.Stdout, "Status          : %s\n", emptyFallback(st.Status, "none"))
	if st.AppID != "" {
		fmt.Fprintf(opts.Stdout, "App ID          : %s\n", st.AppID)
	}
	if st.OwnerOpenID != "" {
		fmt.Fprintf(opts.Stdout, "Owner OpenID    : %s\n", st.OwnerOpenID)
	}
	if st.QRURL != "" {
		fmt.Fprintf(opts.Stdout, "QR URL          : %s\n", st.QRURL)
	}
	if st.Error != "" {
		fmt.Fprintf(opts.Stdout, "Error           : %s\n", st.Error)
	}
	return nil
}

func runFeishuSetup(ctx context.Context, args []string, opts feishuCLIOptions) error {
	fs := flag.NewFlagSet("feishu setup", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	useQR := fs.Bool("qr", false, "use official Feishu one-click QR app registration")
	appID := fs.String("app-id", "", "existing Feishu/Lark App ID")
	appSecret := fs.String("app-secret", "", "existing Feishu/Lark App Secret (or FEISHU_APP_SECRET env)")
	brand := fs.String("brand", "feishu", "feishu | lark")
	appName := fs.String("app-name", "", "bot display name for QR creation")
	appDesc := fs.String("app-desc", "", "bot description for QR creation")
	ownerOpenID := fs.String("owner-open-id", "", "owner open_id for DM receipts & test message")
	publicURL := fs.String("public-url", "", "optional external Web URL embedded in Feishu cards")
	noWait := fs.Bool("no-wait", false, "in QR mode, return QR URL immediately without waiting for scan")
	timeoutSec := fs.Int("timeout", 300, "max seconds to wait for QR scan")
	sendTest := fs.Bool("send-test", false, "send a test welcome card after setup succeeds")
	asJSON := fs.Bool("json", false, "print structured JSON output")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)

	resolvedBrand := strings.ToLower(strings.TrimSpace(*brand))
	if resolvedBrand != "lark" {
		resolvedBrand = "feishu"
	}

	// Credential mode when --app-id is supplied and --qr is not explicitly forced.
	if strings.TrimSpace(*appID) != "" && !*useQR {
		secret := strings.TrimSpace(*appSecret)
		if secret == "" {
			secret = strings.TrimSpace(os.Getenv("FEISHU_APP_SECRET"))
		}
		if secret == "" {
			return errors.New("missing --app-secret (or set FEISHU_APP_SECRET environment variable)")
		}
		enabled := true
		payload := map[string]any{
			"app_id":      strings.TrimSpace(*appID),
			"app_secret":  secret,
			"brand":       resolvedBrand,
			"bot_enabled": enabled,
		}
		if v := strings.TrimSpace(*ownerOpenID); v != "" {
			payload["owner_open_id"] = v
		}
		if v := strings.TrimSpace(*publicURL); v != "" {
			payload["public_url"] = v
		}
		var st feishuCLIStatus
		if err := opts.doJSON(ctx, http.MethodPost, "/api/v1/feishu/config", payload, &st); err != nil {
			return fmt.Errorf("configure feishu bot: %w", err)
		}

		result := map[string]any{
			"ok":     true,
			"mode":   "credentials",
			"status": st,
		}
		if *sendTest {
			msgID, testErr := opts.sendTestCard(ctx, strings.TrimSpace(*ownerOpenID))
			if testErr != nil {
				result["test_message_error"] = testErr.Error()
			} else {
				result["test_message_id"] = msgID
			}
		}
		if *asJSON {
			return writePrettyJSON(opts.Stdout, result)
		}
		fmt.Fprintf(opts.Stdout, "Feishu bot configured (app_id=%s, brand=%s, ready=%v, running=%v)\n",
			st.AppID, st.Brand, st.BotReady, st.BotRunning)
		if st.BotName != "" {
			fmt.Fprintf(opts.Stdout, "  Bot Name : %s\n", st.BotName)
		}
		if st.Hint != "" {
			fmt.Fprintf(opts.Stdout, "  Hint     : %s\n", st.Hint)
		}
		if msgID, ok := result["test_message_id"].(string); ok && msgID != "" {
			fmt.Fprintf(opts.Stdout, "  Test Card: sent (message_id=%s)\n", msgID)
		} else if errStr, ok := result["test_message_error"].(string); ok && errStr != "" {
			fmt.Fprintf(opts.Stderr, "  Warning  : test card failed: %s\n", errStr)
		}
		return nil
	}

	// One-click Feishu QR registration mode.
	reqBody := map[string]string{
		"brand": resolvedBrand,
	}
	if v := strings.TrimSpace(*appID); v != "" {
		reqBody["app_id"] = v
	}
	if v := strings.TrimSpace(*appName); v != "" {
		reqBody["app_name"] = v
	}
	if v := strings.TrimSpace(*appDesc); v != "" {
		reqBody["app_desc"] = v
	}

	var reg feishuCLIRegisterState
	if err := opts.doJSON(ctx, http.MethodPost, "/api/v1/feishu/register/start", reqBody, &reg); err != nil {
		return fmt.Errorf("start feishu QR registration: %w", err)
	}

	if *noWait {
		out := map[string]any{
			"ok":           true,
			"mode":         "qr",
			"waiting_scan": true,
			"registration": reg,
			"next_command": fmt.Sprintf("axon feishu register-status --id %s --json", reg.ID),
		}
		if *asJSON {
			return writePrettyJSON(opts.Stdout, out)
		}
		fmt.Fprintf(opts.Stdout, "Feishu One-Click Bot Registration started (id=%s)\n", reg.ID)
		fmt.Fprintf(opts.Stdout, "Scan or open URL in Feishu within %ds:\n  %s\n", reg.ExpireIn, reg.QRURL)
		if opts.RenderQR != nil && reg.QRURL != "" {
			opts.RenderQR(opts.Stdout, reg.QRURL)
		}
		fmt.Fprintf(opts.Stdout, "Check progress with: axon feishu register-status --id %s\n", reg.ID)
		return nil
	}

	// Interactive / blocking wait mode: print QR instructions to stderr when --json is set.
	infoOut := opts.Stdout
	if *asJSON {
		infoOut = opts.Stderr
	}
	fmt.Fprintf(infoOut, "\n▶ 飞书一键扫码创建机器人已启动 (id=%s, brand=%s)\n", reg.ID, reg.Brand)
	fmt.Fprintf(infoOut, "  请在飞书客户端中扫描二维码，或直接打开授权链接：\n  %s\n", reg.QRURL)
	if opts.RenderQR != nil && reg.QRURL != "" {
		opts.RenderQR(infoOut, reg.QRURL)
	}
	fmt.Fprintf(infoOut, "  (也可打开 Axon Web UI -> 飞书设置页扫码：%s)\n", opts.BaseURL)
	fmt.Fprintf(infoOut, "  等待扫码确认中（最长 %ds，按 Ctrl+C 取消）...\n", *timeoutSec)

	waitDur := time.Duration(*timeoutSec) * time.Second
	if waitDur <= 0 {
		waitDur = 300 * time.Second
	}
	deadline := time.Now().Add(waitDur)
	ticker := time.NewTicker(opts.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_ = opts.doJSON(context.Background(), http.MethodPost, "/api/v1/feishu/register/cancel", map[string]string{"id": reg.ID}, nil)
			return errors.New("feishu QR registration cancelled")
		case <-ticker.C:
			var cur feishuCLIRegisterState
			err := opts.doJSON(ctx, http.MethodGet, "/api/v1/feishu/register/status?id="+url.QueryEscape(reg.ID), nil, &cur)
			if err != nil {
				return fmt.Errorf("poll feishu registration: %w", err)
			}
			reg = cur
			switch cur.Status {
			case "succeeded":
				// Optional public_url update if caller specified one.
				if v := strings.TrimSpace(*publicURL); v != "" {
					_ = opts.doJSON(ctx, http.MethodPost, "/api/v1/feishu/config", map[string]any{"public_url": v}, nil)
				}
				var status feishuCLIStatus
				_ = opts.doJSON(ctx, http.MethodGet, "/api/v1/feishu/status", nil, &status)
				result := map[string]any{
					"ok":           true,
					"mode":         "qr",
					"registration": cur,
					"status":       status,
				}
				if *sendTest {
					msgID, testErr := opts.sendTestCard(ctx, cur.OwnerOpenID)
					if testErr != nil {
						result["test_message_error"] = testErr.Error()
					} else {
						result["test_message_id"] = msgID
					}
				}
				if *asJSON {
					return writePrettyJSON(opts.Stdout, result)
				}
				fmt.Fprintf(opts.Stdout, "✅ 飞书机器人创建并连通成功！\n")
				fmt.Fprintf(opts.Stdout, "  App ID      : %s\n", cur.AppID)
				if cur.OwnerOpenID != "" {
					fmt.Fprintf(opts.Stdout, "  Owner OpenID: %s\n", cur.OwnerOpenID)
				}
				if status.BotName != "" {
					fmt.Fprintf(opts.Stdout, "  Bot Name    : %s\n", status.BotName)
				}
				if msgID, ok := result["test_message_id"].(string); ok && msgID != "" {
					fmt.Fprintf(opts.Stdout, "  Test Card   : sent (message_id=%s)\n", msgID)
				} else if errStr, ok := result["test_message_error"].(string); ok && errStr != "" {
					fmt.Fprintf(opts.Stderr, "  Warning     : test card failed: %s\n", errStr)
				}
				return nil
			case "failed", "expired", "cancelled":
				msg := cur.Error
				if msg == "" {
					msg = cur.Status
				}
				return fmt.Errorf("feishu QR registration %s: %s", cur.Status, msg)
			}
			if time.Now().After(deadline) {
				_ = opts.doJSON(context.Background(), http.MethodPost, "/api/v1/feishu/register/cancel", map[string]string{"id": reg.ID}, nil)
				return fmt.Errorf("feishu QR registration timed out after %ds", *timeoutSec)
			}
		}
	}
}

func runFeishuTest(ctx context.Context, args []string, opts feishuCLIOptions) error {
	fs := flag.NewFlagSet("feishu test", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	receiveID := fs.String("receive-id", "", "optional target open_id or chat_id (defaults to OwnerOpenID)")
	asJSON := fs.Bool("json", false, "print raw JSON")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)

	msgID, err := opts.sendTestCard(ctx, strings.TrimSpace(*receiveID))
	if err != nil {
		return err
	}
	if *asJSON {
		return writePrettyJSON(opts.Stdout, map[string]any{
			"ok":         true,
			"status":     "sent",
			"message_id": msgID,
		})
	}
	fmt.Fprintf(opts.Stdout, "Feishu test card sent (message_id=%s)\n", msgID)
	return nil
}

func (o feishuCLIOptions) sendTestCard(ctx context.Context, receiveID string) (string, error) {
	var resp struct {
		Status    string `json:"status"`
		MessageID string `json:"message_id"`
	}
	if err := o.doJSON(ctx, http.MethodPost, "/api/v1/feishu/test", map[string]string{"receive_id": receiveID}, &resp); err != nil {
		return "", fmt.Errorf("send feishu test card: %w", err)
	}
	return resp.MessageID, nil
}

func (o feishuCLIOptions) doJSON(ctx context.Context, method, path string, body any, out any) error {
	return o.doJSONWithHeaders(ctx, method, path, body, nil, out)
}

func (o feishuCLIOptions) doJSONWithHeaders(ctx context.Context, method, path string, body any, headers map[string]string, out any) error {
	statusCode, raw, err := o.doJSONAllowStatus(ctx, method, path, body, headers, out)
	if err != nil {
		return err
	}
	if statusCode >= 300 {
		var errPayload struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &errPayload) == nil && strings.TrimSpace(errPayload.Error) != "" {
			return fmt.Errorf("HTTP %d: %s", statusCode, strings.TrimSpace(errPayload.Error))
		}
		return fmt.Errorf("HTTP %d: %s", statusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (o feishuCLIOptions) doJSONAllowStatus(ctx context.Context, method, path string, body any, headers map[string]string, out any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.BaseURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if o.AdminToken != "" {
		req.Header.Set("Authorization", "Bearer "+o.AdminToken)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := o.HTTPClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil && resp.StatusCode < 300 {
			return resp.StatusCode, raw, fmt.Errorf("decode response: %w", err)
		}
	}
	return resp.StatusCode, raw, nil
}

func writePrettyJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func emptyFallback(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func renderTerminalQR(w io.Writer, qrURL string) {
	if strings.TrimSpace(qrURL) == "" {
		return
	}
	if bin, err := exec.LookPath("qrencode"); err == nil && bin != "" {
		cmd := exec.Command(bin, "-t", "ANSIUTF8", "-m", "2", qrURL)
		if out, err := cmd.Output(); err == nil && len(out) > 0 {
			fmt.Fprintln(w)
			_, _ = w.Write(out)
		}
	}
}
