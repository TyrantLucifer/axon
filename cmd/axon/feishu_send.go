package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			*s = append(*s, trimmed)
		}
	}
	return nil
}

func runFeishuChats(ctx context.Context, args []string, opts feishuCLIOptions) error {
	fs := flag.NewFlagSet("feishu chats", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	query := fs.String("query", "", "optional keyword to filter chats")
	qShort := fs.String("q", "", "optional keyword to filter chats (shorthand)")
	asJSON := fs.Bool("json", false, "print raw JSON")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)
	q := strings.TrimSpace(*query)
	if q == "" {
		q = strings.TrimSpace(*qShort)
	}
	path := "/api/v1/feishu/outbound/chats"
	if q != "" {
		path += "?q=" + url.QueryEscape(q)
	}
	var resp struct {
		Identity string                    `json:"identity"`
		Chats    []core.OutboundChatOption `json:"chats"`
	}
	if err := opts.doJSONWithHeaders(ctx, http.MethodGet, path, nil, map[string]string{"X-Axon-Caller": "cli"}, &resp); err != nil {
		return fmt.Errorf("list feishu chats: %w", err)
	}
	if *asJSON {
		return writePrettyJSON(opts.Stdout, resp)
	}
	fmt.Fprintf(opts.Stdout, "Visible Feishu Chats (identity=%s, count=%d)\n", emptyFallback(resp.Identity, "bot"), len(resp.Chats))
	for _, c := range resp.Chats {
		var flags []string
		if c.IsWorkspace {
			flags = append(flags, "workspace")
		}
		if c.InAllowlist {
			flags = append(flags, "allowlist")
		}
		if c.InBlacklist {
			flags = append(flags, "BLACKLIST")
		}
		flagStr := ""
		if len(flags) > 0 {
			flagStr = " [" + strings.Join(flags, ",") + "]"
		}
		fmt.Fprintf(opts.Stdout, "  %-36s  %s%s\n", c.ChatID, c.Name, flagStr)
	}
	return nil
}

