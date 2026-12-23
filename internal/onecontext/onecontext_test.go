package onecontext

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TyrantLucifer/axon/internal/store"
)

func TestVaultMCPAndSkillsSync(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	vault, err := NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatalf("NewVault failed: %v", err)
	}

	if err := st.UpsertSummary(ctx, "ext:codex:abc", "Fix payment retry", "default", "Resolved mutex deadlock in retry handler"); err != nil {
		t.Fatalf("UpsertSummary failed: %v", err)
	}

	srv := NewMCPServer(vault, st)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveErrCh := make(chan error, 1)
	go func() {
		err := srv.ServeStdio(ctx, inR, outW)
		_ = outW.Close()
		serveErrCh <- err
	}()

	sc := bufio.NewScanner(outR)
	var outLines []string
	sendAndRead := func(line string) string {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
		if !sc.Scan() {
			t.Fatalf("expected response line for %s (err=%v)", line, sc.Err())
		}
		resp := sc.Text()
		outLines = append(outLines, resp)
		return resp
	}

	sendAndRead(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	sendAndRead(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	sendAndRead(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_upsert","arguments":{"topic":"devbox-rules","content":"Always run make verify on devbox-01."}}}`)
	sendAndRead(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_search","arguments":{"query":"verify"}}}`)
	sendAndRead(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"session_recall","arguments":{"query":"deadlock"}}}`)
	_ = inW.Close()

	if err := <-serveErrCh; err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	got := strings.Join(outLines, "\n")
	for _, want := range []string{"axon-onecontext", "memory_search", "devbox-rules", "devbox-01", "ext:codex:abc"} {
		if !strings.Contains(got, want) {
			t.Fatalf("MCP stdio output missing %q:\n%s", want, got)
		}
	}

	// Verify SyncSkills safely symlinks new skills and preserves non-symlink user folders.
	srcSkills := filepath.Join(tmp, "skills")
	targetSkills := filepath.Join(tmp, "codex-skills")
	_ = os.MkdirAll(filepath.Join(srcSkills, "my-skill"), 0o755)
	_ = os.MkdirAll(filepath.Join(srcSkills, "existing-user-skill"), 0o755)
	_ = os.MkdirAll(filepath.Join(targetSkills, "existing-user-skill"), 0o755)

	res, err := SyncSkills(srcSkills, []string{targetSkills})
	if err != nil {
		t.Fatalf("SyncSkills failed: %v", err)
	}
	if len(res) != 1 || len(res[0].Linked) != 1 || res[0].Linked[0] != "my-skill" || len(res[0].Skipped) != 1 {
		t.Fatalf("unexpected SyncSkills result: %+v", res)
	}
}
