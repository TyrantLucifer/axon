package feishu

import (
	"testing"
)

func TestParseSelfCommandTodo(t *testing.T) {
	cases := []struct {
		input    string
		wantCmd  string
		wantTask string
	}{
		{"/a todo 明天10点对齐数据基建方案", "/a todo", "明天10点对齐数据基建方案"},
		{"/a 待办 下午3点确认灰度名单", "/a todo", "下午3点确认灰度名单"},
		{"/a 待办：把刚才讨论整理成待办", "/a todo", "把刚才讨论整理成待办"},
		{"/a 待办，替换 legacy 接口", "/a todo", "替换 legacy 接口"},
		{"/a 待办, 替换 legacy 接口", "/a todo", "替换 legacy 接口"},
		{"/a 待办、替换 legacy 接口", "/a todo", "替换 legacy 接口"},
		{"/a，待办，替换 legacy 接口", "/a todo", "替换 legacy 接口"},
		{"/a todo 跟进告警", "/a todo", "跟进告警"},
	}
	for _, tc := range cases {
		cmd, ok := ParseSelfCommand(tc.input, nil, nil)
		if !ok {
			t.Fatalf("ParseSelfCommand(%q) expected ok=true", tc.input)
		}
		if cmd.TargetKind != "todo" {
			t.Fatalf("ParseSelfCommand(%q) TargetKind=%q, want todo", tc.input, cmd.TargetKind)
		}
		if cmd.Command != tc.wantCmd || cmd.Task != tc.wantTask {
			t.Fatalf("ParseSelfCommand(%q) got cmd=%q task=%q, want cmd=%q task=%q",
				tc.input, cmd.Command, cmd.Task, tc.wantCmd, tc.wantTask)
		}
	}

	// Non-todo commands containing "待办" as part of a normal sentence must NOT be hijacked as todo capture.
	nonTodo, ok := ParseSelfCommand("/a 待办任务为什么没有触发，排查下", nil, nil)
	if !ok || nonTodo.TargetKind != "thread_session" {
		t.Fatalf("expected normal /a thread_session for non-separated sentence, got ok=%v cmd=%+v", ok, nonTodo)
	}
	// Paths like /todo/list must still be rejected.
	if cmd, ok := ParseSelfCommand("/todo/list", nil, nil); ok {
		t.Fatalf("expected /todo/list to be ignored as path, got %+v", cmd)
	}
}