func runFeishuSend(ctx context.Context, args []string, opts feishuCLIOptions, replyMode bool) error {
	cmdName := "feishu send"
	if replyMode {
		cmdName = "feishu reply"
	}
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	chatID := fs.String("chat", "", "target chat_id (oc_...)")
	userID := fs.String("user", "", "target user open_id (ou_...)")
	replyTo := fs.String("message", "", "target message_id to reply to (om_...)")
	replyToAlt := fs.String("reply-to", "", "alias for --message")
	inThread := fs.Bool("in-thread", false, "reply inside thread")
	identity := fs.String("as", "bot", "sender identity: bot (default)")
	textVal := fs.String("text", "", "plain text content (or @filepath / - for stdin)")
	mdVal := fs.String("markdown", "", "markdown content rendered as Feishu post (or @filepath / - for stdin)")
	title := fs.String("title", "", "optional title for markdown post")
	cardVal := fs.String("card", "", "Feishu Card JSON 2.0 payload (inline JSON, @filepath, or - for stdin)")
	var mentions stringSliceFlag
	fs.Var(&mentions, "mention", "explicit @mention open_id (ou_...) or union_id (on_...), repeatable")
	reason := fs.String("reason", "", "short reason shown on approval card")
	idemKey := fs.String("idempotency-key", "", "optional idempotency key (1h dedup window)")
	dryRun := fs.Bool("dry-run", false, "preview target & policy decision without sending")
	yes := fs.Bool("yes", false, "bypass Feishu confirmation card for local CLI (blacklist still hard-vetoes)")
	wait := fs.Bool("wait", false, "wait synchronously for owner approval when confirmation card is sent")
	timeoutSec := fs.Int("timeout", 120, "wait timeout in seconds when --wait is set")
	asJSON := fs.Bool("json", false, "print raw JSON")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)

	msgID := strings.TrimSpace(*replyTo)
	if msgID == "" {
		msgID = strings.TrimSpace(*replyToAlt)
	}
	if replyMode && msgID == "" {
		return errors.New("feishu reply requires --message om_...")
	}

	req := core.OutboundSendReq{
		Identity:       core.OutboundIdentity(strings.ToLower(strings.TrimSpace(*identity))),
		ReplyToMsgID:   msgID,
		ReplyInThread:  *inThread,
		Title:          strings.TrimSpace(*title),
		Reason:         strings.TrimSpace(*reason),
		IdempotencyKey: strings.TrimSpace(*idemKey),
		DryRun:         *dryRun,
	}

	if strings.TrimSpace(*chatID) != "" && strings.TrimSpace(*userID) != "" {
		return errors.New("specify either --chat or --user, not both")
	}
	if strings.TrimSpace(*chatID) != "" {
		req.TargetType = "chat_id"
		req.TargetID = strings.TrimSpace(*chatID)
	} else if strings.TrimSpace(*userID) != "" {
		req.TargetType = "open_id"
		req.TargetID = strings.TrimSpace(*userID)
	}

	contentModes := 0
	if *textVal != "" {
		contentModes++
	}
	if *mdVal != "" {
		contentModes++
	}
	if *cardVal != "" {
		contentModes++
	}
	if contentModes == 0 {
		return errors.New("one of --text, --markdown, or --card is required")
	}
	if contentModes > 1 {
		return errors.New("specify only one of --text, --markdown, or --card")
	}

	switch {
	case *textVal != "":
		body, err := readContentArg(*textVal, opts.Stdin)
		if err != nil {
			return err
		}
		req.Format = core.OutboundFormatText
		req.Text = body
	case *mdVal != "":
		body, err := readContentArg(*mdVal, opts.Stdin)
		if err != nil {
			return err
		}
		req.Format = core.OutboundFormatMarkdown
		req.Text = body
	case *cardVal != "":
		rawCard, err := readContentArg(*cardVal, opts.Stdin)
		if err != nil {
			return err
		}
		var card map[string]any
		if err := json.Unmarshal([]byte(rawCard), &card); err != nil {
			return fmt.Errorf("parse --card JSON: %w", err)
		}
		req.Format = core.OutboundFormatCard
		req.Card = card
	}

	for _, raw := range mentions {
		m := core.OutboundMention{}
		if strings.HasPrefix(raw, "on_") {
			m.UnionID = raw
		} else {
			m.OpenID = raw
		}
		req.Mentions = append(req.Mentions, m)
	}

	httpPayload := map[string]any{
		"identity":         req.Identity,
		"target_type":      req.TargetType,
		"target_id":        req.TargetID,
		"reply_to":         req.ReplyToMsgID,
		"reply_in_thread":  req.ReplyInThread,
		"format":           req.Format,
		"title":            req.Title,
		"text":             req.Text,
		"card":             req.Card,
		"mentions":         req.Mentions,
		"idempotency_key":  req.IdempotencyKey,
		"dry_run":          req.DryRun,
		"reason":           req.Reason,
		"caller_type":      "cli",
		"bypass_approval":  *yes,
		"wait":             *wait,
		"wait_timeout_sec": *timeoutSec,
	}

	endpoint := "/api/v1/feishu/messages/send"
	if replyMode {
		endpoint = "/api/v1/feishu/messages/reply"
	}

	// Ensure HTTP client timeout accommodates --wait.
	if *wait && opts.HTTPClient != nil {
		need := time.Duration(*timeoutSec+15) * time.Second
		if opts.HTTPClient.Timeout > 0 && opts.HTTPClient.Timeout < need {
			cloned := *opts.HTTPClient
			cloned.Timeout = need
			opts.HTTPClient = &cloned
		}
	}

	var res core.OutboundSendResult
	statusCode, rawBody, err := opts.doJSONAllowStatus(ctx, http.MethodPost, endpoint, httpPayload, map[string]string{"X-Axon-Caller": "cli"}, &res)
	if err != nil {
		return fmt.Errorf("%s failed: %w", cmdName, err)
	}
	if *asJSON {
		if res.Status != "" {
			_ = writePrettyJSON(opts.Stdout, res)
		} else {
			_, _ = opts.Stdout.Write(rawBody)
			_, _ = fmt.Fprintln(opts.Stdout)
		}
		if statusCode >= 400 {
			return fmt.Errorf("%s blocked/failed (%s): %s", cmdName, emptyFallback(res.ErrorCode, fmt.Sprintf("HTTP %d", statusCode)), res.Message)
		}
		return nil
	}

	switch res.Status {
	case core.OutboundStatusSent, core.OutboundStatusDeduplicated:
		fmt.Fprintf(opts.Stdout, "Sent via %s (%s) -> %s (message_id=%s", res.Adapter, res.Identity, emptyFallback(res.TargetName, emptyFallback(res.TargetID, res.MessageID)), res.MessageID)
		if res.Deduplicated {
			fmt.Fprint(opts.Stdout, ", deduplicated")
		}
		fmt.Fprintln(opts.Stdout, ")")
		return nil
	case core.OutboundStatusDryRun:
		fmt.Fprintf(opts.Stdout, "Dry-Run OK\n  Adapter : %s (%s)\n  Target  : %s (%s)\n  Policy  : %s (%s)\n  Digest  : %s\n",
			res.Adapter, res.Identity, emptyFallback(res.TargetName, "-"), emptyFallback(res.TargetID, "-"),
			res.PolicyAction, res.PolicyReason, res.PayloadSHA256)
		return nil
	case core.OutboundStatusPendingApproval:
		if res.NotificationError != "" {
			fmt.Fprintf(opts.Stdout, "Approval required (approval_id=%s)\n  WARNING: failed to send Feishu confirmation card: %s\n  Approve manually via: axon feishu outbound approve %s\n",
				res.ApprovalID, res.NotificationError, res.ApprovalID)
		} else {
			fmt.Fprintf(opts.Stdout, "Approval required (approval_id=%s)\n  Confirmation card sent to owner DM in Feishu.\n  Approve via card click or: axon feishu outbound approve %s\n",
				res.ApprovalID, res.ApprovalID)
		}
		return nil
	default:
		return fmt.Errorf("%s %s (%s): %s", cmdName, emptyFallback(res.Status, fmt.Sprintf("HTTP %d", statusCode)), res.ErrorCode, res.Message)
	}
}

