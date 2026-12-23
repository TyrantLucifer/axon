package main

import (
	"bytes"
	"encoding/json"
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

func runWorld(args []string) {
	if len(args) == 0 {
		printWorldUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "overview", "status":
		runWorldOverview(args[1:])
	case "cases", "ls":
		runWorldCases(args[1:])
	case "case", "show", "get":
		runWorldCase(args[1:])
	case "link":
		runWorldLink(args[1:])
	case "merge":
		runWorldMerge(args[1:])
	case "resolve", "close":
		runWorldResolve(args[1:])
	case "ask":
		runWorldAsk(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown world subcommand: %s\n\n", args[0])
		printWorldUsage()
		os.Exit(1)
	}
}

func printWorldUsage() {
	fmt.Println(`Usage (Canonical World Model Control Plane):
  axon world overview [--zone corp|personal] [--json]
      Show the live World Board overview (active counts, pending decisions, active cases).
  axon world cases [--status active|all|...] [--kind K] [--query Q] [--zone Z] [--limit N] [--json]
      List or search cases in the Canonical World Model.
  axon world case <case_id> [--json]
      Show full case details, evidence timeline, and causal relations.
  axon world link <case_id> <target_case_id> --rel <relation> [--evidence "..."]
      Link two cases (same_incident | same_root_cause | risk_cluster | follow_up_of | blocks | related).
  axon world merge <src_case_id> <dst_case_id> [--rel same_incident] [--evidence "..."]
      Merge a duplicate/child case into a canonical target case.
  axon world resolve <case_id> [--status resolved|archived] [--note "..."]
      Resolve or archive a case with an optional closing note.
  axon world ask <session_id> "<question>"
      Send a follow-up question or nudge to any active execution session.`)
}

// reorderWorldFlags allows flags to appear either before or after positional arguments
// (e.g. `axon world link c1 c2 --rel follow_up_of --evidence "..."`).
func reorderWorldFlags(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			name := strings.TrimLeft(a, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				flags = append(flags, a)
				continue
			}
			flags = append(flags, a)
			if !boolFlags[name] && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func runWorldOverview(args []string) {
	fs := flag.NewFlagSet("world overview", flag.ExitOnError)
	zone := fs.String("zone", "", "compliance zone (corp | personal)")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = fs.Parse(reorderWorldFlags(args, map[string]bool{"json": true}))

	u := baseAddr() + "/api/v1/world/overview"
	z := strings.TrimSpace(*zone)
	if z == "" {
		z = strings.TrimSpace(os.Getenv("AXON_SESSION_ZONE"))
	}
	if z != "" {
		u += "?zone=" + url.QueryEscape(z)
	}
	resp, err := doSuperRequest(http.MethodGet, u, nil, 10*time.Second)
	if err != nil {
		fatalf("world overview: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world overview failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		printPrettyJSON(raw)
		return
	}
	var ov core.WorldOverview
	if err := json.Unmarshal(raw, &ov); err != nil {
		fatalf("decode world overview: %v", err)
	}
	fmt.Printf("World Board [zone=%s] · Active=%d (WaitingUser=%d, Investigating=%d, Open=%d) · Resolved24h=%d · Relations=%d\n",
		ov.Zone, ov.Counts.Active, ov.Counts.WaitingUser, ov.Counts.Investigating, ov.Counts.Open, ov.Counts.Resolved24h, ov.Counts.Relations)
	if len(ov.PendingDecisions) > 0 {
		fmt.Printf("\nPending Decisions (%d):\n", len(ov.PendingDecisions))
		for _, d := range ov.PendingDecisions {
			fmt.Printf("  - [%s] %s (%s)\n", d.ID, d.Title, d.Kind)
		}
	}
	if len(ov.Cases) > 0 {
		fmt.Printf("\nCases (%d):\n", len(ov.Cases))
		for _, c := range ov.Cases {
			printCaseLine(c)
		}
	}
}

func runWorldCases(args []string) {
	fs := flag.NewFlagSet("world cases", flag.ExitOnError)
	status := fs.String("status", "active", "status filter: active | all | open,investigating,waiting_user,resolved,archived")
	kind := fs.String("kind", "", "case kind filter (incident|coding|rsi|group_topic|research|general)")
	query := fs.String("query", "", "search query")
	qShort := fs.String("q", "", "search query (alias for --query)")
	zone := fs.String("zone", "", "compliance zone (corp | personal)")
	limit := fs.Int("limit", 50, "max cases to return")
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = fs.Parse(reorderWorldFlags(args, map[string]bool{"json": true}))

	qVal := strings.TrimSpace(*query)
	if qVal == "" {
		qVal = strings.TrimSpace(*qShort)
	}
	params := url.Values{}
	z := strings.TrimSpace(*zone)
	if z == "" {
		z = strings.TrimSpace(os.Getenv("AXON_SESSION_ZONE"))
	}
	if z != "" {
		params.Set("zone", z)
	}
	if st := strings.TrimSpace(*status); st != "" {
		params.Set("status", st)
		if strings.EqualFold(st, "all") {
			params.Set("include_closed", "true")
		}
	}
	if k := strings.TrimSpace(*kind); k != "" {
		params.Set("kind", k)
	}
	if qVal != "" {
		params.Set("q", qVal)
	}
	if *limit > 0 {
		params.Set("limit", fmt.Sprintf("%d", *limit))
	}

	u := baseAddr() + "/api/v1/world/cases"
	if enc := params.Encode(); enc != "" {
		u += "?" + enc
	}
	resp, err := doSuperRequest(http.MethodGet, u, nil, 10*time.Second)
	if err != nil {
		fatalf("world cases: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world cases failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		printPrettyJSON(raw)
		return
	}
	var out struct {
		Cases []core.Case `json:"cases"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fatalf("decode world cases: %v", err)
	}
	if len(out.Cases) == 0 {
		fmt.Println("No matching cases.")
		return
	}
	for _, c := range out.Cases {
		printCaseLine(c)
	}
}

func runWorldCase(args []string) {
	fs := flag.NewFlagSet("world case", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "output raw JSON")
	_ = fs.Parse(reorderWorldFlags(args, map[string]bool{"json": true}))

	if fs.NArg() < 1 {
		fatalf("usage: axon world case <case_id> [--json]")
	}
	caseID := strings.TrimSpace(fs.Arg(0))
	resp, err := doSuperRequest(http.MethodGet, baseAddr()+"/api/v1/world/cases/"+url.PathEscape(caseID), nil, 10*time.Second)
	if err != nil {
		fatalf("world case: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world case failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if *asJSON {
		printPrettyJSON(raw)
		return
	}
	var detail core.CaseDetail
	if err := json.Unmarshal(raw, &detail); err != nil {
		fatalf("decode world case: %v", err)
	}
	c := detail.Case
	fmt.Printf("[%s] %s\n", c.ID, c.Title)
	fmt.Printf("  Zone: %s | Kind: %s | Status: %s | Priority: %s | Audience: %s\n", c.Zone, c.Kind, c.Status, c.Priority, c.Audience)
	if c.PrimarySessionID != "" {
		fmt.Printf("  Session: %s\n", c.PrimarySessionID)
	}
	if len(c.Entities) > 0 {
		fmt.Printf("  Entities: %s\n", strings.Join(c.Entities, ", "))
	}
	if c.Summary != "" {
		fmt.Printf("  Summary: %s\n", c.Summary)
	}
	if c.NextAction != "" {
		fmt.Printf("  Next Action: %s\n", c.NextAction)
	}
	if len(detail.Relations) > 0 {
		fmt.Printf("\nRelations (%d):\n", len(detail.Relations))
		for _, r := range detail.Relations {
			fmt.Printf("  - %s --[%s]--> %s (conf=%.2f) %s\n", r.CaseID, r.Relation, r.TargetCaseID, r.Confidence, r.Evidence)
		}
	}
	if len(detail.Events) > 0 {
		fmt.Printf("\nEvents (%d):\n", len(detail.Events))
		for _, ev := range detail.Events {
			ts := ev.OccurredAt.Format("01-02 15:04")
			fmt.Printf("  - [%s %s] %s\n", ts, ev.Kind, ev.Fact)
		}
	}
}

func runWorldLink(args []string) {
	fs := flag.NewFlagSet("world link", flag.ExitOnError)
	rel := fs.String("rel", "related", "relation type (same_incident|same_root_cause|risk_cluster|follow_up_of|blocks|related)")
	evidence := fs.String("evidence", "", "concise evidence explaining why these cases are linked")
	_ = fs.Parse(reorderWorldFlags(args, nil))

	if fs.NArg() < 2 {
		fatalf("usage: axon world link <case_id> <target_case_id> --rel <relation> [--evidence \"...\"]")
	}
	body, _ := json.Marshal(map[string]string{
		"case_id":        strings.TrimSpace(fs.Arg(0)),
		"target_case_id": strings.TrimSpace(fs.Arg(1)),
		"relation":       strings.TrimSpace(*rel),
		"evidence":       strings.TrimSpace(*evidence),
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/world/cases/link", body, 15*time.Second)
	if err != nil {
		fatalf("world link: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world link failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	printPrettyJSON(raw)
}

func runWorldMerge(args []string) {
	fs := flag.NewFlagSet("world merge", flag.ExitOnError)
	rel := fs.String("rel", string(core.CaseRelSameIncident), "merge relation (same_incident|same_root_cause)")
	evidence := fs.String("evidence", "", "concise evidence explaining why source is merged into target")
	_ = fs.Parse(reorderWorldFlags(args, nil))

	if fs.NArg() < 2 {
		fatalf("usage: axon world merge <src_case_id> <dst_case_id> [--rel same_incident] [--evidence \"...\"]")
	}
	body, _ := json.Marshal(map[string]string{
		"source_case_id": strings.TrimSpace(fs.Arg(0)),
		"target_case_id": strings.TrimSpace(fs.Arg(1)),
		"relation":       strings.TrimSpace(*rel),
		"evidence":       strings.TrimSpace(*evidence),
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/world/cases/merge", body, 15*time.Second)
	if err != nil {
		fatalf("world merge: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world merge failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	printPrettyJSON(raw)
}

func runWorldResolve(args []string) {
	fs := flag.NewFlagSet("world resolve", flag.ExitOnError)
	status := fs.String("status", string(core.CaseStatusResolved), "terminal status (resolved | archived)")
	note := fs.String("note", "", "closing resolution note")
	_ = fs.Parse(reorderWorldFlags(args, nil))

	if fs.NArg() < 1 {
		fatalf("usage: axon world resolve <case_id> [--status resolved|archived] [--note \"...\"]")
	}
	caseID := strings.TrimSpace(fs.Arg(0))
	body, _ := json.Marshal(map[string]string{
		"status": strings.TrimSpace(*status),
		"note":   strings.TrimSpace(*note),
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/world/cases/"+url.PathEscape(caseID)+"/resolve", body, 15*time.Second)
	if err != nil {
		fatalf("world resolve: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world resolve failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	printPrettyJSON(raw)
}

func runWorldAsk(args []string) {
	if len(args) < 2 {
		fatalf("usage: axon world ask <session_id> \"<question>\"")
	}
	sessionID := strings.TrimSpace(args[0])
	question := strings.TrimSpace(strings.Join(args[1:], " "))
	if sessionID == "" || question == "" {
		fatalf("usage: axon world ask <session_id> \"<question>\"")
	}
	body, _ := json.Marshal(map[string]string{
		"question": question,
	})
	resp, err := doSuperRequest(http.MethodPost, baseAddr()+"/api/v1/world/sessions/"+url.PathEscape(sessionID)+"/ask", body, 30*time.Second)
	if err != nil {
		fatalf("world ask: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		fatalf("world ask failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	fmt.Printf("Sent follow-up to session %s\n", sessionID)
}

func printCaseLine(c core.Case) {
	sessPart := ""
	if c.PrimarySessionID != "" {
		sessPart = " · sess=" + c.PrimarySessionID
	}
	fmt.Printf("- [%s] [%s|%s|%s] %s%s\n", c.ID, c.Status, c.Priority, c.Kind, c.Title, sessPart)
	if c.Summary != "" {
		fmt.Printf("    %s\n", c.Summary)
	}
	if c.NextAction != "" {
		fmt.Printf("    Next: %s\n", c.NextAction)
	}
}

func printPrettyJSON(raw []byte) {
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		fmt.Println(pretty.String())
		return
	}
	fmt.Println(string(bytes.TrimSpace(raw)))
}
