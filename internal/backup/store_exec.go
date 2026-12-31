package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
)

func init() {
	RegisterDriver("exec", newExecStore)
}

// ExecStore delegates BlobStore operations to an external executable or adapter script.
//
// Protocol (args appended after configured TargetConfig.Args):
//   - put <key>       : reads object bytes from stdin; exit 0 on success
//   - get <key>       : writes object bytes to stdout; exit 44 (or stderr "NOT_FOUND") for ErrNotFound
//   - stat <key>      : writes JSON ObjectInfo {"key":"...","size":123} to stdout; exit 44 for ErrNotFound
//   - list <prefix>   : writes either a JSON array of ObjectInfo or NDJSON ObjectInfo lines to stdout
//   - delete <key>    : deletes object (idempotent); exit 0 on success
//
// This keeps Axon completely open to rclone, gsutil, qshell, SFTP, or any private storage backend
// without coupling provider SDKs into the Axon binary.
type ExecStore struct {
	command string
	args    []string
	env     []string
	prefix  string
}

func newExecStore(cfg TargetConfig) (BlobStore, error) {
	cmd := strings.TrimSpace(cfg.Command)
	if cmd == "" {
		return nil, errors.New("exec backup store requires non-empty command")
	}
	pref := strings.Trim(strings.ReplaceAll(strings.TrimSpace(cfg.Prefix), "\\", "/"), "/")
	if pref != "" {
		normPref, err := normalizeStoreKey(pref)
		if err != nil {
			return nil, fmt.Errorf("invalid exec prefix %q: %w", cfg.Prefix, err)
		}
		pref = normPref
	}
	env := os.Environ()
	for k, v := range cfg.Env {
		env = append(env, k+"="+v)
	}
	return &ExecStore{
		command: cmd,
		args:    append([]string(nil), cfg.Args...),
		env:     env,
		prefix:  pref,
	}, nil
}

func (e *ExecStore) Type() string { return "exec" }

func (e *ExecStore) fullKey(key string) (string, error) {
	clean, err := normalizeStoreKey(key)
	if err != nil {
		return "", err
	}
	if e.prefix == "" {
		return clean, nil
	}
	return e.prefix + "/" + clean, nil
}

func (e *ExecStore) stripPrefix(full string) (string, bool) {
	if e.prefix == "" {
		return full, true
	}
	p := e.prefix + "/"
	if !strings.HasPrefix(full, p) {
		return "", false
	}
	return strings.TrimPrefix(full, p), true
}

func (e *ExecStore) buildCmd(ctx context.Context, op, arg string) *exec.Cmd {
	fullArgs := make([]string, 0, len(e.args)+2)
	fullArgs = append(fullArgs, e.args...)
	fullArgs = append(fullArgs, op, arg)
	cmd := exec.CommandContext(ctx, e.command, fullArgs...)
	cmd.Env = e.env
	return cmd
}

func (e *ExecStore) Put(ctx context.Context, key string, r io.Reader, _ int64) error {
	fk, err := e.fullKey(key)
	if err != nil {
		return err
	}
	cmd := e.buildCmd(ctx, "put", fk)
	cmd.Stdin = r
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("exec store put %q: %w (%s)", key, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (e *ExecStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	fk, err := e.fullKey(key)
	if err != nil {
		return nil, err
	}
	cmd := e.buildCmd(ctx, "get", fk)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isExecNotFound(err, stderr.String()) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, fmt.Errorf("exec store get %q: %w (%s)", key, err, strings.TrimSpace(stderr.String()))
	}
	return io.NopCloser(bytes.NewReader(stdout.Bytes())), nil
}

func (e *ExecStore) Stat(ctx context.Context, key string) (ObjectInfo, error) {
	cleanKey, err := normalizeStoreKey(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	fk, err := e.fullKey(cleanKey)
	if err != nil {
		return ObjectInfo{}, err
	}
	cmd := e.buildCmd(ctx, "stat", fk)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isExecNotFound(err, stderr.String()) {
			return ObjectInfo{}, fmt.Errorf("%w: %s", ErrNotFound, cleanKey)
		}
		return ObjectInfo{}, fmt.Errorf("exec store stat %q: %w (%s)", cleanKey, err, strings.TrimSpace(stderr.String()))
	}
	var info ObjectInfo
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &info); err != nil {
		return ObjectInfo{}, fmt.Errorf("exec store stat %q invalid json: %w", cleanKey, err)
	}
	info.Key = cleanKey
	return info, nil
}

func (e *ExecStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	normPrefix := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
	fullPrefix := normPrefix
	if e.prefix != "" {
		if normPrefix == "" {
			fullPrefix = e.prefix + "/"
		} else {
			fullPrefix = e.prefix + "/" + normPrefix
		}
	}
	cmd := e.buildCmd(ctx, "list", fullPrefix)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("exec store list %q: %w (%s)", prefix, err, strings.TrimSpace(stderr.String()))
	}
	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, nil
	}
	var parsed []ObjectInfo
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, fmt.Errorf("exec store list json array: %w", err)
		}
	} else {
		sc := bufio.NewScanner(bytes.NewReader(raw))
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var item ObjectInfo
			if err := json.Unmarshal(line, &item); err != nil {
				return nil, fmt.Errorf("exec store list ndjson: %w", err)
			}
			parsed = append(parsed, item)
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]ObjectInfo, 0, len(parsed))
	for _, item := range parsed {
		rel, ok := e.stripPrefix(item.Key)
		if !ok || rel == "" {
			continue
		}
		if normPrefix != "" && !strings.HasPrefix(rel, normPrefix) {
			continue
		}
		item.Key = rel
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (e *ExecStore) Delete(ctx context.Context, key string) error {
	fk, err := e.fullKey(key)
	if err != nil {
		return err
	}
	cmd := e.buildCmd(ctx, "delete", fk)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if isExecNotFound(err, stderr.String()) {
			return nil
		}
		return fmt.Errorf("exec store delete %q: %w (%s)", key, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func isExecNotFound(err error, stderr string) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 44 {
		return true
	}
	return strings.Contains(strings.ToUpper(stderr), "NOT_FOUND")
}
