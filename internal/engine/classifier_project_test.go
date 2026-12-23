package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TyrantLucifer/axon/internal/core"
	"github.com/TyrantLucifer/axon/internal/onecontext"
	"github.com/TyrantLucifer/axon/internal/store"
)

func TestAutoAssignProjectInClassifyAndUndo(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(filepath.Join(tmp, "axon.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	vault, err := onecontext.NewVault(filepath.Join(tmp, "vault"), "default", st)
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}

	mgr := NewManager(Options{
		DataDir: tmp,
		Store:   st,
		Bus:     core.NewEventBus(),
		Router:  core.NewRouter("mock", "mock"),
		Vault:   vault,
	})

	projMain, err := mgr.CreateProject(ctx, core.Project{
		Name:         "主站平台",
		Description:  "Acme 主站前后端",
		RepoPath:     filepath.Join(tmp, "acme-web"),
		Instructions: "负责 Acme Web 控制台与主站后端服务",
	})
	if err != nil {
		t.Fatalf("create projMain: %v", err)
	}
	projAxon, err := mgr.CreateProject(ctx, core.Project{
		Name:         "Axon 控制面",
		Description:  "个人 Super Agent 控制面",
		RepoPath:     filepath.Join(tmp, "axon"),
		Instructions: "Go daemon + Web UI + 飞书机器人控制面",
	})
	if err != nil {
		t.Fatalf("create projAxon: %v", err)
	}

	now := time.Now().UTC().Add(-2 * time.Hour)

	// 1. Scratch session with repo_path matching projMain -> L1 deterministic rule hit.
	sPath := core.Session{
		ID:        "sess_path_hit",
		Title:     "优化列表分页性能",
		Status:    core.SessionIdle,
		Zone:      "default",
		RepoPath:  filepath.Join(tmp, "acme-web"),
		CreatedAt: now,
		UpdatedAt: now,
	}
	// 2. Scratch session without repo_path, semantic mention of Axon -> AI high confidence hit.
	sSemantic := core.Session{
		ID:        "sess_sem_hit",
		Title:     "给飞书机器人加上待办提醒卡片",
		Status:    core.SessionIdle,
		Zone:      "default",
		CreatedAt: now,
		UpdatedAt: now,
	}
	// 3. Scratch session with low confidence -> should stay unassigned.
	sAmbiguous := core.Session{
		ID:        "sess_ambig",
		Title:     "Go context 超时原理",
		Status:    core.SessionIdle,
		Zone:      "default",
		CreatedAt: now,
		UpdatedAt: now,
	}
	// 4. Noise session -> must never be assigned to a project.
	sNoise := core.Session{
		ID:        "sess_noise_skip",
		Title:     "你好",
		Status:    core.SessionIdle,
		Zone:      "default",
		CreatedAt: now,
		UpdatedAt: now,
	}
	// 5. Manually locked scratch session (user explicitly moved out of project) -> must never be touched.
	sLocked := core.Session{
		ID:            "sess_proj_locked",
		Title:         "Axon 架构讨论",
		ProjectLocked: true,
		Status:        core.SessionIdle,
		Zone:          "default",
		RepoPath:      filepath.Join(tmp, "axon"),
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	for _, s := range []core.Session{sPath, sSemantic, sAmbiguous, sNoise, sLocked} {
		if err := st.CreateSession(ctx, s); err != nil {
			t.Fatalf("create session %s: %v", s.ID, err)
		}
		if s.ID != sNoise.ID {
			_ = st.UpsertSummary(ctx, s.ID, s.Title, "default", s.Title+" 详细记录")
		}
	}

	var capturedSysPrompt string
	mgr.utilityRunner = func(_ context.Context, _ core.UtilityConfig, sysPrompt, _ string) (string, error) {
		capturedSysPrompt = sysPrompt
		resp := []map[string]any{
			{
				"id":                 sPath.ID,
				"category":           "coding",
				"tags":               []string{"分页"},
				"project_id":         projMain.ID,
				"project_confidence": "high",
			},
			{
				"id":                 sSemantic.ID,
				"category":           "coding",
				"tags":               []string{"飞书", "待办"},
				"project_id":         projAxon.ID,
				"project_confidence": "high",
			},
			{
				"id":                 sAmbiguous.ID,
				"category":           "research",
				"tags":               []string{"Go"},
				"project_id":         projAxon.ID,
				"project_confidence": "low",
			},
		}
		b, _ := json.Marshal(resp)
		return string(b), nil
	}

	stAI, err := mgr.StartBatchClassifyWithOptions(ctx, core.BatchClassifyOptions{
		Mode:              "ai",
		Force:             true,
		AutoAssignProject: true,
	})
	if err != nil {
		t.Fatalf("StartBatchClassifyWithOptions(ai): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for stAI.Running && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		stAI = mgr.GetBatchClassifyStatus()
	}
	if stAI.Running {
		t.Fatalf("batch classify did not finish in time")
	}

	if !strings.Contains(capturedSysPrompt, projMain.ID) || !strings.Contains(capturedSysPrompt, projAxon.ID) {
		t.Fatalf("expected project catalog in LLM system prompt, got: %s", capturedSysPrompt)
	}
	if stAI.ProjectAssigned != 2 || !stAI.CanUndoProjectAssign {
		t.Fatalf("expected 2 auto-assigned projects with undo enabled, got %+v", stAI)
	}

	gotPath, _ := st.GetSession(ctx, sPath.ID)
	if gotPath.ProjectID != projMain.ID || gotPath.ProjectLocked {
		t.Fatalf("expected sPath auto-assigned (unlocked) to %s, got %+v", projMain.ID, gotPath)
	}
	gotSem, _ := st.GetSession(ctx, sSemantic.ID)
	if gotSem.ProjectID != projAxon.ID || gotSem.ProjectLocked {
		t.Fatalf("expected sSemantic auto-assigned (unlocked) to %s, got %+v", projAxon.ID, gotSem)
	}
	gotAmbig, _ := st.GetSession(ctx, sAmbiguous.ID)
	if gotAmbig.ProjectID != "" {
		t.Fatalf("low confidence session should remain unassigned, got %q", gotAmbig.ProjectID)
	}
	gotNoise, _ := st.GetSession(ctx, sNoise.ID)
	if gotNoise.ProjectID != "" {
		t.Fatalf("noise session should remain unassigned, got %q", gotNoise.ProjectID)
	}
	gotLocked, _ := st.GetSession(ctx, sLocked.ID)
	if gotLocked.ProjectID != "" {
		t.Fatalf("project-locked session must never be overwritten, got %q", gotLocked.ProjectID)
	}

	// Manually lock sPath before undo -> undo should only revert sSemantic!
	if _, err := mgr.AssignSessionProject(ctx, sPath.ID, projMain.ID); err != nil {
		t.Fatalf("AssignSessionProject: %v", err)
	}
	reverted, err := mgr.UndoLastAutoProjectAssign(ctx)
	if err != nil {
		t.Fatalf("UndoLastAutoProjectAssign: %v", err)
	}
	if reverted != 1 {
		t.Fatalf("expected 1 reverted session (skipping manually locked sPath), got %d", reverted)
	}
	gotPathAfter, _ := st.GetSession(ctx, sPath.ID)
	gotSemAfter, _ := st.GetSession(ctx, sSemantic.ID)
	if gotPathAfter.ProjectID != projMain.ID {
		t.Fatalf("manually locked session should stay in %s, got %q", projMain.ID, gotPathAfter.ProjectID)
	}
	if gotSemAfter.ProjectID != "" {
		t.Fatalf("auto-assigned session should be reverted to empty, got %q", gotSemAfter.ProjectID)
	}
}
