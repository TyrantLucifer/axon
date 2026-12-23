package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const defaultServerAddr = "http://127.0.0.1:7788"

var globalAddrFlag string

type clientConfig struct {
	Addr string `json:"addr,omitempty"`
	Host string `json:"host,omitempty"`
}

func clientConfigPath() string {
	if custom := strings.TrimSpace(os.Getenv("AXON_CLIENT_CONFIG")); custom != "" {
		return custom
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".axon", "client.json")
}

func loadClientConfig() clientConfig {
	p := clientConfigPath()
	if p == "" {
		return clientConfig{}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return clientConfig{}
	}
	var cfg clientConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return clientConfig{}
	}
	return cfg
}

func saveClientConfig(cfg clientConfig) error {
	p := clientConfigPath()
	if p == "" {
		return fmt.Errorf("cannot determine home directory for client config")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return os.WriteFile(p, raw, 0o600)
}

func normalizeServerAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}

func resolveBaseAddr() (addr string, source string) {
	if s := normalizeServerAddr(globalAddrFlag); s != "" {
		return s, "flag (--addr)"
	}
	if s := normalizeServerAddr(os.Getenv("AXON_ADDR")); s != "" {
		return s, "env (AXON_ADDR)"
	}
	cfg := loadClientConfig()
	if s := normalizeServerAddr(cfg.Addr); s != "" {
		return s, clientConfigPath()
	}
	return defaultServerAddr, "default"
}

func baseAddr() string {
	addr, _ := resolveBaseAddr()
	return addr
}

// extractGlobalFlags strips leading `--addr <url>` / `--addr=<url>` before the subcommand.
func extractGlobalFlags(args []string) []string {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--addr" && i+1 < len(args) {
			globalAddrFlag = args[i+1]
			i += 2
			continue
		}
		if strings.HasPrefix(a, "--addr=") {
			globalAddrFlag = strings.TrimPrefix(a, "--addr=")
			i++
			continue
		}
		break
	}
	return args[i:]
}

func runConfig(args []string) {
	if len(args) == 0 || args[0] == "show" || args[0] == "get" {
		addr, src := resolveBaseAddr()
		cfg := loadClientConfig()
		fmt.Printf("Config file : %s\n", clientConfigPath())
		fmt.Printf("Server addr : %s  (source: %s)\n", addr, src)
		host := cfg.Host
		if host == "" {
			host = defaultLocalHostTag() + " (auto)"
		}
		fmt.Printf("Host label  : %s\n", host)
		return
	}

	switch args[0] {
	case "set":
		if len(args) < 3 {
			fatalf("usage: axon config set <addr|host> <value>")
		}
		key := strings.ToLower(strings.TrimSpace(args[1]))
		val := strings.TrimSpace(args[2])
		cfg := loadClientConfig()
		switch key {
		case "addr", "server", "url":
			cfg.Addr = normalizeServerAddr(val)
			if cfg.Addr == "" {
				fatalf("addr must not be empty")
			}
		case "host":
			cfg.Host = sanitizeHostSegment(val, "")
			if cfg.Host == "" {
				fatalf("host must contain letters or digits")
			}
		default:
			fatalf("unknown config key %q (supported: addr, host)", key)
		}
		if err := saveClientConfig(cfg); err != nil {
			fatalf("save config: %v", err)
		}
		fmt.Printf("Saved %s in %s\n", key, clientConfigPath())

	case "unset", "clear", "reset":
		if len(args) < 2 {
			fatalf("usage: axon config unset <addr|host>")
		}
		key := strings.ToLower(strings.TrimSpace(args[1]))
		cfg := loadClientConfig()
		switch key {
		case "addr", "server", "url":
			cfg.Addr = ""
		case "host":
			cfg.Host = ""
		default:
			fatalf("unknown config key %q (supported: addr, host)", key)
		}
		if err := saveClientConfig(cfg); err != nil {
			fatalf("save config: %v", err)
		}
		fmt.Printf("Cleared %s in %s\n", key, clientConfigPath())

	default:
		fatalf("unknown config action %q (supported: show, set, unset)", args[0])
	}
}