func runFeishuPatch(ctx context.Context, args []string, opts feishuCLIOptions) error {
	fs := flag.NewFlagSet("feishu patch", flag.ContinueOnError)
	fs.SetOutput(opts.Stderr)
	msgID := fs.String("message", "", "Feishu message_id (om_...) to patch")
	cardVal := fs.String("card", "", "Feishu Card JSON 2.0 payload (inline JSON, @filepath, or - for stdin)")
	reason := fs.String("reason", "", "optional audit reason")
	asJSON := fs.Bool("json", false, "print raw JSON")
	token := fs.String("token", opts.AdminToken, "optional admin bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	opts.AdminToken = strings.TrimSpace(*token)
	if strings.TrimSpace(*msgID) == "" {
		return errors.New("--message om_... is required")
	}
	if *cardVal == "" {
		return errors.New("--card is required")
	}
	rawCard, err := readContentArg(*cardVal, opts.Stdin)
	if err != nil {
		return err
	}
	var card map[string]any
	if err := json.Unmarshal([]byte(rawCard), &card); err != nil {
		return fmt.Errorf("parse --card JSON: %w", err)
	}
	var res core.OutboundSendResult
	path := "/api/v1/feishu/messages/" + url.PathEscape(strings.TrimSpace(*msgID)) + "/card"
	if err := opts.doJSONWithHeaders(ctx, http.MethodPatch, path, map[string]any{
		"card":   card,
		"reason": strings.TrimSpace(*reason),
	}, map[string]string{"X-Axon-Caller": "cli"}, &res); err != nil {
		return fmt.Errorf("patch card: %w", err)
	}
	if *asJSON {
		return writePrettyJSON(opts.Stdout, res)
	}
	fmt.Fprintf(opts.Stdout, "Patched Feishu card (message_id=%s)\n", res.MessageID)
	return nil
}

func runFeishuOutbound(ctx context.Context, args []string, opts feishuCLIOptions) error {
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}
	switch sub {
	case "status":
		fs := flag.NewFlagSet("feishu outbound status", flag.ContinueOnError)
		fs.SetOutput(opts.Stderr)
		asJSON := fs.Bool("json", false, "print raw JSON")
		token := fs.String("token", opts.AdminToken, "optional admin bearer token")
		if err := fs.Parse(args); err != nil {
			return err
		}
		opts.AdminToken = strings.TrimSpace(*token)
		var st core.OutboundStatusView
		if err := opts.doJSONWithHeaders(ctx, http.MethodGet, "/api/v1/feishu/outbound/status", nil, map[string]string{"X-Axon-Caller": "cli"}, &st); err != nil {
			return err
		}
		if *asJSON {
			return writePrettyJSON(opts.Stdout, st)
		}
		fmt.Fprintf(opts.Stdout, "Feishu Outbound Status (enabled=%v, policy=%s, rate=%d/min, pending=%d)\n",
			st.Enabled, st.BotPolicyMode, st.RateLimitPerMin, st.PendingCount)
		fmt.Fprintf(opts.Stdout, "  Owner OpenID : %s\n", emptyFallback(st.OwnerOpenID, "-"))
		fmt.Fprintf(opts.Stdout, "  Allow Chats  : %d\n", len(st.BotAllowChats))
		fmt.Fprintf(opts.Stdout, "  Exclude Chats: %d\n", len(st.ExcludeChats))
		for _, s := range st.Senders {
			fmt.Fprintf(opts.Stdout, "  Sender %-12s identity=%-4s ready=%v account=%s %s\n",
				s.Name, s.Identity, s.Ready, emptyFallback(s.AccountName, "-"), s.Message)
		}
		return nil

	case "approvals":
		fs := flag.NewFlagSet("feishu outbound approvals", flag.ContinueOnError)
		fs.SetOutput(opts.Stderr)
		statusFilter := fs.String("status", "pending_approval", "filter: pending_approval | sent | rejected | all")
		limit := fs.Int("limit", 20, "max entries")
		asJSON := fs.Bool("json", false, "print raw JSON")
		token := fs.String("token", opts.AdminToken, "optional admin bearer token")
		if err := fs.Parse(args); err != nil {
			return err
		}
		opts.AdminToken = strings.TrimSpace(*token)
		var resp struct {
			Approvals []core.OutboundApproval `json:"approvals"`
		}
		path := fmt.Sprintf("/api/v1/feishu/outbound/approvals?status=%s&limit=%d", url.QueryEscape(*statusFilter), *limit)
		if err := opts.doJSONWithHeaders(ctx, http.MethodGet, path, nil, map[string]string{"X-Axon-Caller": "cli"}, &resp); err != nil {
			return err
		}
		if *asJSON {
			return writePrettyJSON(opts.Stdout, resp)
		}
		fmt.Fprintf(opts.Stdout, "Outbound Approvals (count=%d)\n", len(resp.Approvals))
		for _, a := range resp.Approvals {
			fmt.Fprintf(opts.Stdout, "  %s  %-16s  [%s] %s (%s)  %q\n",
				a.ID, a.Status, a.Identity, emptyFallback(a.TargetName, "-"), a.TargetID, core.OutboundContentPreview(a.Request, 60))
		}
		return nil

	case "approve", "reject":
		fs := flag.NewFlagSet("feishu outbound "+sub, flag.ContinueOnError)
		fs.SetOutput(opts.Stderr)
		reason := fs.String("reason", "", "optional reject reason")
		asJSON := fs.Bool("json", false, "print raw JSON")
		token := fs.String("token", opts.AdminToken, "optional admin bearer token")
		if err := fs.Parse(args); err != nil {
			return err
		}
		opts.AdminToken = strings.TrimSpace(*token)
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: axon feishu outbound %s <approval_id>", sub)
		}
		id := strings.TrimSpace(fs.Arg(0))
		var resp map[string]any
		body := map[string]string{}
		if sub == "reject" && strings.TrimSpace(*reason) != "" {
			body["reason"] = strings.TrimSpace(*reason)
		}
		path := fmt.Sprintf("/api/v1/feishu/outbound/approvals/%s/%s", url.PathEscape(id), sub)
		if err := opts.doJSONWithHeaders(ctx, http.MethodPost, path, body, map[string]string{"X-Axon-Caller": "cli"}, &resp); err != nil {
			return err
		}
		if *asJSON {
			return writePrettyJSON(opts.Stdout, resp)
		}
		fmt.Fprintf(opts.Stdout, "Outbound approval %s: %sd\n", id, sub)
		return nil

	case "audit":
		fs := flag.NewFlagSet("feishu outbound audit", flag.ContinueOnError)
		fs.SetOutput(opts.Stderr)
		limit := fs.Int("limit", 20, "max entries")
		asJSON := fs.Bool("json", false, "print raw JSON")
		token := fs.String("token", opts.AdminToken, "optional admin bearer token")
		if err := fs.Parse(args); err != nil {
			return err
		}
		opts.AdminToken = strings.TrimSpace(*token)
		var resp struct {
			Records []core.OutboundAuditRecord `json:"records"`
		}
		path := fmt.Sprintf("/api/v1/feishu/outbound/audit?limit=%d", *limit)
		if err := opts.doJSONWithHeaders(ctx, http.MethodGet, path, nil, map[string]string{"X-Axon-Caller": "cli"}, &resp); err != nil {
			return err
		}
		if *asJSON {
			return writePrettyJSON(opts.Stdout, resp)
		}
		fmt.Fprintf(opts.Stdout, "Outbound Audit (count=%d)\n", len(resp.Records))
		for _, r := range resp.Records {
			fmt.Fprintf(opts.Stdout, "  %s  %-16s  [%s/%s] %s  msg=%s  %q\n",
				r.CreatedAt.Format("01-02 15:04:05"), r.Status, r.CallerType, r.Identity,
				emptyFallback(r.TargetName, r.TargetID), emptyFallback(r.SentMessageID, "-"), r.ContentPreview)
		}
		return nil

	default:
		return fmt.Errorf("unknown outbound subcommand %q (expected: status | approvals | approve | reject | audit)", sub)
	}
}

func readContentArg(val string, stdin io.Reader) (string, error) {
	if val == "-" {
		if stdin == nil {
			stdin = os.Stdin
		}
		b, err := io.ReadAll(stdin)
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		return string(b), nil
	}
	if strings.HasPrefix(val, "@") && len(val) > 1 {
		cand := val[1:]
		// Only treat @path as a file reference when it has no whitespace and actually exists on disk,
		// so leading @mentions like `--text "@Alice please review"` are sent as literal text.
		if !strings.ContainsAny(cand, " \t\r\n") {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				b, rErr := os.ReadFile(cand)
				if rErr != nil {
					return "", fmt.Errorf("read file %s: %w", cand, rErr)
				}
				return string(b), nil
			}
		}
	}
	return val, nil
}
