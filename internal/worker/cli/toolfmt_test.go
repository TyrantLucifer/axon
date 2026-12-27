package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildToolCallPayloadAskQuestion(t *testing.T) {
	args := map[string]any{
		"questions": []any{
			map[string]any{
				"question":        "仓库可见性怎么定？",
				"options":         []any{"(Recommended) public", "private"},
				"is_multi_select": false,
			},
			map[string]any{
				"question":        "展示形态选哪种？",
				"options":         []any{"(Recommended) MkDocs", "Slidev"},
				"is_multi_select": false,
			},
		},
	}

	raw := buildToolCallPayload("call_q1", "ask_question", args, "", "", "Run ask_question")
	var got ToolEventData
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if got.Category != "question" {
		t.Fatalf("expected category=question, got %q", got.Category)
	}
	if got.Title != "向用户确认" {
		t.Fatalf("expected title=向用户确认, got %q", got.Title)
	}
	if !strings.Contains(got.Summary, "2 个待确认问题") || !strings.Contains(got.Summary, "仓库可见性怎么定") {
		t.Fatalf("unexpected summary: %q", got.Summary)
	}
	if _, ok := got.Args["questions"]; !ok {
		t.Fatalf("expected args.questions to be preserved")
	}

	// Single Claude AskUserQuestion tool call.
	claudeArgs := map[string]any{
		"questions": []any{
			map[string]any{
				"question":    "Which database should we use?",
				"header":      "DB",
				"multiSelect": false,
				"options": []any{
					map[string]any{"label": "SQLite", "description": "Zero config"},
					map[string]any{"label": "Postgres", "description": "Production scale"},
				},
			},
		},
	}
	rawClaude := buildToolCallPayload("call_q2", "AskUserQuestion", claudeArgs, "", "", "")
	var gotClaude ToolEventData
	if err := json.Unmarshal(rawClaude, &gotClaude); err != nil {
		t.Fatalf("unmarshal claude payload: %v", err)
	}
	if gotClaude.Category != "question" || gotClaude.Title != "向用户确认" {
		t.Fatalf("unexpected claude classification: cat=%q title=%q", gotClaude.Category, gotClaude.Title)
	}
	if gotClaude.Summary != "Which database should we use?" {
		t.Fatalf("unexpected single question summary: %q", gotClaude.Summary)
	}
}
