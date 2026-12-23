package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
)

// MediaEventData is the canonical JSON payload for EventWorkerMedia (`worker.media`).
type MediaEventData struct {
	MediaID  string `json:"media_id"`
	Kind     string `json:"kind"` // "image" | "video" | "audio"
	Path     string `json:"path"`
	MimeType string `json:"mime_type,omitempty"`
	Title    string `json:"title,omitempty"`
	Prompt   string `json:"prompt,omitempty"`
	Status   string `json:"status,omitempty"`
}

// CodexGeneratedMedia represents one image/video artifact produced by Codex in a thread.
type CodexGeneratedMedia struct {
	MediaID     string
	Kind        string
	Path        string
	Title       string
	Prompt      string
	CompletedAt time.Time
}

type codexMediaCacheEntry struct {
	path  string
	modNs int64
	size  int64
	items []CodexGeneratedMedia
}

var (
	codexMediaMu    sync.Mutex
	codexMediaCache = make(map[string]*codexMediaCacheEntry)
)

// SniffImageMimeType inspects raw file magic bytes and returns a canonical raster
// image MIME type when recognized, or "" otherwise.
func SniffImageMimeType(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	switch http.DetectContentType(sample) {
	case "image/jpeg":
		return "image/jpeg"
	case "image/png":
		return "image/png"
	case "image/webp":
		return "image/webp"
	case "image/gif":
		return "image/gif"
	case "image/bmp":
		return "image/bmp"
	default:
		return ""
	}
}

// CanonicalImageExt returns the standard file extension for a known image MIME type.
func CanonicalImageExt(mimeType string) string {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	case "image/bmp":
		return ".bmp"
	case "image/svg+xml":
		return ".svg"
	case "image/avif":
		return ".avif"
	default:
		return ""
	}
}

// DetectMediaFromBytes prefers sniffed raster image magic bytes over filename extension,
// falling back to DetectMediaKind for non-raster images (e.g. SVG/AVIF), video, and audio.
func DetectMediaFromBytes(p string, data []byte) (string, string) {
	if sniffed := SniffImageMimeType(data); sniffed != "" {
		return "image", sniffed
	}
	return DetectMediaKind(p)
}

func detectImageMimeType(raw []byte, declaredMime, path string) string {
	if sniffed := SniffImageMimeType(raw); sniffed != "" {
		return sniffed
	}
	if m := strings.TrimSpace(declaredMime); m != "" {
		return m
	}
	return guessImageMimeType(path)
}

// DetectMediaKind returns ("image"|"video"|"audio", mimeType) for supported media extensions.
func DetectMediaKind(p string) (string, string) {
	switch strings.ToLower(filepath.Ext(strings.TrimSpace(p))) {
	case ".png":
		return "image", "image/png"
	case ".jpg", ".jpeg":
		return "image", "image/jpeg"
	case ".webp":
		return "image", "image/webp"
	case ".gif":
		return "image", "image/gif"
	case ".svg":
		return "image", "image/svg+xml"
	case ".avif":
		return "image", "image/avif"
	case ".bmp":
		return "image", "image/bmp"
	case ".mp4", ".m4v":
		return "video", "video/mp4"
	case ".webm":
		return "video", "video/webm"
	case ".mov":
		return "video", "video/quicktime"
	case ".ogv":
		return "video", "video/ogg"
	case ".mp3":
		return "audio", "audio/mpeg"
	case ".wav":
		return "audio", "audio/wav"
	case ".ogg":
		return "audio", "audio/ogg"
	case ".m4a":
		return "audio", "audio/mp4"
	case ".flac":
		return "audio", "audio/flac"
	default:
		return "", ""
	}
}

