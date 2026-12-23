package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

func runProviders(args []string) {
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
		args = args[1:]
	}
	client := &http.Client{Timeout: 30 * time.Second}

	switch sub {
	case "list", "ls":
		resp, err := client.Get(baseAddr() + "/api/v1/providers")
		if err != nil {
			fatalf("fetch providers: %v", err)
		}
		defer resp.Body.Close()
		var ov core.ProvidersOverview
		if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil {
			fatalf("decode providers: %v", err)
		}
		if len(ov.Providers) == 0 {
			fmt.Println("No managed model providers yet. Run: axon providers import")
			return
		}
		fmt.Printf("%-20s %-20s %-8s %-8s %-7s %s\n", "ID", "PROTOCOL", "TIER", "MODELS", "SECRET", "BASE URL")
		for _, p := range ov.Providers {
			sec := "missing"
			if p.Auth.HasSecret {
				sec = p.Auth.SecretSource
			}
			fmt.Printf("%-20s %-20s %-8s %-8d %-7s %s\n", p.ID, p.Protocol, p.TrustTier, len(p.Models), sec, p.BaseURL)
		}

	case "targets":
		resp, err := client.Get(baseAddr() + "/api/v1/providers")
		if err != nil {
			fatalf("fetch provider targets: %v", err)
		}
		defer resp.Body.Close()
		var ov core.ProvidersOverview
		if err := json.NewDecoder(resp.Body).Decode(&ov); err != nil {
			fatalf("decode providers: %v", err)
		}
		fmt.Printf("%-10s %-18s %-12s %-18s %s\n", "TARGET", "AUTH STATE", "PROTECTED", "SYNCED", "DETAIL")
		for _, t := range ov.Targets {
			prot := "no"
			if t.ProtectedBySubscription {
				prot = "YES"
			}
			synced := strings.Join(t.SyncedProviderIDs, ",")
			if synced == "" {
				synced = "-"
			}
			fmt.Printf("%-10s %-18s %-12s %-18s %s\n", t.Name, t.AuthState, prot, synced, t.AuthDetail)
		}

	case "import":
		resp, err := client.Post(baseAddr()+"/api/v1/providers/import", "application/json", bytes.NewReader([]byte(`{}`)))
		if err != nil {
			fatalf("import providers: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			fatalf("import failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Result core.ProviderImportResult `json:"result"`
		}
		_ = json.Unmarshal(raw, &out)
		fmt.Printf("Imported %d new, updated %d existing from %v\n", len(out.Result.Imported), len(out.Result.Updated), out.Result.Sources)
		for _, p := range out.Result.Imported {
			fmt.Printf("  + %s (%s) -> %s [%d models]\n", p.ID, p.Protocol, p.BaseURL, len(p.Models))
		}
		for _, w := range out.Result.Warnings {
			fmt.Printf("  ! %s\n", w)
		}

	case "test":
		if len(args) < 1 {
			fatalf("usage: axon providers test <provider_id>")
		}
		id := args[0]
		resp, err := client.Post(baseAddr()+"/api/v1/providers/"+id+"/test", "application/json", nil)
		if err != nil {
			fatalf("test provider %s: %v", id, err)
		}
		defer resp.Body.Close()
		var res core.ProviderProbeResult
		if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
			fatalf("decode probe result: %v", err)
		}
		if res.OK {
			fmt.Printf("OK [%s] %s\n", res.ProviderID, res.Message)
		} else {
			fatalf("FAIL [%s] %s", res.ProviderID, res.Error)
		}

	case "sync":
		fs := flag.NewFlagSet("providers sync", flag.ExitOnError)
		targetsCSV := fs.String("target", "", "comma-separated target list (default: all safe targets; skips codex/agy/OAuth claude)")
		dryRun := fs.Bool("dry-run", false, "preview changes without writing files")
		allowOverride := fs.Bool("allow-override", false, "explicitly confirm overriding personal OAuth target")
		_ = fs.Parse(args)

		var targets []string
		for _, part := range strings.Split(*targetsCSV, ",") {
			if s := strings.TrimSpace(part); s != "" {
				targets = append(targets, s)
			}
		}
		payload, _ := json.Marshal(map[string]any{
			"targets":                     targets,
			"allow_subscription_override": *allowOverride,
		})
		endpoint := "/api/v1/providers/sync"
		if *dryRun {
			endpoint = "/api/v1/providers/sync/preview"
		}
		resp, err := client.Post(baseAddr()+endpoint, "application/json", bytes.NewReader(payload))
		if err != nil {
			fatalf("providers sync: %v", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			fatalf("sync failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		if *dryRun {
			var out struct {
				Plans []core.ProviderSyncPlan `json:"plans"`
			}
			_ = json.Unmarshal(raw, &out)
			for _, pl := range out.Plans {
				fmt.Printf("[%s] action=%s reason=%s\n", pl.Target, pl.Action, pl.Reason)
				for _, fc := range pl.Files {
					fmt.Printf("  - (%s) %s: %s\n", fc.Action, fc.Path, fc.Summary)
				}
				for _, w := range pl.Warnings {
					fmt.Printf("  ! %s\n", w)
				}
			}
			return
		}
		var out struct {
			Results []core.ProviderSyncResult `json:"results"`
		}
		_ = json.Unmarshal(raw, &out)
		for _, r := range out.Results {
			fmt.Printf("[%s] status=%s %s\n", r.Target, r.Status, r.Message)
			for _, w := range r.Warnings {
				fmt.Printf("  ! %s\n", w)
			}
		}

	case "restore":
		if len(args) < 1 {
			fatalf("usage: axon providers restore <claude|codex>")
		}
		target := args[0]
		resp, err := client.Post(baseAddr()+"/api/v1/providers/targets/"+target+"/restore", "application/json", nil)
		if err != nil {
			fatalf("restore %s: %v", target, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			fatalf("restore %s failed (%d): %s", target, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var out struct {
			Result core.ProviderRestoreResult `json:"result"`
		}
		_ = json.Unmarshal(raw, &out)
		fmt.Printf("[%s] status=%s %s\n", out.Result.Target, out.Result.Status, out.Result.Message)

	default:
		fatalf("unknown providers subcommand %q (expected: list | targets | import | test <id> | sync | restore <target>)", sub)
	}
}
