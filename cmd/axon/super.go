package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

type multiStringFlag []string

func (m *multiStringFlag) String() string { return strings.Join(*m, ", ") }
func (m *multiStringFlag) Set(v string) error {
	if s := strings.TrimSpace(v); s != "" {
		*m = append(*m, s)
	}
	return nil
}

func runSuper(args []string) {
	if len(args) == 0 {
		printSuperUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "spawn":
		runSuperSpawn(args[1:])
	case "status":
		runSuperStatus()
	case "send":
		runSuperSend(args[1:])
	case "reply":
		runSuperReply(args[1:])
	case "handover":
		runSuperHandover(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown super subcommand: %s\n\n", args[0])
		printSuperUsage()
		os.Exit(1)
	}
}

func printSuperUsage() {
	fmt.Println(`Usage (Chief-of-Staff Router Control Plane):
  axon super spawn [--preset P] [--worker W] [--model M] [--thinking L] [--reason R] [--node N] [--dir D] [--request-id ID] "<task>"
      Spawn a background specialist worker linked to the current Super Chat session.
      Reuse the same --request-id for retries of one delegation. A deferred task resumes automatically.
  axon super status
      Print active delegations, pending decision cards, and context utilization.
  axon super send <child_session_id> "<follow-up>"
      Send a follow-up prompt to a delegated worker session.
  axon super reply [--title T] [--topic K] [--case C] [--opt "A" --opt "B"] [--ack-opt "确认知悉并归档"] [--check] "<summary>"
      Emit a structured 3-line decision card (--opt / --ack-opt) or mandatory checklist (--check) to Super Chat.
  axon super handover
      Compact and hand over the Super Chat context cleanly into memory.`)
}

func doSuperRequest(method, url string, body []byte, timeout time.Duration) (*http.Response, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, bodyReader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sid := strings.TrimSpace(os.Getenv("AXON_SESSION_ID")); sid != "" {
		req.Header.Set("X-Axon-Session-ID", sid)
	}
	if z := strings.TrimSpace(os.Getenv("AXON_SESSION_ZONE")); z != "" {
		req.Header.Set("X-Axon-Session-Zone", z)
	}
	attachCLIAuth(req)
	client := &http.Client{Timeout: timeout}
	return client.Do(req)
}

func resolveSuperSessionID() string {
	if sid := strings.TrimSpace(os.Getenv("AXON_SESSION_ID")); sid != "" {
		return sid
	}
	resp, err := doSuperRequest(http.MethodGet, baseAddr()+"/api/v1/super/overview", nil, 5*time.Second)
	if err != nil {
		fatalf("resolve super session: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		fatalf("resolve super session failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var ov core.SuperOverview
	if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil || ov.Session.ID == "" {
		fatalf("failed to resolve super session")
	}
	return ov.Session.ID
}

func runSuperSpawn(args []string) {
	fs := flag.NewFlagSet("super spawn", flag.ExitOnError)
	requestID := fs.String("request-id", "", "stable identifier for retries of this delegation in the parent session")
	preset := fs.String("preset", "", "specialist preset id or alias (e.g. review, triage, arch, doc)")
	workerName := fs.String("worker", "", "explicit worker adapter (codex, pi, gemini, claude)")
	modelName := fs.String("model", "", "optional model override (e.g. gpt-5.4, gemini-2.5-pro)")
	thinkingLevel := fs.String("thinking", "", "optional thinking level (off, low, medium, high, max)")
	reason := fs.String("reason", "", "concise routing rationale explaining why this engine/model was chosen")
	nodeID := fs.String("node", "", "target compute node id (optional, defaults to local)")
	workdir := fs.String("dir", "", "target working directory (optional)")
	sessionID := fs.String("session", "", "parent session id (defaults to $AXON_SESSION_ID or Super Chat)")
	_ = fs.Parse(args)

	task := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if task == "" {
		fatalf("usage: axon super spawn [--request-id ID] [--preset review] [--worker codex] [--model gpt-5.4] \"<task>\"")
	}
	parentID := strings.TrimSpace(*sessionID)
	if parentID == "" {
		parentID = resolveSuperSessionID()
	}

	body, _ := json.Marshal(map[string]string{
		"request_id":     strings.TrimSpace(*requestID),
		"preset_id":      strings.TrimSpace(*preset),
		"worker":         strings.TrimSpace(*workerName),
		"model":          strings.TrimSpace(*modelName),
		"thinking_level": strings.TrimSpace(*thinkingLevel),
		"routing_reason": strings.TrimSpace(*reason),
		"node_id":        strings.TrimSpace(*nodeID),
		"workdir":        strings.TrimSpace(*workdir),
		"task":           task,
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/sessions/"+parentID+"/delegate", body, 30*time.Second)
	if err != nil {
		fatalf("super spawn: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("super spawn failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	fmt.Println(string(bytes.TrimSpace(raw)))
}

func runSuperStatus() {
	resp, err := doSuperRequest(http.MethodGet, baseAddr()+"/api/v1/super/overview", nil, 5*time.Second)
	if err != nil {
		fatalf("super status: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("super status failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		fmt.Println(pretty.String())
	} else {
		fmt.Println(string(raw))
	}
}

func runSuperSend(args []string) {
	if len(args) < 2 {
		fatalf("usage: axon super send <child_session_id> <text...>")
	}
	body, _ := json.Marshal(map[string]string{
		"text":    strings.Join(args[1:], " "),
		"surface": "tui",
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/sessions/"+args[0]+"/prompt", body, 30*time.Second)
	if err != nil {
		fatalf("super send: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(resp.Body)
		fatalf("super send failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("Sent follow-up to %s\n", args[0])
}

func runSuperReply(args []string) {
	fs := flag.NewFlagSet("super reply", flag.ExitOnError)
	title := fs.String("title", "", "short card title")
	topic := fs.String("topic", "", "optional topic key")
	caseID := fs.String("case", "", "optional World Model case id")
	check := fs.Bool("check", false, "emit mandatory confirmation --check card (never auto-receded)")
	sessionID := fs.String("session", "", "target session id (defaults to $AXON_SESSION_ID or Super Chat)")
	var opts multiStringFlag
	fs.Var(&opts, "opt", "clickable option label (repeat for multiple choices)")
	var ackOpts multiStringFlag
	fs.Var(&ackOpts, "ack-opt", "clickable silent-ack/archive option label (resolves without waking SuperBrain)")
	_ = fs.Parse(args)

	summary := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if summary == "" {
		// Allow piped stdin (e.g., heredoc `axon super reply --opt A --opt B <<'EOF'`).
		if st, err := os.Stdin.Stat(); err == nil && (st.Mode()&os.ModeCharDevice) == 0 {
			raw, _ := io.ReadAll(os.Stdin)
			summary = strings.TrimSpace(string(raw))
		}
	}
	if summary == "" {
		fatalf("usage: axon super reply [--title T] [--case C] [--opt \"A\" --opt \"B\"] [--ack-opt \"确认知悉并归档\"] [--check] \"<summary>\"")
	}
	summary = strings.ReplaceAll(summary, `\n`, "\n")
	sid := strings.TrimSpace(*sessionID)
	if sid == "" {
		sid = resolveSuperSessionID()
	}

	kind := core.DecisionKindOpt
	if *check {
		kind = core.DecisionKindCheck
	}
	cardOpts := make([]core.DecisionOption, 0, len(opts)+len(ackOpts))
	for i, lbl := range opts {
		style := "default"
		if i == 0 {
			style = "primary"
		}
		cardOpts = append(cardOpts, core.DecisionOption{
			Key:    fmt.Sprintf("opt_%d", i+1),
			Label:  lbl,
			Style:  style,
			Effect: core.DecisionEffectExecute,
		})
	}
	for i, lbl := range ackOpts {
		cardOpts = append(cardOpts, core.DecisionOption{
			Key:    fmt.Sprintf("ack_%d", i+1),
			Label:  lbl,
			Style:  "default",
			Effect: core.DecisionEffectAck,
		})
	}
	if kind == core.DecisionKindCheck && len(cardOpts) == 0 {
		cardOpts = []core.DecisionOption{
			{Key: "confirm", Label: "确认继续", Style: "primary", Effect: core.DecisionEffectExecute},
			{Key: "hold", Label: "暂缓", Style: "default", Effect: core.DecisionEffectAck},
		}
	}

	body, _ := json.Marshal(core.DecisionCard{
		SessionID: sid,
		CaseID:    strings.TrimSpace(*caseID),
		Kind:      kind,
		Title:     strings.TrimSpace(*title),
		Summary:   summary,
		Options:   cardOpts,
		Topic:     strings.TrimSpace(*topic),
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/super/decisions", body, 30*time.Second)
	if err != nil {
		fatalf("super reply: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("super reply failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	fmt.Println(string(bytes.TrimSpace(raw)))
}

func runSuperHandover(args []string) {
	fs := flag.NewFlagSet("super handover", flag.ExitOnError)
	sessionID := fs.String("session", "", "target session id")
	_ = fs.Parse(args)
	sid := strings.TrimSpace(*sessionID)
	if sid == "" {
		sid = resolveSuperSessionID()
	}
	body, _ := json.Marshal(map[string]string{"session_id": sid})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/super/handover", body, 30*time.Second)
	if err != nil {
		fatalf("super handover: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("super handover failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	fmt.Println(string(bytes.TrimSpace(raw)))
}