// BuildMediaEvent creates a canonical EventWorkerMedia event.
func BuildMediaEvent(mediaID, kind, filePath, title, prompt string) core.CanonicalEvent {
	detKind, mimeType := DetectMediaKind(filePath)
	if kind == "" {
		kind = detKind
	}
	if kind == "" {
		kind = "image"
	}
	if title == "" {
		switch kind {
		case "video":
			title = "AI 生成视频"
		case "audio":
			title = "AI 生成音频"
		default:
			title = "AI 生成图片"
		}
	}
	if mediaID == "" {
		mediaID = filepath.Base(filePath)
	}
	return core.CanonicalEvent{
		Type: core.EventWorkerMedia,
		Payload: marshalPayload(MediaEventData{
			MediaID:  mediaID,
			Kind:     kind,
			Path:     filePath,
			MimeType: mimeType,
			Title:    title,
			Prompt:   strings.TrimSpace(prompt),
			Status:   "completed",
		}),
	}
}

// LoadCodexGeneratedMedia finds all generated images/videos for a Codex thread from its rollout JSONL
// and `~/.codex/generated_images/<threadID>/`, using an mtime+size cache.
func LoadCodexGeneratedMedia(threadID string) []CodexGeneratedMedia {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}

	var items []CodexGeneratedMedia
	seenPaths := make(map[string]bool)

	if rolloutPath := findCodexRolloutPath(home, threadID); rolloutPath != "" {
		if info, err := os.Stat(rolloutPath); err == nil && !info.IsDir() && info.Size() > 0 {
			modNs := info.ModTime().UnixNano()
			size := info.Size()

			codexMediaMu.Lock()
			ent, cached := codexMediaCache[threadID]
			if cached && ent.path == rolloutPath && ent.modNs == modNs && ent.size == size {
				items = append(items, ent.items...)
				codexMediaMu.Unlock()
			} else {
				codexMediaMu.Unlock()
				parsed := parseCodexRolloutMediaFile(rolloutPath)
				codexMediaMu.Lock()
				if len(codexMediaCache) > 64 {
					codexMediaCache = make(map[string]*codexMediaCacheEntry)
				}
				codexMediaCache[threadID] = &codexMediaCacheEntry{
					path:  rolloutPath,
					modNs: modNs,
					size:  size,
					items: parsed,
				}
				codexMediaMu.Unlock()
				items = append(items, parsed...)
			}
		}
	}
	for _, it := range items {
		seenPaths[it.Path] = true
	}

	// Fallback: also scan ~/.codex/generated_images/<threadID>/ directly for any saved media files.
	genDir := filepath.Join(home, ".codex", "generated_images", threadID)
	if entries, err := os.ReadDir(genDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			full := filepath.Join(genDir, ent.Name())
			if seenPaths[full] {
				continue
			}
			kind, _ := DetectMediaKind(full)
			if kind == "" {
				continue
			}
			var ts time.Time
			if info, err := ent.Info(); err == nil {
				ts = info.ModTime().UTC()
			}
			items = append(items, CodexGeneratedMedia{
				MediaID:     strings.TrimSuffix(ent.Name(), filepath.Ext(ent.Name())),
				Kind:        kind,
				Path:        full,
				Title:       "AI 生成图片",
				CompletedAt: ts,
			})
			seenPaths[full] = true
		}
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].CompletedAt.Before(items[j].CompletedAt)
	})
	return items
}

func findCodexRolloutPath(home, threadID string) string {
	root := filepath.Join(home, ".codex", "sessions")
	var found string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if strings.Contains(d.Name(), threadID) && strings.HasSuffix(d.Name(), ".jsonl") {
			found = p
			return io.EOF
		}
		return nil
	})
	return found
}

