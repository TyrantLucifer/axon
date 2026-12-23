package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
)

// inspectSessionCompactions scans a native session JSONL log for explicit context compaction / checkpoint events
// across Agy (CHECKPOINT), Pi (compaction), Codex (compacted / context_compacted), and Claude (compact_boundary).
func inspectSessionCompactions(path, adapter string) *CompactionInfo {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var (
		info          CompactionInfo
		awaitingAfter bool
		prevCtx       int64
	)

	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && trimmed[0] == '{' {
				switch adapter {
				case "agy":
					if bytes.Contains(trimmed, []byte(`"CHECKPOINT"`)) || (awaitingAfter && bytes.Contains(trimmed, []byte(`"PLANNER_RESPONSE"`))) {
						var row struct {
							Type            string `json:"type"`
							CreatedAt       string `json:"created_at"`
							Timestamp       string `json:"timestamp"`
							InputTokens     int64  `json:"input_tokens"`
							CacheReadTokens int64  `json:"cache_read_tokens"`
							CacheWrite      int64  `json:"cache_creation_input_tokens"`
							OutputTokens    int64  `json:"output_tokens"`
						}
						if json.Unmarshal(trimmed, &row) == nil {
							if row.Type == "CHECKPOINT" {
								info.Count++
								if row.CreatedAt != "" {
									info.LastAt = row.CreatedAt
								} else if row.Timestamp != "" {
									info.LastAt = row.Timestamp
								}
								info.TokensBefore = row.InputTokens + row.CacheReadTokens + row.CacheWrite
								info.TokensAfter = row.OutputTokens
								awaitingAfter = true
							} else if awaitingAfter && row.Type == "PLANNER_RESPONSE" {
								if ctx := row.InputTokens + row.CacheReadTokens + row.CacheWrite; ctx > 0 {
									info.TokensAfter = ctx
									awaitingAfter = false
								}
							}
						}
					}

				case "pi":
					if bytes.Contains(trimmed, []byte(`"compaction"`)) || bytes.Contains(trimmed, []byte(`"usage"`)) {
						var row struct {
							Type         string `json:"type"`
							Timestamp    string `json:"timestamp"`
							TokensBefore int64  `json:"tokensBefore"`
							Message      *struct {
								Role  string `json:"role"`
								Usage *struct {
									Input      int64 `json:"input"`
									CacheRead  int64 `json:"cacheRead"`
									CacheWrite int64 `json:"cacheWrite"`
								} `json:"usage"`
							} `json:"message"`
						}
						if json.Unmarshal(trimmed, &row) == nil {
							if row.Type == "compaction" {
								info.Count++
								if row.Timestamp != "" {
									info.LastAt = row.Timestamp
								}
								if row.TokensBefore > 0 {
									info.TokensBefore = row.TokensBefore
								} else if prevCtx > 0 {
									info.TokensBefore = prevCtx
								}
								info.TokensAfter = 0
								awaitingAfter = true
							} else if row.Message != nil && row.Message.Usage != nil {
								ctx := row.Message.Usage.Input + row.Message.Usage.CacheRead + row.Message.Usage.CacheWrite
								if ctx > 0 {
									prevCtx = ctx
									if awaitingAfter {
										info.TokensAfter = ctx
										awaitingAfter = false
									}
								}
							}
						}
					}

				case "codex":
					if bytes.Contains(trimmed, []byte(`"compacted"`)) ||
						bytes.Contains(trimmed, []byte(`"context_compacted"`)) ||
						bytes.Contains(trimmed, []byte(`"token_count"`)) {
						var env struct {
							Timestamp string          `json:"timestamp"`
							Type      string          `json:"type"`
							Payload   json.RawMessage `json:"payload"`
						}
						if json.Unmarshal(trimmed, &env) == nil {
							if env.Type == "compacted" {
								info.Count++
								info.LastAt = env.Timestamp
								if prevCtx > 0 {
									info.TokensBefore = prevCtx
								}
								info.TokensAfter = 0
								awaitingAfter = true
							} else if env.Type == "event_msg" {
								var ev struct {
									Type string `json:"type"`
									Info *struct {
										LastTokenUsage *struct {
											InputTokens int64 `json:"input_tokens"`
										} `json:"last_token_usage"`
									} `json:"info"`
								}
								if json.Unmarshal(env.Payload, &ev) == nil {
									if ev.Type == "context_compacted" {
										info.Count++
										info.LastAt = env.Timestamp
										if prevCtx > 0 {
											info.TokensBefore = prevCtx
										}
										info.TokensAfter = 0
										awaitingAfter = true
									} else if ev.Type == "token_count" && ev.Info != nil && ev.Info.LastTokenUsage != nil && ev.Info.LastTokenUsage.InputTokens > 0 {
										ctx := ev.Info.LastTokenUsage.InputTokens
										if awaitingAfter {
											info.TokensAfter = ctx
											awaitingAfter = false
										}
										prevCtx = ctx
									}
								}
							}
						}
					}

				case "claude":
					if bytes.Contains(trimmed, []byte(`"compact_boundary"`)) || bytes.Contains(trimmed, []byte(`"usage"`)) {
						var row struct {
							Type            string `json:"type"`
							Subtype         string `json:"subtype"`
							Timestamp       string `json:"timestamp"`
							CompactMetadata *struct {
								PreTokens int64 `json:"preTokens"`
							} `json:"compactMetadata"`
							Message *struct {
								Usage *struct {
									Input      int64 `json:"input_tokens"`
									CacheRead  int64 `json:"cache_read_input_tokens"`
									CacheWrite int64 `json:"cache_creation_input_tokens"`
								} `json:"usage"`
							} `json:"message"`
						}
						if json.Unmarshal(trimmed, &row) == nil {
							if row.Type == "system" && row.Subtype == "compact_boundary" {
								info.Count++
								info.LastAt = row.Timestamp
								if row.CompactMetadata != nil && row.CompactMetadata.PreTokens > 0 {
									info.TokensBefore = row.CompactMetadata.PreTokens
								} else if prevCtx > 0 {
									info.TokensBefore = prevCtx
								}
								info.TokensAfter = 0
								awaitingAfter = true
							} else if row.Message != nil && row.Message.Usage != nil {
								ctx := row.Message.Usage.Input + row.Message.Usage.CacheRead + row.Message.Usage.CacheWrite
								if ctx > 0 {
									prevCtx = ctx
									if awaitingAfter {
										info.TokensAfter = ctx
										awaitingAfter = false
									}
								}
							}
						}
					}
				}
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}

	if info.Count == 0 {
		return nil
	}
	return &info
}