func parseCodexRolloutMediaFile(path string) []CodexGeneratedMedia {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var out []CodexGeneratedMedia
	seen := make(map[string]bool)
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := bytes.TrimSpace(line)
			// Fast pre-filter: only unmarshal lines mentioning savedPath / saved_path / image_gen / video_gen.
			if len(trimmed) > 0 && trimmed[0] == '{' &&
				(bytes.Contains(trimmed, []byte(`"savedPath"`)) ||
					bytes.Contains(trimmed, []byte(`"saved_path"`)) ||
					bytes.Contains(trimmed, []byte(`"image_gen.generation"`)) ||
					bytes.Contains(trimmed, []byte(`"video_gen`))) {
				var env struct {
					Timestamp string `json:"timestamp"`
					Type      string `json:"type"`
					Payload   struct {
						Type          string `json:"type"`
						CompletedAtMs int64  `json:"completed_at_ms"`
						Item          struct {
							ID                 string `json:"id"`
							Type               string `json:"type"`
							Kind               string `json:"kind"`
							Status             string `json:"status"`
							SavedPath          string `json:"savedPath"`
							SavedPathSnake     string `json:"saved_path"`
							RevisedPrompt      string `json:"revisedPrompt"`
							RevisedPromptSnake string `json:"revised_prompt"`
						} `json:"item"`
					} `json:"payload"`
				}
				if json.Unmarshal(trimmed, &env) == nil && env.Payload.Type == "item_completed" {
					it := env.Payload.Item
					saved := firstNonEmpty(it.SavedPath, it.SavedPathSnake)
					if saved != "" && !seen[saved] {
						if _, sErr := os.Stat(saved); sErr == nil {
							kind, _ := DetectMediaKind(saved)
							if kind == "" {
								if strings.Contains(strings.ToLower(it.Kind), "video") {
									kind = "video"
								} else {
									kind = "image"
								}
							}
							ts := time.Time{}
							if env.Payload.CompletedAtMs > 0 {
								ts = time.UnixMilli(env.Payload.CompletedAtMs).UTC()
							} else if parsed, pErr := time.Parse(time.RFC3339Nano, env.Timestamp); pErr == nil {
								ts = parsed.UTC()
							}
							title := "AI 生成图片"
							if kind == "video" {
								title = "AI 生成视频"
							}
							out = append(out, CodexGeneratedMedia{
								MediaID:     firstNonEmpty(it.ID, filepath.Base(saved)),
								Kind:        kind,
								Path:        saved,
								Title:       title,
								Prompt:      firstNonEmpty(it.RevisedPrompt, it.RevisedPromptSnake),
								CompletedAt: ts,
							})
							seen[saved] = true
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
	return out
}

// EnrichCodexReplayedMedia injects EventWorkerMedia events into replayed Codex event streams
// for any generated images/videos stored in the Codex rollout that were not already emitted as worker.media.
func EnrichCodexReplayedMedia(threadID string, events []core.CanonicalEvent) []core.CanonicalEvent {
	if strings.TrimSpace(threadID) == "" || len(events) == 0 {
		return events
	}
	media := LoadCodexGeneratedMedia(threadID)
	if len(media) == 0 {
		return events
	}

	existingPaths := make(map[string]bool)
	for _, ev := range events {
		if ev.Type == core.EventWorkerMedia {
			var d MediaEventData
			if json.Unmarshal(ev.Payload, &d) == nil && d.Path != "" {
				existingPaths[d.Path] = true
			}
		}
	}

	var missing []CodexGeneratedMedia
	for _, m := range media {
		if !existingPaths[m.Path] {
			missing = append(missing, m)
		}
	}
	if len(missing) == 0 {
		return events
	}

	out := make([]core.CanonicalEvent, 0, len(events)+len(missing))
	used := make([]bool, len(missing))
	for _, ev := range events {
		// Insert any media completed on or before this event's timestamp right before the assistant reply.
		for i, m := range missing {
			if used[i] {
				continue
			}
			if !m.CompletedAt.IsZero() && !ev.Timestamp.IsZero() && !m.CompletedAt.After(ev.Timestamp) &&
				(ev.Type == core.EventWorkerDelta || ev.Type == core.EventWorkerUsage || ev.Type == core.EventSystemNotice) {
				mev := BuildMediaEvent(m.MediaID, m.Kind, m.Path, m.Title, m.Prompt)
				mev.SessionID = ev.SessionID
				mev.Worker = "codex"
				mev.Timestamp = m.CompletedAt
				out = append(out, mev)
				used[i] = true
			}
		}
		out = append(out, ev)
	}
	// Append any remaining media whose timestamp was after the last replayed event.
	lastEv := events[len(events)-1]
	for i, m := range missing {
		if used[i] {
			continue
		}
		mev := BuildMediaEvent(m.MediaID, m.Kind, m.Path, m.Title, m.Prompt)
		mev.SessionID = lastEv.SessionID
		mev.Worker = "codex"
		mev.Timestamp = m.CompletedAt
		out = append(out, mev)
	}
	return out
}
